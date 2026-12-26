package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

func strPtr(s string) *string { return &s }

// TestUpdateSecretsInBulk covers POST .../secrets: a batch of sets and deletes
// lands atomically under one new version, and an invalid batch changes nothing.
func TestUpdateSecretsInBulk(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app = %d %s", code, body)
	}
	code, body := h.do(http.MethodPost, "/v1/apps/demo/secrets/OLD", flaps.SetAppSecretRequest{Value: "x"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("set OLD = %d %s", code, body)
	}
	var set flaps.SetAppSecretResp
	h.mustJSON(body, &set)

	code, body = h.do(http.MethodPost, "/v1/apps/demo/secrets", flaps.UpdateAppSecretsRequest{Values: map[string]*string{
		"A":       strPtr("alpha"),
		"B":       strPtr("beta"),
		"OLD":     nil, // delete
		"MISSING": nil, // deleting an absent secret is a no-op
	}}, nil)
	if code != http.StatusOK {
		t.Fatalf("bulk update = %d %s", code, body)
	}
	if strings.Contains(string(body), "alpha") || strings.Contains(string(body), "beta") {
		t.Fatalf("bulk update leaked a value: %s", body)
	}
	var upd flaps.UpdateAppSecretsResp
	h.mustJSON(body, &upd)
	if upd.Version != set.Version+1 {
		t.Fatalf("bulk version = %d, want exactly one bump over %d", upd.Version, set.Version)
	}
	if len(upd.Secrets) != 2 || upd.Secrets[0].Name != "A" || upd.Secrets[1].Name != "B" || upd.Secrets[0].Digest == "" {
		t.Fatalf("bulk secrets = %+v, want A and B with digests", upd.Secrets)
	}
	if code, _ := h.do(http.MethodGet, "/v1/apps/demo/secrets/OLD", nil, nil); code != http.StatusNotFound {
		t.Fatalf("OLD after bulk delete = %d, want 404", code)
	}

	// An invalid batch is rejected whole: nothing set, no version spent.
	for _, bad := range []flaps.UpdateAppSecretsRequest{
		{Values: map[string]*string{"C": strPtr("c"), "": strPtr("nameless")}},
		{Values: map[string]*string{}},
	} {
		if code, body := h.do(http.MethodPost, "/v1/apps/demo/secrets", bad, nil); code != http.StatusBadRequest {
			t.Fatalf("bulk update %v = %d %s, want 400", bad.Values, code, body)
		}
	}
	if code, _ := h.do(http.MethodGet, "/v1/apps/demo/secrets/C", nil, nil); code != http.StatusNotFound {
		t.Fatal("a rejected batch set C")
	}
	_, body = h.do(http.MethodPost, "/v1/apps/demo/secrets", flaps.UpdateAppSecretsRequest{Values: map[string]*string{"A": strPtr("alpha2")}}, nil)
	h.mustJSON(body, &upd)
	if upd.Version != set.Version+2 {
		t.Fatalf("version after rejected batches = %d, want %d", upd.Version, set.Version+2)
	}

	if code, _ := h.do(http.MethodPost, "/v1/apps/nope/secrets", flaps.UpdateAppSecretsRequest{Values: map[string]*string{"A": strPtr("a")}}, nil); code != http.StatusNotFound {
		t.Fatalf("bulk update on a missing app = %d, want 404", code)
	}
}
