package identity

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

var testConfig = Config{
	ClientIDClaims: []string{"client_id", "azp"},
	RolesClaim:     "roles",
	AdminRole:      "Gateway.Admin",
	UserRole:       "Gateway.User",
}

func TestFromClaims(t *testing.T) {
	for name, tc := range map[string]struct {
		claims map[string]any
		want   Caller
	}{
		"roles list":            {map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Gateway.User", "Gateway.Admin", "Other"}}, Caller{"u", "c", []string{RoleAdmin, RoleUser}}},
		"roles space-separated": {map[string]any{"sub": "u", "roles": "Gateway.User Other"}, Caller{"u", "", []string{RoleUser}}},
		"no roles":              {map[string]any{"sub": "u", "client_id": "c"}, Caller{"u", "c", nil}},
		"unknown role only":     {map[string]any{"sub": "u", "roles": []any{"Gateway.Access.All"}}, Caller{"u", "", nil}},
		"case matters":          {map[string]any{"sub": "u", "roles": []any{"gateway.admin"}}, Caller{"u", "", nil}},
		"non-string role":       {map[string]any{"sub": "u", "roles": []any{1.0, "Gateway.Admin"}}, Caller{"u", "", []string{RoleAdmin}}},
		"azp fallback":          {map[string]any{"sub": "u", "azp": "a"}, Caller{"u", "a", nil}},
		"client_id first":       {map[string]any{"sub": "u", "client_id": "c", "azp": "a"}, Caller{"u", "c", nil}},
		"empty client_id":       {map[string]any{"sub": "u", "client_id": "", "azp": "a"}, Caller{"u", "a", nil}},
		"non-string sub":        {map[string]any{"sub": 42.0}, Caller{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := testConfig.FromClaims(tc.claims); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRequire(t *testing.T) {
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, tc := range map[string]struct {
		payloads []string
		want     int
		caller   Caller
	}{
		"valid":         {[]string{b64(`{"sub":"alice","client_id":"portal","roles":["Gateway.User"]}`)}, 200, Caller{"alice", "portal", []string{RoleUser}}},
		"padded":        {[]string{base64.URLEncoding.EncodeToString([]byte(`{"sub":"ab"}`))}, 200, Caller{Subject: "ab"}},
		"no header":     {nil, 401, Caller{}},
		"two headers":   {[]string{b64(`{"sub":"a"}`), b64(`{"sub":"b"}`)}, 401, Caller{}},
		"no sub":        {[]string{b64(`{"client_id":"c","roles":["Gateway.Admin"]}`)}, 401, Caller{}},
		"not base64url": {[]string{"!!!"}, 401, Caller{}},
		"not JSON":      {[]string{b64("sub=alice")}, 401, Caller{}},
		"JSON array":    {[]string{b64(`["sub"]`)}, 401, Caller{}},
	} {
		t.Run(name, func(t *testing.T) {
			var got Caller
			var called bool
			h := testConfig.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, called = FromContext(r.Context())
			}))
			r := httptest.NewRequest("GET", "/v1/me", nil)
			for _, p := range tc.payloads {
				r.Header.Add(HeaderPayload, p)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			if called != (tc.want == 200) || !reflect.DeepEqual(got, tc.caller) {
				t.Fatalf("caller = %+v (called %v), want %+v", got, called, tc.caller)
			}
		})
	}
	if _, ok := FromContext(httptest.NewRequest("GET", "/", nil).Context()); ok {
		t.Fatal("FromContext without Require")
	}
}
