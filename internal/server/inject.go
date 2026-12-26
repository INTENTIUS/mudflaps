package server

import (
	"errors"
	"net/http"

	"github.com/intentius/mudflaps/internal/flaps"
)

// The routes in this file live under /_mudflaps/: they are mudflaps' control
// surface, not part of the Machines API. Like the UnpullableImage sentinel,
// each injects a condition real Fly produces on its own, so a client can test
// how it copes, offline and deterministically.

// hostDownError refuses an operation that needs a host whose status is not
// "ok". It answers 503 with flaps' gRPC-style "unavailable: …" message; the
// spec documents no code for this.
type hostDownError struct {
	what   string
	status flaps.HostStatus
}

func (e hostDownError) Error() string {
	return "unavailable: the " + e.what + "'s host is " + string(e.status)
}

// checkHost returns a hostDownError unless the host status is "ok" (or unset,
// for records made before host status existed).
func checkHost(what string, status flaps.HostStatus) error {
	if status == "" || status == flaps.HostStatusOK {
		return nil
	}
	return hostDownError{what: what, status: status}
}

// handleHostDown writes the 503 for a hostDownError and reports whether it
// did.
func (s *Server) handleHostDown(w http.ResponseWriter, err error) bool {
	var down hostDownError
	if !errors.As(err, &down) {
		return false
	}
	s.writeError(w, http.StatusServiceUnavailable, down.Error())
	return true
}

// hostStatusRequest is the body of the host_status injection routes.
type hostStatusRequest struct {
	HostStatus flaps.HostStatus `json:"host_status"`
}

// decodeHostStatus reads and validates a hostStatusRequest, writing the 400
// itself when the body is not one of ok, unknown, unreachable.
func (s *Server) decodeHostStatus(w http.ResponseWriter, r *http.Request) (flaps.HostStatus, bool) {
	var req hostStatusRequest
	if !decodeJSON(w, r, &req) {
		return "", false
	}
	if !req.HostStatus.Valid() {
		s.writeError(w, http.StatusBadRequest, "host_status must be ok, unknown or unreachable")
		return "", false
	}
	return req.HostStatus, true
}

// injectMachineHostStatus handles PUT /_mudflaps/apps/{app}/machines/{id}/host_status:
// set the health of the machine's host. Until it is "ok" again, the machine
// answers its config as incomplete_config, as flaps does.
func (s *Server) injectMachineHostStatus(w http.ResponseWriter, r *http.Request) {
	status, ok := s.decodeHostStatus(w, r)
	if !ok {
		return
	}
	m, err := s.store.UpdateMachine(r.PathValue("app"), r.PathValue("id"), func(m *flaps.Machine) error {
		m.HostStatus = status
		return nil
	})
	if s.handleLookupError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// injectVolumeHostStatus handles PUT /_mudflaps/apps/{app}/volumes/{vol}/host_status:
// set the health of the host holding the volume.
func (s *Server) injectVolumeHostStatus(w http.ResponseWriter, r *http.Request) {
	status, ok := s.decodeHostStatus(w, r)
	if !ok {
		return
	}
	v, err := s.store.UpdateVolume(r.PathValue("app"), r.PathValue("vol"), func(v *flaps.Volume) error {
		v.HostStatus = status
		return nil
	})
	if s.handleVolumeLookup(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, v)
}
