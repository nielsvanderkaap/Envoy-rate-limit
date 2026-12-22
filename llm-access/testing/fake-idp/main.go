// Command fake-idp stands in for the OAuth2 authorization server in the local test setup.
// It serves a JWKS and mints RS256 access tokens on request:
//
//	GET /token?client_id=chat-app&sub=alice[&roles=Gateway.User,Gateway.Admin][&aud=...][&ttl=3600]
//
// Never expose it: it signs a token for anyone who asks.
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"log"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer = "http://fake-idp:9000"
	kid    = "test-key"
)

func main() {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}

	http.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		b64 := base64.RawURLEncoding.EncodeToString
		writeJSON(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid,
			"n": b64(key.N.Bytes()),
			"e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})

	http.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		aud := q.Get("aud")
		if aud == "" {
			aud = "llm-gateway"
		}
		ttl, err := strconv.Atoi(q.Get("ttl"))
		if err != nil {
			ttl = 3600
		}
		now := time.Now()
		claims := jwt.MapClaims{
			"iss": issuer,
			"aud": aud,
			"sub": q.Get("sub"),
			"iat": now.Unix(),
			"exp": now.Add(time.Duration(ttl) * time.Second).Unix(),
		}
		if c := q.Get("client_id"); c != "" {
			claims["client_id"] = c
		}
		if r := q.Get("roles"); r != "" {
			claims["roles"] = strings.Split(r, ",") // like Entra's app roles
		}
		t := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		t.Header["kid"] = kid
		signed, err := t.SignedString(key)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"access_token": signed, "token_type": "Bearer", "expires_in": ttl})
	})

	log.Print("fake IdP on :9000")
	log.Fatal(http.ListenAndServe(":9000", nil))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
