package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
		{[]string{"-oidc-key", "main.go"}, "OIDC key main.go: no PEM block"},
		{[]string{"-oidc-issuer", "nowhere"}, `OIDC issuer "nowhere"`},
		{[]string{"-proxy-addr", "127.0.0.1:0"}, "the proxy needs a backend that runs machines"},
	} {
		err := run(t.Context(), append([]string{"-addr", "127.0.0.1:0"}, c.args...))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("run(%q) = %v, want %q", c.args, err, c.want)
		}
	}
}

// TestPortsAreTakenBeforeClean: a mudflaps whose address is in use stops
// before it asks the daemon for anything, so -docker-clean cannot remove what
// the one that holds the address runs.
func TestPortsAreTakenBeforeClean(t *testing.T) {
	var asked atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	t.Cleanup(daemon.Close)
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	taken := first.Addr().String()
	for _, addrs := range [][]string{
		{"-addr", taken},
		{"-addr", "127.0.0.1:0", "-proxy-addr", taken},
	} {
		args := append(addrs, "-backend", "docker", "-docker-clean", "-docker-host", daemon.URL)
		if err := run(t.Context(), args); err == nil || !strings.Contains(err.Error(), "address already in use") {
			t.Errorf("run(%q) = %v, want the address in use", args, err)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the daemon got %d requests, want none", n)
	}
}

func TestListenAddr(t *testing.T) {
	for _, c := range []struct{ addr, backend, want string }{
		{"", "memory", ":4280"},
		{"", "docker", "127.0.0.1:4280"},
		{":4280", "docker", ":4280"},
		{"0.0.0.0:80", "memory", "0.0.0.0:80"},
	} {
		if got := listenAddr(c.addr, c.backend); got != c.want {
			t.Errorf("listenAddr(%q, %s) = %q, want %q", c.addr, c.backend, got, c.want)
		}
	}
}
