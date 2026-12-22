// Package authz implements Envoy's external authorization service
// (envoy.service.auth.v3). Envoy has already validated any JWT (jwt_authn) and
// parsed the model from the request body (json_to_metadata) or set it on the route;
// this service maps the caller to a bucket, checks the model is registered and
// enabled for its client application, and hands Envoy the limits to enforce.
// Counting is done by the rate limit server. It also authorizes the self-service
// API key endpoints (user role), the admin API (admin role) and /v1/me (any valid
// access token).
package authz

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/structpb"

	"example.com/llm-access/internal/cache"
	"example.com/llm-access/internal/limits"
	"example.com/llm-access/internal/store"
)

// Metadata namespaces, as configured in envoy.yaml.
const (
	nsJWT     = "envoy.filters.http.jwt_authn"
	jwtField  = "jwt_payload"
	nsRequest = "llm.request"
)

// Headers set on the request after authorization. Any client-sent value is
// overwritten, or removed when there is no value.
const (
	HeaderBucket    = "x-gw-bucket"
	HeaderClientApp = "x-gw-client-app"
	HeaderSubject   = "x-gw-subject"
	HeaderMethod    = "x-gw-auth-method"
	HeaderRoles     = "x-gw-roles" // comma-separated RoleAdmin / RoleUser; keys and admin routes only
)

const (
	MethodOAuth2 = "oauth2"
	MethodAPIKey = "api_key"
)

// Roles, mapped from the configured role values in the access token's roles claim.
// API keys have no roles.
const (
	RoleAdmin = "admin" // the admin API
	RoleUser  = "user"  // self-service API keys, on client applications that allow it
)

// Routes, from the ext_authz context extension "route" in envoy.yaml. Any other
// value (or none) is an LLM route.
const (
	RouteKeys  = "keys"
	RouteAdmin = "admin"
	RouteMe    = "me"
)

// APIKeyPrefix starts every API key. Envoy's jwt_authn rules match it too, to skip
// JWT validation for API keys.
const APIKeyPrefix = "GW_"

type Config struct {
	ClientIDClaims    []string // first non-empty claim wins, e.g. client_id, azp
	AutoCreateBuckets bool
	RolesClaim        string // e.g. roles
	AdminRole         string // role value of RoleAdmin, e.g. Gateway.Admin
	UserRole          string // role value of RoleUser, e.g. Gateway.User
}

type Server struct {
	authv3.UnimplementedAuthorizationServer

	cfg        Config
	store      *store.Store
	principals *cache.TTL[string, store.Principal]
	models     *cache.TTL[ModelKey, store.ModelAccess]
}

type ModelKey struct{ ClientApp, Model string }

func New(cfg Config, st *store.Store, principals *cache.TTL[string, store.Principal], models *cache.TTL[ModelKey, store.ModelAccess]) *Server {
	return &Server{cfg: cfg, store: st, principals: principals, models: models}
}

// HasRole reports whether the request headers that ext_authz set carry a role.
func HasRole(h http.Header, role string) bool {
	return slices.Contains(strings.Split(h.Get(HeaderRoles), ","), role)
}

// denial is an authorization failure with the HTTP status Envoy should return.
type denial struct {
	status  int
	errType string
	msg     string
}

func (d *denial) Error() string { return d.msg }

func deny(status int, errType, format string, args ...any) *denial {
	return &denial{status: status, errType: errType, msg: fmt.Sprintf(format, args...)}
}

// allowed is a successful check.
type allowed struct {
	p      store.Principal
	method string
	roles  []string       // passed on to the keys and admin endpoints
	meta   map[string]any // extra dynamic metadata: model and limits
}

func (s *Server) Check(ctx context.Context, req *authv3.CheckRequest) (*authv3.CheckResponse, error) {
	attrs := req.GetAttributes()
	ext := attrs.GetContextExtensions()
	md := attrs.GetMetadataContext().GetFilterMetadata()

	var a allowed
	var err error
	switch ext["route"] {
	case RouteAdmin:
		a, err = s.checkAdmin(md)
	case RouteKeys:
		a, err = s.checkKeys(ctx, md)
	case RouteMe:
		a, err = s.checkMe(md)
	default:
		a, err = s.checkLLM(ctx, ext, md, attrs.GetRequest().GetHttp().GetHeaders())
	}
	if err != nil {
		return s.denied(err), nil
	}
	return a.response()
}

func (a allowed) response() (*authv3.CheckResponse, error) {
	meta := map[string]any{"auth_method": a.method}
	for k, v := range map[string]string{
		"bucket":     a.p.BucketID,
		"client_app": a.p.ClientAppID,
		"subject":    a.p.Subject,
		"api_key_id": a.p.APIKeyID, // for the access log; the key itself is never logged
	} {
		if v != "" {
			meta[k] = v
		}
	}
	for k, v := range a.meta {
		meta[k] = v
	}
	dm, err := structpb.NewStruct(meta)
	if err != nil {
		return nil, err
	}

	// The caller's credentials never reach the backend.
	remove := []string{"authorization", "x-api-key"}
	var set []*corev3.HeaderValueOption
	for _, h := range [][2]string{
		{HeaderBucket, a.p.BucketID},
		{HeaderClientApp, a.p.ClientAppID},
		{HeaderSubject, a.p.Subject},
		{HeaderMethod, a.method},
		{HeaderRoles, strings.Join(a.roles, ",")},
	} {
		if h[1] != "" {
			set = append(set, setHeader(h[0], h[1]))
		} else {
			remove = append(remove, h[0])
		}
	}
	return &authv3.CheckResponse{
		Status:          &rpcstatus.Status{Code: int32(codes.OK)},
		DynamicMetadata: dm,
		HttpResponse: &authv3.CheckResponse_OkResponse{OkResponse: &authv3.OkHttpResponse{
			Headers:         set,
			HeadersToRemove: remove,
		}},
	}, nil
}

// checkAdmin: the admin API needs an OAuth2 token with the admin role. The token's
// client application doesn't have to be registered.
func (s *Server) checkAdmin(md map[string]*structpb.Struct) (allowed, error) {
	id, ok := s.jwtIdentity(md)
	if !ok {
		return allowed{}, deny(401, "authentication_error", "the admin API requires an OAuth2 access token")
	}
	if id.sub == "" {
		return allowed{}, deny(401, "authentication_error", "the access token has no sub claim")
	}
	if !slices.Contains(id.roles, RoleAdmin) {
		return allowed{}, deny(403, "permission_error", "the admin API requires the %s role", s.cfg.AdminRole)
	}
	return allowed{
		p:      store.Principal{ClientAppID: id.clientID, Subject: id.sub},
		method: MethodOAuth2,
		roles:  id.roles,
	}, nil
}

// checkMe: /v1/me tells a signed-in user who they are to the gateway (subject, client
// application, roles), so a portal can show what they may manage. Any valid access
// token with a sub: no role needed, and the client application needn't be registered.
func (s *Server) checkMe(md map[string]*structpb.Struct) (allowed, error) {
	id, ok := s.jwtIdentity(md)
	if !ok {
		return allowed{}, deny(401, "authentication_error", "/v1/me requires an OAuth2 access token")
	}
	if id.sub == "" {
		return allowed{}, deny(401, "authentication_error", "the access token has no sub claim")
	}
	return allowed{
		p:      store.Principal{ClientAppID: id.clientID, Subject: id.sub},
		method: MethodOAuth2,
		roles:  id.roles,
	}, nil
}

// checkKeys: self-service API keys need an OAuth2 token with the user role, of a
// client application that allows self-service.
func (s *Server) checkKeys(ctx context.Context, md map[string]*structpb.Struct) (allowed, error) {
	id, ok := s.jwtIdentity(md)
	if !ok {
		return allowed{}, deny(401, "authentication_error", "managing API keys requires an OAuth2 access token")
	}
	if id.sub == "" || id.clientID == "" {
		return allowed{}, deny(401, "authentication_error", "the access token has no sub or client id claim")
	}
	if !slices.Contains(id.roles, RoleUser) {
		return allowed{}, deny(403, "permission_error", "managing API keys requires the %s role", s.cfg.UserRole)
	}
	app, err := s.store.ClientApp(ctx, id.clientID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return allowed{}, deny(403, "permission_error", "client application %q is not registered", id.clientID)
	case err != nil:
		return allowed{}, err
	case !app.SelfService:
		return allowed{}, deny(403, "permission_error", "client application %q does not allow self-service API key management", id.clientID)
	}
	p, err := s.resolveOAuth(ctx, id)
	if err != nil {
		return allowed{}, err
	}
	return allowed{p: p, method: MethodOAuth2, roles: id.roles}, nil
}

// checkLLM: an LLM call with an OAuth2 token or an API key.
func (s *Server) checkLLM(ctx context.Context, ext map[string]string, md map[string]*structpb.Struct, headers map[string]string) (allowed, error) {
	p, method, err := s.authenticate(ctx, md, headers)
	if err != nil {
		return allowed{}, err
	}

	// The model a route names (the Azure provider routes), else the one in the body.
	model := ext["model"]
	if model == "" {
		model = md[nsRequest].GetFields()["model"].GetStringValue()
	}
	if model == "" {
		return allowed{}, deny(400, "invalid_request_error", "the request body must be JSON with a \"model\" field")
	}
	ma, err := s.models.Get(ctx, ModelKey{p.ClientAppID, model}, func(ctx context.Context) (store.ModelAccess, error) {
		return s.store.ModelAccess(ctx, p.ClientAppID, model)
	})
	switch {
	case err != nil:
		return allowed{}, err
	case !ma.Registered:
		return allowed{}, deny(403, "permission_error", "model %q is not available", model)
	case !ma.Enabled:
		return allowed{}, deny(403, "permission_error", "model %q is disabled", model)
	case !ma.ClientAllowed():
		return allowed{}, deny(403, "permission_error", "model %q is not enabled for client application %q", model, p.ClientAppID)
	}

	meta := map[string]any{
		// The descriptor values of the counters: the row sets the limits came from
		// (the model itself or "*"), and the model for the global limit.
		"model":           cmp.Or(ma.BucketModel, model),
		"requested_model": model,
	}
	if ma.ClientModel != "" {
		meta["client_model"] = ma.ClientModel
	}
	meta["rl_slot"], meta["rl_limit"] = rateLimitMetadata(ma)
	return allowed{p: p, method: method, meta: meta}, nil
}

// identity is what an access token says about the caller.
type identity struct {
	clientID, sub string
	roles         []string
}

// jwtIdentity reads the payload jwt_authn validated. ok is false without a token.
func (s *Server) jwtIdentity(md map[string]*structpb.Struct) (identity, bool) {
	payload := md[nsJWT].GetFields()[jwtField].GetStructValue()
	if payload == nil {
		return identity{}, false
	}
	claims := payload.GetFields()
	id := identity{sub: claims["sub"].GetStringValue()}
	for _, c := range s.cfg.ClientIDClaims {
		if id.clientID = claims[c].GetStringValue(); id.clientID != "" {
			break
		}
	}
	id.roles = s.roles(claims[s.cfg.RolesClaim])
	return id, true
}

// roles maps the roles claim (a list, or a space-separated string) to RoleAdmin and
// RoleUser. Other values are ignored.
func (s *Server) roles(v *structpb.Value) []string {
	var values []string
	switch x := v.GetKind().(type) {
	case *structpb.Value_ListValue:
		for _, e := range x.ListValue.GetValues() {
			values = append(values, e.GetStringValue())
		}
	case *structpb.Value_StringValue:
		values = strings.Fields(x.StringValue)
	}
	var out []string
	if slices.Contains(values, s.cfg.AdminRole) {
		out = append(out, RoleAdmin)
	}
	if slices.Contains(values, s.cfg.UserRole) {
		out = append(out, RoleUser)
	}
	return out
}

func (s *Server) resolveOAuth(ctx context.Context, id identity) (store.Principal, error) {
	p, err := s.principals.Get(ctx, "oauth\x00"+id.clientID+"\x00"+id.sub, func(ctx context.Context) (store.Principal, error) {
		return s.store.ResolveOAuth(ctx, id.clientID, id.sub, s.cfg.AutoCreateBuckets)
	})
	switch {
	case errors.Is(err, store.ErrUnknownClient):
		return p, deny(403, "permission_error", "client application %q is not registered", id.clientID)
	case errors.Is(err, store.ErrNoBucket):
		return p, deny(403, "permission_error", "no bucket is configured for this user")
	}
	return p, err
}

func (s *Server) authenticate(ctx context.Context, md map[string]*structpb.Struct, headers map[string]string) (store.Principal, string, error) {
	// OAuth2: jwt_authn validated the token and put its payload in metadata.
	if id, ok := s.jwtIdentity(md); ok {
		if id.sub == "" || id.clientID == "" {
			return store.Principal{}, "", deny(401, "authentication_error", "the access token has no sub or client id claim")
		}
		p, err := s.resolveOAuth(ctx, id)
		return p, MethodOAuth2, err
	}

	// API keys are only accepted as "Authorization: Bearer GW_...".
	var key string
	if auth := headers["authorization"]; len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		key = strings.TrimSpace(auth[7:])
	}
	if key == "" {
		msg := "missing credentials: send an OAuth2 access token or an API key in the Authorization header"
		if headers["x-api-key"] != "" {
			msg = "API keys must be sent in the Authorization header: \"Authorization: Bearer " + APIKeyPrefix + "...\""
		}
		return store.Principal{}, "", deny(401, "authentication_error", "%s", msg)
	}
	if !strings.HasPrefix(key, APIKeyPrefix) {
		return store.Principal{}, "", deny(401, "authentication_error", "invalid API key")
	}

	sum := sha256.Sum256([]byte(key))
	p, err := s.principals.Get(ctx, "key\x00"+hex.EncodeToString(sum[:]), func(ctx context.Context) (store.Principal, error) {
		return s.store.ResolveAPIKey(ctx, sum[:])
	})
	if errors.Is(err, store.ErrNotFound) {
		return p, "", deny(401, "authentication_error", "invalid, expired or revoked API key")
	}
	return p, MethodAPIKey, err
}

func (s *Server) denied(err error) *authv3.CheckResponse {
	var d *denial
	if !errors.As(err, &d) {
		log.Printf("authorization error: %v", err)
		d = deny(503, "api_error", "authorization is temporarily unavailable")
	}

	body, _ := json.Marshal(map[string]any{"error": map[string]string{"type": d.errType, "message": d.msg}})
	hdrs := []*corev3.HeaderValueOption{setHeader("content-type", "application/json")}
	code := codes.PermissionDenied
	if d.status == 401 {
		code = codes.Unauthenticated
		hdrs = append(hdrs, setHeader("www-authenticate", `Bearer realm="llm-gateway"`))
	}
	return &authv3.CheckResponse{
		Status: &rpcstatus.Status{Code: int32(code), Message: d.msg},
		HttpResponse: &authv3.CheckResponse_DeniedResponse{DeniedResponse: &authv3.DeniedHttpResponse{
			Status:  &typev3.HttpStatus{Code: typev3.StatusCode(d.status)},
			Headers: hdrs,
			Body:    string(body),
		}},
	}
}

// rateLimitMetadata turns the configured limits into what Envoy's rate limit rules read.
// All limits are monthly, so Envoy has one slot per scope and kind:
//
//	requests_month, tokens_month   per bucket          (descriptor: bucket, model)
//	client_tokens_month            per client app      (descriptor: client_app, client_model)
//	global_tokens_month            per model, globally (descriptor: requested_model)
//
//	rl_slot.<slot>  = "<slot>"                                   descriptor value; a slot
//	                                                             without a limit is skipped
//	rl_limit.<slot> = {requests_per_unit: N, unit: "MONTH"}      limit override sent to the
//	                                                             rate limit server
func rateLimitMetadata(ma store.ModelAccess) (slots, overrides map[string]any) {
	slots, overrides = map[string]any{}, map[string]any{}
	add := func(prefix string, ls []limits.Limit) {
		for _, l := range ls {
			slot := prefix + l.Kind.String() + "_month"
			slots[slot] = slot
			overrides[slot] = map[string]any{
				"requests_per_unit": float64(min(l.Amount, math.MaxUint32)),
				"unit":              "MONTH",
			}
		}
	}
	add("", ma.Bucket)
	add("client_", ma.Client)
	add("global_", ma.Global)
	return slots, overrides
}

func setHeader(k, v string) *corev3.HeaderValueOption {
	return &corev3.HeaderValueOption{
		Header:       &corev3.HeaderValue{Key: k, Value: v},
		AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
	}
}
