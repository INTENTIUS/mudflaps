package server

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/machine"
	"github.com/intentius/mudflaps/internal/store"
)

// TestMachineHostStatus: a machine starts on an "ok" host; an injected
// unknown/unreachable host status is reported, and the config moves to
// incomplete_config until the host is "ok" again.
func TestMachineHostStatus(t *testing.T) {
	h := newHarness(t)
	m := h.createStartedMachine("demo")
	base := "/v1/apps/demo/machines/" + m.ID
	inject := "/_mudflaps/apps/demo/machines/" + m.ID + "/host_status"

	_, body := h.do(http.MethodGet, base, nil, nil)
	raw := decodeAny(t, body).(map[string]any)
	config := raw["config"]
	if raw["host_status"] != "ok" || config == nil || raw["incomplete_config"] != nil {
		t.Fatalf("new machine = %s, want host_status ok with its config", body)
	}

	for _, status := range []flaps.HostStatus{flaps.HostStatusUnreachable, flaps.HostStatusUnknown} {
		if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": status}, nil); code != http.StatusOK {
			t.Fatalf("inject %s = %d %s", status, code, body)
		}
		for _, path := range []string{base, "/v1/apps/demo/machines"} {
			_, body := h.do(http.MethodGet, path, nil, nil)
			got := decodeAny(t, body)
			if list, ok := got.([]any); ok {
				got = list[0]
			}
			mm := got.(map[string]any)
			if mm["host_status"] != string(status) || mm["config"] != nil || !reflect.DeepEqual(mm["incomplete_config"], config) {
				t.Fatalf("GET %s on a %s host = %s, want incomplete_config instead of config", path, status, body)
			}
		}
	}

	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "ok"}, nil); code != http.StatusOK {
		t.Fatalf("inject ok = %d %s", code, body)
	}
	_, body = h.do(http.MethodGet, base, nil, nil)
	raw = decodeAny(t, body).(map[string]any)
	if raw["host_status"] != "ok" || !reflect.DeepEqual(raw["config"], config) || raw["incomplete_config"] != nil {
		t.Fatalf("machine back on an ok host = %s, want its config back", body)
	}

	for _, bad := range []map[string]any{{"host_status": "down"}, {}} {
		if code, _ := h.do(http.MethodPut, inject, bad, nil); code != http.StatusBadRequest {
			t.Fatalf("inject %v = %d, want 400", bad, code)
		}
	}
	if code, _ := h.do(http.MethodPut, "/_mudflaps/apps/demo/machines/nope/host_status", map[string]any{"host_status": "ok"}, nil); code != http.StatusNotFound {
		t.Fatalf("inject on a missing machine = %d, want 404", code)
	}
}

func TestVolumeHostStatus(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	vol := h.createVolume("demo", flaps.CreateVolumeRequest{Name: "data"})
	if vol.HostStatus != flaps.HostStatusOK {
		t.Fatalf("new volume host_status = %q, want ok", vol.HostStatus)
	}
	inject := "/_mudflaps/apps/demo/volumes/" + vol.ID + "/host_status"
	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "unreachable"}, nil); code != http.StatusOK {
		t.Fatalf("inject = %d %s", code, body)
	}
	if got := h.getVolume("demo", vol.ID).HostStatus; got != flaps.HostStatusUnreachable {
		t.Fatalf("volume host_status = %q, want unreachable", got)
	}
	if code, _ := h.do(http.MethodPut, inject, map[string]any{"host_status": "gone"}, nil); code != http.StatusBadRequest {
		t.Fatalf("inject an invalid status = %d, want 400", code)
	}
	if code, _ := h.do(http.MethodPut, "/_mudflaps/apps/demo/volumes/vol_nope/host_status", map[string]any{"host_status": "ok"}, nil); code != http.StatusNotFound {
		t.Fatalf("inject on a missing volume = %d, want 404", code)
	}
}

// TestInjectedHostStatusWins: what a client injects wins over what the backend
// observes, until the client withdraws it.
func TestInjectedHostStatusWins(t *testing.T) {
	clk := clock.NewFake(time.Time{})
	opts := withDefaults(Options{Version: "test", Clock: clk})
	st := store.New()
	ts := httptest.NewServer(newServer(opts, st, machine.NewAdvancer(st, clk, opts.Delays, nil)).Handler())
	t.Cleanup(ts.Close)
	h := &harness{t: t, ts: ts, clk: clk}
	machineHost := func(id string) flaps.HostStatus {
		_, body := h.do(http.MethodGet, "/v1/apps/demo/machines/"+id, nil, nil)
		var got flaps.Machine
		h.mustJSON(body, &got)
		return got.HostStatus
	}
	m := h.createStartedMachine("demo")
	vol := h.createVolume("demo", flaps.CreateVolumeRequest{Name: "data"})
	if _, err := st.SetMachineHostStatus("demo", m.ID, store.Observed, flaps.HostStatusUnreachable); err != nil {
		t.Fatal(err)
	}
	st.SetAllHostsStatus(flaps.HostStatusUnknown)

	for _, c := range []struct {
		inject string
		get    func() flaps.HostStatus
		before flaps.HostStatus
	}{
		{"/_mudflaps/apps/demo/machines/" + m.ID + "/host_status", func() flaps.HostStatus { return machineHost(m.ID) }, flaps.HostStatusUnknown},
		{"/_mudflaps/apps/demo/volumes/" + vol.ID + "/host_status", func() flaps.HostStatus { return h.getVolume("demo", vol.ID).HostStatus }, flaps.HostStatusUnknown},
	} {
		if got := c.get(); got != c.before {
			t.Fatalf("%s observed = %q, want %q", c.inject, got, c.before)
		}
		if code, body := h.do(http.MethodPut, c.inject, map[string]any{"host_status": "ok"}, nil); code != http.StatusOK {
			t.Fatalf("inject ok: %d %s", code, body)
		}
		if got := c.get(); got != flaps.HostStatusOK {
			t.Fatalf("%s injected ok = %q, want ok", c.inject, got)
		}
		code, body := h.do(http.MethodDelete, c.inject, nil, nil)
		if code != http.StatusOK || !strings.Contains(string(body), `"host_status":"`+string(c.before)+`"`) {
			t.Fatalf("withdraw = %d %s, want 200 with host_status %s", code, body, c.before)
		}
		if got := c.get(); got != c.before {
			t.Fatalf("%s withdrawn = %q, want %q", c.inject, got, c.before)
		}
	}
	st.SetAllHostsStatus(flaps.HostStatusOK)
	if got := machineHost(m.ID); got != flaps.HostStatusUnreachable {
		t.Fatalf("machine once every host is back = %q, want its own unreachable", got)
	}
	if code, _ := h.do(http.MethodDelete, "/_mudflaps/apps/demo/machines/nope/host_status", nil, nil); code != http.StatusNotFound {
		t.Fatalf("withdraw on a missing machine = %d, want 404", code)
	}
}

// TestHostDownRefusesHostOperations: while a machine's host is not ok, the
// operations that need the host answer 503 and reach neither the store nor the
// backend; reads and a forced destroy still work.
func TestHostDownRefusesHostOperations(t *testing.T) {
	h, rec := newRecordingHarness(t)
	m := h.createStartedMachine("demo")
	base := "/v1/apps/demo/machines/" + m.ID
	inject := "/_mudflaps/apps/demo/machines/" + m.ID + "/host_status"
	if code, body := h.do(http.MethodPost, base+"/stop", nil, nil); code != http.StatusOK {
		t.Fatalf("stop: %d %s", code, body)
	}
	h.clk.Advance(time.Hour)
	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "unreachable"}, nil); code != http.StatusOK {
		t.Fatalf("inject: %d %s", code, body)
	}
	before := len(rec.log())

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, base + "/start", nil},
		{http.MethodPost, base + "/stop", nil},
		{http.MethodPost, base + "/restart", nil},
		{http.MethodPost, base + "/suspend", nil},
		{http.MethodPost, base, flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx:2"}}},
		{http.MethodPost, base + "/exec", flaps.MachineExecRequest{Cmd: "ls"}},
		{http.MethodPost, base + "/signal", flaps.SignalRequest{Signal: "SIGTERM"}},
		{http.MethodGet, base + "/ps", nil},
		{http.MethodDelete, base, nil}, // a bare destroy needs the host
	} {
		code, body := h.do(c.method, c.path, c.body, nil)
		if code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s on an unreachable host = %d %s, want 503", c.method, c.path, code, body)
		}
		if e := decodeFlyGoError(t, body); !strings.HasPrefix(e.Error, "unavailable") {
			t.Fatalf("503 body = %s, want an unavailable message", body)
		}
	}
	if after := rec.log(); len(after) != before {
		t.Fatalf("refused operations reached the backend: %v", after[before:])
	}

	// Reads still work, and the machine is untouched.
	_, body := h.do(http.MethodGet, base, nil, nil)
	var got flaps.Machine
	h.mustJSON(body, &got)
	if got.State != flaps.StateStopped || got.InstanceID != m.InstanceID {
		t.Fatalf("machine after refused operations = %s, want it stopped and unchanged", body)
	}
	for _, path := range []string{"/v1/apps/demo/machines", base + "/metadata", base + "/versions"} {
		if code, body := h.do(http.MethodGet, path, nil, nil); code != http.StatusOK {
			t.Fatalf("GET %s on an unreachable host = %d %s, want 200", path, code, body)
		}
	}

	// Back on an ok host the operations work again.
	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "ok"}, nil); code != http.StatusOK {
		t.Fatalf("inject ok: %d %s", code, body)
	}
	if code, body := h.do(http.MethodPost, base+"/start", nil, nil); code != http.StatusOK {
		t.Fatalf("start on an ok host = %d %s", code, body)
	}
	h.clk.Advance(time.Hour)

	// A forced destroy does not need the host.
	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "unknown"}, nil); code != http.StatusOK {
		t.Fatalf("inject unknown: %d %s", code, body)
	}
	if code, body := h.do(http.MethodDelete, base+"?force=true", nil, nil); code != http.StatusOK {
		t.Fatalf("forced destroy on an unknown host = %d %s, want 200", code, body)
	}
}

// TestVolumeHostDownRefusesHostOperations: extend, snapshot and delete need the
// volume's host; reads do not.
func TestVolumeHostDownRefusesHostOperations(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	vol := h.createVolume("demo", flaps.CreateVolumeRequest{Name: "data"})
	base := "/v1/apps/demo/volumes/" + vol.ID
	inject := "/_mudflaps/apps/demo/volumes/" + vol.ID + "/host_status"
	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "unreachable"}, nil); code != http.StatusOK {
		t.Fatalf("inject: %d %s", code, body)
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, base + "/extend", flaps.ExtendVolumeRequest{SizeGb: 10}},
		{http.MethodPost, base + "/snapshots", nil},
		{http.MethodDelete, base, nil},
	} {
		if code, body := h.do(c.method, c.path, c.body, nil); code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s on an unreachable host = %d %s, want 503", c.method, c.path, code, body)
		}
	}
	if got := h.getVolume("demo", vol.ID); got.SizeGb != vol.SizeGb {
		t.Fatalf("refused extend changed the size to %d", got.SizeGb)
	}
	if got := h.snapshots("demo", vol.ID); len(got) != 0 {
		t.Fatalf("refused snapshot was taken: %+v", got)
	}
	if code, body := h.do(http.MethodPut, inject, map[string]any{"host_status": "ok"}, nil); code != http.StatusOK {
		t.Fatalf("inject ok: %d %s", code, body)
	}
	if code, body := h.do(http.MethodPut, base+"/extend", flaps.ExtendVolumeRequest{SizeGb: 10}, nil); code != http.StatusOK {
		t.Fatalf("extend on an ok host = %d %s", code, body)
	}
}
