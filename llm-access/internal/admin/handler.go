// Package admin is the management API (/v1/admin/...): models with their global
// limits, client applications with their limits, and API keys. Administrators may
// use all of it. Users may manage their own API keys, and only those, in each
// client application whose self-service group they are a member of
// (/v1/admin/clients/{client}/api-keys). This package does all of that
// authorization itself (authorized); ext_authz doesn't run here. It runs behind
// Envoy, whose jwt_authn validates the access token and forwards its payload
// (identity.HeaderPayload), so the service must only be reachable through Envoy.
// Changes reach ext_authz within ACCESS_CACHE_TTL.
package admin

import (
	"errors"
	"log"
	"math"
	"net/http"
	"strings"
	"unicode"

	"example.com/llm-access/internal/httpapi"
	"example.com/llm-access/internal/identity"
	"example.com/llm-access/internal/store"
)

type Handler struct {
	Store    *store.Store
	Identity identity.Config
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
	} {
		mux.Handle(pattern, h.authorized(fn, false))
	}
	// Users may manage their own keys here too (see ownKeys).
	for pattern, fn := range map[string]http.HandlerFunc{
		"GET /v1/admin/clients/{client}/api-keys":         h.listKeys,
		"POST /v1/admin/clients/{client}/api-keys":        h.createKey,
		"DELETE /v1/admin/clients/{client}/api-keys/{id}": h.revokeKey,
	} {
		mux.Handle(pattern, h.authorized(fn, true))
	}
}

// authorized authorizes every admin API request and logs every change with the
// caller's sub. It needs an OAuth2 access token with a sub claim (identity.Require).
// Administrators may call everything. With users set, so may members of the self-
// service group of the client application in the path (the token's groups claim).
// The group is read on every request, so changing or clearing it takes effect at
// once; a change of membership takes effect with the user's next token. The token's
// client application doesn't matter, nor whether it is registered: sub identifies
// the user in every client application.
func (h *Handler) authorized(next http.HandlerFunc, users bool) http.Handler {
	return h.Identity.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := identity.FromContext(r.Context())
		if !c.HasRole(identity.RoleAdmin) {
			if !users {
				httpapi.WriteError(w, http.StatusForbidden, "the admin API requires the admin role")
				return
			}
			app, err := h.Store.ClientApp(r.Context(), r.PathValue("client"))
			switch {
			case err != nil && !errors.Is(err, store.ErrNotFound):
				respond(w, "read the client application", 0, nil, err)
				return
			case err == nil && app.SelfServiceGroup != nil && c.InGroup(*app.SelfServiceGroup):
			case c.GroupsOverage:
				httpapi.WriteError(w, http.StatusForbidden, "your access token has too many groups to list them (over 200); ask an administrator")
				return
			default:
				httpapi.WriteError(w, http.StatusForbidden, "users can only manage their own API keys in client applications whose self-service group they are a member of")
				return
			}
		}
		if r.Method == http.MethodGet {
			next(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next(rec, r)
		log.Printf("admin: %s %s -> %d by %s", r.Method, r.URL.Path, rec.status, c.Subject)
	}))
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
	Name string `json:"name"`
	// Members of this group (a value of the groups claim; on Entra ID the group's
	// object ID) may manage their own API keys. null or empty: no self-service.
	SelfServiceGroup *string `json:"self_service_group"`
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
	if req.SelfServiceGroup != nil {
		if g := strings.TrimSpace(*req.SelfServiceGroup); g == "" {
			req.SelfServiceGroup = nil
		} else if !validGroup(w, g) {
			return
		} else {
			req.SelfServiceGroup = &g
		}
	}
	c, created, err := h.Store.PutClientApp(r.Context(), store.ClientApp{ID: id, Name: req.Name, SelfServiceGroup: req.SelfServiceGroup})
	respond(w, "put client", createdOrOK(created), c, err)
}

func (h *Handler) deleteClient(w http.ResponseWriter, r *http.Request) {
	respond(w, "delete client", http.StatusNoContent, nil, h.Store.DeleteClientApp(r.Context(), r.PathValue("client")))
}

// --- Limits of a client application -------------------------------------------

type limitsRequest struct {
	BucketTokens *int64 `json:"bucket_tokens"` // per bucket: each user's, and the client application's own
	ClientTokens *int64 `json:"client_tokens"` // all buckets of the client application together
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
	var req limitsRequest
	if !httpapi.Decode(w, r, &req, true) ||
		!validAmount(w, "bucket_tokens", req.BucketTokens) || !validAmount(w, "client_tokens", req.ClientTokens) {
		return
	}
	if req.BucketTokens == nil && req.ClientTokens == nil {
		httpapi.WriteError(w, http.StatusBadRequest, "set bucket_tokens, client_tokens or both; DELETE takes the model away")
		return
	}
	ml := store.ModelLimits{Model: r.PathValue("model"), BucketTokens: req.BucketTokens, ClientTokens: req.ClientTokens}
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

func (h *Handler) deleteLimits(w http.ResponseWriter, r *http.Request) {
	err := h.Store.DeleteClientLimits(r.Context(), r.PathValue("client"), r.PathValue("model"))
	respond(w, "delete limits", http.StatusNoContent, nil, err)
}

// --- helpers ------------------------------------------------------------------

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

// validGroup accepts 1 to 200 printable characters without spaces: a value of the
// groups claim. Not checked against the directory; on Entra ID, a group object ID.
func validGroup(w http.ResponseWriter, g string) bool {
	ok := len(g) <= 200 && !strings.ContainsFunc(g, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
	if !ok {
		httpapi.WriteError(w, http.StatusBadRequest, "self_service_group must be at most 200 printable characters without spaces")
	}
	return ok
}

// validAmount: token budgets are uint32 in the rate limit API.
func validAmount(w http.ResponseWriter, name string, v *int64) bool {
	if v != nil && (*v < 0 || *v > math.MaxUint32) {
		httpapi.WriteError(w, http.StatusBadRequest, name+" must be between 0 and 4294967295")
		return false
	}
	return true
}
