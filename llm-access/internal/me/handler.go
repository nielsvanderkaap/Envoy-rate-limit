// Package me is GET /v1/me: who the caller is to the gateway, for a portal that
// shows each user what they may manage. It runs behind Envoy: ext_authz has already
// validated the access token and set the x-gw-* headers, so the service must only be
// reachable through Envoy. The portal only uses the answer to choose what to show;
// the API key endpoints and the admin API check the roles themselves.
package me

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"

	"example.com/llm-access/internal/authz"
	"example.com/llm-access/internal/httpapi"
	"example.com/llm-access/internal/store"
)

type Handler struct {
	Store *store.Store
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/me", h.get)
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
	res := Response{
		Subject:            r.Header.Get(authz.HeaderSubject),
		ClientApp:          r.Header.Get(authz.HeaderClientApp),
		Roles:              []string{},
		SelfServiceClients: []ClientRef{},
	}
	if r.Header.Get(authz.HeaderMethod) != authz.MethodOAuth2 || res.Subject == "" {
		httpapi.WriteError(w, http.StatusUnauthorized, "/v1/me requires an OAuth2 access token")
		return
	}
	for _, role := range strings.Split(r.Header.Get(authz.HeaderRoles), ",") {
		if role == authz.RoleAdmin || role == authz.RoleUser {
			res.Roles = append(res.Roles, role)
		}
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
	if slices.Contains(res.Roles, authz.RoleUser) {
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
