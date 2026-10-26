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

// joinPriority is the gateway priority of the endpoints joinNetwork adds,
// below the default 0. Docker gives a container the default gateway of its
// highest-priority network and, among equals, of the one whose name sorts
// first — and moves its published ports there. Without it, a container that
// joins an app's network sorting before its own (mudflaps', or a shared one)
// would lose its published ports, and the requests on them, the moment the app
// is created.
const joinPriority = -1

// joinNetwork attaches to an app's network mudflaps' own container, when it
// runs in one, so it can reach the app's machines; and the shared containers,
// with their aliases, so the machines can reach them. Where the API allows
// (1.48+), their endpoints there have a negative gateway priority, so their
// default gateway stays where it was.
func (b *Backend) joinNetwork(ctx context.Context, network string) error {
	endpoint := func(alias string) *EndpointSettings {
		var ep EndpointSettings
		if alias != "" {
			ep.Aliases = []string{alias}
		}
		if b.client.HasGwPriority() {
			ep.GwPriority = joinPriority
		}
		if ep.Aliases == nil && ep.GwPriority == 0 {
			return nil
		}
		return &ep
	}
	if b.self != "" {
		if err := b.client.ConnectNetwork(ctx, network, b.self, endpoint("")); err != nil {
			return err
		}
	}
	for _, sc := range b.cfg.SharedContainers {
		if err := b.client.ConnectNetwork(ctx, network, sc.Name, endpoint(sc.Alias)); err != nil {
			return fmt.Errorf("shared container %s: %w", sc.Name, err)
		}
	}
	return nil
}

// leaveNetwork detaches every container still attached to a network —
// mudflaps' own, the shared ones — before the network is removed: Docker
// refuses to remove a network with endpoints.
func (b *Backend) leaveNetwork(ctx context.Context, network string) {
	n, err := b.client.InspectNetwork(ctx, network)
	if err != nil {
		if !IsNotFound(err) {
			b.log.Debug("docker: inspecting a network to leave it failed", "network", network, "err", err)
		}
		return
	}
	for id := range n.Containers {
		if err := b.client.DisconnectNetwork(ctx, network, id, true); err != nil && !IsNotFound(err) {
			b.log.Debug("docker: leaving network failed", "network", network, "container", id, "err", err)
		}
	}
}

// MachineAddr returns the machine container's IP on its app's network. That
// network is a bridge: the address is reachable from the host, and from
// mudflaps' own container once it has joined the network.
func (b *Backend) MachineAddr(ctx context.Context, app, machineID string) (string, error) {
	in, err := b.inspectMachine(ctx, app, machineID)
	if err != nil {
		return "", err
	}
	ep, ok := in.NetworkSettings.Networks[b.networkName(app)]
	if !ok || ep.IPAddress == "" {
		return "", fmt.Errorf("machine %s has no address on network %s", machineID, b.networkName(app))
	}
	return ep.IPAddress, nil
}
