// Package authz implements Envoy's external authorization service
// (envoy.service.auth.v3). Envoy has already validated any JWT (jwt_authn) and
// parsed the model from the request body (json_to_metadata) or set it on the route;
// this service maps the caller to a bucket, checks the model is registered and
// enabled for its client application, and hands Envoy the limits to enforce.
// Counting is done by the rate limit server. It authorizes LLM calls only: ext_authz
// doesn't run on the admin API and /v1/me, which authorize the caller themselves
// (see package identity).
package authz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/structpb"

	"example.com/llm-access/internal/cache"
	"example.com/llm-access/internal/identity"
	"example.com/llm-access/internal/store"
)

// Metadata namespaces, as configured in envoy.yaml.
const (
	nsJWT     = "envoy.filters.http.jwt_authn"
	jwtField  = "jwt_payload"
	nsRequest = "llm.request"
)

// Headers set on the request to the LLM backend after authorization. Any
// client-sent value is overwritten, or removed when there is no value.
const (
	HeaderBucket    = "x-gw-bucket"
	HeaderClientApp = "x-gw-client-app"
	HeaderSubject   = "x-gw-subject"
	HeaderMethod    = "x-gw-auth-method"
)

const (
	MethodOAuth2 = "oauth2"
	MethodAPIKey = "api_key"
)

// APIKeyPrefix starts every API key. Envoy's jwt_authn rules match it too, to skip
// JWT validation for API keys.
const APIKeyPrefix = "GW_"

type Server struct {
	authv3.UnimplementedAuthorizationServer

	cfg        identity.Config // the client id claims; roles aren't used for LLM calls
	store      *store.Store
	principals *cache.TTL[string, store.Principal]
	models     *cache.TTL[ModelKey, store.ModelAccess]
}

type ModelKey struct{ ClientApp, Model string }

func New(cfg identity.Config, st *store.Store, principals *cache.TTL[string, store.Principal], models *cache.TTL[ModelKey, store.ModelAccess]) *Server {
	return &Server{cfg: cfg, store: st, principals: principals, models: models}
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
	meta   map[string]any // extra dynamic metadata: model and limits
}

func (s *Server) Check(ctx context.Context, req *authv3.CheckRequest) (*authv3.CheckResponse, error) {
	attrs := req.GetAttributes()
	ext := attrs.GetContextExtensions()
	md := attrs.GetMetadataContext().GetFilterMetadata()

	// Every check is of an LLM call. Should ext_authz run on another route by
	// mistake, it fails closed: there's no model.
	a, err := s.checkLLM(ctx, ext, md, attrs.GetRequest().GetHttp().GetHeaders())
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

	// The caller's credentials, and the token payload jwt_authn forwards (for the
	// admin API and /v1/me), never reach the backend.
	remove := []string{"authorization", "x-api-key", identity.HeaderPayload}
	var set []*corev3.HeaderValueOption
	for _, h := range [][2]string{
		{HeaderBucket, a.p.BucketID},
		{HeaderClientApp, a.p.ClientAppID},
		{HeaderSubject, a.p.Subject},
		{HeaderMethod, a.method},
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

	// The descriptor values of the counters: the rows the budgets came from (the
	// model itself or "*", so a "*" budget is one counter for every model it covers),
	// and the model for the global budget.
	meta := map[string]any{"model": model, "requested_model": model}
	if ma.Bucket != nil {
		meta["model"] = ma.Bucket.Model
	}
	if ma.Client != nil {
		meta["client_model"] = ma.Client.Model
	}
	meta["rl_slot"], meta["rl_limit"] = rateLimitMetadata(ma)
	return allowed{p: p, method: method, meta: meta}, nil
}

// jwtIdentity reads the payload jwt_authn validated. ok is false without a token.
func (s *Server) jwtIdentity(md map[string]*structpb.Struct) (identity.Caller, bool) {
	payload := md[nsJWT].GetFields()[jwtField].GetStructValue()
	if payload == nil {
		return identity.Caller{}, false
	}
	return s.cfg.FromClaims(payload.AsMap()), true
}

func (s *Server) resolveOAuth(ctx context.Context, id identity.Caller) (store.Principal, error) {
	p, err := s.principals.Get(ctx, "oauth\x00"+id.ClientApp+"\x00"+id.Subject, func(ctx context.Context) (store.Principal, error) {
		return s.store.ResolveOAuth(ctx, id.ClientApp, id.Subject)
	})
	switch {
	case errors.Is(err, store.ErrUnknownClient):
		return p, deny(403, "permission_error", "client application %q is not registered", id.ClientApp)
	}
	return p, err
}

func (s *Server) authenticate(ctx context.Context, md map[string]*structpb.Struct, headers map[string]string) (store.Principal, string, error) {
	// OAuth2: jwt_authn validated the token and put its payload in metadata.
	if id, ok := s.jwtIdentity(md); ok {
		if id.Subject == "" || id.ClientApp == "" {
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

// rateLimitMetadata turns the token budgets into what Envoy's rate limit rules read,
// one slot per budget:
//
//	tokens_month          per bucket          (descriptor: bucket, model)
//	client_tokens_month   per client app      (descriptor: client_app, client_model)
//	global_tokens_month   per model, globally (descriptor: requested_model)
//
//	rl_slot.<slot>  = "<slot>"                                   descriptor value; a slot
//	                                                             without a budget is skipped
//	rl_limit.<slot> = {requests_per_unit: N, unit: "MONTH"}      limit override sent to the
//	                                                             rate limit server (N tokens:
//	                                                             each token is one hit)
func rateLimitMetadata(ma store.ModelAccess) (slots, overrides map[string]any) {
	slots, overrides = map[string]any{}, map[string]any{}
	add := func(slot string, tokens uint64) {
		slots[slot] = slot
		overrides[slot] = map[string]any{
			"requests_per_unit": float64(min(tokens, math.MaxUint32)),
			"unit":              "MONTH",
		}
	}
	if ma.Bucket != nil {
		add("tokens_month", ma.Bucket.Tokens)
	}
	if ma.Client != nil {
		add("client_tokens_month", ma.Client.Tokens)
	}
	if ma.Global != nil {
		add("global_tokens_month", *ma.Global)
	}
	return slots, overrides
}

func setHeader(k, v string) *corev3.HeaderValueOption {
	return &corev3.HeaderValueOption{
		Header:       &corev3.HeaderValue{Key: k, Value: v},
		AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
	}
}
