// Package httpapi has the JSON helpers shared by the HTTP endpoints.
package httpapi

import (
	"encoding/json"
	"net/http"
)

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func WriteError(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]any{"error": map[string]string{"message": msg}})
}

// Decode reads a JSON body of at most 4 KiB into v. With strict, unknown fields are
// an error. On failure it writes a 400 and returns false.
func Decode(w http.ResponseWriter, r *http.Request, v any, strict bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		msg := "invalid JSON body"
		if strict {
			msg += ": " + err.Error()
		}
		WriteError(w, http.StatusBadRequest, msg)
		return false
	}
	return true
}
