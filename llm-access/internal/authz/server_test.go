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
	return checkPath(t, route, "", claims)
}

func checkPath(t *testing.T, route, path string, claims map[string]any) *authv3.CheckRequest {
	t.Helper()
	attrs := &authv3.AttributeContext{
		ContextExtensions: map[string]string{"route": route},
		Request:           &authv3.AttributeContext_Request{Http: &authv3.AttributeContext_HttpRequest{Path: path}},
	}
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

func TestAdminRouteUserKeys(t *testing.T) {
	// No store: these are refused before it is used. Which client applications allow
	// self-service (any of them, not only the token's) is checked in the store: see
	// e2e.sh.
	s := testServer()
	ctx := context.Background()
	user := map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Gateway.User"}}
	for name, tc := range map[string]struct {
		path   string
		claims map[string]any
		want   int
	}{
		"other path":        {"/v1/admin/models", user, 403},
		"limits":            {"/v1/admin/clients/c/limits", user, 403},
		"the client itself": {"/v1/admin/clients/c", user, 403},
		"other client":      {"/v1/admin/clients/d", user, 403},
		"dot-dot":           {"/v1/admin/clients/c/api-keys/..", user, 403},
		"no user role":      {"/v1/admin/clients/c/api-keys", map[string]any{"sub": "u", "client_id": "c"}, 403},
		"no sub":            {"/v1/admin/clients/c/api-keys", map[string]any{"client_id": "c", "roles": []any{"Gateway.User"}}, 401},
		"no token":          {"/v1/admin/clients/c/api-keys", nil, 401},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := s.Check(ctx, checkPath(t, RouteAdmin, tc.path, tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if got := status(t, res); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestKeysPathClient(t *testing.T) {
	for path, want := range map[string]string{
		"/v1/admin/clients/c/api-keys":           "c",
		"/v1/admin/clients/c/api-keys?subject=x": "c",
		"/v1/admin/clients/c/api-keys/k1":        "c",
		"/v1/admin/clients/chat%2Dapp/api-keys":  "chat-app",
		"/v1/admin/clients/c/api-keys/k1/x":      "",
		"/v1/admin/clients/c/api-keys/":          "",
		"/v1/admin/clients/c/limits":             "",
		"/v1/admin/clients//api-keys":            "",
		"/v1/admin/clients/../api-keys":          "",
		"/v1/admin/clients/%2E%2E/api-keys":      "",
		"/v1/admin/clients/a%2Fb/api-keys":       "",
		"/v1/admin/clients/c/api-keys/%2e":       "",
		"/v1/admin/clients/%zz/api-keys":         "",
		"/v1/admin/clients/c/api-keys-other":     "",
		"/x/v1/admin/clients/c/api-keys":         "",
	} {
		got, ok := keysPathClient(path)
		if got != want || ok != (want != "") {
			t.Errorf("%s: got %q, %v; want %q", path, got, ok, want)
		}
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
	global := uint64(1 << 40) // capped to uint32
	slots, overrides := rateLimitMetadata(store.ModelAccess{
		Bucket: &store.Budget{Model: "gpt-4o", Tokens: 1000},
		Client: &store.Budget{Model: "*", Tokens: 5000},
		Global: &global,
	})
	wantSlots := map[string]any{
		"tokens_month":        "tokens_month",
		"client_tokens_month": "client_tokens_month",
		"global_tokens_month": "global_tokens_month",
	}
	if !reflect.DeepEqual(slots, wantSlots) {
		t.Fatalf("slots = %v", slots)
	}
	for slot, n := range map[string]float64{"tokens_month": 1000, "client_tokens_month": 5000, "global_tokens_month": 4294967295} {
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
