package docker

import (
	"slices"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// startedMachine creates and boots machine id with the given restart config,
// once the watcher listens.
func startedMachine(t *testing.T, fd *fakeDaemon, b *Backend, st *store.Store, id, restart string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Contains(fd.callLog(), "GET /events") {
		if time.Now().After(deadline) {
			t.Fatal("the watcher never subscribed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	newMachine(t, st, id, `{"image": "app:1"`+restart+`}`, flaps.StateCreating)
	b.Create("demo", id)
	waitState(t, st, id, flaps.StateStarted)
}

// TestWatchSettlesExits: a container that dies on its own settles its
// machine — stopped for a clean exit, failed for an error or an OOM kill —
// with an exit event.
func TestWatchSettlesExits(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, st := openBackend(t, fd)

	for _, c := range []struct {
		id       string
		exitCode int
		oom      bool
		want     flaps.MachineState
	}{
		{"clean", 0, false, flaps.StateStopped},
		{"crash", 2, false, flaps.StateFailed},
		{"oom", 137, true, flaps.StateFailed},
	} {
		startedMachine(t, fd, b, st, c.id, "")
		fd.crash("mf-demo-"+c.id, c.exitCode, c.oom)
		m := waitState(t, st, c.id, c.want)
		if m.Events[0].Type != flaps.EventExit || m.Events[0].Status != string(c.want) {
			t.Fatalf("%s events = %+v, want exit/%s first", c.id, m.Events, c.want)
		}
	}
}

// A container Docker restarts (its restart policy applies) keeps its machine
// started, and a stop mudflaps asked for is not mistaken for an exit.
func TestWatchIgnoresRestartsAndOwnStops(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, st := openBackend(t, fd)

	startedMachine(t, fd, b, st, "resilient", `, "restart": {"policy": "on-failure", "max_retries": 5}`)
	fd.crash("mf-demo-resilient", 1, false)

	startedMachine(t, fd, b, st, "stopped", "")
	setState(t, st, "stopped", flaps.StateStopping)
	b.Stop("demo", "stopped")
	waitState(t, st, "stopped", flaps.StateStopped)

	// Let the watcher see the events, then drain the queues.
	time.Sleep(50 * time.Millisecond)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.GetMachine("demo", "resilient"); m.State != flaps.StateStarted || m.Events[0].Type == flaps.EventExit {
		t.Fatalf("restarted machine = %s %+v, want started without an exit event", m.State, m.Events)
	}
	if m, _ := st.GetMachine("demo", "stopped"); m.State != flaps.StateStopped || m.Events[0].Type != flaps.EventStop {
		t.Fatalf("stopped machine = %s %+v, want stopped by a stop event", m.State, m.Events)
	}
}
