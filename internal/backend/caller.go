package backend

import "context"

// callerKey is the context key of the machine a request comes from.
type callerKey struct{}

type caller struct{ app, machineID string }

// WithCallingMachine marks a request's context with the machine that sent it
// over its /.fly/api, as an APIServer does before it hands the request to the
// server's handler.
func WithCallingMachine(ctx context.Context, app, machineID string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller{app, machineID})
}

// CallingMachine returns the machine a request came from, if it came over a
// machine's /.fly/api.
func CallingMachine(ctx context.Context) (app, machineID string, ok bool) {
	c, ok := ctx.Value(callerKey{}).(caller)
	return c.app, c.machineID, ok
}
