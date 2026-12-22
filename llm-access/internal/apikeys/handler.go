// Package apikeys is the self-service API where an OAuth2 user creates, lists and
// revokes API keys for their bucket. It runs behind Envoy: ext_authz has already
// authenticated the user, checked their user role and that the client application
// allows self-service, and set the x-gw-* headers, so the service must only be
// reachable through Envoy.
package apikeys

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"example.com/llm-access/internal/authz"
	"example.com/llm-access/internal/httpapi"
	"example.com/llm-access/internal/store"
)

type Handler struct {
	Store *store.Store
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/api-keys", h.create)
	mux.HandleFunc("GET /v1/api-keys", h.list)
	mux.HandleFunc("DELETE /v1/api-keys/{id}", h.revoke)
}

type caller struct{ bucket, subject string }

func (h *Handler) caller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	c := caller{bucket: r.Header.Get(authz.HeaderBucket), subject: r.Header.Get(authz.HeaderSubject)}
	if r.Header.Get(authz.HeaderMethod) != authz.MethodOAuth2 || c.bucket == "" || c.subject == "" {
		httpapi.WriteError(w, http.StatusUnauthorized, "managing API keys requires an OAuth2 access token")
		return c, false
	}
	if !authz.HasRole(r.Header, authz.RoleUser) {
		httpapi.WriteError(w, http.StatusForbidden, "managing API keys requires the user role")
		return c, false
	}
	return c, true
}

// CreateRequest is the body that creates a key.
type CreateRequest struct {
	Name          string `json:"name"`
	ExpiresInDays int    `json:"expires_in_days"` // 0 = no expiry
}

// Validate trims the name and returns the expiry time (nil: none).
func (req *CreateRequest) Validate() (*time.Time, error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		return nil, errors.New("name is required (at most 100 characters)")
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		return nil, errors.New("expires_in_days must be between 0 and 3650")
	}
	if req.ExpiresInDays == 0 {
		return nil, nil
	}
	t := time.Now().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
	return &t, nil
}

// Created is the response to a create: the stored key, plus the key itself, which
// is shown only in this response.
type Created struct {
	store.APIKey
	Key string `json:"key"`
}

// Create generates a key, stores its hash with the details in n, and writes the
// 201 response. Shared with the admin API.
func Create(w http.ResponseWriter, r *http.Request, st *store.Store, n store.NewAPIKey) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		httpapi.WriteError(w, http.StatusInternalServerError, "could not generate a key")
		return
	}
	key := authz.APIKeyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(key))
	n.Prefix, n.Hash = key[:len(authz.APIKeyPrefix)+6], sum[:]

	k, err := st.CreateAPIKey(r.Context(), n)
	if err != nil {
		log.Printf("create API key: %v", err)
		httpapi.WriteError(w, http.StatusInternalServerError, "could not create the key")
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, Created{APIKey: k, Key: key})
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateRequest
	if !httpapi.Decode(w, r, &req, false) {
		return
	}
	expiresAt, err := req.Validate()
	if err != nil {
		httpapi.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	Create(w, r, h.Store, store.NewAPIKey{
		BucketID: c.bucket, Subject: c.subject, CreatedBy: c.subject, Name: req.Name, ExpiresAt: expiresAt,
	})
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	keys, err := h.Store.ListAPIKeys(r.Context(), c.bucket, c.subject)
	if err != nil {
		log.Printf("list API keys: %v", err)
		httpapi.WriteError(w, http.StatusInternalServerError, "could not list keys")
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"data": keys})
}

func (h *Handler) revoke(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	err := h.Store.RevokeAPIKey(r.Context(), r.PathValue("id"), c.bucket, c.subject)
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpapi.WriteError(w, http.StatusNotFound, "no active key with this id")
	case err != nil:
		log.Printf("revoke API key: %v", err)
		httpapi.WriteError(w, http.StatusInternalServerError, "could not revoke the key")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
