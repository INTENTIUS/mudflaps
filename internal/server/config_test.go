package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// sentConfig is a machine config as a deploy tool sends it: modelled fields
// next to members mudflaps does not model (files, init, stop_config, checks,
// services[].autostop/autostart/min_machines_running, ports[].force_https).
const sentConfig = `{
  "image": "registry.fly.io/demo:v1",
  "env": {"PORT": "8080"},
  "guest": {"cpu_kind": "shared", "cpus": 1, "memory_mb": 512},
  "init": {"cmd": ["serve"]},
  "files": [{"guest_path": "/etc/app/config.toml", "raw_value": "a2V5ID0gMQo="}],
  "services": [{
    "protocol": "tcp",
    "internal_port": 8080,
    "autostop": "off",
    "autostart": true,
    "min_machines_running": 0,
    "ports": [
      {"port": 80, "handlers": ["http"], "force_https": true},
      {"port": 443, "handlers": ["tls", "http"]}
    ]
  }],
  "checks": {"alive": {"type": "http", "port": 8080, "path": "/health", "interval": "15s", "timeout": "2s"}},
  "stop_config": {"signal": "SIGTERM", "timeout": "10s"},
  "restart": {"policy": "on-failure", "max_retries": 3},
  "mounts": [{"volume": "vol_123", "path": "/data"}]
}`

// configOf extracts the config member of a machine JSON body as a generic value.
func configOf(t *testing.T, machine []byte) any {
	t.Helper()
	var m struct {
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(machine, &m); err != nil {
		t.Fatalf("unmarshal machine %s: %v", machine, err)
	}
	return decodeAny(t, m.Config)
}

func decodeAny(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return v
}

func assertConfig(t *testing.T, where string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Fatalf("%s: config differs\n got: %s\nwant: %s", where, gotJSON, wantJSON)
	}
}

// answeredConfig is sentConfig as real flaps answers it: autostop "off" comes
// back as the legacy boolean false.
func answeredConfig(t *testing.T) map[string]any {
	t.Helper()
	cfg := decodeAny(t, []byte(sentConfig)).(map[string]any)
	cfg["services"].([]any)[0].(map[string]any)["autostop"] = false
	return cfg
}

// TestMachineConfigRoundTripsThroughAPI: what the client sends as config is
// what every read returns — create response, GET, list, org list — and an
// update replaces it whole. The one rewrite is real flaps' own: autostop
// "off"/"stop" answer as booleans.
func TestMachineConfigRoundTripsThroughAPI(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{AppName: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	want := any(answeredConfig(t))

	code, body := h.do(http.MethodPost, "/v1/apps/demo/machines", map[string]any{
		"region": "iad",
		"config": json.RawMessage(sentConfig),
	}, nil)
	if code != http.StatusOK {
		t.Fatalf("create machine: %d %s", code, body)
	}
	assertConfig(t, "create response", configOf(t, body), want)
	var m flaps.Machine
	h.mustJSON(body, &m)
	h.clk.Advance(time.Hour)
	base := "/v1/apps/demo/machines/" + m.ID

	_, body = h.do(http.MethodGet, base, nil, nil)
	assertConfig(t, "GET machine", configOf(t, body), want)

	for _, path := range []string{"/v1/apps/demo/machines", "/v1/orgs/personal/machines"} {
		_, body = h.do(http.MethodGet, path, nil, nil)
		var list []json.RawMessage
		h.mustJSON(body, &list)
		if len(list) != 1 {
			t.Fatalf("GET %s = %s, want one machine", path, body)
		}
		assertConfig(t, "GET "+path, configOf(t, list[0]), want)
	}

	// A metadata write touches only metadata.
	if code, body := h.do(http.MethodPost, base+"/metadata/owner", map[string]string{"value": "tests"}, nil); code != http.StatusNoContent {
		t.Fatalf("set metadata: %d %s", code, body)
	}
	_, body = h.do(http.MethodGet, base, nil, nil)
	withMetadata := answeredConfig(t)
	withMetadata["metadata"] = map[string]any{"owner": "tests"}
	assertConfig(t, "GET after metadata write", configOf(t, body), withMetadata)

	// An update replaces the config whole: members it leaves out are gone.
	const updatedConfig = `{"image": "registry.fly.io/demo:v2", "services": [{"internal_port": 8080, "autostop": "suspend"}]}`
	code, body = h.do(http.MethodPost, base, map[string]any{"config": json.RawMessage(updatedConfig)}, nil)
	if code != http.StatusOK {
		t.Fatalf("update machine: %d %s", code, body)
	}
	wantUpdated := decodeAny(t, []byte(updatedConfig))
	assertConfig(t, "update response", configOf(t, body), wantUpdated)
	h.clk.Advance(time.Hour)
	_, body = h.do(http.MethodGet, base, nil, nil)
	assertConfig(t, "GET after update", configOf(t, body), wantUpdated)
}
