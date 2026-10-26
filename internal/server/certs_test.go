package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestAcmeCertificatePath is #69: certificates are created at
// POST .../certificates/acme (201), and the bare POST answers 404 as on Fly.
func TestAcmeCertificatePath(t *testing.T) {
	h := newHarness(t)
	h.createStartedMachine("demo")

	code, body := h.do(http.MethodPost, "/v1/apps/demo/certificates/acme", flaps.CreateCertificateRequest{Hostname: "www.example.com"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("POST .../certificates/acme = %d %s, want 201", code, body)
	}
	var cert flaps.CertificateDetailResponse
	h.mustJSON(body, &cert)
	if cert.Hostname != "www.example.com" || !cert.AcmeRequested || cert.Configured || cert.Status != flaps.CertificatePendingValidation {
		t.Fatalf("acme certificate = %+v, want a pending ACME request", cert)
	}
	// As on Fly, the pending certificate lists its certificates, none yet.
	if !strings.Contains(string(body), `"certificates":[]`) {
		t.Fatalf("acme certificate = %s, want an empty certificates list", body)
	}
	var list flaps.ListCertificatesResponse
	_, body = h.do(http.MethodGet, "/v1/apps/demo/certificates", nil, nil)
	h.mustJSON(body, &list)
	if len(list.Certificates) != 1 || list.Certificates[0].Hostname != "www.example.com" {
		t.Fatalf("list after acme create = %s", body)
	}

	if code, body := h.do(http.MethodPost, "/v1/apps/demo/certificates", flaps.CreateCertificateRequest{Hostname: "x.example.com"}, nil); code != http.StatusNotFound {
		t.Fatalf("POST .../certificates = %d %s, want 404", code, body)
	}
	if code, body := h.do(http.MethodPost, "/v1/apps/nope/certificates/acme", flaps.CreateCertificateRequest{Hostname: "x.example.com"}, nil); code != http.StatusNotFound {
		t.Fatalf("acme create on a missing app = %d %s, want 404", code, body)
	}

	_, body = h.do(http.MethodGet, "/_mudflaps/health", nil, nil)
	var health struct {
		Implemented []string `json:"implemented"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("health: %v", err)
	}
	if !slices.Contains(health.Implemented, "POST /v1/apps/{app}/certificates/acme") {
		t.Fatal("health does not list the acme route")
	}
	if slices.ContainsFunc(health.Implemented, func(p string) bool { return strings.HasSuffix(p, "/certificates") && strings.HasPrefix(p, "POST ") }) {
		t.Fatal("health still lists POST on the bare certificates collection")
	}
}
