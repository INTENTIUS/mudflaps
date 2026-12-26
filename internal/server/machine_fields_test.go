package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestMachineVersion: version is the instance_id on every read, follows an
// update, and current_version guards an update (409, nothing changes).
func TestMachineVersion(t *testing.T) {
	h := newHarness(t)
	m := h.createStartedMachine("demo")
	base := "/v1/apps/demo/machines/" + m.ID
	if m.Version == "" || m.Version != m.InstanceID {
		t.Fatalf("create: version %q, instance_id %q; want them equal", m.Version, m.InstanceID)
	}
	_, body := h.do(http.MethodGet, "/v1/apps/demo/machines", nil, nil)
	var list []flaps.Machine
	h.mustJSON(body, &list)
	if list[0].Version != m.InstanceID {
		t.Fatalf("list version = %q, want %q", list[0].Version, m.InstanceID)
	}

	// A stale current_version is refused and changes nothing.
	code, body := h.do(http.MethodPost, base, flaps.CreateMachineRequest{
		Config: &flaps.MachineConfig{Image: "nginx:2"}, CurrentVersion: "STALE",
	}, nil)
	if code != http.StatusConflict {
		t.Fatalf("update with a stale current_version = %d %s, want 409", code, body)
	}
	_, body = h.do(http.MethodGet, base, nil, nil)
	var same flaps.Machine
	h.mustJSON(body, &same)
	if same.Version != m.Version || same.Config.Image != "nginx" {
		t.Fatalf("refused update changed the machine: %s", body)
	}

	// The current one goes through and the version moves on.
	code, body = h.do(http.MethodPost, base, flaps.CreateMachineRequest{
		Config: &flaps.MachineConfig{Image: "nginx:2"}, CurrentVersion: m.Version,
	}, nil)
	if code != http.StatusOK {
		t.Fatalf("update with the current version = %d %s", code, body)
	}
	var updated flaps.Machine
	h.mustJSON(body, &updated)
	if updated.Version == m.Version || updated.Version != updated.InstanceID {
		t.Fatalf("after update: version %q, instance_id %q; want a new, equal pair", updated.Version, updated.InstanceID)
	}
}

// TestCreateWithLeaseTTL: lease_ttl on create takes a lease and returns its
// nonce, only in the create response.
func TestCreateWithLeaseTTL(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	code, body := h.do(http.MethodPost, "/v1/apps/demo/machines", flaps.CreateMachineRequest{
		Config: &flaps.MachineConfig{Image: "nginx"}, LeaseTTL: 60,
	}, nil)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	var m flaps.Machine
	h.mustJSON(body, &m)
	if m.LeaseNonce == "" {
		t.Fatalf("create with lease_ttl = %s, want a nonce", body)
	}
	h.clk.Advance(time.Second)
	base := "/v1/apps/demo/machines/" + m.ID
	_, body = h.do(http.MethodGet, base, nil, nil)
	if raw := decodeAny(t, body).(map[string]any); raw["nonce"] != nil {
		t.Fatalf("GET machine = %s, want no nonce", body)
	}
	if code, _ := h.do(http.MethodPost, base+"/stop", nil, nil); code != http.StatusConflict {
		t.Fatalf("stop without the nonce = %d, want 409 (leased)", code)
	}
	if code, body := h.do(http.MethodPost, base+"/stop", nil, map[string]string{LeaseNonceHeader: m.LeaseNonce}); code != http.StatusOK {
		t.Fatalf("stop with the nonce = %d %s", code, body)
	}

	code, body = h.do(http.MethodPost, "/v1/apps/demo/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx"}}, nil)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	if raw := decodeAny(t, body).(map[string]any); raw["nonce"] != nil {
		t.Fatalf("create without lease_ttl = %s, want no nonce", body)
	}
}

// TestMachineChecksFromConfig: checks are named after config.checks and the
// services' checks, and pass only while the machine is started.
func TestMachineChecksFromConfig(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	cfg := json.RawMessage(`{
	  "image": "nginx",
	  "checks": {"db": {"type": "tcp", "port": 5432}, "alive": {"type": "http", "port": 8080, "path": "/"}},
	  "services": [{"internal_port": 8080, "checks": [{"type": "http", "path": "/health"}, {"type": "TCP", "port": 9000}]}]
	}`)
	code, body := h.do(http.MethodPost, "/v1/apps/demo/machines", map[string]any{"config": cfg}, nil)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	var m flaps.Machine
	h.mustJSON(body, &m)
	wantNames := []string{"alive", "db", "servicecheck-00-http-8080", "servicecheck-01-tcp-9000"}
	assertChecks := func(m flaps.Machine, status string) {
		t.Helper()
		if len(m.Checks) != len(wantNames) {
			t.Fatalf("checks = %+v, want %v", m.Checks, wantNames)
		}
		for i, c := range m.Checks {
			if c.Name != wantNames[i] || c.Status != status || c.UpdatedAt == "" {
				t.Fatalf("check %d = %+v, want %s %s with updated_at", i, c, wantNames[i], status)
			}
		}
	}
	assertChecks(m, flaps.CheckWarning) // creating: not run yet

	h.clk.Advance(time.Hour)
	_, body = h.do(http.MethodGet, "/v1/apps/demo/machines/"+m.ID, nil, nil)
	h.mustJSON(body, &m)
	assertChecks(m, flaps.CheckPassing)

	plain := h.createStartedMachine("plain")
	_, body = h.do(http.MethodGet, "/v1/apps/plain/machines/"+plain.ID, nil, nil)
	if raw := decodeAny(t, body).(map[string]any); raw["checks"] != nil {
		t.Fatalf("machine without checks = %s, want no checks member", body)
	}
}
