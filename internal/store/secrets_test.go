package store

import (
	"errors"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestSecretValuesStayInMemory: the values reach SecretValues (a copy) and
// follow sets, bulk updates and deletes, while the metadata never carries
// them.
func TestSecretValuesStayInMemory(t *testing.T) {
	s := New()
	if _, err := s.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	sec, _, err := s.SetSecret("demo", "A", "alpha", "t1")
	if err != nil || sec.Value != nil || sec.Digest == "" {
		t.Fatalf("SetSecret = %+v, %v; want a digest and no value", sec, err)
	}
	b := "beta"
	if _, _, err := s.UpdateSecrets("demo", map[string]*string{"B": &b, "A": nil}, "t2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetSecret("demo", "C", "gamma", "t3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteSecret("demo", "C"); err != nil {
		t.Fatal(err)
	}
	values, version, err := s.SecretValues("demo")
	if err != nil || version != 4 || len(values) != 1 || values["B"] != "beta" {
		t.Fatalf("SecretValues = %v, %d, %v; want {B: beta} at version 4", values, version, err)
	}
	values["B"] = "mutated"
	if again, _, _ := s.SecretValues("demo"); again["B"] != "beta" {
		t.Fatal("SecretValues returned the stored map, not a copy")
	}
	if v, err := s.SecretsVersion("demo"); v != 4 || err != nil {
		t.Fatalf("SecretsVersion = %d, %v", v, err)
	}
	if _, _, err := s.SecretValues("nope"); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("SecretValues of a missing app = %v", err)
	}
}

// TestSetMachineState: the backend helper moves the state, keeps the version
// entry in step and records the event with the new status.
func TestSetMachineState(t *testing.T) {
	s := New()
	if _, err := s.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	m := flaps.Machine{ID: "m1", State: flaps.StateStarting, InstanceID: "I1",
		Versions: []flaps.MachineVersion{{InstanceID: "I1", State: flaps.StateStarting}}}
	if _, err := s.CreateMachine("demo", m); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMachineState("demo", "m1", flaps.StateStarted, flaps.MachineEvent{Type: flaps.EventStart}); err != nil {
		t.Fatalf("SetMachineState: %v", err)
	}
	got, _ := s.GetMachine("demo", "m1")
	if got.State != flaps.StateStarted || got.Versions[0].State != flaps.StateStarted ||
		len(got.Events) != 1 || got.Events[0].Status != "started" || got.Events[0].Type != flaps.EventStart {
		t.Fatalf("machine = %+v", got)
	}
	got.Events[0].Type = "mutated"
	if again, _ := s.GetMachine("demo", "m1"); again.Events[0].Type != flaps.EventStart {
		t.Fatal("events aliased between copies")
	}
	if err := s.SetMachineState("demo", "gone", flaps.StateStarted, flaps.MachineEvent{}); !errors.Is(err, ErrMachineNotFound) {
		t.Fatalf("SetMachineState on a missing machine = %v", err)
	}
}
