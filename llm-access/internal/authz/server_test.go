package authz

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"example.com/llm-access/internal/identity"
	"example.com/llm-access/internal/store"
)

func testServer() *Server {
	return &Server{cfg: identity.Config{
		ClientIDClaims: []string{"client_id", "azp"},
		RolesClaim:     "roles",
		AdminRole:      "Gateway.Admin",
		GroupsClaim:    "groups",
	}}
}

// jwtMetadata is what jwt_authn puts in the metadata for a validated token.
func jwtMetadata(t *testing.T, claims map[string]any) map[string]*structpb.Struct {
	t.Helper()
	payload, err := structpb.NewStruct(map[string]any{jwtField: claims})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]*structpb.Struct{nsJWT: payload}
}

// checkRequest is a check with the context extensions of a route and, with claims,
// a token jwt_authn validated.
func checkRequest(t *testing.T, ext map[string]string, claims map[string]any) *authv3.CheckRequest {
	t.Helper()
	attrs := &authv3.AttributeContext{
		ContextExtensions: ext,
		Request:           &authv3.AttributeContext_Request{Http: &authv3.AttributeContext_HttpRequest{Path: "/v1/chat/completions"}},
	}
	if claims != nil {
		attrs.MetadataContext = &corev3.Metadata{FilterMetadata: jwtMetadata(t, claims)}
	}
	return &authv3.CheckRequest{Attributes: attrs}
}

func status(t *testing.T, res *authv3.CheckResponse) int {
	t.Helper()
	if d := res.GetDeniedResponse(); d != nil {
		return int(d.GetStatus().GetCode())
	}
	return 200
}

// No store: these are refused before it is used.
func TestLLMRouteNeedsCredentials(t *testing.T) {
	for name, tc := range map[string]struct {
		ext    map[string]string
		claims map[string]any
	}{
		"no credentials": {nil, nil},
		"no oid":         {nil, map[string]any{"client_id": "c"}},
		"sub only":       {nil, map[string]any{"sub": "u", "client_id": "c"}},
		"no client id":   {nil, map[string]any{"oid": "u", "roles": []any{"Gateway.Admin"}}},
		// The admin API and /v1/me no longer have their own checks: should ext_authz
		// run there by mistake, they are LLM calls and an admin token doesn't help.
		"old admin route": {map[string]string{"route": "admin"}, map[string]any{"oid": "root", "roles": []any{"Gateway.Admin"}}},
		"old me route":    {map[string]string{"route": "me"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := testServer().Check(context.Background(), checkRequest(t, tc.ext, tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if got := status(t, res); got != 401 {
				t.Fatalf("status = %d, want 401", got)
			}
		})
	}
}

func TestResponseHeaders(t *testing.T) {
	res, err := allowed{
		p:      store.Principal{ClientAppID: "chat-app", OID: "alice", BucketID: "b1"},
		method: MethodOAuth2,
	}.response()
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]string{}
	for _, h := range res.GetOkResponse().GetHeaders() {
		set[h.GetHeader().GetKey()] = h.GetHeader().GetValue()
	}
	want := map[string]string{HeaderBucket: "b1", HeaderClientApp: "chat-app", HeaderOID: "alice", HeaderMethod: MethodOAuth2}
	if !reflect.DeepEqual(set, want) {
		t.Fatalf("headers = %v, want %v", set, want)
	}
	// Credentials and the forwarded token payload never reach the backend.
	removed := res.GetOkResponse().GetHeadersToRemove()
	for _, h := range []string{"authorization", "x-api-key", identity.HeaderPayload} {
		if !contains(removed, h) {
			t.Errorf("%s should be removed: %v", h, removed)
		}
	}

	// A client application's own key: no oid, so a client-sent one is removed.
	res, _ = allowed{p: store.Principal{ClientAppID: "chat-app", BucketID: "b2"}, method: MethodAPIKey}.response()
	if !contains(res.GetOkResponse().GetHeadersToRemove(), HeaderOID) {
		t.Errorf("%s should be removed", HeaderOID)
	}
}

func TestRateLimitMetadata(t *testing.T) {
	global := uint64(1 << 40) // capped to uint32
	slots, overrides := rateLimitMetadata(store.ModelAccess{
		Bucket: &store.Budget{Model: "gpt-4o", Tokens: 1000},
		Client: &store.Budget{Model: "*", Tokens: 5000},
		Global: &global,
	})
	wantSlots := map[string]any{
		"user_tokens_month":   "user_tokens_month",
		"client_tokens_month": "client_tokens_month",
		"global_tokens_month": "global_tokens_month",
	}
	if !reflect.DeepEqual(slots, wantSlots) {
		t.Fatalf("slots = %v", slots)
	}
	for slot, n := range map[string]float64{"user_tokens_month": 1000, "client_tokens_month": 5000, "global_tokens_month": 4294967295} {
		o := overrides[slot].(map[string]any)
		if o["requests_per_unit"] != n || o["unit"] != "MONTH" {
			t.Errorf("%s: %v", slot, o)
		}
	}

	// No budgets: no slots, so Envoy generates no descriptors.
	slots, overrides = rateLimitMetadata(store.ModelAccess{})
	if len(slots) != 0 || len(overrides) != 0 {
		t.Fatalf("expected no slots: %v %v", slots, overrides)
	}
	// The metadata must convert to a protobuf Struct.
	if _, err := structpb.NewStruct(map[string]any{"rl_slot": slots, "rl_limit": overrides}); err != nil {
		t.Fatal(err)
	}
}

func TestDeniedUnexpectedErrorIs503(t *testing.T) {
	res := testServer().denied(errors.New("database down"))
	if got := status(t, res); got != 503 {
		t.Fatalf("status = %d", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
