package docker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// mountinfoPath is where the kernel lists the process's mounts.
const mountinfoPath = "/proc/self/mountinfo"

// hostnameMount matches the root of the /etc/hostname bind mount Docker gives
// every container: .../containers/<64-hex id>/hostname.
var hostnameMount = regexp.MustCompile(`/containers/([0-9a-f]{64})/hostname$`)

// containerIDFromMountinfo finds the ID of the container this process runs in
// from /proc/self/mountinfo: Docker bind-mounts /etc/hostname from
// <data-root>/containers/<id>/hostname. Only the line whose mount point is
// /etc/hostname counts — on a host, other lines also name container
// directories. It returns "" outside a container.
func containerIDFromMountinfo(r io.Reader) string {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		// Fields: id parent major:minor root mountpoint options ...
		f := strings.Fields(sc.Text())
		if len(f) < 5 || f[4] != "/etc/hostname" {
			continue
		}
		if m := hostnameMount.FindStringSubmatch(f[3]); m != nil {
			return m[1]
		}
	}
	return ""
}

// resolveSelf settles which container mudflaps runs in: cfg.Self when set
// (an ID or name that must exist), otherwise the one /proc/self/mountinfo
// names if the daemon knows it, otherwise none (mudflaps runs on the host).
func (b *Backend) resolveSelf(ctx context.Context) error {
	if b.cfg.Self != "" {
		in, err := b.client.InspectContainer(ctx, b.cfg.Self)
		if err != nil {
			return fmt.Errorf("docker self %q: %w", b.cfg.Self, err)
		}
		b.self = in.ID
		return nil
	}
	f, err := os.Open(mountinfoPath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	id := containerIDFromMountinfo(f)
	if id == "" {
		return nil
	}
	if in, err := b.client.InspectContainer(ctx, id); err == nil {
		b.self = in.ID
	}
	return nil
}

// joinNetwork attaches mudflaps' own container, when it runs in one, to an
// app's network so it can reach the app's machines.
func (b *Backend) joinNetwork(ctx context.Context, network string) error {
	if b.self == "" {
		return nil
	}
	return b.client.ConnectNetwork(ctx, network, b.self)
}

// leaveNetwork detaches mudflaps' own container from a network before the
// network is removed (Docker refuses to remove one with endpoints).
func (b *Backend) leaveNetwork(ctx context.Context, network string) {
	if b.self == "" {
		return
	}
	if err := b.client.DisconnectNetwork(ctx, network, b.self, true); err != nil && !IsNotFound(err) {
		b.log.Debug("docker: leaving network failed", "network", network, "err", err)
	}
}

// MachineAddr returns the machine container's IP on its app's network. That
// network is a bridge: the address is reachable from the host, and from
// mudflaps' own container once it has joined the network.
func (b *Backend) MachineAddr(ctx context.Context, app, machineID string) (string, error) {
	in, err := b.client.InspectContainer(ctx, b.containerName(app, machineID))
	if err != nil {
		return "", err
	}
	ep, ok := in.NetworkSettings.Networks[b.networkName(app)]
	if !ok || ep.IPAddress == "" {
		return "", fmt.Errorf("machine %s has no address on network %s", machineID, b.networkName(app))
	}
	return ep.IPAddress, nil
}
