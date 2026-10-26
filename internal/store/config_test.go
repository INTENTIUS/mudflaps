package store

import (
	"encoding/json"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// configWithExtra builds a config carrying unmodelled members at every level
// that keeps them.
func configWithExtra() *flaps.MachineConfig {
	raw := func(v string) json.RawMessage { return json.RawMessage(v) }
	return &flaps.MachineConfig{
		Image:   "nginx",
		Extra:   flaps.Extra{"stop_config": raw(`{"signal":"SIGTERM"}`)},
		Guest:   &flaps.MachineGuest{CPUs: 1, Extra: flaps.Extra{"kernel_args": raw(`["quiet"]`)}},
		Restart: &flaps.Restart{Policy: "always", Extra: flaps.Extra{"gpu_bid_price": raw(`1`)}},
		Services: []flaps.Service{{
			InternalPort: 80,
			Extra:        flaps.Extra{"autostop": raw(`"off"`)},
			Ports:        []flaps.Port{{Port: 443, Extra: flaps.Extra{"force_https": raw(`true`)}}},
		}},
		Mounts: []flaps.MachineMount{{Volume: "vol_1", Path: "/data", Extra: flaps.Extra{"add_size_percent": raw(`10`)}}},
	}
}

// scribble mutates every Extra of a config in place: raw bytes and map entries.
func scribble(c *flaps.MachineConfig) {
	extras := []flaps.Extra{c.Extra, c.Guest.Extra, c.Restart.Extra, c.Services[0].Extra, c.Services[0].Ports[0].Extra, c.Mounts[0].Extra}
	for _, e := range extras {
		for k := range e {
			e[k][0] = 'X'
		}
		e["scribbled"] = json.RawMessage(`1`)
	}
}

// TestMachineConfigExtraIsNotAliased extends the copy-on-read guarantee to the
// unmodelled config members: neither the caller's input nor a returned copy
// shares an Extra map or its raw bytes with the stored machine.
func TestMachineConfigExtraIsNotAliased(t *testing.T) {
	s := New()
	if _, err := s.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatalf("CreateApp: %v", err)
	}
	in := flaps.Machine{ID: "m1", State: flaps.StateCreating, Config: configWithExtra()}
	created, err := s.CreateMachine("demo", in)
	if err != nil {
		t.Fatalf("CreateMachine: %v", err)
	}
	scribble(in.Config)
	scribble(created.Config)

	got, err := s.GetMachine("demo", "m1")
	if err != nil {
		t.Fatalf("GetMachine: %v", err)
	}
	gotJSON, err := json.Marshal(got.Config)
	if err != nil {
		t.Fatalf("Marshal stored config: %v", err)
	}
	wantJSON, _ := json.Marshal(configWithExtra())
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("stored config was mutated through a copy\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}
