// Package authz implements Envoy's external authorization service
// (envoy.service.auth.v3). Envoy has already validated any JWT (jwt_authn) and
// parsed the model from the request body (json_to_metadata); this service maps the
// caller to a bucket, checks the model is enabled for its client application, and
// hands Envoy the limits to enforce. Counting is done by the rate limit server.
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

	"example.com/llm-gateway/internal/cache"
	"example.com/llm-gateway/internal/limits"
	"example.com/llm-gateway/internal/store"
)

// Metadata namespaces, as configured in envoy.yaml.
const (
	nsJWT     = "envoy.filters.http.jwt_authn"
	jwtField  = "jwt_payload"
	nsRequest = "llm.request"
)

// Headers set on the request after authorization. Any client-sent value is overwritten.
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

type Config struct {
	ClientIDClaims    []string // first non-empty claim wins, e.g. client_id, azp
	AutoCreateBuckets bool
}

type Server struct {
	authv3.UnimplementedAuthorizationServer

	cfg        Config
	store      *store.Store
	principals *cache.TTL[string, store.Principal]
	models     *cache.TTL[ModelKey, store.ModelLimits]
}

type ModelKey struct{ ClientApp, Model string }

func New(cfg Config, st *store.Store, principals *cache.TTL[string, store.Principal], models *cache.TTL[ModelKey, store.ModelLimits]) *Server {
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

func (s *Server) Check(ctx context.Context, req *authv3.CheckRequest) (*authv3.CheckResponse, error) {
	attrs := req.GetAttributes()
	route := attrs.GetContextExtensions()["route"] // "keys" for the API key endpoints, else an LLM route
	md := attrs.GetMetadataContext().GetFilterMetadata()
	headers := attrs.GetRequest().GetHttp().GetHeaders()

	p, method, err := s.authenticate(ctx, route, md, headers)
	if err != nil {
		return s.denied(err), nil
	}

	meta := map[string]any{
		"bucket":      p.BucketID,
		"client_app":  p.ClientAppID,
		"subject":     p.Subject,
		"auth_method": method,
	}
	if p.APIKeyID != "" {
		meta["api_key_id"] = p.APIKeyID // for the access log; the key itself is never logged
	}

	if route != "keys" {
		model := md[nsRequest].GetFields()["model"].GetStringValue()
		if model == "" {
			return s.denied(deny(400, "invalid_request_error", "the request body must be JSON with a \"model\" field")), nil
		}
		ml, err := s.models.Get(ctx, ModelKey{p.ClientAppID, model}, func(ctx context.Context) (store.ModelLimits, error) {
			return s.store.ModelLimits(ctx, p.ClientAppID, model)
		})
		if err != nil {
			return s.denied(err), nil
		}
		if ml.Model == "" {
			return s.denied(deny(403, "permission_error", "model %q is not enabled for client application %q", model, p.ClientAppID)), nil
		}
		meta["model"] = ml.Model // the limits row set: the model itself or "*"
		meta["requested_model"] = model
		meta["rl_slot"], meta["rl_limit"] = rateLimitMetadata(ml.Limits)
	}

	dm, err := structpb.NewStruct(meta)
	if err != nil {
		return nil, err
	}
	return &authv3.CheckResponse{
		Status:          &rpcstatus.Status{Code: int32(codes.OK)},
		DynamicMetadata: dm,
		HttpResponse: &authv3.CheckResponse_OkResponse{OkResponse: &authv3.OkHttpResponse{
			Headers: []*corev3.HeaderValueOption{
				setHeader(HeaderBucket, p.BucketID),
				setHeader(HeaderClientApp, p.ClientAppID),
				setHeader(HeaderSubject, p.Subject),
				setHeader(HeaderMethod, method),
			},
			// The caller's credentials never reach the backend.
			HeadersToRemove: []string{"authorization", "x-api-key"},
		}},
	}, nil
}

func (s *Server) authenticate(ctx context.Context, route string, md map[string]*structpb.Struct, headers map[string]string) (store.Principal, string, error) {
	// OAuth2: jwt_authn validated the token and put its payload in metadata.
	if payload := md[nsJWT].GetFields()[jwtField].GetStructValue(); payload != nil {
		claims := payload.GetFields()
		sub := claims["sub"].GetStringValue()
		var clientID string
		for _, c := range s.cfg.ClientIDClaims {
			if clientID = claims[c].GetStringValue(); clientID != "" {
				break
			}
		}
		if sub == "" || clientID == "" {
			return store.Principal{}, "", deny(401, "authentication_error", "the access token has no sub or client id claim")
		}
		p, err := s.principals.Get(ctx, "oauth\x00"+clientID+"\x00"+sub, func(ctx context.Context) (store.Principal, error) {
			return s.store.ResolveOAuth(ctx, clientID, sub, s.cfg.AutoCreateBuckets)
		})
		switch {
		case errors.Is(err, store.ErrUnknownClient):
			return p, "", deny(403, "permission_error", "client application %q is not registered", clientID)
		case errors.Is(err, store.ErrNoBucket):
			return p, "", deny(403, "permission_error", "no bucket is configured for this user")
		}
		return p, MethodOAuth2, err
	}

	if route == "keys" {
		return store.Principal{}, "", deny(401, "authentication_error", "managing API keys requires an OAuth2 access token")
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
// All limits are monthly, so Envoy has one slot per kind ("requests_month", "tokens_month"):
//
//	rl_slot.<slot>  = "<slot>"                                   descriptor value; a slot
//	                                                             without a limit is skipped
//	rl_limit.<slot> = {requests_per_unit: N, unit: "MONTH"}      limit override sent to the
//	                                                             rate limit server
func rateLimitMetadata(ls []limits.Limit) (slots, overrides map[string]any) {
	slots, overrides = map[string]any{}, map[string]any{}
	for _, l := range ls {
		slot := l.Kind.String() + "_month"
		slots[slot] = slot
		overrides[slot] = map[string]any{
			"requests_per_unit": float64(min(l.Amount, math.MaxUint32)),
			"unit":              "MONTH",
		}
	}
	return slots, overrides
}

func setHeader(k, v string) *corev3.HeaderValueOption {
	return &corev3.HeaderValueOption{
		Header:       &corev3.HeaderValue{Key: k, Value: v},
		AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
	}
}
