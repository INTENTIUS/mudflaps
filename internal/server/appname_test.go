package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestAppNamesAreValidated: a name that is not Fly's is refused before the
// store or the backend sees it.
func TestAppNamesAreValidated(t *testing.T) {
	h, rec := newRecordingHarness(t)
	for _, name := range []string{"../../etc", "..", "a/b", "Demo", "my_app", "my app", "-demo", "demo-", "démo", strings.Repeat("a", 64)} {
		code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: name, OrgSlug: "personal"}, nil)
		var e flaps.ErrorResponse
		h.mustJSON(body, &e)
		if code != http.StatusUnprocessableEntity || e.Error != flaps.InvalidNameMessage || e.Status != "" {
			t.Errorf("create app %q = %d %s, want 422", name, code, body)
		}
	}
	if calls := rec.log(); len(calls) != 0 {
		t.Fatalf("refused names reached the backend: %v", calls)
	}
	for _, name := range []string{"demo", "a", "9-lives", strings.Repeat("a", 63)} {
		if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{AppName: name, OrgSlug: "personal"}, nil); code != http.StatusCreated {
			t.Errorf("create app %q = %d %s, want 201", name, code, body)
		}
	}
}
