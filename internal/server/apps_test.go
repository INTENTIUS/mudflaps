package server

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// createAppRaw posts a raw JSON body to POST /v1/apps, so the test controls the
// exact wire field names.
func (h *harness) createAppRaw(body map[string]any) (int, flaps.App, []byte) {
	h.t.Helper()
	code, out := h.do(http.MethodPost, "/v1/apps", body, nil)
	var app flaps.App
	if code == http.StatusCreated {
		h.mustJSON(out, &app)
	}
	return code, app, out
}

func TestCreateAppAcceptsSpecFields(t *testing.T) {
	h := newHarness(t)

	// `name` is the spec's field; `network` is kept.
	code, app, out := h.createAppRaw(map[string]any{"name": "web", "org_slug": "personal", "network": "blue", "enable_subdomains": true})
	if code != http.StatusCreated || app.Name != "web" || app.Network != "blue" {
		t.Fatalf("create with name = %d %s, want 201 web on network blue", code, out)
	}
	_, body := h.do(http.MethodGet, "/v1/apps/web", nil, nil)
	var got flaps.App
	h.mustJSON(body, &got)
	if got.Name != "web" || got.Network != "blue" {
		t.Fatalf("GET app = %s, want web on network blue", body)
	}

	// `app_name` stays accepted; no network means the default one.
	code, app, out = h.createAppRaw(map[string]any{"app_name": "legacy", "org_slug": "personal"})
	if code != http.StatusCreated || app.Name != "legacy" || app.Network != "default" {
		t.Fatalf("create with app_name = %d %s, want 201 legacy on the default network", code, out)
	}

	for _, bad := range []map[string]any{
		{"org_slug": "personal"},                                  // no name
		{"name": "a", "app_name": "b", "org_slug": "personal"},    // conflicting spellings
		{"name": "no-org"},                                        // no org_slug
		{"org_slug": "personal", "idempotency_key": "never-used"}, // a key alone creates nothing
	} {
		if code, _, out := h.createAppRaw(bad); code != http.StatusBadRequest {
			t.Fatalf("create %v = %d %s, want 400", bad, code, out)
		}
	}
	if code, _ := h.do(http.MethodGet, "/v1/apps/no-org", nil, nil); code != http.StatusNotFound {
		t.Fatalf("a rejected create left an app behind")
	}
}

func TestCreateAppIdempotencyKey(t *testing.T) {
	h, rec := newRecordingHarness(t)
	first := map[string]any{"name": "once", "org_slug": "personal", "idempotency_key": "k1"}

	code, app, out := h.createAppRaw(first)
	if code != http.StatusCreated {
		t.Fatalf("first create = %d %s", code, out)
	}
	// A retry — same key with the same name, or with no name — gets the same
	// app back instead of a name conflict.
	for _, retry := range []map[string]any{first, {"org_slug": "personal", "idempotency_key": "k1"}} {
		code, again, out := h.createAppRaw(retry)
		if code != http.StatusCreated || again != app {
			t.Fatalf("retry %v = %d %s, want 201 with %+v", retry, code, out, app)
		}
	}
	// The same key with another name is rejected outright.
	if code, _, out := h.createAppRaw(map[string]any{"name": "other", "org_slug": "personal", "idempotency_key": "k1"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("same key, other name = %d %s, want 422", code, out)
	}
	// Without the key the name conflict is still a conflict.
	if code, _, _ := h.createAppRaw(map[string]any{"name": "once", "org_slug": "personal"}); code == http.StatusCreated {
		t.Fatal("a create without the key reused the existing app")
	}
	if calls := rec.log(); len(calls) != 1 || calls[0] != "CreateApp once" {
		t.Fatalf("backend calls = %q, want a single CreateApp once", calls)
	}

	// Once the app is deleted the key no longer answers for it.
	if code, _ := h.do(http.MethodDelete, "/v1/apps/once", nil, nil); code != http.StatusAccepted {
		t.Fatalf("delete app = %d", code)
	}
	if code, _, _ := h.createAppRaw(map[string]any{"org_slug": "personal", "idempotency_key": "k1"}); code != http.StatusBadRequest {
		t.Fatalf("nameless retry after delete = %d, want 400", code)
	}
	if code, _, out := h.createAppRaw(first); code != http.StatusCreated {
		t.Fatalf("create after delete = %d %s, want 201", code, out)
	}
}

// TestAppShapeMatchesSpec pins the App schema: ids, the organization as an
// object, the network and its CIDR, and live machine and volume counts.
func TestAppShapeMatchesSpec(t *testing.T) {
	h := newHarness(t)
	create := func(name, org, network string) flaps.App {
		t.Helper()
		code, app, out := h.createAppRaw(map[string]any{"name": name, "org_slug": org, "network": network})
		if code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, code, out)
		}
		return app
	}
	web := create("web", "acme", "")
	api := create("api", "acme", "")
	blue := create("blue", "acme", "blue")
	other := create("other", "personal", "")

	// The wire names: organization is an object, every member is present.
	_, body := h.do(http.MethodGet, "/v1/apps/web", nil, nil)
	raw := decodeAny(t, body).(map[string]any)
	for _, k := range []string{"id", "name", "internal_numeric_id", "organization", "status", "network", "network_cidr", "machine_count", "volume_count"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("GET app %s lacks %q", body, k)
		}
	}
	if org, ok := raw["organization"].(map[string]any); !ok || org["slug"] != "acme" || org["name"] == "" || org["internal_numeric_id"] == nil {
		t.Fatalf("organization = %v, want an object with slug acme", raw["organization"])
	}

	if web.ID == "" || web.ID == api.ID || web.InternalNumericID == api.InternalNumericID {
		t.Fatalf("apps need distinct ids: %+v %+v", web, api)
	}
	if web.Network != "default" || web.NetworkCIDR == "" || web.NetworkCIDR != api.NetworkCIDR {
		t.Fatalf("apps on one org's default network share it: %+v %+v", web, api)
	}
	if blue.NetworkCIDR == web.NetworkCIDR || other.NetworkCIDR == web.NetworkCIDR {
		t.Fatalf("other networks need their own CIDR: %s %s %s", web.NetworkCIDR, blue.NetworkCIDR, other.NetworkCIDR)
	}
	if web.Organization.InternalNumericID != api.Organization.InternalNumericID ||
		web.Organization.InternalNumericID == other.Organization.InternalNumericID {
		t.Fatalf("organization numbers: %+v %+v %+v", web.Organization, api.Organization, other.Organization)
	}

	// Counts follow the app's machines and volumes.
	if web.MachineCount != 0 || web.VolumeCount != 0 {
		t.Fatalf("new app counts = %d/%d, want 0/0", web.MachineCount, web.VolumeCount)
	}
	if code, out := h.do(http.MethodPost, "/v1/apps/web/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx"}}, nil); code != http.StatusOK {
		t.Fatalf("create machine = %d %s", code, out)
	}
	if code, out := h.do(http.MethodPost, "/v1/apps/web/volumes", flaps.CreateVolumeRequest{Name: "data"}, nil); code != http.StatusOK {
		t.Fatalf("create volume = %d %s", code, out)
	}
	_, body = h.do(http.MethodGet, "/v1/apps/web", nil, nil)
	var got flaps.App
	h.mustJSON(body, &got)
	if got.MachineCount != 1 || got.VolumeCount != 1 || got.ID != web.ID {
		t.Fatalf("GET app after a machine and a volume = %s, want counts 1/1", body)
	}
}

// TestMachinePrivateIPsLiveInTheAppNetwork: each machine's private_ip is a
// distinct address inside its app's network_cidr.
func TestMachinePrivateIPsLiveInTheAppNetwork(t *testing.T) {
	h := newHarness(t)
	seen := map[string]bool{}
	for _, c := range []struct{ app, network string }{{"web", ""}, {"api", ""}, {"blue", "blue"}} {
		code, app, out := h.createAppRaw(map[string]any{"name": c.app, "org_slug": "acme", "network": c.network})
		if code != http.StatusCreated {
			t.Fatalf("create app: %d %s", code, out)
		}
		prefix, err := netip.ParsePrefix(app.NetworkCIDR)
		if err != nil {
			t.Fatalf("network_cidr %q: %v", app.NetworkCIDR, err)
		}
		for range 2 {
			code, body := h.do(http.MethodPost, "/v1/apps/"+c.app+"/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx"}}, nil)
			if code != http.StatusOK {
				t.Fatalf("create machine: %d %s", code, body)
			}
			var m flaps.Machine
			h.mustJSON(body, &m)
			addr, err := netip.ParseAddr(m.PrivateIP)
			if err != nil || !prefix.Contains(addr) {
				t.Fatalf("machine in %s: private_ip %q not inside %s", c.app, m.PrivateIP, app.NetworkCIDR)
			}
			if seen[m.PrivateIP] {
				t.Fatalf("private_ip %s handed out twice", m.PrivateIP)
			}
			seen[m.PrivateIP] = true
		}
	}
}
