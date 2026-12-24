// Package me is GET /v1/me: who the caller is to the gateway, for a portal that
// shows each user what they may manage. Any OAuth2 access token with a sub claim:
// no role needed, and the client application needn't be registered. It authorizes
// the caller itself (identity.Require); ext_authz doesn't run here. It runs behind
// Envoy, whose jwt_authn validates the access token and forwards its payload, so
// the service must only be reachable through Envoy. The portal only uses the answer
// to choose what to show; the admin API checks the roles itself.
package me

import (
	"errors"
	"log"
	"net/http"

	"example.com/llm-access/internal/httpapi"
	"example.com/llm-access/internal/identity"
	"example.com/llm-access/internal/store"
)

type Handler struct {
	Store    *store.Store
	Identity identity.Config
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/me", h.Identity.Require(http.HandlerFunc(h.get)))
}

// Response is the caller as the gateway sees them.
type Response struct {
	Subject   string `json:"subject"`
	ClientApp string `json:"client_app"`
	// admin and/or user: the gateway roles the access token carries.
	Roles []string `json:"roles"`
	// The token's client application is registered and lets its users manage their
	// own API keys.
	SelfService bool `json:"self_service"`
	// With the user role: the client applications in which the caller may manage
	// their own API keys, at /v1/admin/clients/{id}/api-keys. Empty without it.
	SelfServiceClients []ClientRef `json:"self_service_clients"`
}

// ClientRef names a client application.
type ClientRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	c, _ := identity.FromContext(r.Context())
	res := Response{
		Subject:            c.Subject,
		ClientApp:          c.ClientApp,
		Roles:              append([]string{}, c.Roles...),
		SelfServiceClients: []ClientRef{},
	}
	if res.ClientApp != "" {
		app, err := h.Store.ClientApp(r.Context(), res.ClientApp)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			log.Printf("me: %v", err)
			httpapi.WriteError(w, http.StatusInternalServerError, "could not read the client application")
			return
		default:
			res.SelfService = app.SelfService
		}
	}
	if c.HasRole(identity.RoleUser) {
		apps, err := h.Store.SelfServiceClientApps(r.Context())
		if err != nil {
			log.Printf("me: %v", err)
			httpapi.WriteError(w, http.StatusInternalServerError, "could not read the client applications")
			return
		}
		for _, a := range apps {
			res.SelfServiceClients = append(res.SelfServiceClients, ClientRef{ID: a.ID, Name: a.Name})
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpapi.WriteJSON(w, http.StatusOK, res)
}
