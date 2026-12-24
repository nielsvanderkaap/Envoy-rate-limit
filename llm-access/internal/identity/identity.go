// Package identity is who an OAuth2 access token says the caller is: user (the oid
// claim), client application, gateway roles and groups. ext_authz reads it for LLM calls.
// The admin API and /v1/me authorize with it themselves: Envoy's jwt_authn validates
// their access token and forwards its payload in HeaderPayload (ext_authz doesn't
// run on those routes), and Require turns that into a Caller.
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

// OIDClaim identifies the user: Entra ID's object ID (oid), a GUID that is the
// same in every application of the tenant and that the Entra admin center shows. For
// the client credentials flow it is the calling app's service principal. Entra's sub
// isn't used: it is pairwise (it differs per application) and can't be looked up.
const OIDClaim = "oid"

// RoleAdmin is the only gateway role, mapped from the configured role value in the
// roles claim: the admin API. Users may manage their own API keys by group
// membership instead (Caller.Groups). API keys have no roles or groups.
const RoleAdmin = "admin"

type Config struct {
	ClientIDClaims []string // first non-empty claim wins, e.g. client_id, azp
	RolesClaim     string   // e.g. roles
	AdminRole      string   // role value of RoleAdmin, e.g. Gateway.Admin
	GroupsClaim    string   // e.g. groups
}

// Caller is who a validated access token is about.
type Caller struct {
	OID       string   // the OIDClaim: the user, or a client credentials app's service principal
	ClientApp string   // empty when no client id claim is set
	Roles     []string // RoleAdmin, or none
	Groups    []string // the groups claim's values, as they are
	// The token has too many groups to carry them (Entra ID: over 200 in a JWT) and
	// points to Microsoft Graph instead: Groups is empty, but the caller may well be
	// in a group. Group checks refuse such a caller rather than look the groups up.
	GroupsOverage bool
}

func (c Caller) HasRole(role string) bool { return slices.Contains(c.Roles, role) }

// InGroup reports whether the token lists group; never for an empty group.
func (c Caller) InGroup(group string) bool { return group != "" && slices.Contains(c.Groups, group) }

// FromClaims reads a token's claims. The roles and groups claims may be a list or a
// space-separated string; role values other than the admin role are ignored.
func (cfg Config) FromClaims(claims map[string]any) Caller {
	c := Caller{}
	c.OID, _ = claims[OIDClaim].(string)
	for _, name := range cfg.ClientIDClaims {
		if c.ClientApp, _ = claims[name].(string); c.ClientApp != "" {
			break
		}
	}
	if slices.Contains(stringList(claims[cfg.RolesClaim]), cfg.AdminRole) {
		c.Roles = append(c.Roles, RoleAdmin)
	}
	c.Groups = stringList(claims[cfg.GroupsClaim])
	c.GroupsOverage = groupsOverage(claims, cfg.GroupsClaim)
	return c
}

// stringList reads a claim that is a list of strings or a space-separated string.
// Other values in a list are skipped.
func stringList(claim any) []string {
	var values []string
	switch x := claim.(type) {
	case []any:
		for _, v := range x {
			if s, ok := v.(string); ok {
				values = append(values, s)
			}
		}
	case string:
		values = strings.Fields(x)
	}
	return values
}

// groupsOverage reports Entra ID's groups overage indication: the claim is left out
// and _claim_names maps it to a source (access and ID tokens), or hasgroups is true
// (implicit flow).
func groupsOverage(claims map[string]any, groupsClaim string) bool {
	if names, ok := claims["_claim_names"].(map[string]any); ok {
		if _, ok := names[groupsClaim]; ok {
			return true
		}
	}
	has, _ := claims["hasgroups"].(bool)
	return has
}

type ctxKey struct{}

// Require serves next only for a request with a validated access token that has an
// oid claim (OIDClaim), with the Caller in the request context (see
// FromContext); others get 401.
func (cfg Config) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := cfg.fromRequest(r)
		if !ok {
			httpapi.WriteError(w, http.StatusUnauthorized, "an OAuth2 access token with an "+OIDClaim+" claim is required")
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
	return c, c.OID != ""
}
