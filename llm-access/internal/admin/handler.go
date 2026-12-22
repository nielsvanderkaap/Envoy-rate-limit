// Package admin is the admin API (/v1/admin/...): models with their global limits,
// client applications with their limits, and the API keys of every user and client
// application. It runs behind Envoy: ext_authz has already checked the caller's
// admin role and set the x-gw-* headers, so the service must only be reachable
// through Envoy. Changes reach ext_authz within ACCESS_CACHE_TTL.
package admin

import (
	"errors"
	"log"
	"math"
	"net/http"
	"strings"
	"unicode"

	"example.com/llm-access/internal/apikeys"
	"example.com/llm-access/internal/authz"
	"example.com/llm-access/internal/httpapi"
	"example.com/llm-access/internal/store"
)

type Handler struct {
	Store *store.Store
	// As ACCESS_AUTH_AUTO_CREATE_BUCKETS: give a user without a bucket a personal
	// one when an administrator creates a key for them.
	AutoCreateBuckets bool
}

func (h *Handler) Register(mux *http.ServeMux) {
	for pattern, fn := range map[string]http.HandlerFunc{
		"GET /v1/admin/models":               h.listModels,
		"GET /v1/admin/models/{model...}":    h.getModel,
		"PUT /v1/admin/models/{model...}":    h.putModel,
		"DELETE /v1/admin/models/{model...}": h.deleteModel,

		"GET /v1/admin/clients":             h.listClients,
		"GET /v1/admin/clients/{client}":    h.getClient,
		"PUT /v1/admin/clients/{client}":    h.putClient,
		"DELETE /v1/admin/clients/{client}": h.deleteClient,

		"GET /v1/admin/clients/{client}/limits":               h.listLimits,
		"PUT /v1/admin/clients/{client}/limits/{model...}":    h.putLimits,
		"DELETE /v1/admin/clients/{client}/limits/{model...}": h.deleteLimits,

		"GET /v1/admin/clients/{client}/api-keys":         h.listKeys,
		"POST /v1/admin/clients/{client}/api-keys":        h.createKey,
		"DELETE /v1/admin/clients/{client}/api-keys/{id}": h.revokeKey,
	} {
		mux.Handle(pattern, adminOnly(fn))
	}
}

// adminOnly checks the headers ext_authz set (defence in depth: ext_authz already
// refused everyone else) and logs every change with the administrator's sub.
func adminOnly(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(authz.HeaderMethod) != authz.MethodOAuth2 || r.Header.Get(authz.HeaderSubject) == "" {
			httpapi.WriteError(w, http.StatusUnauthorized, "the admin API requires an OAuth2 access token")
			return
		}
		if !authz.HasRole(r.Header, authz.RoleAdmin) {
			httpapi.WriteError(w, http.StatusForbidden, "the admin API requires the admin role")
			return
		}
		if r.Method == http.MethodGet {
			next(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next(rec, r)
		log.Printf("admin: %s %s -> %d by %s", r.Method, r.URL.Path, rec.status, r.Header.Get(authz.HeaderSubject))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// --- Models -------------------------------------------------------------------

type modelRequest struct {
	Description       string `json:"description"`
	Enabled           *bool  `json:"enabled"`             // default true
	MonthlyTokenLimit *int64 `json:"monthly_token_limit"` // null: no global limit
}

func (h *Handler) listModels(w http.ResponseWriter, r *http.Request) {
	ms, err := h.Store.Models(r.Context())
	respond(w, "list models", http.StatusOK, map[string]any{"data": ms}, err)
}

func (h *Handler) getModel(w http.ResponseWriter, r *http.Request) {
	m, err := h.Store.Model(r.Context(), r.PathValue("model"))
	respond(w, "get model", http.StatusOK, m, err)
}

func (h *Handler) putModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("model")
	var req modelRequest
	if !validID(w, "model id", id) || !httpapi.Decode(w, r, &req, true) {
		return
	}
	if !validAmount(w, "monthly_token_limit", req.MonthlyTokenLimit) {
		return
	}
	if len(req.Description) > 500 {
		httpapi.WriteError(w, http.StatusBadRequest, "description is at most 500 characters")
		return
	}
	m := store.Model{ID: id, Description: req.Description, Enabled: true, MonthlyTokenLimit: req.MonthlyTokenLimit}
	if req.Enabled != nil {
		m.Enabled = *req.Enabled
	}
	m, created, err := h.Store.PutModel(r.Context(), m)
	respond(w, "put model", createdOrOK(created), m, err)
}

func (h *Handler) deleteModel(w http.ResponseWriter, r *http.Request) {
	respond(w, "delete model", http.StatusNoContent, nil, h.Store.DeleteModel(r.Context(), r.PathValue("model")))
}

// --- Client applications ------------------------------------------------------

type clientRequest struct {
	Name        string `json:"name"`
	SelfService bool   `json:"self_service"`
}

func (h *Handler) listClients(w http.ResponseWriter, r *http.Request) {
	cs, err := h.Store.ClientApps(r.Context())
	respond(w, "list clients", http.StatusOK, map[string]any{"data": cs}, err)
}

func (h *Handler) getClient(w http.ResponseWriter, r *http.Request) {
	c, err := h.Store.ClientApp(r.Context(), r.PathValue("client"))
	if err != nil {
		respond(w, "get client", 0, nil, err)
		return
	}
	ls, err := h.Store.ClientLimits(r.Context(), c.ID)
	respond(w, "get client", http.StatusOK, struct {
		store.ClientApp
		Limits []store.ModelLimits `json:"limits"`
	}{c, ls}, err)
}

func (h *Handler) putClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("client")
	var req clientRequest
	if !validID(w, "client id", id) || !httpapi.Decode(w, r, &req, true) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 200 {
		httpapi.WriteError(w, http.StatusBadRequest, "name is required (at most 200 characters)")
		return
	}
	c, created, err := h.Store.PutClientApp(r.Context(), store.ClientApp{ID: id, Name: req.Name, SelfService: req.SelfService})
	respond(w, "put client", createdOrOK(created), c, err)
}

func (h *Handler) deleteClient(w http.ResponseWriter, r *http.Request) {
	respond(w, "delete client", http.StatusNoContent, nil, h.Store.DeleteClientApp(r.Context(), r.PathValue("client")))
}

// --- Limits of a client application -------------------------------------------

type limitsRequest struct {
	Bucket *store.Amounts `json:"bucket"` // per bucket: a user's personal bucket, or a shared one
	Client *store.Amounts `json:"client"` // all buckets of the client application together; tokens only
}

func (h *Handler) listLimits(w http.ResponseWriter, r *http.Request) {
	client := r.PathValue("client")
	if _, err := h.Store.ClientApp(r.Context(), client); err != nil {
		respond(w, "list limits", 0, nil, err)
		return
	}
	ls, err := h.Store.ClientLimits(r.Context(), client)
	respond(w, "list limits", http.StatusOK, map[string]any{"data": ls}, err)
}

// putLimits replaces the client application's limits for one model, or for '*'
// (every registered model without its own limits).
func (h *Handler) putLimits(w http.ResponseWriter, r *http.Request) {
	ml := store.ModelLimits{Model: r.PathValue("model")}
	var req limitsRequest
	if !httpapi.Decode(w, r, &req, true) {
		return
	}
	ml.Bucket, ml.Client = req.Bucket, req.Client
	if ml.Client != nil && ml.Client.Requests != nil {
		httpapi.WriteError(w, http.StatusBadRequest, "client-level limits are tokens only")
		return
	}
	n := 0
	for name, v := range map[string]*int64{
		"bucket.requests": field(ml.Bucket, func(a *store.Amounts) *int64 { return a.Requests }),
		"bucket.tokens":   field(ml.Bucket, func(a *store.Amounts) *int64 { return a.Tokens }),
		"client.tokens":   field(ml.Client, func(a *store.Amounts) *int64 { return a.Tokens }),
	} {
		if !validAmount(w, name, v) {
			return
		}
		if v != nil {
			n++
		}
	}
	if n == 0 {
		httpapi.WriteError(w, http.StatusBadRequest,
			"set at least one limit (bucket.requests, bucket.tokens, client.tokens); DELETE takes the model away")
		return
	}
	err := h.Store.PutClientLimits(r.Context(), r.PathValue("client"), ml)
	switch {
	case errors.Is(err, store.ErrUnknownClient):
		httpapi.WriteError(w, http.StatusNotFound, "no such client application")
	case errors.Is(err, store.ErrUnknownModel):
		httpapi.WriteError(w, http.StatusBadRequest, "model "+ml.Model+" is not registered: PUT /v1/admin/models/"+ml.Model+" first")
	default:
		respond(w, "put limits", http.StatusOK, ml, err)
	}
}

func field(a *store.Amounts, f func(*store.Amounts) *int64) *int64 {
	if a == nil {
		return nil
	}
	return f(a)
}

func (h *Handler) deleteLimits(w http.ResponseWriter, r *http.Request) {
	err := h.Store.DeleteClientLimits(r.Context(), r.PathValue("client"), r.PathValue("model"))
	respond(w, "delete limits", http.StatusNoContent, nil, err)
}

// --- API keys -----------------------------------------------------------------

type keyRequest struct {
	apikeys.CreateRequest
	// The user (sub) the key is for: it counts against their bucket. Empty: a key of
	// the client application itself, counted against its "client" bucket.
	Subject string `json:"subject"`
}

// listKeys lists every key of the client application. ?subject=<sub> keeps one
// user's keys, ?type=client only the client application's own keys.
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
	if _, err := h.Store.ClientApp(r.Context(), client); err != nil {
		respond(w, "list keys", 0, nil, err)
		return
	}
	keys, err := h.Store.ClientAPIKeys(r.Context(), client, f)
	respond(w, "list keys", http.StatusOK, map[string]any{"data": keys}, err)
}

func (h *Handler) createKey(w http.ResponseWriter, r *http.Request) {
	client := r.PathValue("client")
	var req keyRequest
	if !httpapi.Decode(w, r, &req, true) {
		return
	}
	expiresAt, err := req.Validate()
	if err != nil {
		httpapi.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Subject = strings.TrimSpace(req.Subject)
	if len(req.Subject) > 200 {
		httpapi.WriteError(w, http.StatusBadRequest, "subject is at most 200 characters")
		return
	}

	var bucket string
	if req.Subject != "" {
		var p store.Principal
		p, err = h.Store.ResolveOAuth(r.Context(), client, req.Subject, h.AutoCreateBuckets)
		bucket = p.BucketID
	} else {
		if _, err = h.Store.ClientApp(r.Context(), client); err == nil {
			bucket, err = h.Store.ClientBucket(r.Context(), client)
		}
	}
	switch {
	case errors.Is(err, store.ErrUnknownClient), errors.Is(err, store.ErrNotFound):
		httpapi.WriteError(w, http.StatusNotFound, "no such client application")
		return
	case errors.Is(err, store.ErrNoBucket):
		httpapi.WriteError(w, http.StatusConflict, "this user has no bucket; add them to one (bucket_members) first")
		return
	case err != nil:
		respond(w, "create key", 0, nil, err)
		return
	}
	apikeys.Create(w, r, h.Store, store.NewAPIKey{
		BucketID:  bucket,
		Subject:   req.Subject,
		CreatedBy: r.Header.Get(authz.HeaderSubject),
		Name:      req.Name,
		ExpiresAt: expiresAt,
	})
}

func (h *Handler) revokeKey(w http.ResponseWriter, r *http.Request) {
	err := h.Store.RevokeClientAPIKey(r.Context(), r.PathValue("client"), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		httpapi.WriteError(w, http.StatusNotFound, "no active key with this id")
		return
	}
	respond(w, "revoke key", http.StatusNoContent, nil, err)
}

// --- helpers ------------------------------------------------------------------

// respond writes v with status, 404 for store.ErrNotFound, or 500 for other errors.
// A nil v writes no body.
func respond(w http.ResponseWriter, what string, status int, v any, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpapi.WriteError(w, http.StatusNotFound, "not found")
	case err != nil:
		log.Printf("admin: %s: %v", what, err)
		httpapi.WriteError(w, http.StatusInternalServerError, "could not "+what)
	case v == nil:
		w.WriteHeader(status)
	default:
		httpapi.WriteJSON(w, status, v)
	}
}

func createdOrOK(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

// validID accepts 1 to 200 printable characters without spaces. "*" is reserved
// for the fallback limits.
func validID(w http.ResponseWriter, what, id string) bool {
	ok := id != "" && id != "*" && len(id) <= 200 &&
		!strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
	if !ok {
		httpapi.WriteError(w, http.StatusBadRequest, what+" must be 1 to 200 printable characters without spaces, and not *")
	}
	return ok
}

// validAmount: limits are uint32 in the rate limit API.
func validAmount(w http.ResponseWriter, name string, v *int64) bool {
	if v != nil && (*v < 0 || *v > math.MaxUint32) {
		httpapi.WriteError(w, http.StatusBadRequest, name+" must be between 0 and 4294967295")
		return false
	}
	return true
}
