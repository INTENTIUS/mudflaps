package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// createVolume creates a volume through the API and returns it.
func (h *harness) createVolume(app string, req any) flaps.Volume {
	h.t.Helper()
	code, body := h.do(http.MethodPost, "/v1/apps/"+app+"/volumes", req, nil)
	if code != http.StatusOK {
		h.t.Fatalf("create volume: %d %s", code, body)
	}
	var v flaps.Volume
	h.mustJSON(body, &v)
	return v
}

func (h *harness) getVolume(app, id string) flaps.Volume {
	h.t.Helper()
	code, body := h.do(http.MethodGet, "/v1/apps/"+app+"/volumes/"+id, nil, nil)
	if code != http.StatusOK {
		h.t.Fatalf("get volume: %d %s", code, body)
	}
	var v flaps.Volume
	h.mustJSON(body, &v)
	return v
}

// TestVolumeAttachedMachineOverHTTP: attached_machine_id is null until a
// machine mounts the volume, names that machine while it exists, and clears
// once the machine is destroyed.
func TestVolumeAttachedMachineOverHTTP(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	vol := h.createVolume("demo", flaps.CreateVolumeRequest{Name: "data"})
	if vol.AttachedMachine != nil {
		t.Fatalf("new volume attached to %q", *vol.AttachedMachine)
	}

	code, body := h.do(http.MethodPost, "/v1/apps/demo/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{
		Image:  "nginx",
		Mounts: []flaps.MachineMount{{Volume: vol.ID, Path: "/data"}},
	}}, nil)
	if code != http.StatusOK {
		t.Fatalf("create machine: %d %s", code, body)
	}
	var m flaps.Machine
	h.mustJSON(body, &m)
	if got := h.getVolume("demo", vol.ID).AttachedMachine; got == nil || *got != m.ID {
		t.Fatalf("attached_machine_id = %v, want %s", got, m.ID)
	}

	// An update that drops the mount releases the volume.
	h.clk.Advance(time.Hour)
	if code, body := h.do(http.MethodPost, "/v1/apps/demo/machines/"+m.ID, flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx:2"}}, nil); code != http.StatusOK {
		t.Fatalf("update machine: %d %s", code, body)
	}
	if got := h.getVolume("demo", vol.ID).AttachedMachine; got != nil {
		t.Fatalf("attached_machine_id after dropping the mount = %s, want null", *got)
	}
	// Mount it again, then destroy the machine: once reaped the volume is free.
	if code, body := h.do(http.MethodPost, "/v1/apps/demo/machines/"+m.ID, flaps.CreateMachineRequest{Config: &flaps.MachineConfig{
		Image:  "nginx:3",
		Mounts: []flaps.MachineMount{{Volume: vol.ID, Path: "/data"}},
	}}, nil); code != http.StatusOK {
		t.Fatalf("update machine: %d %s", code, body)
	}
	if got := h.getVolume("demo", vol.ID).AttachedMachine; got == nil || *got != m.ID {
		t.Fatalf("attached_machine_id after remounting = %v, want %s", got, m.ID)
	}
	h.clk.Advance(time.Hour)
	if code, body := h.do(http.MethodPost, "/v1/apps/demo/machines/"+m.ID+"/stop", nil, nil); code != http.StatusOK {
		t.Fatalf("stop: %d %s", code, body)
	}
	h.clk.Advance(time.Hour)
	if code, body := h.do(http.MethodDelete, "/v1/apps/demo/machines/"+m.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("destroy: %d %s", code, body)
	}
	h.clk.Advance(time.Hour)
	if got := h.getVolume("demo", vol.ID).AttachedMachine; got != nil {
		t.Fatalf("attached_machine_id after destroy = %s, want null", *got)
	}
}
