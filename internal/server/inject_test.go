package server

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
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
