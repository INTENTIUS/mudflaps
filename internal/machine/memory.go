package machine

import (
	"context"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/flaps"
)

// The methods below complete backend.Backend for the memory backend. No process
// runs behind a machine and no resource exists outside the store, so they do
// no work: exec and ps answer deterministically, everything else succeeds.

var _ backend.Backend = (*Advancer)(nil)

// Signal accepts the signal without delivering it; there is no process.
func (a *Advancer) Signal(context.Context, string, string, string) error { return nil }

// Exec cannot run a command, so it returns a deterministic result (exit 0) that
// echoes the requested command line — enough for a client to exercise the
// request/response contract.
func (a *Advancer) Exec(_ context.Context, _, _ string, req flaps.MachineExecRequest) (flaps.ExecResponse, error) {
	return flaps.ExecResponse{
		ExitCode: 0,
		Stdout:   req.CommandLine() + "\n",
		Stderr:   "",
	}, nil
}

// Ps returns a deterministic process list: a single pid-1 init.
func (a *Advancer) Ps(context.Context, string, string) ([]flaps.ProcessStat, error) {
	return []flaps.ProcessStat{
		{Command: "/init", PID: 1, Directory: "/", CPU: 0, RSS: 0, Rtime: 0, Stime: 0, ListenSockets: []flaps.ListenSocket{}},
	}, nil
}

// CreateVolume has nothing to provision: the store record is the volume.
func (a *Advancer) CreateVolume(context.Context, string, flaps.Volume) error { return nil }

// DestroyVolume has nothing to release.
func (a *Advancer) DestroyVolume(context.Context, string, flaps.Volume) error { return nil }

// CreateApp has nothing to provision.
func (a *Advancer) CreateApp(context.Context, flaps.App) error { return nil }

// DestroyApp has nothing to release: dropping the app from the store drops its
// machines, and any transition still pending for them becomes a no-op.
func (a *Advancer) DestroyApp(context.Context, string) error { return nil }
