package admin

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
	"example.com/llm-access/internal/identity"
	"example.com/llm-access/internal/store"
)

// API keys of a client application's users and of the client application itself.
// Administrators manage all of them. A user (without the admin role) manages only
// their own, in each client application whose self-service group they are a member
// of: authorized has checked the client application in the path, and ownKeys limits
// each request to the user's keys. sub identifies the user in every client
// application, so a key a user creates in one counts against the same bucket as
// their own sign-ins to it.

// ownKeys returns the caller's sub when they act as a user, so the request is
// limited to their own keys, and false for an administrator.
func ownKeys(r *http.Request) (string, bool) {
	c, _ := identity.FromContext(r.Context())
	if c.HasRole(identity.RoleAdmin) {
		return "", false
	}
	return c.Subject, true
}

// caller is the sub of whoever makes the request (see authorized).
func caller(r *http.Request) string {
	c, _ := identity.FromContext(r.Context())
	return c.Subject
}

type keyRequest struct {
	Name          string `json:"name"`
	ExpiresInDays int    `json:"expires_in_days"` // 0 = no expiry
	// The user (sub) the key is for: it counts against their budget. Empty: a key of
	// the client application itself, with a budget of its own. For a user: left out
	// (or their own sub); the key is always theirs.
	Subject string `json:"subject"`
}

// validate trims the fields and returns the expiry time (nil: none).
func (req *keyRequest) validate() (*time.Time, error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		return nil, errors.New("name is required (at most 100 characters)")
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		return nil, errors.New("expires_in_days must be between 0 and 3650")
	}
	req.Subject = strings.TrimSpace(req.Subject)
	if len(req.Subject) > 200 {
		return nil, errors.New("subject is at most 200 characters")
	}
	if req.ExpiresInDays == 0 {
		return nil, nil
	}
	t := time.Now().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
	return &t, nil
}

// createdKey is the response to a create: the stored key, plus the key itself,
// which is shown only in this response.
type createdKey struct {
	store.APIKey
	Key string `json:"key"`
}

// listKeys lists the keys of the client application, newest first. Administrators
// see every key; ?subject=<sub> keeps one user's keys, ?type=client only the client
// application's own keys. Users see their own keys.
func (h *Handler) listKeys(w http.ResponseWriter, r *http.Request) {
	client := r.PathValue("client")
	q := r.URL.Query()
	f := store.KeyFilter{Subject: q.Get("subject")}
	switch q.Get("type") {
	case "":
	case "client":
		f.ClientOnly = true
	default:
		httpapi.WriteError(w, http.StatusBadRequest, "type must be client, or left out")
		return
	}
	if sub, own := ownKeys(r); own {
		if f.ClientOnly || (f.Subject != "" && f.Subject != sub) {
			httpapi.WriteError(w, http.StatusForbidden, "users can only list their own API keys")
			return
		}
		f.Subject = sub
	}
	if _, err := h.Store.ClientApp(r.Context(), client); err != nil {
		respond(w, "list keys", 0, nil, err)
		return
	}
	keys, err := h.Store.ClientAPIKeys(r.Context(), client, f)
	respond(w, "list keys", http.StatusOK, map[string]any{"data": keys}, err)
}

// createKey creates a key for a user or for the client application itself. A user
// creates keys for themselves only.
func (h *Handler) createKey(w http.ResponseWriter, r *http.Request) {
	client := r.PathValue("client")
	var req keyRequest
	if !httpapi.Decode(w, r, &req, true) {
		return
	}
	expiresAt, err := req.validate()
	if err != nil {
		httpapi.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if sub, own := ownKeys(r); own {
		if req.Subject != "" && req.Subject != sub {
			httpapi.WriteError(w, http.StatusForbidden, "users can only create API keys for themselves")
			return
		}
		req.Subject = sub
	}
	switch _, err := h.Store.ClientApp(r.Context(), client); {
	case errors.Is(err, store.ErrNotFound):
		httpapi.WriteError(w, http.StatusNotFound, "no such client application")
		return
	case err != nil:
		respond(w, "create key", 0, nil, err)
		return
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		httpapi.WriteError(w, http.StatusInternalServerError, "could not generate a key")
		return
	}
	key := authz.APIKeyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(key))
	k, err := h.Store.CreateAPIKey(r.Context(), store.NewAPIKey{
		ClientAppID: client,
		Subject:     req.Subject,
		CreatedBy:   caller(r),
		Name:        req.Name,
		Prefix:      key[:len(authz.APIKeyPrefix)+6],
		Hash:        sum[:],
		ExpiresAt:   expiresAt,
	})
	if err != nil {
		log.Printf("admin: create key: %v", err)
		httpapi.WriteError(w, http.StatusInternalServerError, "could not create the key")
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, createdKey{APIKey: k, Key: key})
}

// revokeKey revokes a key of the client application; a user only their own.
func (h *Handler) revokeKey(w http.ResponseWriter, r *http.Request) {
	sub, _ := ownKeys(r)
	err := h.Store.RevokeAPIKey(r.Context(), r.PathValue("client"), r.PathValue("id"), sub)
	if errors.Is(err, store.ErrNotFound) {
		httpapi.WriteError(w, http.StatusNotFound, "no active key with this id")
		return
	}
	respond(w, "revoke key", http.StatusNoContent, nil, err)
}
