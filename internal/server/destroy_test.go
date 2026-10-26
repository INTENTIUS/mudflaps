package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestDestroyNeedsForceUnlessAtRest is #70: a bare DELETE of a machine that is
// not stopped, suspended or failed answers 412 failed_precondition and leaves
// it running; ?force=true (or fly-go's ?kill=true) destroys it in any state.
func TestDestroyNeedsForceUnlessAtRest(t *testing.T) {
	h := newHarness(t)
	m := h.createStartedMachine("demo")
	base := "/v1/apps/demo/machines/" + m.ID

	code, body := h.do(http.MethodDelete, base, nil, nil)
	if code != http.StatusPreconditionFailed {
		t.Fatalf("bare DELETE of a started machine = %d %s, want 412", code, body)
	}
	if e := decodeFlyGoError(t, body); !strings.HasPrefix(e.Error, "failed_precondition") || e.Status != "" {
		t.Fatalf("412 body = %s, want a failed_precondition message and no status", body)
	}
	for _, q := range []string{"?force=false", "?force=nope"} {
		if code, _ := h.do(http.MethodDelete, base+q, nil, nil); code != http.StatusPreconditionFailed {
			t.Fatalf("DELETE%s = %d, want 412", q, code)
		}
	}
	_, body = h.do(http.MethodGet, base, nil, nil)
	var got flaps.Machine
	h.mustJSON(body, &got)
	if got.State != flaps.StateStarted {
		t.Fatalf("refused destroy left state %q, want started", got.State)
	}

	// At rest, a bare DELETE is enough.
	for _, rest := range []string{"/stop", "/suspend"} {
		other := h.createStartedMachine("rest" + strings.TrimPrefix(rest, "/"))
		otherBase := "/v1/apps/rest" + strings.TrimPrefix(rest, "/") + "/machines/" + other.ID
		if code, body := h.do(http.MethodPost, otherBase+rest, nil, nil); code != http.StatusOK {
			t.Fatalf("%s = %d %s", rest, code, body)
		}
		h.clk.Advance(time.Hour)
		if code, body := h.do(http.MethodDelete, otherBase, nil, nil); code != http.StatusOK {
			t.Fatalf("bare DELETE after %s = %d %s, want 200", rest, code, body)
		}
	}

	// force (or kill) destroys a started machine.
	if code, body := h.do(http.MethodDelete, base+"?force=true", nil, nil); code != http.StatusOK {
		t.Fatalf("DELETE?force=true = %d %s, want 200", code, body)
	}
	killed := h.createStartedMachine("killed")
	if code, body := h.do(http.MethodDelete, "/v1/apps/killed/machines/"+killed.ID+"?kill=true", nil, nil); code != http.StatusOK {
		t.Fatalf("DELETE?kill=true = %d %s, want 200", code, body)
	}
}
