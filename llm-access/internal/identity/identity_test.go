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
	GroupsClaim:    "groups",
}

func TestFromClaims(t *testing.T) {
	admin := []string{RoleAdmin}
	for name, tc := range map[string]struct {
		claims map[string]any
		want   Caller
	}{
		"roles list":            {map[string]any{"sub": "u", "client_id": "c", "roles": []any{"Gateway.User", "Gateway.Admin", "Other"}}, Caller{Subject: "u", ClientApp: "c", Roles: admin}},
		"roles space-separated": {map[string]any{"sub": "u", "roles": "Other Gateway.Admin"}, Caller{Subject: "u", Roles: admin}},
		"no roles":              {map[string]any{"sub": "u", "client_id": "c"}, Caller{Subject: "u", ClientApp: "c"}},
		"old user role ignored": {map[string]any{"sub": "u", "roles": []any{"Gateway.User"}}, Caller{Subject: "u"}},
		"case matters":          {map[string]any{"sub": "u", "roles": []any{"gateway.admin"}}, Caller{Subject: "u"}},
		"non-string role":       {map[string]any{"sub": "u", "roles": []any{1.0, "Gateway.Admin"}}, Caller{Subject: "u", Roles: admin}},
		"azp fallback":          {map[string]any{"sub": "u", "azp": "a"}, Caller{Subject: "u", ClientApp: "a"}},
		"client_id first":       {map[string]any{"sub": "u", "client_id": "c", "azp": "a"}, Caller{Subject: "u", ClientApp: "c"}},
		"empty client_id":       {map[string]any{"sub": "u", "client_id": "", "azp": "a"}, Caller{Subject: "u", ClientApp: "a"}},
		"non-string sub":        {map[string]any{"sub": 42.0}, Caller{}},
		"groups list": {map[string]any{"sub": "u", "groups": []any{"g1", 7.0, "g2"}},
			Caller{Subject: "u", Groups: []string{"g1", "g2"}}},
		"groups space-separated": {map[string]any{"sub": "u", "groups": "g1 g2"}, Caller{Subject: "u", Groups: []string{"g1", "g2"}}},
		"groups and admin": {map[string]any{"sub": "u", "roles": []any{"Gateway.Admin"}, "groups": []any{"g1"}},
			Caller{Subject: "u", Roles: admin, Groups: []string{"g1"}}},
		"overage": {map[string]any{"sub": "u", "_claim_names": map[string]any{"groups": "src1"},
			"_claim_sources": map[string]any{"src1": map[string]any{"endpoint": "https://graph.microsoft.com/..."}}},
			Caller{Subject: "u", GroupsOverage: true}},
		"other claim names": {map[string]any{"sub": "u", "_claim_names": map[string]any{"wids": "src1"}}, Caller{Subject: "u"}},
		"hasgroups":         {map[string]any{"sub": "u", "hasgroups": true}, Caller{Subject: "u", GroupsOverage: true}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := testConfig.FromClaims(tc.claims); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestInGroup(t *testing.T) {
	c := Caller{Groups: []string{"g1", "g2"}}
	if !c.InGroup("g2") || c.InGroup("g3") || c.InGroup("") || c.InGroup("G1") {
		t.Fatal("InGroup")
	}
	if (Caller{Groups: []string{""}}).InGroup("") {
		t.Fatal("an empty group matched")
	}
}

func TestRequire(t *testing.T) {
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, tc := range map[string]struct {
		payloads []string
		want     int
		caller   Caller
	}{
		"valid": {[]string{b64(`{"sub":"alice","client_id":"portal","groups":["g1"]}`)}, 200,
			Caller{Subject: "alice", ClientApp: "portal", Groups: []string{"g1"}}},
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
