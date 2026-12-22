package authz

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"example.com/llm-access/internal/limits"
	"example.com/llm-access/internal/store"
)

func testServer() *Server {
	return &Server{cfg: Config{
		ClientIDClaims: []string{"client_id", "azp"},
		RolesClaim:     "roles",
		AdminRole:      "Gateway.Admin",
		UserRole:       "Gateway.User",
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

func checkRequest(t *testing.T, route string, claims map[string]any) *authv3.CheckRequest {
	t.Helper()
	attrs := &authv3.AttributeContext{ContextExtensions: map[string]string{"route": route}}
	if claims != nil {
		attrs.MetadataContext = &corev3.Metadata{FilterMetadata: jwtMetadata(t, claims)}
	}
	return &authv3.CheckRequest{Attributes: attrs}
}

func TestRoles(t *testing.T) {
	s := testServer()
	for name, tc := range map[string]struct {
		claim any
		want  []string
	}{
		"list":            {[]any{"Gateway.User", "Gateway.Admin", "Other"}, []string{RoleAdmin, RoleUser}},
		"space-separated": {"Gateway.User Other", []string{RoleUser}},
		"none":            {nil, nil},
		"unknown only":    {[]any{"Gateway.Access.All"}, nil},
		"case matters":    {[]any{"gateway.admin"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			v, err := structpb.NewValue(tc.claim)
			if err != nil {
				t.Fatal(err)
			}
			if tc.claim == nil {
				v = nil
			}
			if got := s.roles(v); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("roles = %v, want %v", got, tc.want)
			}
		})
	}
}

func status(t *testing.T, res *authv3.CheckResponse) int {
	t.Helper()
	if d := res.GetDeniedResponse(); d != nil {
		return int(d.GetStatus().GetCode())
	}
	return 200
}

func headers(res *authv3.CheckResponse) (set map[string]string, removed []string) {
	set = map[string]string{}
	for _, h := range res.GetOkResponse().GetHeaders() {
		set[h.GetHeader().GetKey()] = h.GetHeader().GetValue()
	}
	return set, res.GetOkResponse().GetHeadersToRemove()
}

func TestAdminRoute(t *testing.T) {
	s := testServer()
	ctx := context.Background()

	for name, tc := range map[string]struct {
		claims map[string]any
		want   int
	}{
		"no token":          {nil, 401},
		"no sub":            {map[string]any{"roles": []any{"Gateway.Admin"}}, 401},
		"user role only":    {map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Gateway.User"}}, 403},
		"no roles":          {map[string]any{"sub": "u", "client_id": "c"}, 403},
		"admin":             {map[string]any{"sub": "root", "client_id": "portal", "roles": []any{"Gateway.Admin"}}, 200},
		"admin without app": {map[string]any{"sub": "root", "roles": "Gateway.Admin"}, 200},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := s.Check(ctx, checkRequest(t, RouteAdmin, tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if got := status(t, res); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}

	// Headers for the admin API: subject and roles set, no bucket, credentials removed.
	res, _ := s.Check(ctx, checkRequest(t, RouteAdmin, map[string]any{
		"sub": "root", "roles": []any{"Gateway.Admin", "Gateway.User"},
	}))
	set, removed := headers(res)
	want := map[string]string{HeaderSubject: "root", HeaderMethod: MethodOAuth2, HeaderRoles: "admin,user"}
	if !reflect.DeepEqual(set, want) {
		t.Fatalf("headers = %v, want %v", set, want)
	}
	for _, h := range []string{"authorization", "x-api-key", HeaderBucket, HeaderClientApp} {
		if !contains(removed, h) {
			t.Errorf("%s should be removed: %v", h, removed)
		}
	}
	hdr := http.Header{}
	hdr.Set(HeaderRoles, set[HeaderRoles])
	if !HasRole(hdr, RoleAdmin) || !HasRole(hdr, RoleUser) || HasRole(http.Header{}, RoleAdmin) {
		t.Fatal("HasRole")
	}
}

func TestMeRoute(t *testing.T) {
	s := testServer() // no store: /v1/me doesn't resolve a bucket
	ctx := context.Background()
	for name, tc := range map[string]struct {
		claims map[string]any
		want   int
	}{
		"no token":        {nil, 401},
		"no sub":          {map[string]any{"client_id": "c", "roles": []any{"Gateway.User"}}, 401},
		"no roles":        {map[string]any{"sub": "u", "client_id": "c"}, 200},
		"no client":       {map[string]any{"sub": "u", "roles": []any{"Gateway.Admin"}}, 200},
		"user and admin":  {map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Gateway.User", "Gateway.Admin"}}, 200},
		"unknown role ok": {map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Other"}}, 200},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := s.Check(ctx, checkRequest(t, RouteMe, tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if got := status(t, res); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}

	// Headers: subject, client application and roles; no bucket; credentials removed.
	res, _ := s.Check(ctx, checkRequest(t, RouteMe, map[string]any{
		"sub": "alice", "client_id": "portal", "roles": []any{"Gateway.User"},
	}))
	set, removed := headers(res)
	want := map[string]string{HeaderSubject: "alice", HeaderClientApp: "portal", HeaderMethod: MethodOAuth2, HeaderRoles: "user"}
	if !reflect.DeepEqual(set, want) {
		t.Fatalf("headers = %v, want %v", set, want)
	}
	for _, h := range []string{"authorization", "x-api-key", HeaderBucket} {
		if !contains(removed, h) {
			t.Errorf("%s should be removed: %v", h, removed)
		}
	}
}

func TestKeysRouteNeedsUserRole(t *testing.T) {
	s := testServer() // no store: these are refused before it is used
	ctx := context.Background()
	for name, tc := range map[string]struct {
		claims map[string]any
		want   int
	}{
		"no token":        {nil, 401},
		"no client":       {map[string]any{"sub": "u", "roles": []any{"Gateway.User"}}, 401},
		"no user role":    {map[string]any{"sub": "u", "client_id": "c"}, 403},
		"admin role only": {map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Gateway.Admin"}}, 403},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := s.Check(ctx, checkRequest(t, RouteKeys, tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if got := status(t, res); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLLMRouteNeedsCredentials(t *testing.T) {
	res, err := testServer().Check(context.Background(), checkRequest(t, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := status(t, res); got != 401 {
		t.Fatalf("status = %d, want 401", got)
	}
}

func TestRateLimitMetadata(t *testing.T) {
	slots, overrides := rateLimitMetadata(store.ModelAccess{
		Bucket: []limits.Limit{{Kind: limits.Requests, Amount: 5}, {Kind: limits.Tokens, Amount: 1000}},
		Client: []limits.Limit{{Kind: limits.Tokens, Amount: 5000}},
		Global: []limits.Limit{{Kind: limits.Tokens, Amount: 1 << 40}}, // capped to uint32
	})
	wantSlots := map[string]any{
		"requests_month":      "requests_month",
		"tokens_month":        "tokens_month",
		"client_tokens_month": "client_tokens_month",
		"global_tokens_month": "global_tokens_month",
	}
	if !reflect.DeepEqual(slots, wantSlots) {
		t.Fatalf("slots = %v", slots)
	}
	for slot, n := range map[string]float64{
		"requests_month": 5, "tokens_month": 1000, "client_tokens_month": 5000, "global_tokens_month": 4294967295,
	} {
		o := overrides[slot].(map[string]any)
		if o["requests_per_unit"] != n || o["unit"] != "MONTH" {
			t.Errorf("%s: %v", slot, o)
		}
	}

	// No limits: no slots, so Envoy generates no descriptors.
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
