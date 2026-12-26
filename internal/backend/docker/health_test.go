package docker

import (
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// openPinging opens a backend on the fake that pings every 10ms and gives up
// on the daemon after two failures, with app "demo" holding a started
// machine "m1" and a volume "vol_1".
func openPinging(t *testing.T, fd *fakeDaemon) (*Backend, *store.Store) {
	t.Helper()
	fd.images["app:1"] = true
	st := store.New()
	if _, err := st.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(fd)
	cfg.PingInterval, cfg.PingFailures = 10*time.Millisecond, 2
	b, err := Open(t.Context(), cfg, st, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	vol, err := st.CreateVolume("demo", flaps.Volume{ID: "vol_1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.CreateVolume(t.Context(), "demo", vol); err != nil {
		t.Fatal(err)
	}
	newMachine(t, st, "m1", `{"image": "app:1"}`, flaps.StateCreating)
	b.Create("demo", "m1")
	waitState(t, st, "m1", flaps.StateStarted)
	return b, st
}

// waitHosts waits until machine m1 and volume vol_1 report the given host
// statuses.
func waitHosts(t *testing.T, st *store.Store, machine, volume flaps.HostStatus) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m, _ := st.GetMachine("demo", "m1")
		v, _ := st.GetVolume("demo", "vol_1")
		if m.HostStatus == machine && v.HostStatus == volume {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("host status: machine %q, volume %q; want %q, %q", m.HostStatus, v.HostStatus, machine, volume)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestPingReportsHosts: once pings fail PingFailures times in a row every
// host is unreachable — machines and volumes, existing or new — and ok again
// when the daemon answers; an injected status wins throughout.
func TestPingReportsHosts(t *testing.T) {
	fd := newFakeDaemon(t)
	_, st := openPinging(t, fd)
	waitHosts(t, st, flaps.HostStatusOK, flaps.HostStatusOK)

	fd.failPing(500)
	waitHosts(t, st, flaps.HostStatusUnreachable, flaps.HostStatusUnreachable)
	if m, err := st.CreateMachine("demo", flaps.Machine{ID: "m2"}); err != nil || m.HostStatus != flaps.HostStatusUnreachable {
		t.Fatalf("machine created while the daemon is down: %q, %v; want unreachable", m.HostStatus, err)
	}
	if _, err := st.SetVolumeHostStatus("demo", "vol_1", store.Injected, flaps.HostStatusOK); err != nil {
		t.Fatal(err)
	}
	waitHosts(t, st, flaps.HostStatusUnreachable, flaps.HostStatusOK)

	// m1's container exits while the daemon "is down", with no event.
	fd.mu.Lock()
	c := fd.find("mf-demo-m1")
	c.State.Running, c.State.Status = false, "exited"
	fd.mu.Unlock()

	fd.failPing(0)
	if _, err := st.SetVolumeHostStatus("demo", "vol_1", store.Injected, flaps.HostStatusUnknown); err != nil {
		t.Fatal(err)
	}
	waitHosts(t, st, flaps.HostStatusOK, flaps.HostStatusUnknown)
	if m, _ := st.GetMachine("demo", "m2"); m.HostStatus != flaps.HostStatusOK {
		t.Fatalf("m2 once the daemon answers: %q, want ok", m.HostStatus)
	}
	// Back, the backend checks the started machines again.
	if m := waitState(t, st, "m1", flaps.StateStopped); m.Events[0].Type != flaps.EventExit {
		t.Fatalf("m1 events = %+v, want an exit first", m.Events)
	}
}

// TestInspectReportsHost: an inspect that fails with anything but a 404 makes
// that machine's or volume's host unknown, until the ping loop inspects it
// again successfully; a 404 says nothing about the host.
func TestInspectReportsHost(t *testing.T) {
	fd := newFakeDaemon(t)
	b, st := openPinging(t, fd)

	fd.failInspect("mf-demo-m1", 500)
	fd.failInspect("mf-demo-vol_1", 500)
	if _, err := b.MachineAddr(t.Context(), "demo", "m1"); err == nil {
		t.Fatal("MachineAddr succeeded with a failing inspect")
	}
	if _, err := b.inspectVolume(t.Context(), "demo", "vol_1"); err == nil {
		t.Fatal("inspectVolume succeeded with a failing inspect")
	}
	waitHosts(t, st, flaps.HostStatusUnknown, flaps.HostStatusUnknown)

	// Injected wins over observed; withdrawn, the observation shows again.
	if _, err := st.SetMachineHostStatus("demo", "m1", store.Injected, flaps.HostStatusOK); err != nil {
		t.Fatal(err)
	}
	waitHosts(t, st, flaps.HostStatusOK, flaps.HostStatusUnknown)
	if _, err := st.SetMachineHostStatus("demo", "m1", store.Injected, ""); err != nil {
		t.Fatal(err)
	}
	waitHosts(t, st, flaps.HostStatusUnknown, flaps.HostStatusUnknown)

	fd.failInspect("mf-demo-m1", 0)
	fd.failInspect("mf-demo-vol_1", 0)
	waitHosts(t, st, flaps.HostStatusOK, flaps.HostStatusOK)

	fd.failInspect("mf-demo-m1", 404)
	if _, err := b.MachineAddr(t.Context(), "demo", "m1"); !IsNotFound(err) {
		t.Fatalf("MachineAddr = %v, want a 404", err)
	}
	if m, _ := st.GetMachine("demo", "m1"); m.HostStatus != flaps.HostStatusOK {
		t.Fatalf("host after a 404: %q, want ok", m.HostStatus)
	}
}
