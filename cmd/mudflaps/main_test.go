package main

import (
	"net"
	"strings"
	"testing"
)

// deadAddr is an address nobody listens on.
func deadAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// TestRunRefusesToStart: a backend that does not exist or does not answer, and
// a proxy with nothing to forward to, stop mudflaps at once.
func TestRunRefusesToStart(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-backend", "nope"}, `unknown backend "nope" (available: memory, docker)`},
		{[]string{"-backend", "docker", "-docker-host", "tcp://" + deadAddr(t)}, "docker backend: docker daemon not reachable"},
		{[]string{"-proxy-addr", "127.0.0.1:0"}, "the proxy needs a backend that runs machines"},
	} {
		err := run(t.Context(), append([]string{"-addr", "127.0.0.1:0"}, c.args...))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("run(%q) = %v, want %q", c.args, err, c.want)
		}
	}
}
