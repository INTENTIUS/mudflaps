package store

import (
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestHostStatusSources: the store keeps what the backend observes and what a
// client injects apart, and reports the injected status first, then the
// backend's view of every host when it is not ok, then its view of the host.
func TestHostStatusSources(t *testing.T) {
	s := New()
	if _, err := s.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateMachine("demo", flaps.Machine{ID: "m1", HostStatus: flaps.HostStatusUnknown}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateVolume("demo", flaps.Volume{ID: "vol_1"}); err != nil {
		t.Fatal(err)
	}
	check := func(step string, machine, volume flaps.HostStatus) {
		t.Helper()
		m, _ := s.GetMachine("demo", "m1")
		v, _ := s.GetVolume("demo", "vol_1")
		if m.HostStatus != machine || v.HostStatus != volume {
			t.Fatalf("%s: machine %q, volume %q; want %q, %q", step, m.HostStatus, v.HostStatus, machine, volume)
		}
	}
	setM := func(src HostSource, status flaps.HostStatus) {
		t.Helper()
		if _, err := s.SetMachineHostStatus("demo", "m1", src, status); err != nil {
			t.Fatal(err)
		}
	}
	setV := func(src HostSource, status flaps.HostStatus) {
		t.Helper()
		if _, err := s.SetVolumeHostStatus("demo", "vol_1", src, status); err != nil {
			t.Fatal(err)
		}
	}
	ok, unknown, unreachable := flaps.HostStatusOK, flaps.HostStatusUnknown, flaps.HostStatusUnreachable

	check("created", ok, ok) // the store decides, not the caller
	setM(Observed, unknown)
	check("observed", unknown, ok)
	setM(Injected, ok)
	check("injected over observed", ok, ok)
	setM(Observed, unreachable)
	check("observed under an injection", ok, ok)
	setM(Injected, "")
	check("injection withdrawn", unreachable, ok)

	s.SetAllHostsStatus(unreachable)
	check("every host down", unreachable, unreachable)
	setM(Observed, ok)
	setV(Injected, unknown)
	check("injected over every host down", unreachable, unknown)
	if _, err := s.CreateMachine("demo", flaps.Machine{ID: "m2"}); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.GetMachine("demo", "m2"); m.HostStatus != unreachable {
		t.Fatalf("machine created while every host is down: %q, want unreachable", m.HostStatus)
	}
	s.SetAllHostsStatus(ok)
	check("every host back", ok, unknown)
	setV(Injected, "")
	check("volume injection withdrawn", ok, ok)

	// Nobody else writes host_status.
	if _, err := s.UpdateMachine("demo", "m1", func(m *flaps.Machine) error { m.HostStatus = unreachable; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateVolume("demo", "vol_1", func(v *flaps.Volume) error { v.HostStatus = unreachable; return nil }); err != nil {
		t.Fatal(err)
	}
	check("UpdateMachine/UpdateVolume", ok, ok)

	// A deleted machine's statuses go with it.
	setM(Injected, unknown)
	if err := s.DeleteMachine("demo", "m1"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.CreateMachine("demo", flaps.Machine{ID: "m1"}); m.HostStatus != ok {
		t.Fatalf("recreated machine: %q, want ok", m.HostStatus)
	}
	if _, err := s.SetMachineHostStatus("demo", "nope", Observed, ok); err != ErrMachineNotFound {
		t.Fatalf("missing machine = %v", err)
	}
	if _, err := s.SetVolumeHostStatus("demo", "nope", Observed, ok); err != ErrVolumeNotFound {
		t.Fatalf("missing volume = %v", err)
	}
}
