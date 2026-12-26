package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/machine"
	"github.com/intentius/mudflaps/internal/store"
)

// snapshottingBackend is a recordingBackend whose volumes hold data: it also
// implements backend.Snapshotter, keeping each snapshot's expiry.
type snapshottingBackend struct {
	*recordingBackend

	mu      sync.Mutex
	expires map[string]time.Time
	failSet error
}

func (b *snapshottingBackend) SnapshotVolume(_ context.Context, app string, v flaps.Volume, snapshotID string, expiresAt time.Time) (int64, string, error) {
	if err := b.record("SnapshotVolume %s/%s %s", app, v.Name, snapshotID); err != nil {
		return 0, "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failSet != nil {
		return 0, "", b.failSet
	}
	b.expires[snapshotID] = expiresAt
	return 1234, "digest-of-" + snapshotID, nil
}

func (b *snapshottingBackend) RestoreVolume(_ context.Context, app string, v flaps.Volume, snapshotID string) error {
	if err := b.record("RestoreVolume %s/%s %s", app, v.Name, snapshotID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.expires[snapshotID]; !ok {
		return errors.New("no such snapshot: " + snapshotID)
	}
	return b.failSet
}

func newSnapshottingHarness(t *testing.T) (*harness, *snapshottingBackend) {
	t.Helper()
	clk := clock.NewFake(time.Time{})
	opts := withDefaults(Options{Version: "test", Clock: clk})
	st := store.New()
	b := &snapshottingBackend{
		recordingBackend: &recordingBackend{Backend: machine.NewAdvancer(st, clk, opts.Delays, nil)},
		expires:          map[string]time.Time{},
	}
	ts := httptest.NewServer(newServer(opts, st, b).Handler())
	t.Cleanup(ts.Close)
	h := &harness{t: t, ts: ts, clk: clk}
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "demo", OrgSlug: "personal"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	return h, b
}

// TestSnapshotterBackend: with a backend.Snapshotter, a snapshot carries the
// size and digest the backend reports and expires when it is told to, and a
// volume created from it is restored after being provisioned; a backend
// failure answers 500 and leaves no record behind.
func TestSnapshotterBackend(t *testing.T) {
	h, b := newSnapshottingHarness(t)
	vol := h.createVolume("demo", flaps.CreateVolumeRequest{Name: "data", SnapshotRetention: intPtr(2)})
	h.snapshot("demo", vol.ID)
	snaps := h.snapshots("demo", vol.ID)
	if len(snaps) != 1 || snaps[0].Size != 1234 || snaps[0].Digest != "digest-of-"+snaps[0].ID {
		t.Fatalf("snapshots = %+v, want the backend's size and digest", snaps)
	}
	if got, want := b.expires[snaps[0].ID], h.clk.Now().Add(48*time.Hour); !got.Equal(want) {
		t.Fatalf("expiry handed to the backend = %v, want %v", got, want)
	}

	restored := h.createVolume("demo", map[string]any{"name": "restored", "snapshot_id": snaps[0].ID})
	log := b.log()
	created := slices.Index(log, "CreateVolume demo/"+restored.Name)
	filled := slices.Index(log, "RestoreVolume demo/"+restored.Name+" "+snaps[0].ID)
	if created < 0 || filled < created {
		t.Fatalf("backend calls = %v, want CreateVolume then RestoreVolume of %s", log, restored.Name)
	}
	if code, _ := h.do(http.MethodPost, "/v1/apps/demo/volumes", map[string]any{"name": "fresh"}, nil); code != http.StatusOK {
		t.Fatalf("create a plain volume = %d", code)
	}
	if n := len(slices.DeleteFunc(b.log(), func(c string) bool { return !strings.HasPrefix(c, "RestoreVolume") })); n != 1 {
		t.Fatalf("a volume without snapshot_id was restored: %v", b.log())
	}

	// Failures.
	b.mu.Lock()
	b.failSet = errors.New("disk on fire")
	b.mu.Unlock()
	code, body := h.do(http.MethodPost, "/v1/apps/demo/volumes/"+vol.ID+"/snapshots", nil, nil)
	if code != http.StatusInternalServerError || !strings.Contains(string(body), "disk on fire") {
		t.Fatalf("snapshot with a failing backend = %d %s, want 500", code, body)
	}
	if got := h.snapshots("demo", vol.ID); len(got) != 1 {
		t.Fatalf("a failed snapshot was recorded: %+v", got)
	}
	before := len(h.volumes("demo"))
	code, body = h.do(http.MethodPost, "/v1/apps/demo/volumes", map[string]any{"name": "bad", "snapshot_id": snaps[0].ID}, nil)
	if code != http.StatusInternalServerError {
		t.Fatalf("restore with a failing backend = %d %s, want 500", code, body)
	}
	if after := len(h.volumes("demo")); after != before {
		t.Fatalf("a failed restore left a volume: %d volumes, want %d", after, before)
	}
	if last := b.log()[len(b.log())-1]; last != "DestroyVolume demo/bad" {
		t.Fatalf("a failed restore did not release the volume: last call %q", last)
	}
}

func (h *harness) volumes(app string) []flaps.Volume {
	h.t.Helper()
	code, body := h.do(http.MethodGet, "/v1/apps/"+app+"/volumes", nil, nil)
	if code != http.StatusOK {
		h.t.Fatalf("list volumes = %d %s", code, body)
	}
	var out []flaps.Volume
	h.mustJSON(body, &out)
	return out
}
