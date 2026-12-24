// Command fake-idp stands in for the OAuth2 authorization server in the local test setup.
// It serves a JWKS and mints RS256 access tokens on request:
//
//	GET /token?client_id=chat-app&oid=alice[&roles=Gateway.Admin][&groups=g1,g2][&groups_overage=1][&aud=...][&ttl=3600]
//
// groups_overage=1 leaves the groups claim out and points to Microsoft Graph instead,
// like Entra ID for a user in more than 200 groups.
//
// Like Entra ID, the user is the oid claim (the object ID, here whatever you pass as
// oid) and sub is pairwise: a hash of the user and the client application, different
// in each one. The gateway must identify users by oid, never by sub.
//
// For the portal (a browser app) it is also a minimal OpenID Connect provider:
// discovery, the authorization code flow with PKCE (S256 only) on a sign-in form
// where you type any user and their groups and pick roles, and logout. No refresh
// tokens: the portal doesn't use them. Sign-ins are remembered in a cookie until
// logout, like an IdP session.
//
// Settings (environment):
//
//	FAKE_IDP_PUBLIC_URL     where browsers reach it (default http://localhost:9000)
//	FAKE_IDP_REDIRECT_URIS  allowed redirect and post-logout URIs, comma-separated
//	                        (default http://localhost:3000/callback,http://localhost:3000/signed-out)
//
// Tokens keep the issuer http://fake-idp:9000, the one Envoy checks; browsers use the
// public URL for the endpoints. Never expose it: it signs a token for anyone who asks.
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer      = "http://fake-idp:9000"
	kid         = "test-key"
	audience    = "llm-gateway"
	sessionName = "fake_idp_session"
	accessTTL   = 15 * time.Minute
)

// The roles the sign-in form offers. Self-service API keys go by group instead.
var formRoles = []string{"Gateway.Admin"}

type server struct {
	key          *rsa.PrivateKey
	publicURL    string
	redirectURIs []string

	mu       sync.Mutex
	codes    map[string]grant // authorization codes: one use, 60 s
	sessions map[string]user  // sign-in sessions, by cookie value
}

type user struct {
	OID    string // the user's object ID: the oid claim
	Name   string
	Roles  []string
	Groups []string // like Entra's groups claim: group object IDs
	// Too many groups for the token: the groups claim is left out, and
	// _claim_names/_claim_sources point to Microsoft Graph, like Entra ID.
	GroupsOverage bool
}

type grant struct {
	user
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	Nonce         string
	Scope         string
	Expires       time.Time
}

func main() {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{
		key:          key,
		publicURL:    strings.TrimRight(env("FAKE_IDP_PUBLIC_URL", "http://localhost:9000"), "/"),
		redirectURIs: strings.Split(env("FAKE_IDP_REDIRECT_URIS", "http://localhost:3000/callback,http://localhost:3000/signed-out"), ","),
		codes:        map[string]grant{},
		sessions:     map[string]user{},
	}

	http.HandleFunc("GET /.well-known/jwks.json", cors(s.jwks))
	http.HandleFunc("GET /.well-known/openid-configuration", cors(s.discovery))
	http.HandleFunc("GET /token", s.testToken)
	http.HandleFunc("POST /token", cors(s.token))
	http.HandleFunc("OPTIONS /token", cors(func(http.ResponseWriter, *http.Request) {}))
	http.HandleFunc("GET /authorize", s.authorize)
	http.HandleFunc("POST /authorize", s.authorize)
	http.HandleFunc("GET /logout", s.logout)

	log.Printf("fake IdP on :9000 (public URL %s)", s.publicURL)
	log.Fatal(http.ListenAndServe(":9000", nil))
}

func (s *server) jwks(w http.ResponseWriter, _ *http.Request) {
	b64 := base64.RawURLEncoding.EncodeToString
	writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid,
		"n": b64(s.key.N.Bytes()),
		"e": b64(big.NewInt(int64(s.key.E)).Bytes()),
	}}})
}

func (s *server) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                s.publicURL + "/authorize",
		"token_endpoint":                        s.publicURL + "/token",
		"jwks_uri":                              s.publicURL + "/.well-known/jwks.json",
		"end_session_endpoint":                  s.publicURL + "/logout",
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"grant_types_supported":                 []string{"authorization_code"},
		"code_challenge_methods_supported":      []string{"S256"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"openid", "profile", "Gateway.Access"},
	})
}

// testToken mints an access token for anyone: the e2e tests and the Bruno collection.
func (s *server) testToken(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ttl, err := strconv.Atoi(q.Get("ttl"))
	if err != nil {
		ttl = 3600
	}
	u := user{OID: q.Get("oid"), Roles: list(q.Get("roles")), Groups: list(q.Get("groups")), GroupsOverage: q.Get("groups_overage") == "1"}
	signed, err := s.accessToken(q.Get("client_id"), u,
		cmpOr(q.Get("aud"), audience), "", time.Duration(ttl)*time.Second)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"access_token": signed, "token_type": "Bearer", "expires_in": ttl})
}

func (s *server) accessToken(clientID string, u user, aud, scope string, ttl time.Duration) (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": issuer,
		"aud": aud,
		"oid": u.OID,
		"sub": pairwiseSub(u.OID, clientID),
		"iat": now.Unix(),
		"exp": now.Add(ttl).Unix(),
	}
	if clientID != "" {
		claims["client_id"] = clientID
	}
	if len(u.Roles) > 0 {
		claims["roles"] = u.Roles // like Entra's app roles
	}
	if u.GroupsOverage {
		claims["_claim_names"] = map[string]string{"groups": "src1"}
		claims["_claim_sources"] = map[string]any{"src1": map[string]string{
			"endpoint": "https://graph.microsoft.com/v1.0/users/" + u.OID + "/getMemberObjects"}}
	} else if len(u.Groups) > 0 {
		claims["groups"] = u.Groups
	}
	if scope != "" {
		claims["scope"] = scope
	}
	return s.sign(claims)
}

func (s *server) sign(claims jwt.MapClaims) (string, error) {
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	t.Header["kid"] = kid
	return t.SignedString(s.key)
}

var signInPage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Fake IdP: sign in</title>
<meta name="viewport" content="width=device-width, initial-scale=1"></head>
<body>
<h1>Fake IdP</h1>
<p>Test only: signs in anyone. Client <code>{{.ClientID}}</code>.</p>
{{if .Error}}<p><strong>{{.Error}}</strong></p>{{end}}
<form method="post" action="/authorize">
{{range $k, $v := .Params}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<p><label>User (oid) <input name="oid" value="{{.OID}}" required autofocus></label></p>
<p><label>Name <input name="name" value="{{.Name}}"></label></p>
{{range .Roles}}<p><label><input type="checkbox" name="role" value="{{.}}"> {{.}}</label></p>{{end}}
<p><label>Groups (comma-separated) <input name="groups" value="{{.Groups}}"></label></p>
<p><button type="submit" name="signin" value="1">Sign in</button></p>
</form>
</body></html>`))

// authorize is the authorization endpoint: the authorization code flow with PKCE.
// GET shows the sign-in form, or redirects at once when a session exists; POST signs in.
func (s *server) authorize(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p := map[string]string{}
	for _, k := range []string{"response_type", "client_id", "redirect_uri", "scope", "state", "nonce", "code_challenge", "code_challenge_method", "prompt"} {
		p[k] = r.Form.Get(k)
	}
	if !slices.Contains(s.redirectURIs, p["redirect_uri"]) {
		http.Error(w, "redirect_uri is not registered (FAKE_IDP_REDIRECT_URIS)", http.StatusBadRequest)
		return
	}
	fail := func(code, desc string) {
		redirect(w, r, p["redirect_uri"], url.Values{"error": {code}, "error_description": {desc}, "state": {p["state"]}})
	}
	switch {
	case p["response_type"] != "code":
		fail("unsupported_response_type", "only the authorization code flow is supported")
		return
	case p["client_id"] == "":
		fail("invalid_request", "client_id is required")
		return
	case p["code_challenge"] == "" || p["code_challenge_method"] != "S256":
		fail("invalid_request", "PKCE with S256 is required")
		return
	}

	var u user
	var signedIn bool
	if r.Method == http.MethodPost && r.Form.Get("signin") != "" {
		u = user{OID: strings.TrimSpace(r.Form.Get("oid")), Name: strings.TrimSpace(r.Form.Get("name")), Roles: r.Form["role"],
			Groups: list(r.Form.Get("groups"))}
		signedIn = u.OID != ""
		if signedIn {
			s.startSession(w, u)
		}
	} else if c, err := r.Cookie(sessionName); err == nil && p["prompt"] != "login" {
		s.mu.Lock()
		u, signedIn = s.sessions[c.Value]
		s.mu.Unlock()
	}
	if !signedIn {
		if p["prompt"] == "none" {
			fail("login_required", "no session")
			return
		}
		params := map[string]string{}
		for k, v := range p {
			if v != "" && k != "prompt" {
				params[k] = v
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// form-action also covers the redirect after the POST, back to the client.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self' "+s.redirectOrigins()+"; frame-ancestors 'none'")
		_ = signInPage.Execute(w, map[string]any{"ClientID": p["client_id"], "Params": params, "Roles": formRoles,
			"OID": u.OID, "Name": u.Name, "Groups": strings.Join(u.Groups, ","), "Error": map[bool]string{true: "Enter a user."}[r.Method == http.MethodPost]})
		return
	}

	code := randomString()
	s.mu.Lock()
	s.codes[code] = grant{user: u, ClientID: p["client_id"], RedirectURI: p["redirect_uri"], CodeChallenge: p["code_challenge"],
		Nonce: p["nonce"], Scope: p["scope"], Expires: time.Now().Add(time.Minute)}
	s.mu.Unlock()
	redirect(w, r, p["redirect_uri"], url.Values{"code": {code}, "state": {p["state"]}})
}

// redirectOrigins lists the origins of the registered redirect URIs, for the CSP.
func (s *server) redirectOrigins() string {
	var out []string
	for _, r := range s.redirectURIs {
		if u, err := url.Parse(r); err == nil && u.Host != "" && !slices.Contains(out, u.Scheme+"://"+u.Host) {
			out = append(out, u.Scheme+"://"+u.Host)
		}
	}
	return strings.Join(out, " ")
}

func (s *server) startSession(w http.ResponseWriter, u user) {
	id := randomString()
	s.mu.Lock()
	s.sessions[id] = u
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionName, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// token is the token endpoint for the browser flows (public clients: no secret):
// the authorization code grant only.
func (s *server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, "invalid_request", "form body expected")
		return
	}
	f := r.PostForm
	if f.Get("grant_type") != "authorization_code" {
		tokenError(w, "unsupported_grant_type", "authorization_code only")
		return
	}
	s.mu.Lock()
	g, ok := s.codes[f.Get("code")]
	delete(s.codes, f.Get("code"))
	s.mu.Unlock()

	switch {
	case !ok || time.Now().After(g.Expires):
		tokenError(w, "invalid_grant", "unknown, used or expired code")
		return
	case g.ClientID != f.Get("client_id"):
		tokenError(w, "invalid_grant", "issued to another client")
		return
	case g.RedirectURI != f.Get("redirect_uri"):
		tokenError(w, "invalid_grant", "redirect_uri differs from the authorization request")
		return
	case !pkceMatches(f.Get("code_verifier"), g.CodeChallenge):
		tokenError(w, "invalid_grant", "code_verifier doesn't match the code_challenge")
		return
	}

	access, err := s.accessToken(g.ClientID, g.user, audience, g.Scope, accessTTL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	res := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()), "scope": g.Scope}
	scopes := strings.Fields(g.Scope)
	if slices.Contains(scopes, "openid") {
		now := time.Now()
		claims := jwt.MapClaims{"iss": issuer, "aud": g.ClientID, "sub": pairwiseSub(g.OID, g.ClientID), "oid": g.OID,
			"iat": now.Unix(), "exp": now.Add(accessTTL).Unix(), "name": cmpOr(g.Name, g.OID), "preferred_username": g.OID}
		if g.Nonce != "" {
			claims["nonce"] = g.Nonce
		}
		if res["id_token"], err = s.sign(claims); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

// logout ends the session and returns to post_logout_redirect_uri if it is registered.
func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionName); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	q := r.URL.Query()
	if target := q.Get("post_logout_redirect_uri"); slices.Contains(s.redirectURIs, target) {
		v := url.Values{}
		if st := q.Get("state"); st != "" {
			v.Set("state", st)
		}
		redirect(w, r, target, v)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("Signed out of the fake IdP.\n"))
}

// pairwiseSub is the sub claim, like Entra ID's: unique to the user and the client
// application, so the same user has another sub in every client application.
func pairwiseSub(oid, clientID string) string {
	sum := sha256.Sum256([]byte(clientID + "\x00" + oid))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func pkceMatches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return verifier != "" && base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

func redirect(w http.ResponseWriter, r *http.Request, target string, v url.Values) {
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	for k := range v {
		if v.Get(k) == "" {
			v.Del(k)
		}
	}
	http.Redirect(w, r, target+sep+v.Encode(), http.StatusFound)
}

func tokenError(w http.ResponseWriter, code, desc string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": desc})
}

// cors lets the portal, a browser app on another origin, call the endpoint.
func cors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
		w.Header().Set("Access-Control-Allow-Headers", "content-type")
		next(w, r)
	}
}

func randomString() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// list splits a comma-separated list, leaving out empty items.
func list(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func env(k, def string) string { return cmpOr(os.Getenv(k), def) }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
