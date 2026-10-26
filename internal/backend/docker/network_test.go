package docker

import (
	"slices"
	"strings"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

func TestContainerIDFromMountinfo(t *testing.T) {
	id := strings.Repeat("ab12", 16)
	inContainer := `1234 1200 0:52 / / rw,relatime master:1 - overlay overlay rw
1250 1234 259:2 /var/lib/docker/containers/` + id + `/resolv.conf /etc/resolv.conf rw,relatime - ext4 /dev/nvme0n1p2 rw
1251 1234 259:2 /var/lib/docker/containers/` + id + `/hostname /etc/hostname rw,relatime - ext4 /dev/nvme0n1p2 rw
`
	if got := containerIDFromMountinfo(strings.NewReader(inContainer)); got != id {
		t.Fatalf("in a container: %q, want %s", got, id)
	}
	// A data root on its own file system shows a shorter root path.
	ownFS := `1251 1234 259:3 /containers/` + id + `/hostname /etc/hostname rw - ext4 /dev/sdb1 rw` + "\n"
	if got := containerIDFromMountinfo(strings.NewReader(ownFS)); got != id {
		t.Fatalf("data root on its own fs: %q, want %s", got, id)
	}
	// On a host, container directories appear, but never mounted at /etc/hostname.
	onHost := `30 1 259:2 / / rw,relatime - ext4 /dev/nvme0n1p2 rw
512 30 0:66 / /var/lib/docker/containers/` + id + `/mounts/shm rw - tmpfs shm rw
`
	if got := containerIDFromMountinfo(strings.NewReader(onHost)); got != "" {
		t.Fatalf("on a host: %q, want none", got)
	}
}

func TestMachineAddr(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, st := openBackend(t, fd)
	newMachine(t, st, "m1", `{"image": "app:1"}`, flaps.StateCreating)
	b.Create("demo", "m1")
	waitState(t, st, "m1", flaps.StateStarted)

	addr, err := b.MachineAddr(t.Context(), "demo", "m1")
	if err != nil || addr != fakeIP(fd.container("mf-demo-m1").ID) {
		t.Fatalf("MachineAddr = %q, %v", addr, err)
	}
	setState(t, st, "m1", flaps.StateStopping)
	b.Stop("demo", "m1")
	waitState(t, st, "m1", flaps.StateStopped)
	if _, err := b.MachineAddr(t.Context(), "demo", "m1"); err == nil {
		t.Fatal("a stopped machine has an address")
	}
	if _, err := b.MachineAddr(t.Context(), "demo", "nope"); err == nil {
		t.Fatal("a missing machine has an address")
	}
}

// TestSelfJoinsAppNetworks: mudflaps' own container joins every app network
// it creates and leaves it before removing it.
func TestSelfJoinsAppNetworks(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["mudflaps:local"] = true
	cl := fd.client()
	selfID, _ := cl.CreateContainer(t.Context(), "mudflaps-self", "", ContainerSpec{Image: "mudflaps:local"})
	_ = cl.StartContainer(t.Context(), selfID)

	cfg := testConfig(fd)
	cfg.Self = "nope"
	if _, err := Open(t.Context(), cfg, store.New(), nil, nil); err == nil {
		t.Fatal("Open accepted a self container that does not exist")
	}

	cfg.Self = "mudflaps-self"
	b, err := Open(t.Context(), cfg, store.New(), nil, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = b.Close() }()
	ctx := t.Context()
	if err := b.CreateApp(ctx, flaps.App{Name: "demo"}); err != nil {
		t.Fatalf("CreateApp: %v", err)
	}
	if members := fd.networkMembers("mf-demo"); !slices.Equal(members, []string{selfID}) {
		t.Fatalf("network members = %v, want mudflaps' own container", members)
	}
	if err := b.DestroyApp(ctx, "demo"); err != nil {
		t.Fatalf("DestroyApp with self joined: %v", err)
	}
	if nets, _ := cl.ListNetworks(ctx, []string{LabelApp + "=demo"}); len(nets) != 0 {
		t.Fatalf("network left: %+v", nets)
	}

	// The leftover cleanup leaves the networks before removing them too.
	if err := b.CreateApp(ctx, flaps.App{Name: "again"}); err != nil {
		t.Fatal(err)
	}
	cfg.Clean = true
	b2, err := Open(ctx, cfg, store.New(), nil, nil)
	if err != nil {
		t.Fatalf("Open with Clean and self joined: %v", err)
	}
	_ = b2.Close()
	if nets, _ := cl.ListNetworks(ctx, []string{LabelNamespace + "=test"}); len(nets) != 0 {
		t.Fatalf("Clean left %+v", nets)
	}
}
