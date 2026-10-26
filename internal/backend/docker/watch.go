package docker

import (
	"context"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// watchRetry is how long the watcher waits before reopening a broken event
// stream.
const watchRetry = time.Second

// watch follows the daemon's container events for the namespace until the
// backend closes, reopening the stream when it breaks. A container that dies
// or is killed for running out of memory gets its machine re-checked (see
// checkExit).
func (b *Backend) watch() {
	defer b.watchers.Done()
	for b.ctx.Err() == nil {
		err := b.client.Events(b.ctx, []string{"container"}, b.filter(), func(ev Event) {
			if ev.Action != "die" && ev.Action != "oom" {
				return
			}
			app, machineID := ev.Actor.Attributes[LabelApp], ev.Actor.Attributes[LabelMachine]
			if app == "" || machineID == "" {
				return
			}
			b.enqueue(app, machineID, "exit", func(ctx context.Context) error {
				return b.checkExit(ctx, app, machineID)
			})
		})
		if err != nil {
			b.log.Warn("docker event stream broke; reopening", "err", err)
		}
		select {
		case <-b.ctx.Done():
		case <-time.After(watchRetry):
		}
	}
}

// checkExit runs on the machine's queue after every operation asked before
// the event: it settles a machine whose container stopped on its own. One
// Docker restarted (its restart policy applied) or that an operation moved
// out of started (a stop, an update, a destroy) is left alone. A clean exit
// settles in stopped; a non-zero exit code or an OOM kill, in failed.
func (b *Backend) checkExit(ctx context.Context, app, machineID string) error {
	m, err := b.store.GetMachine(app, machineID)
	if err != nil || m.State != flaps.StateStarted {
		return nil
	}
	in, err := b.client.InspectContainer(ctx, b.containerName(app, machineID))
	if IsNotFound(err) {
		b.settle(app, machineID, flaps.StateStopped, flaps.EventExit)
		return nil
	}
	if err != nil {
		return err
	}
	if in.State.Running || in.State.Restarting {
		return nil
	}
	state := flaps.StateStopped
	if in.State.ExitCode != 0 || in.State.OOMKilled {
		state = flaps.StateFailed
	}
	b.settle(app, machineID, state, flaps.EventExit)
	return nil
}
