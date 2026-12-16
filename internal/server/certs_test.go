package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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

// TestCertificateIssuance: an ACME certificate is pending until
// Options.CertificateIssueDelay has passed since it was requested — never when
// the delay is unset, at once when it is zero — and is then issued with Fly's
// shape, in the detail and in the list alike. Only the clock moves it, and
// asking again for the hostname does not restart it.
func TestCertificateIssuance(t *testing.T) {
	const host = "www.example.com"
	delay := func(d time.Duration) *time.Duration { return &d }
	for _, tc := range []struct {
		name  string
		delay *time.Duration
	}{
		{"never", nil},
		{"at once", delay(0)},
		{"after a delay", delay(5 * time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, Options{CertificateIssueDelay: tc.delay})
			h.createStartedMachine("demo")
			requested := h.clk.Now()
			issued := func() bool { return tc.delay != nil && !h.clk.Now().Before(requested.Add(*tc.delay)) }
			check := func(what string, body []byte) {
				t.Helper()
				var c flaps.CertificateDetailResponse
				h.mustJSON(body, &c)
				if c.Hostname != host || !c.AcmeRequested {
					t.Fatalf("%s = %s, want the ACME certificate of %s", what, body, host)
				}
				if !issued() {
					if c.Status != flaps.CertificatePendingValidation || c.Configured || c.Certificates == nil || len(c.Certificates) != 0 {
						t.Fatalf("%s at +%s = %s, want it pending", what, h.clk.Now().Sub(requested), body)
					}
					return
				}
				at := requested.Add(*tc.delay).UTC()
				expires := at.Add(90 * 24 * time.Hour).Format(time.RFC3339Nano)
				want := []flaps.CertificateDetail{{
					Source:    "fly",
					Status:    flaps.CertificateActive,
					CreatedAt: at.Format(time.RFC3339Nano),
					ExpiresAt: expires,
					Issued:    []flaps.IssuedCertInfo{{Type: "ecdsa", ExpiresAt: expires, CertificateAuthority: "lets_encrypt"}},
				}}
				if c.Status != flaps.CertificateActive || !c.Configured || !reflect.DeepEqual(c.Certificates, want) {
					t.Fatalf("%s at +%s = %s, want it issued at %s", what, h.clk.Now().Sub(requested), body, at)
				}
			}
			checkList := func() {
				t.Helper()
				var list flaps.ListCertificatesResponse
				_, body := h.do(http.MethodGet, "/v1/apps/demo/certificates", nil, nil)
				h.mustJSON(body, &list)
				want := flaps.CertificateSummary{Hostname: host, Status: flaps.CertificatePendingValidation, AcmeRequested: true}
				if issued() {
					want.Status, want.Configured, want.HasFlyCertificate = flaps.CertificateActive, true, true
				}
				if len(list.Certificates) != 1 || list.Certificates[0] != want {
					t.Fatalf("list at +%s = %s, want %+v", h.clk.Now().Sub(requested), body, want)
				}
			}
			create := func() []byte {
				t.Helper()
				code, body := h.do(http.MethodPost, "/v1/apps/demo/certificates/acme", flaps.CreateCertificateRequest{Hostname: host}, nil)
				if code != http.StatusCreated {
					t.Fatalf("POST .../certificates/acme = %d %s, want 201", code, body)
				}
				return body
			}

			check("create", create())
			checkList()
			for _, step := range []time.Duration{4 * time.Second, time.Second, 24 * time.Hour} {
				h.clk.Advance(step)
				if h.clk.Now().Sub(requested) == 4*time.Second {
					check("repeated create", create())
				}
				_, body := h.do(http.MethodGet, "/v1/apps/demo/certificates/"+host, nil, nil)
				check("get", body)
				checkList()
			}
			if tc.delay != nil && !issued() {
				t.Fatal("the certificate was never issued")
			}
		})
	}
}

// TestNegativeCertificateIssueDelay: a certificate cannot be issued before it
// is requested, so a negative delay stops mudflaps at startup.
func TestNegativeCertificateIssueDelay(t *testing.T) {
	d := -time.Second
	if _, err := Open(Options{CertificateIssueDelay: &d}); err == nil || !strings.Contains(err.Error(), "certificate issue delay") {
		t.Fatalf("Open with a negative certificate issue delay = %v, want an error", err)
	}
}
