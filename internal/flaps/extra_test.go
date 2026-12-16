package flaps

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// fullConfig is a machine config with the members mudflaps models next to many
// it does not, shaped after the Machines OpenAPI schemas.
const fullConfig = `{
  "image": "registry.fly.io/demo:v1",
  "env": {"A": "1"},
  "metadata": {"owner": "test"},
  "init": {"cmd": ["serve"], "entrypoint": ["/entry"], "tty": false, "swap_size_mb": 512},
  "files": [
    {"guest_path": "/etc/app.conf", "raw_value": "aGVsbG8=", "mode": 420},
    {"guest_path": "/etc/token", "secret_name": "TOKEN"}
  ],
  "guest": {"cpu_kind": "shared", "cpus": 1, "memory_mb": 256, "kernel_args": ["quiet"], "max_memory_mb": 512},
  "services": [{
    "protocol": "tcp",
    "internal_port": 8080,
    "autostop": "suspend",
    "autostart": true,
    "min_machines_running": 0,
    "concurrency": {"type": "requests", "soft_limit": 20, "hard_limit": 25},
    "checks": [{"type": "http", "interval": "15s", "timeout": "2s", "path": "/health"}],
    "ports": [
      {"port": 80, "handlers": ["http"], "force_https": true},
      {"port": 443, "handlers": ["tls", "http"], "tls_options": {"alpn": ["h2", "http/1.1"]}, "http_options": {"compress": true}},
      {"start_port": 9000, "end_port": 9010}
    ]
  }],
  "restart": {"policy": "on-failure", "max_retries": 3, "gpu_bid_price": 0.5},
  "mounts": [{"volume": "vol_123", "path": "/data", "add_size_percent": 10, "min_add_size_gb": 1}],
  "stop_config": {"signal": "SIGTERM", "timeout": "10s"},
  "checks": {"alive": {"type": "tcp", "port": 8080, "interval": "10s"}},
  "dns": {"skip_registration": true, "nameservers": ["1.1.1.1"]},
  "processes": [{"cmd": ["worker"], "env": {"ROLE": "worker"}}],
  "statics": [{"guest_path": "/app/public", "url_prefix": "/static"}],
  "metrics": {"port": 9091, "path": "/metrics"},
  "auto_destroy": false,
  "schedule": "daily",
  "standbys": ["148ed19d1d4986"],
  "size": "shared-cpu-1x",
  "disable_machine_autostart": false
}`

// assertJSONEqual fails unless got and want hold the same JSON value (member
// order and whitespace aside).
func assertJSONEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want is not JSON: %v\n%s", err, want)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("JSON differs\n got: %s\nwant: %s", got, want)
	}
}

func TestMachineConfigRoundTripsUnmodelledMembers(t *testing.T) {
	var c MachineConfig
	if err := json.Unmarshal([]byte(fullConfig), &c); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	// Modelled fields still decode into their Go fields…
	if c.Image != "registry.fly.io/demo:v1" || c.Guest.CPUs != 1 || c.Restart.MaxRetries != 3 ||
		c.Services[0].InternalPort != 8080 || c.Services[0].Ports[1].Handlers[0] != "tls" ||
		c.Mounts[0].Path != "/data" {
		t.Fatalf("modelled fields not decoded: %+v", c)
	}
	// …and everything else lands in Extra on the object it belongs to.
	for _, check := range []struct {
		name  string
		extra Extra
		key   string
	}{
		{"config", c.Extra, "files"},
		{"config", c.Extra, "init"},
		{"config", c.Extra, "stop_config"},
		{"guest", c.Guest.Extra, "kernel_args"},
		{"service", c.Services[0].Extra, "autostop"},
		{"service", c.Services[0].Extra, "min_machines_running"},
		{"port", c.Services[0].Ports[0].Extra, "force_https"},
		{"restart", c.Restart.Extra, "gpu_bid_price"},
		{"mount", c.Mounts[0].Extra, "add_size_percent"},
	} {
		if _, ok := check.extra[check.key]; !ok {
			t.Fatalf("%s Extra lacks %q: %v", check.name, check.key, check.extra)
		}
	}
	if _, ok := c.Extra["image"]; ok {
		t.Fatal("a modelled member was also kept in Extra")
	}

	out, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	assertJSONEqual(t, out, fullConfig)
}

// autostop is a string in the spec ("off"|"stop"|"suspend") and a boolean in
// older clients. Extra keeps the form sent; the encoding answers like real
// flaps, which still uses booleans for "off" and "stop".
func TestAutostopAnswersLikeFly(t *testing.T) {
	for _, c := range []struct{ sent, answered string }{
		{`"off"`, `false`},
		{`"stop"`, `true`},
		{`"suspend"`, `"suspend"`},
		{`true`, `true`},
		{`false`, `false`},
	} {
		in := `{"services":[{"internal_port":80,"autostop":` + c.sent + `}]}`
		var cfg MachineConfig
		if err := json.Unmarshal([]byte(in), &cfg); err != nil {
			t.Fatalf("Unmarshal(%s): %v", in, err)
		}
		if got := cfg.Services[0].Extra["autostop"]; !bytes.Equal(got, []byte(c.sent)) {
			t.Fatalf("autostop stored as %s, want %s", got, c.sent)
		}
		out, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		assertJSONEqual(t, out, `{"services":[{"internal_port":80,"autostop":`+c.answered+`}]}`)
		if got := cfg.Services[0].Extra["autostop"]; !bytes.Equal(got, []byte(c.sent)) {
			t.Fatalf("encoding changed the stored autostop to %s", got)
		}
	}
}

func TestModelledFieldsWinOverExtra(t *testing.T) {
	// encoding/json matches member names case-insensitively, so "Image" fills
	// the Image field; it must not also be echoed as an unmodelled member.
	var c MachineConfig
	if err := json.Unmarshal([]byte(`{"Image":"a"}`), &c); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	out, _ := json.Marshal(c)
	assertJSONEqual(t, out, `{"image":"a"}`)

	// A Go-set field beats a stale raw member of the same name.
	c = MachineConfig{Image: "new", Extra: Extra{"image": json.RawMessage(`"old"`), "files": json.RawMessage(`[]`)}}
	out, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	assertJSONEqual(t, out, `{"image":"new","files":[]}`)
}

// Modelled fields keep fly-go's omitempty tags, so their zero values are not
// echoed — as on real Fly, whose types carry the same tags. Unmodelled members
// keep zero values (min_machines_running: 0 above).
func TestModelledZeroValuesFollowFlyGo(t *testing.T) {
	var c MachineConfig
	if err := json.Unmarshal([]byte(`{"restart":{"policy":"no","max_retries":0}}`), &c); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	out, _ := json.Marshal(c)
	assertJSONEqual(t, out, `{"restart":{"policy":"no"}}`)
}

func TestExtraEncodingEdges(t *testing.T) {
	cases := []struct {
		name string
		in   MachineConfig
		want string
	}{
		{"empty", MachineConfig{}, `{}`},
		{"only extra", MachineConfig{Extra: Extra{"stop_config": json.RawMessage(`{"signal":"SIGINT"}`)}}, `{"stop_config":{"signal":"SIGINT"}}`},
		{"nil raw is null", MachineConfig{Image: "x", Extra: Extra{"schedule": nil}}, `{"image":"x","schedule":null}`},
	}
	for _, c := range cases {
		out, err := json.Marshal(c.in)
		if err != nil {
			t.Fatalf("%s: Marshal: %v", c.name, err)
		}
		assertJSONEqual(t, out, c.want)
	}

	if _, err := json.Marshal(MachineConfig{Extra: Extra{"files": json.RawMessage(`{`)}}); err == nil {
		t.Fatal("Marshal accepted an invalid raw member")
	}

	var req CreateMachineRequest
	if err := json.Unmarshal([]byte(`{"config":null}`), &req); err != nil || req.Config != nil {
		t.Fatalf("null config = %+v, %v; want nil config", req.Config, err)
	}
	for _, bad := range []string{`{"image":5}`, `{"services":[{"internal_port":"x"}]}`} {
		var c MachineConfig
		if err := json.Unmarshal([]byte(bad), &c); err == nil {
			t.Fatalf("Unmarshal(%s) accepted a mistyped modelled field", bad)
		}
	}
}

func TestExtraCloneIsDeep(t *testing.T) {
	if Extra(nil).Clone() != nil {
		t.Fatal("nil Extra cloned to non-nil")
	}
	orig := Extra{"a": json.RawMessage(`[1]`)}
	c := orig.Clone()
	c["a"][1] = '2'
	c["b"] = json.RawMessage(`true`)
	if string(orig["a"]) != `[1]` || len(orig) != 1 {
		t.Fatalf("Clone aliased the original: %v", orig)
	}
}
