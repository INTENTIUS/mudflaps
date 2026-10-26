package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// Secrets are apply-only: mudflaps stores a digest of each value, never the
// value itself, so no endpoint ever returns a secret value.

func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request) {
	secs, err := s.store.ListSecrets(r.PathValue("app"))
	if errors.Is(err, store.ErrAppNotFound) {
		s.writeError(w, http.StatusNotFound, "app not found")
		return
	}
	writeJSON(w, http.StatusOK, flaps.ListAppSecretsResp{Secrets: secs})
}

func (s *Server) getSecret(w http.ResponseWriter, r *http.Request) {
	sec, err := s.store.GetSecret(r.PathValue("app"), r.PathValue("name"))
	if s.handleSecretLookup(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, sec)
}

func (s *Server) setSecret(w http.ResponseWriter, r *http.Request) {
	app, name := r.PathValue("app"), r.PathValue("name")
	if _, err := s.store.GetApp(app); errors.Is(err, store.ErrAppNotFound) {
		s.writeError(w, http.StatusNotFound, "app not found")
		return
	}
	var req flaps.SetAppSecretRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	now := s.clk.Now().UTC().Format(time.RFC3339Nano)
	sec, version, err := s.store.SetSecret(app, name, secretDigest(req.Value), now)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, flaps.SetAppSecretResp{AppSecret: sec, Version: version})
}

// updateSecrets handles POST .../secrets: set and delete many secrets at once.
// The batch is validated first and applied atomically under a single new
// secrets version; a null value deletes that secret.
func (s *Server) updateSecrets(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	if _, err := s.store.GetApp(app); errors.Is(err, store.ErrAppNotFound) {
		s.writeError(w, http.StatusNotFound, "app not found")
		return
	}
	var req flaps.UpdateAppSecretsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Values) == 0 {
		s.writeError(w, http.StatusBadRequest, "values is required")
		return
	}
	digests := make(map[string]*string, len(req.Values))
	for name, value := range req.Values {
		if name == "" {
			s.writeError(w, http.StatusBadRequest, "secret names must not be empty")
			return
		}
		if value != nil {
			d := secretDigest(*value)
			digests[name] = &d
		} else {
			digests[name] = nil
		}
	}
	now := s.clk.Now().UTC().Format(time.RFC3339Nano)
	secs, version, err := s.store.UpdateSecrets(app, digests, now)
	if s.handleSecretLookup(w, err) {
		return
	}
	slices.SortFunc(secs, func(a, b flaps.AppSecret) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, flaps.UpdateAppSecretsResp{Secrets: secs, Version: version})
}

// secretDigest digests a value so a change is observable without storing it.
func secretDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:16]
}

func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	version, err := s.store.DeleteSecret(r.PathValue("app"), r.PathValue("name"))
	if s.handleSecretLookup(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, flaps.DeleteAppSecretResp{Version: version})
}

func (s *Server) handleSecretLookup(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrAppNotFound):
		s.writeError(w, http.StatusNotFound, "app not found")
	case errors.Is(err, store.ErrSecretNotFound):
		s.writeError(w, http.StatusNotFound, "secret not found")
	default:
		s.writeError(w, http.StatusInternalServerError, err.Error())
	}
	return true
}
