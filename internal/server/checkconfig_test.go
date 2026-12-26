package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/machine"
	"github.com/intentius/mudflaps/internal/store"
)

// pickyBackend is the memory backend, but runs no config with containers.
type pickyBackend struct{ *recordingBackend }

func (pickyBackend) CheckConfig(cfg *flaps.MachineConfig) error {
	if _, ok := cfg.Extra["containers"]; ok {
		return errors.New("no containers here")
	}
	return nil
}

// TestConfigTheBackendCannotRun: a config the backend refuses answers 400 to a
// create and to an update, and changes nothing.
func TestConfigTheBackendCannotRun(t *testing.T) {
	clk, st := clock.NewFake(time.Time{}), store.New()
	opts := withDefaults(Options{Version: "test", Clock: clk})
	rec := &recordingBackend{Backend: machine.NewAdvancer(st, clk, opts.Delays, nil)}
	ts := httptest.NewServer(newServer(opts, st, pickyBackend{rec}).Handler())
	t.Cleanup(ts.Close)
	h := &harness{t: t, ts: ts, clk: clk}
	m := h.createStartedMachine("demo")
	before := len(rec.log())

	bad := map[string]any{"config": map[string]any{"image": "nginx", "containers": []any{map[string]any{"name": "a", "image": "b"}}}}
	for _, path := range []string{"/v1/apps/demo/machines", "/v1/apps/demo/machines/" + m.ID} {
		if code, body := h.do(http.MethodPost, path, bad, nil); code != http.StatusBadRequest || !strings.Contains(string(body), "no containers here") {
			t.Errorf("POST %s = %d %s, want 400", path, code, body)
		}
	}
	if got, _ := st.GetMachine("demo", m.ID); got.InstanceID != m.InstanceID {
		t.Error("the refused update changed the machine's version")
	}
	if ms, _ := st.ListMachines("demo"); len(ms) != 1 || len(rec.log()) != before {
		t.Errorf("after refused requests: %d machines, calls %v", len(ms), rec.log()[before:])
	}
	if code, body := h.do(http.MethodPost, "/v1/apps/demo/machines/"+m.ID, map[string]any{"skip_launch": true}, nil); code != http.StatusOK {
		t.Errorf("an update without a config = %d %s, want it taken", code, body)
	}
}
