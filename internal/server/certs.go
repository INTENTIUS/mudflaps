package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// Certificates model the flaps API shape, not real ACME issuance: a new
// certificate is "pending_validation" and unconfigured, with no certificate
// issued (DNS isn't validated here).

// listCertificates always pages, as flaps does (#71): ?limit= defaults to 25
// and is capped at 500, ?cursor= takes the previous next_cursor, ?filter=
// keeps hostnames containing it, and total_count counts every match.
func (s *Server) listCertificates(w http.ResponseWriter, r *http.Request) {
	p, err := parsePage(r, 25, 500, true, false)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid limit or cursor")
		return
	}
	certs, err := s.store.ListCertificates(r.PathValue("app"))
	if errors.Is(err, store.ErrAppNotFound) {
		s.writeError(w, http.StatusNotFound, "app not found")
		return
	}
	filter := r.URL.Query().Get("filter")
	matching := make([]flaps.CertificateDetailResponse, 0, len(certs))
	for _, c := range certs {
		if strings.Contains(c.Hostname, filter) {
			matching = append(matching, c)
		}
	}
	page, next := paginate(matching, func(c flaps.CertificateDetailResponse) string { return c.Hostname }, p)
	summaries := make([]flaps.CertificateSummary, 0, len(page))
	for _, c := range page {
		summaries = append(summaries, flaps.CertificateSummary{Hostname: c.Hostname, Status: c.Status})
	}
	writeJSON(w, http.StatusOK, flaps.ListCertificatesResponse{Certificates: summaries, NextCursor: next, TotalCount: len(matching)})
}

// createAcmeCertificate handles POST .../certificates/acme: request an ACME
// certificate for a hostname. It answers 201 with the pending certificate, as
// Fly does: pending validation, unconfigured, no certificate issued yet.
func (s *Server) createAcmeCertificate(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	if _, err := s.store.GetApp(app); errors.Is(err, store.ErrAppNotFound) {
		s.writeError(w, http.StatusNotFound, "app not found")
		return
	}
	var req flaps.CreateCertificateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Hostname == "" {
		s.writeError(w, http.StatusBadRequest, "hostname is required")
		return
	}
	cert := flaps.CertificateDetailResponse{
		Hostname:      req.Hostname,
		Configured:    false,
		AcmeRequested: true,
		Status:        flaps.CertificatePendingValidation,
		Certificates:  []flaps.CertificateDetail{},
	}
	created, err := s.store.SetCertificate(app, cert)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) getCertificate(w http.ResponseWriter, r *http.Request) {
	cert, err := s.store.GetCertificate(r.PathValue("app"), r.PathValue("hostname"))
	if s.handleCertLookup(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, cert)
}

func (s *Server) deleteCertificate(w http.ResponseWriter, r *http.Request) {
	err := s.store.DeleteCertificate(r.PathValue("app"), r.PathValue("hostname"))
	if s.handleCertLookup(w, err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCertLookup(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrAppNotFound):
		s.writeError(w, http.StatusNotFound, "app not found")
	case errors.Is(err, store.ErrCertNotFound):
		s.writeError(w, http.StatusNotFound, "certificate not found")
	default:
		s.writeError(w, http.StatusInternalServerError, err.Error())
	}
	return true
}
