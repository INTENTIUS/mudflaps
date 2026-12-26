package docker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// Defaults for watching the daemon's health.
const (
	DefaultPingInterval = 5 * time.Second
	DefaultPingFailures = 3
)

// health is what the backend has seen of its hosts, which it reports to the
// store as observed host_status:
//
//   - every host: unreachable once PingFailures pings in a row fail, ok again
//     at the first that answers — when every started machine is checked
//     again, since the exits of that time never reached the event watcher;
//   - one machine or volume: unknown when inspecting it fails with anything
//     but a 404 (the daemon answered, and the container or volume is gone),
//     ok again once an inspect succeeds. While the daemon answers, each ping
//     inspects the unknown ones again.
type health struct {
	mu       sync.Mutex
	failures int  // pings failed in a row
	down     bool // every host reported unreachable
	unknown  map[hostRef]bool
}

// hostRef names a machine or a volume of an app.
type hostRef struct {
	volume  bool
	app, id string
}

// pingLoop pings the daemon every PingInterval until the backend closes.
func (b *Backend) pingLoop() {
	defer b.watchers.Done()
	t := time.NewTicker(b.cfg.PingInterval)
	defer t.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(b.ctx, b.cfg.PingInterval)
		err := b.client.Ping(ctx)
		if b.ctx.Err() != nil {
			cancel()
			return
		}
		if b.observePing(err) {
			b.resync()
		}
		if err == nil {
			b.recheck(ctx)
		}
		cancel()
	}
}

// observePing counts a ping and reports every host unreachable, or ok again,
// when that changes. It reports whether the daemon is back.
func (b *Backend) observePing(err error) (back bool) {
	h := &b.health
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.failures = 0
		if h.down {
			h.down = false
			b.store.SetAllHostsStatus(flaps.HostStatusOK)
			b.log.Info("docker daemon answers again: hosts are ok")
			return true
		}
		return false
	}
	h.failures++
	if !h.down && h.failures >= b.cfg.PingFailures {
		h.down = true
		b.store.SetAllHostsStatus(flaps.HostStatusUnreachable)
		b.log.Warn("docker daemon does not answer: hosts are unreachable", "failures", h.failures, "err", err)
	}
	return false
}

// resync checks every started machine's container again, on its queue.
func (b *Backend) resync() {
	for _, app := range b.store.ListApps() {
		machines, err := b.store.ListMachines(app.Name)
		if err != nil {
			continue
		}
		for _, m := range machines {
			if m.State != flaps.StateStarted {
				continue
			}
			name, id := app.Name, m.ID
			b.enqueue(name, id, "exit", func(ctx context.Context) error {
				return b.checkExit(ctx, name, id)
			})
		}
	}
}

// observe reports what an inspect of a machine's container or of a volume
// said about its host. Errors of the backend's own shutdown say nothing.
func (b *Backend) observe(ref hostRef, err error) {
	unknown := err != nil && !IsNotFound(err)
	if unknown && errors.Is(err, context.Canceled) && b.ctx.Err() != nil {
		return
	}
	h := &b.health
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unknown[ref] == unknown {
		return
	}
	status := flaps.HostStatus("") // the backend has nothing to say: ok
	if unknown {
		status = flaps.HostStatusUnknown
		h.unknown[ref] = true
		b.log.Warn("docker inspect failed: host unknown", "app", ref.app, "id", ref.id, "err", err)
	} else {
		delete(h.unknown, ref)
	}
	var serr error
	if ref.volume {
		_, serr = b.store.SetVolumeHostStatus(ref.app, ref.id, store.Observed, status)
	} else {
		_, serr = b.store.SetMachineHostStatus(ref.app, ref.id, store.Observed, status)
	}
	if serr != nil { // gone from the store: nothing to track
		delete(h.unknown, ref)
	}
}

// recheck inspects again the machines and volumes whose host is unknown.
func (b *Backend) recheck(ctx context.Context) {
	b.health.mu.Lock()
	refs := make([]hostRef, 0, len(b.health.unknown))
	for ref := range b.health.unknown {
		refs = append(refs, ref)
	}
	b.health.mu.Unlock()
	for _, ref := range refs {
		if ref.volume {
			_, _ = b.inspectVolume(ctx, ref.app, ref.id)
		} else {
			_, _ = b.inspectMachine(ctx, ref.app, ref.id)
		}
	}
}

// inspectMachine inspects a machine's container and reports what that says
// about its host. A container that only has its name counts as none.
func (b *Backend) inspectMachine(ctx context.Context, app, machineID string) (ContainerInspect, error) {
	in, err := b.client.InspectContainer(ctx, b.containerName(app, machineID))
	if err == nil && !b.isMachine(in.Config.Labels, app, machineID) {
		in, err = ContainerInspect{}, noContainer(app, machineID)
	}
	b.observe(hostRef{app: app, id: machineID}, err)
	return in, err
}

// inspectVolume inspects a volume's Docker volume and reports what that says
// about its host.
func (b *Backend) inspectVolume(ctx context.Context, app, volumeID string) (Volume, error) {
	v, err := b.client.InspectVolume(ctx, b.volumeName(app, volumeID))
	b.observe(hostRef{volume: true, app: app, id: volumeID}, err)
	return v, err
}
