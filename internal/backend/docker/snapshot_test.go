package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// openSnapshotting opens a backend on the fake with a fake clock and app
// "demo", whose volume vol_1 holds two files.
func openSnapshotting(t *testing.T, fd *fakeDaemon, mutate func(*Config)) (*Backend, *store.Store, *clock.Fake, flaps.Volume) {
	t.Helper()
	fd.images["app:1"] = true
	st := store.New()
	if _, err := st.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := testConfig(fd)
	if mutate != nil {
		mutate(&cfg)
	}
	b, err := Open(t.Context(), cfg, st, clk, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	vol := createVolume(t, b, st, "vol_1")
	fd.mu.Lock()
	fd.volumes["mf-demo-vol_1"].Files = map[string]fakeFile{
		"hello.txt": {Mode: 0o644, Data: []byte("hello")},
		"sub/n":     {Mode: 0o600, Data: []byte("12")},
	}
	fd.mu.Unlock()
	return b, st, clk, vol
}

func createVolume(t *testing.T, b *Backend, st *store.Store, id string) flaps.Volume {
	t.Helper()
	v, err := st.CreateVolume("demo", flaps.Volume{ID: id, Name: id})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.CreateVolume(t.Context(), "demo", v); err != nil {
		t.Fatal(err)
	}
	return v
}

// bootOn boots machine id with vol_1 mounted, so the backend knows an image
// that has run on the volume.
func bootOn(t *testing.T, b *Backend, st *store.Store, id string) {
	t.Helper()
	newMachine(t, st, id, `{"image": "app:1", "mounts": [{"volume": "vol_1", "path": "/data"}]}`, flaps.StateCreating)
	b.Create("demo", id)
	waitState(t, st, id, flaps.StateStarted)
}

// TestSnapshotRoundTrip: a snapshot copies the volume's files through a
// read-only helper running the last machine's image; its size is the files'
// and its digest the stored archive's; restoring it into a new volume gives
// the same files; it is gone once it expires.
func TestSnapshotRoundTrip(t *testing.T) {
	fd := newFakeDaemon(t)
	b, st, clk, vol := openSnapshotting(t, fd, nil)
	bootOn(t, b, st, "m1")

	size, digest, err := b.SnapshotVolume(t.Context(), "demo", vol, "vs_1", clk.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("SnapshotVolume: %v", err)
	}
	if size != int64(len("hello")+len("12")) {
		t.Fatalf("size = %d, want 7", size)
	}
	path := filepath.Join(b.cfg.DataDir, "test", "snapshots", "demo", "vs_1.tar")
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(stored); digest != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("digest = %s, want the archive's sha256", digest)
	}
	fd.mu.Lock()
	helper := fd.helpers[0]
	fd.mu.Unlock()
	m := helper.HostConfig.Mounts
	if helper.Image != "app:1" || len(m) != 1 || m[0].Source != "mf-demo-vol_1" || !m[0].ReadOnly ||
		m[0].VolumeOptions == nil || !m[0].VolumeOptions.NoCopy || helper.HostConfig.NetworkMode != "none" {
		t.Fatalf("snapshot helper = %+v, want app:1 mounting the volume read-only, no copy, no network", helper)
	}

	vol2 := createVolume(t, b, st, "vol_2")
	if err := b.RestoreVolume(t.Context(), "demo", vol2, "vs_1"); err != nil {
		t.Fatalf("RestoreVolume: %v", err)
	}
	if got, want := fd.volumeFiles("mf-demo-vol_2"), fd.volumeFiles("mf-demo-vol_1"); !maps.Equal(got, want) {
		t.Fatalf("restored files = %v, want %v", got, want)
	}
	for _, c := range fd.callLog() {
		if c == "POST /images/create" {
			t.Fatal("a snapshot pulled an image")
		}
	}
	fd.mu.Lock()
	for _, c := range fd.containers {
		if c.Spec.Labels[LabelHelper] != "" {
			t.Errorf("helper container %s left behind", c.Name)
		}
	}
	fd.mu.Unlock()

	clk.Advance(time.Hour)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired snapshot's archive: %v, want it gone", err)
	}
	if err := b.RestoreVolume(t.Context(), "demo", vol2, "vs_1"); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("restore of an expired snapshot = %v, want its data gone", err)
	}
}

// TestSnapshotHelperImage: with no machine ever on the volume, the helper
// runs HelperImage — when it is on the daemon; nothing is pulled.
func TestSnapshotHelperImage(t *testing.T) {
	fd := newFakeDaemon(t)
	b, _, clk, vol := openSnapshotting(t, fd, nil)
	_, _, err := b.SnapshotVolume(t.Context(), "demo", vol, "vs_1", clk.Now().Add(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "MUDFLAPS_DOCKER_HELPER_IMAGE is not set") {
		t.Fatalf("snapshot without any image = %v, want a hint at MUDFLAPS_DOCKER_HELPER_IMAGE", err)
	}

	fd = newFakeDaemon(t)
	b, _, clk, vol = openSnapshotting(t, fd, func(c *Config) { c.HelperImage = "helper:1" })
	fd.pullable["helper:1"] = true // pullable, but must not be pulled
	_, _, err = b.SnapshotVolume(t.Context(), "demo", vol, "vs_1", clk.Now().Add(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "(helper:1) is not on the daemon") {
		t.Fatalf("snapshot with a missing helper image = %v", err)
	}
	if slices.Contains(fd.callLog(), "POST /images/create") {
		t.Fatal("the helper image was pulled")
	}
	fd.mu.Lock()
	fd.images["helper:1"] = true
	fd.mu.Unlock()
	if _, _, err := b.SnapshotVolume(t.Context(), "demo", vol, "vs_1", clk.Now().Add(time.Hour)); err != nil {
		t.Fatalf("snapshot with the helper image: %v", err)
	}
	fd.mu.Lock()
	image := fd.helpers[len(fd.helpers)-1].Image
	fd.mu.Unlock()
	if image != "helper:1" {
		t.Fatalf("helper image = %s, want helper:1", image)
	}
}

// TestSnapshotsGoWithTheApp: destroying the app drops its snapshots' data.
func TestSnapshotsGoWithTheApp(t *testing.T) {
	fd := newFakeDaemon(t)
	b, st, clk, vol := openSnapshotting(t, fd, nil)
	bootOn(t, b, st, "m1")
	if _, _, err := b.SnapshotVolume(t.Context(), "demo", vol, "vs_1", clk.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.cfg.DataDir, "test", "snapshots", "demo")
	if _, err := os.Stat(filepath.Join(dir, "vs_1.tar")); err != nil {
		t.Fatal(err)
	}
	if err := b.DestroyApp(t.Context(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the app's snapshots after DestroyApp: %v, want them gone", err)
	}
	if err := b.RestoreVolume(t.Context(), "demo", vol, "vs_1"); err == nil {
		t.Fatal("restore after DestroyApp succeeded")
	}
}
