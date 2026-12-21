// Package apikeys is the self-service API where an OAuth2 user creates, lists and
// revokes API keys for their bucket. It runs behind Envoy: ext_authz has already
// authenticated the user and set the x-gw-* headers, so the service must only be
// reachable through Envoy.
package apikeys

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"example.com/llm-gateway/internal/authz"
	"example.com/llm-gateway/internal/store"
)

type Handler struct {
	Store *store.Store
}

func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/api-keys", h.create)
	mux.HandleFunc("GET /v1/api-keys", h.list)
	mux.HandleFunc("DELETE /v1/api-keys/{id}", h.revoke)
	return mux
}

type caller struct{ bucket, subject string }

func (h *Handler) caller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	c := caller{bucket: r.Header.Get(authz.HeaderBucket), subject: r.Header.Get(authz.HeaderSubject)}
	if r.Header.Get(authz.HeaderMethod) != authz.MethodOAuth2 || c.bucket == "" || c.subject == "" {
		writeError(w, http.StatusUnauthorized, "managing API keys requires an OAuth2 access token")
		return c, false
	}
	return c, true
}

type createRequest struct {
	Name          string `json:"name"`
	ExpiresInDays int    `json:"expires_in_days"` // 0 = no expiry
}

type createResponse struct {
	store.APIKey
	Key string `json:"key"` // shown only in this response
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req createRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		writeError(w, http.StatusBadRequest, "name is required (at most 100 characters)")
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		writeError(w, http.StatusBadRequest, "expires_in_days must be between 0 and 3650")
		return
	}
	var expiresAt *time.Time
	if req.ExpiresInDays > 0 {
		t := time.Now().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &t
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "could not generate a key")
		return
	}
	key := authz.APIKeyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(key))

	k, err := h.Store.CreateAPIKey(r.Context(), c.bucket, c.subject, req.Name, key[:len(authz.APIKeyPrefix)+6], sum[:], expiresAt)
	if err != nil {
		log.Printf("create API key: %v", err)
		writeError(w, http.StatusInternalServerError, "could not create the key")
		return
	}
	writeJSON(w, http.StatusCreated, createResponse{APIKey: k, Key: key})
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	keys, err := h.Store.ListAPIKeys(r.Context(), c.bucket, c.subject)
	if err != nil {
		log.Printf("list API keys: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list keys")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": keys})
}

func (h *Handler) revoke(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	err := h.Store.RevokeAPIKey(r.Context(), r.PathValue("id"), c.bucket, c.subject)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no active key with this id")
	case err != nil:
		log.Printf("revoke API key: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke the key")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": msg}})
}
