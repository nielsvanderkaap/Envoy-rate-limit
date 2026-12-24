// Package identity is who an OAuth2 access token says the caller is: subject,
// client application and gateway roles. ext_authz reads it for LLM calls. The admin
// API and /v1/me authorize with it themselves: Envoy's jwt_authn validates their
// access token and forwards its payload in HeaderPayload (ext_authz doesn't run on
// those routes), and Require turns that into a Caller.
package identity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"example.com/llm-access/internal/httpapi"
)

// HeaderPayload carries the payload of the access token jwt_authn validated
// (forward_payload_header in envoy.yaml), base64url-encoded JSON. Envoy removes any
// client-sent value before jwt_authn runs, so only a validated payload gets here.
const HeaderPayload = "x-jwt-payload"

// Gateway roles, mapped from the configured role values in the roles claim. API
// keys have no roles.
const (
	RoleAdmin = "admin" // the admin API
	RoleUser  = "user"  // their own API keys in the admin API, in any client application that allows it
)

type Config struct {
	ClientIDClaims []string // first non-empty claim wins, e.g. client_id, azp
	RolesClaim     string   // e.g. roles
	AdminRole      string   // role value of RoleAdmin, e.g. Gateway.Admin
	UserRole       string   // role value of RoleUser, e.g. Gateway.User
}

// Caller is the subject of a validated access token.
type Caller struct {
	Subject   string
	ClientApp string   // empty when no client id claim is set
	Roles     []string // RoleAdmin and/or RoleUser, in that order
}

func (c Caller) HasRole(role string) bool { return slices.Contains(c.Roles, role) }

// FromClaims reads a token's claims. The roles claim may be a list or a
// space-separated string; values other than the admin and user roles are ignored.
func (cfg Config) FromClaims(claims map[string]any) Caller {
	c := Caller{}
	c.Subject, _ = claims["sub"].(string)
	for _, name := range cfg.ClientIDClaims {
		if c.ClientApp, _ = claims[name].(string); c.ClientApp != "" {
			break
		}
	}
	var values []string
	switch x := claims[cfg.RolesClaim].(type) {
	case []any:
		for _, v := range x {
			if s, ok := v.(string); ok {
				values = append(values, s)
			}
		}
	case string:
		values = strings.Fields(x)
	}
	if slices.Contains(values, cfg.AdminRole) {
		c.Roles = append(c.Roles, RoleAdmin)
	}
	if slices.Contains(values, cfg.UserRole) {
		c.Roles = append(c.Roles, RoleUser)
	}
	return c
}

type ctxKey struct{}

// Require serves next only for a request with a validated access token that has a
// sub claim, with the Caller in the request context (see FromContext); others get
// 401.
func (cfg Config) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := cfg.fromRequest(r)
		if !ok {
			httpapi.WriteError(w, http.StatusUnauthorized, "an OAuth2 access token with a sub claim is required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, c)))
	})
}

// FromContext returns the Caller that Require put in the context.
func FromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(ctxKey{}).(Caller)
	return c, ok
}

func (cfg Config) fromRequest(r *http.Request) (Caller, bool) {
	values := r.Header.Values(HeaderPayload)
	if len(values) != 1 {
		return Caller{}, false
	}
	// Envoy writes base64url without padding unless pad_forward_payload_header is set.
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(values[0], "="))
	if err != nil {
		return Caller{}, false
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return Caller{}, false
	}
	c := cfg.FromClaims(claims)
	return c, c.Subject != ""
}
