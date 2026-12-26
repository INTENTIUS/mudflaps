package docker

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// testConfig is the configuration the backend tests open the fake with.
func testConfig(fd *fakeDaemon) Config {
	cfg := DefaultConfig()
	cfg.Host = fd.host()
	cfg.Prefix = "mf-"
	cfg.Namespace = "test"
	cfg.DataDir = fd.t.TempDir()
	return cfg
}

// openBackend opens a backend on the fake with a fresh store holding app
// "demo" (org personal).
func openBackend(t *testing.T, fd *fakeDaemon) (*Backend, *store.Store) {
	t.Helper()
	st := store.New()
	if _, err := st.CreateApp(flaps.App{Name: "demo", Organization: flaps.AppOrganizationInfo{Slug: "personal"}}); err != nil {
		t.Fatal(err)
	}
	b, err := Open(t.Context(), testConfig(fd), st, nil, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, st
}

func TestOpenValidatesAndConnects(t *testing.T) {
	fd := newFakeDaemon(t)
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Prefix = "-bad" },
		func(c *Config) { c.Namespace = "has space" },
		func(c *Config) { c.Platform = "amd64" },
		func(c *Config) { c.Host = "ftp://nope" },
		func(c *Config) { c.Host = "tcp://127.0.0.1:1" }, // nobody listens
		func(c *Config) { c.Labels = map[string]string{LabelNamespace: "other"} },
		func(c *Config) { c.Labels = map[string]string{"": "x"} },
	} {
		cfg := testConfig(fd)
		mutate(&cfg)
		if _, err := Open(t.Context(), cfg, store.New(), nil, nil); err == nil {
			t.Fatalf("Open(%+v) succeeded", cfg)
		}
	}
	b, err := Open(t.Context(), testConfig(fd), store.New(), nil, nil)
	if err != nil {
		t.Fatalf("Open with a good config: %v", err)
	}
	_ = b.Close()
}

// TestOpenRefusesLeftovers: resources of the namespace from an earlier run
// stop Open, which names them; Clean removes them — and only them.
func TestOpenRefusesLeftovers(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	cl := fd.client()
	ctx := t.Context()
	ours := map[string]string{LabelNamespace: "test"}
	theirs := map[string]string{LabelNamespace: "other"}
	_, _ = cl.CreateNetwork(ctx, "mf-old", ours)
	_ = cl.CreateVolume(ctx, "mf-old-vol_1", ours)
	id, _ := cl.CreateContainer(ctx, "mf-old-m1", "", ContainerSpec{Image: "app:1", Labels: ours})
	_ = cl.StartContainer(ctx, id)
	_, _ = cl.CreateNetwork(ctx, "other-net", theirs)
	_ = cl.CreateVolume(ctx, "unlabeled", nil)
	_, _ = cl.CreateContainer(ctx, "someone-else", "", ContainerSpec{Image: "app:1"})

	_, err := Open(ctx, testConfig(fd), store.New(), nil, nil)
	if err == nil {
		t.Fatal("Open succeeded with leftovers in its namespace")
	}
	for _, name := range []string{"container mf-old-m1", "network mf-old", "volume mf-old-vol_1", "-docker-clean"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("Open error %q does not mention %q", err, name)
		}
	}
	if strings.Contains(err.Error(), "other-net") || strings.Contains(err.Error(), "someone-else") {
		t.Fatalf("Open error %q lists resources outside its namespace", err)
	}
	if fd.container("mf-old-m1") == nil {
		t.Fatal("a refused Open removed something")
	}

	cfg := testConfig(fd)
	cfg.Clean = true
	b, err := Open(ctx, cfg, store.New(), nil, nil)
	if err != nil {
		t.Fatalf("Open with Clean: %v", err)
	}
	_ = b.Close()
	if fd.container("mf-old-m1") != nil {
		t.Fatal("Clean left the container")
	}
	if nets, _ := cl.ListNetworks(ctx, []string{LabelNamespace + "=test"}); len(nets) != 0 {
		t.Fatalf("Clean left networks: %+v", nets)
	}
	if vols, _ := cl.ListVolumes(ctx, []string{LabelNamespace + "=test"}); len(vols) != 0 {
		t.Fatalf("Clean left volumes: %+v", vols)
	}
	if fd.container("someone-else") == nil {
		t.Fatal("Clean removed a container outside its namespace")
	}
	if nets, _ := cl.ListNetworks(ctx, []string{LabelNamespace + "=other"}); len(nets) != 1 {
		t.Fatal("Clean removed another namespace's network")
	}
	if vols, _ := cl.ListVolumes(ctx, nil); len(vols) != 1 || vols[0].Name != "unlabeled" {
		t.Fatalf("volumes after Clean = %+v, want only the unlabeled one", vols)
	}
}

func TestAppNetworks(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, _ := openBackend(t, fd)
	cl := fd.client()
	ctx := t.Context()

	if err := b.CreateApp(ctx, flaps.App{Name: "demo"}); err != nil {
		t.Fatalf("CreateApp: %v", err)
	}
	if err := b.CreateApp(ctx, flaps.App{Name: "keep"}); err != nil {
		t.Fatal(err)
	}
	nets, _ := cl.ListNetworks(ctx, []string{LabelNamespace + "=test", LabelApp + "=demo"})
	if len(nets) != 1 || nets[0].Name != "mf-demo" {
		t.Fatalf("app network = %+v, want mf-demo with the namespace and app labels", nets)
	}

	// DestroyApp removes the app's containers, volumes and network, and only
	// those.
	appLabels := b.labels(LabelApp, "demo")
	cid, _ := cl.CreateContainer(ctx, "mf-demo-m1", "", ContainerSpec{Image: "app:1", Labels: appLabels})
	_ = cl.StartContainer(ctx, cid)
	if err := b.CreateVolume(ctx, "demo", flaps.Volume{ID: "vol_1"}); err != nil {
		t.Fatal(err)
	}
	if err := b.CreateVolume(ctx, "keep", flaps.Volume{ID: "vol_2"}); err != nil {
		t.Fatal(err)
	}
	if err := b.DestroyApp(ctx, "demo"); err != nil {
		t.Fatalf("DestroyApp: %v", err)
	}
	if fd.container(cid) != nil {
		t.Fatal("DestroyApp left the app's container")
	}
	if left, _ := cl.ListNetworks(ctx, []string{LabelApp + "=demo"}); len(left) != 0 {
		t.Fatalf("DestroyApp left networks: %+v", left)
	}
	if left, _ := cl.ListVolumes(ctx, []string{LabelApp + "=demo"}); len(left) != 0 {
		t.Fatalf("DestroyApp left volumes: %+v", left)
	}
	if kept, _ := cl.ListVolumes(ctx, []string{LabelApp + "=keep"}); len(kept) != 1 {
		t.Fatal("DestroyApp removed another app's volume")
	}
	if kept, _ := cl.ListNetworks(ctx, []string{LabelApp + "=keep"}); len(kept) != 1 {
		t.Fatal("DestroyApp removed another app's network")
	}
}

// DestroyApp, and a machine's destroy, wait for a removal of a container the
// daemon is already doing (it answers 409) instead of failing, and remove the
// app's volumes and network only once the container is gone.
func TestRemovalInProgressIsWaitedFor(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, st := openBackend(t, fd)
	ctx := t.Context()
	if err := b.CreateApp(ctx, flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := b.CreateVolume(ctx, "demo", flaps.Volume{ID: "vol_1"}); err != nil {
		t.Fatal(err)
	}
	newMachine(t, st, "m1", `{"image": "app:1", "mounts": [{"volume": "vol_1", "path": "/data"}]}`, flaps.StateCreating)
	newMachine(t, st, "m2", `{"image": "app:1"}`, flaps.StateCreating)
	b.Create("demo", "m1")
	b.Create("demo", "m2")
	waitState(t, st, "m1", flaps.StateStarted)
	waitState(t, st, "m2", flaps.StateStarted)

	// A machine's destroy waits for the removal and then reaps the machine.
	fd.startRemoval("mf-demo-m2")
	setState(t, st, "m2", flaps.StateDestroying)
	b.Destroy("demo", "m2")
	time.Sleep(30 * time.Millisecond)
	if _, err := st.GetMachine("demo", "m2"); err != nil {
		t.Fatal("the machine was reaped while its container was still being removed")
	}
	fd.finishRemoval("mf-demo-m2")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := st.GetMachine("demo", "m2"); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("destroy did not reap the machine once its container was gone")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// DestroyApp waits too, and keeps the volume and the network meanwhile.
	fd.startRemoval("mf-demo-m1")
	done := make(chan error, 1)
	go func() { done <- b.DestroyApp(ctx, "demo") }()
	select {
	case err := <-done:
		t.Fatalf("DestroyApp returned (%v) while the container was still being removed", err)
	case <-time.After(30 * time.Millisecond):
	}
	if fd.volumeFiles("mf-demo-vol_1") == nil {
		t.Fatal("DestroyApp removed the volume before the container was gone")
	}
	fd.finishRemoval("mf-demo-m1")
	if err := <-done; err != nil {
		t.Fatalf("DestroyApp = %v, want nil", err)
	}
	cl := fd.client()
	if left, _ := cl.ListVolumes(ctx, []string{LabelApp + "=demo"}); len(left) != 0 {
		t.Fatalf("DestroyApp left volumes: %+v", left)
	}
	if left, _ := cl.ListNetworks(ctx, []string{LabelApp + "=demo"}); len(left) != 0 {
		t.Fatalf("DestroyApp left networks: %+v", left)
	}
}

// TestExtraLabels: the configured labels go on every resource mudflaps
// creates — networks, volumes, machines' containers and helpers — next to its
// own.
func TestExtraLabels(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	cfg := testConfig(fd)
	cfg.Labels = map[string]string{"example.env": "s", "team": ""}
	st := store.New()
	if _, err := st.CreateApp(flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	b, err := Open(t.Context(), cfg, st, nil, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = b.Close() }()
	ctx := t.Context()
	if err := b.CreateApp(ctx, flaps.App{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := b.CreateVolume(ctx, "demo", flaps.Volume{ID: "vol_1"}); err != nil {
		t.Fatal(err)
	}
	newMachine(t, st, "m1", `{"image": "app:1", "mounts": [{"volume": "vol_1", "path": "/data"}]}`, flaps.StateCreating)
	b.Create("demo", "m1")
	waitState(t, st, "m1", flaps.StateStarted)
	if _, _, err := b.SnapshotVolume(ctx, "demo", flaps.Volume{ID: "vol_1"}, "snap1", b.clk.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SnapshotVolume: %v", err)
	}

	want := []string{"example.env=s", "team=", LabelNamespace + "=test", LabelApp + "=demo"}
	cl := fd.client()
	if nets, _ := cl.ListNetworks(ctx, want); len(nets) != 1 {
		t.Fatalf("networks with the labels: %+v", nets)
	}
	if vols, _ := cl.ListVolumes(ctx, want); len(vols) != 1 {
		t.Fatalf("volumes with the labels: %+v", vols)
	}
	if cs, _ := cl.ListContainers(ctx, append(want, LabelMachine+"=m1")); len(cs) != 1 {
		t.Fatalf("machine containers with the labels: %+v", cs)
	}
	fd.mu.Lock()
	helpers := slices.Clone(fd.helpers)
	fd.mu.Unlock()
	if len(helpers) != 1 || helpers[0].Labels["example.env"] != "s" || helpers[0].Labels[LabelHelper] == "" {
		t.Fatalf("helper labels: %+v", helpers)
	}
}

func TestParseLabels(t *testing.T) {
	got, err := ParseLabels(" example.env=s, team= ,,a=b=c")
	if err != nil || !maps.Equal(got, map[string]string{"example.env": "s", "team": "", "a": "b=c"}) {
		t.Fatalf("ParseLabels = %v, %v", got, err)
	}
	if got, err := ParseLabels(""); err != nil || got != nil {
		t.Fatalf("empty = %v, %v; want none", got, err)
	}
	for _, bad := range []string{"novalue", "=x"} {
		if _, err := ParseLabels(bad); err == nil {
			t.Errorf("ParseLabels(%q) accepted", bad)
		}
	}
}

func TestVolumes(t *testing.T) {
	fd := newFakeDaemon(t)
	b, _ := openBackend(t, fd)
	cl := fd.client()
	ctx := t.Context()
	if err := b.CreateVolume(ctx, "demo", flaps.Volume{ID: "vol_abc"}); err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}
	vols, _ := cl.ListVolumes(ctx, []string{LabelVolume + "=vol_abc", LabelApp + "=demo", LabelNamespace + "=test"})
	if len(vols) != 1 || vols[0].Name != "mf-demo-vol_abc" {
		t.Fatalf("volume = %+v, want mf-demo-vol_abc with its labels", vols)
	}
	if err := b.DestroyVolume(ctx, "demo", flaps.Volume{ID: "vol_abc"}); err != nil {
		t.Fatalf("DestroyVolume: %v", err)
	}
	if err := b.DestroyVolume(ctx, "demo", flaps.Volume{ID: "vol_abc"}); err != nil {
		t.Fatalf("DestroyVolume of a gone volume = %v, want nil", err)
	}
}

// TestCleanOnExit: with CleanOnExit, Close removes everything of the
// namespace — and nothing else; without it, Close leaves it all.
func TestCleanOnExit(t *testing.T) {
	for _, clean := range []bool{false, true} {
		fd := newFakeDaemon(t)
		fd.images["app:1"] = true
		cl := fd.client()
		ctx := t.Context()
		cfg := testConfig(fd)
		cfg.CleanOnExit = clean
		b, err := Open(ctx, cfg, store.New(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.CreateApp(ctx, flaps.App{Name: "demo"}); err != nil {
			t.Fatal(err)
		}
		if err := b.CreateVolume(ctx, "demo", flaps.Volume{ID: "vol_1"}); err != nil {
			t.Fatal(err)
		}
		id, _ := cl.CreateContainer(ctx, "mf-demo-m1", "", ContainerSpec{Image: "app:1", Labels: b.labels(LabelApp, "demo")})
		_ = cl.StartContainer(ctx, id)
		_, _ = cl.CreateContainer(ctx, "unrelated", "", ContainerSpec{Image: "app:1"})
		if err := b.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		left, _ := b.listNamespace(ctx)
		if got := len(left.names()); clean && got != 0 || !clean && got != 3 {
			t.Fatalf("CleanOnExit=%v: %d namespace resources left (%v)", clean, got, left.names())
		}
		if fd.container("unrelated") == nil {
			t.Fatal("Close removed a container outside the namespace")
		}
	}
}

// TestDataDir: Open empties <data dir>/<namespace> — and only it — and Close
// removes it.
func TestDataDir(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := testConfig(fd)
	stale := filepath.Join(cfg.DataDir, "test", "snapshots", "demo", "old.tar")
	other := filepath.Join(cfg.DataDir, "other", "keep")
	marker := filepath.Join(cfg.DataDir, "test", dataMarker)
	for _, p := range []string{stale, other, marker} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := Open(t.Context(), cfg, store.New(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("a leftover of the namespace survived Open: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "test")); err != nil {
		t.Errorf("Open did not create the namespace's data dir: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "test")); !os.IsNotExist(err) {
		t.Errorf("Close left the namespace's data dir: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another namespace's file is gone: %v", err)
	}
}

// TestDataDirNotOurs: Open refuses a directory with files and no marker, and
// Close leaves one that has lost its marker; an empty one is taken.
func TestDataDirNotOurs(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := testConfig(fd)
	root := filepath.Join(cfg.DataDir, "test")
	theirs := filepath.Join(root, "thesis.txt")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := Open(t.Context(), cfg, store.New(), nil, nil)
	if err != nil {
		t.Fatalf("Open on an empty directory: %v", err)
	}
	if err := os.WriteFile(theirs, []byte("years of work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, dataMarker)); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), cfg, store.New(), nil, nil); err == nil || !strings.Contains(err.Error(), dataMarker) {
		t.Fatalf("Open over a directory that is not mudflaps' = %v, want it refused", err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Fatalf("a file of someone else's: %v, want it kept", err)
	}
}
