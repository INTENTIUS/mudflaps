//go:build docker

// Integration tests of the whole stack — API, docker backend, Fly Proxy and
// /.fly/api — against the real Docker daemon at MUDFLAPS_DOCKER_HOST (default:
// the local socket). They run only with -tags docker:
//
//	go test -tags docker -run Integration ./internal/server/
//
// They build their workload image FROM scratch from the docker backend's
// testdata/machine (nothing is pulled), running as user 1000:1000; every
// resource lives in a namespace of its own, and the run fails if any
// container, network or volume of it is left at the end.

package server

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/backend/docker"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/proxy"
)

var (
	itHost      string
	itNamespace string
	itImage     string
)

func TestMain(m *testing.M) {
	itHost = os.Getenv("MUDFLAPS_DOCKER_HOST")
	if itHost == "" {
		itHost = docker.DefaultHost
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	itNamespace = "itest-proxy-" + suffix
	itImage = "mudflaps-itest-proxy:" + suffix

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client, err := docker.NewClient(itHost)
	if err == nil {
		_, err = client.Negotiate(ctx)
	}
	if err == nil {
		err = buildMachineImage(ctx, client)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration:", err)
		os.Exit(1)
	}
	code := m.Run()
	filter := []string{docker.LabelNamespace + "=" + itNamespace}
	var left []string
	if cs, _ := client.ListContainers(ctx, filter); len(cs) > 0 {
		for _, c := range cs {
			left = append(left, "container "+c.Names[0])
			_ = client.RemoveContainer(ctx, c.ID, true)
		}
	}
	if ns, _ := client.ListNetworks(ctx, filter); len(ns) > 0 {
		for _, n := range ns {
			left = append(left, "network "+n.Name)
			_ = client.RemoveNetwork(ctx, n.ID)
		}
	}
	if vs, _ := client.ListVolumes(ctx, filter); len(vs) > 0 {
		for _, v := range vs {
			left = append(left, "volume "+v.Name)
			_ = client.RemoveVolume(ctx, v.Name, true)
		}
	}
	if len(left) > 0 {
		fmt.Fprintln(os.Stderr, "integration: resources left behind:", strings.Join(left, ", "))
		code = 1
	}
	if err := client.RemoveImage(ctx, itImage, true); err != nil {
		fmt.Fprintln(os.Stderr, "integration: removing the workload image:", err)
		code = 1
	}
	os.Exit(code)
}

// buildMachineImage compiles the docker backend's test workload and builds
// it into a FROM scratch image that runs as 1000:1000.
func buildMachineImage(ctx context.Context, c *docker.Client) error {
	tmp, err := os.MkdirTemp("", "mudflaps-itest-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	bin := filepath.Join(tmp, "machine")
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", bin, "../backend/docker/testdata/machine")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %v: %s", err, out)
	}
	binary, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dockerfile := "FROM scratch\nCOPY machine /machine\nCOPY --chown=1000:1000 data /data\nUSER 1000:1000\nENTRYPOINT [\"/machine\"]\n"
	_ = tw.WriteHeader(&tar.Header{Name: "data/", Mode: 0o755, Typeflag: tar.TypeDir})
	for _, f := range []struct {
		name string
		mode int64
		data []byte
	}{{"Dockerfile", 0o644, []byte(dockerfile)}, {"machine", 0o755, binary}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(f.data)
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return c.BuildImage(ctx, itImage, "linux/amd64", &buf)
}

// stack is a running mudflaps: the API on an httptest server, the docker
// backend, and the proxy on a listener of its own.
type stack struct {
	*harness
	srv   *Server
	proxy string // http://127.0.0.1:<port>
}

func startStack(t *testing.T, idle time.Duration) *stack {
	t.Helper()
	srv, err := Open(Options{
		Version: "itest",
		Backend: backend.Docker,
		Docker: docker.Config{
			Host:      itHost,
			Prefix:    strings.TrimPrefix(itNamespace, "itest-") + "-",
			Namespace: itNamespace,
			Platform:  "linux/amd64",
			FlyAPIDir: t.TempDir(),
		},
		Proxy: proxy.Config{Addr: "127.0.0.1:0", Idle: idle, WakeTimeout: 30 * time.Second},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Proxy().Serve(ctx, ln); close(done) }()
	s := &stack{harness: &harness{t: t, ts: ts}, srv: srv, proxy: "http://" + ln.Addr().String()}
	t.Cleanup(func() {
		for _, app := range []string{"web", "idle"} {
			s.do(http.MethodDelete, "/v1/apps/"+app, nil, nil)
		}
		cancel()
		<-done
		ts.Close()
		_ = srv.Close()
	})
	return s
}

// app creates an app and one machine of the workload serving HTTP on 8080,
// with the given extra service members, and waits for it to start.
func (s *stack) app(name, serviceExtra string) flaps.Machine {
	s.t.Helper()
	if code, body := s.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: name, OrgSlug: "personal"}, nil); code != http.StatusCreated {
		s.t.Fatalf("create app %s: %d %s", name, code, body)
	}
	cfg := `{"image": "` + itImage + `", "env": {"PORT": "8080"},
	  "services": [{"protocol": "tcp", "internal_port": 8080, "ports": [{"port": 80, "handlers": ["http"]}]` + serviceExtra + `}]}`
	code, body := s.do(http.MethodPost, "/v1/apps/"+name+"/machines", map[string]any{"config": rawJSON(cfg)}, nil)
	if code != http.StatusOK {
		s.t.Fatalf("create machine in %s: %d %s", name, code, body)
	}
	var m flaps.Machine
	s.mustJSON(body, &m)
	s.waitFor(name, m.ID, flaps.StateStarted)
	return m
}

type rawJSON string

func (r rawJSON) MarshalJSON() ([]byte, error) { return []byte(r), nil }

// waitFor polls the API until the machine reaches state.
func (s *stack) waitFor(app, id string, state flaps.MachineState) flaps.Machine {
	s.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		_, body := s.do(http.MethodGet, "/v1/apps/"+app+"/machines/"+id, nil, nil)
		var m flaps.Machine
		s.mustJSON(body, &m)
		if m.State == state {
			return m
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("machine %s: state %s, want %s", id, m.State, state)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// via sends a GET through the proxy to <app>.localhost.
func (s *stack) via(app, path string) (int, string) {
	s.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, s.proxy+path, nil)
	req.Host = app + ".localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("proxy GET %s%s: %v", app, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// lifecycle posts start/stop/suspend and waits for the resting state.
func (s *stack) lifecycle(app, id, op string, rest flaps.MachineState) {
	s.t.Helper()
	if code, body := s.do(http.MethodPost, "/v1/apps/"+app+"/machines/"+id+"/"+op, nil, nil); code != http.StatusOK {
		s.t.Fatalf("%s: %d %s", op, code, body)
	}
	s.waitFor(app, id, rest)
}

func countEvents(m flaps.Machine, typ string) int {
	n := 0
	for _, ev := range m.Events {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

// TestIntegrationProxy: the proxy routes to the container, wakes a stopped
// and a suspended machine (once, however many requests arrive together), and
// a machine suspends itself through /.fly/api and is woken by the next
// request; /.fly/api serves only the machine's own app.
func TestIntegrationProxy(t *testing.T) {
	s := startStack(t, time.Hour)
	m := s.app("web", "")
	hello := "hello from " + m.ID + "\n"

	if code, body := s.via("web", "/"); code != 200 || body != hello {
		t.Fatalf("proxy to the container = %d %q", code, body)
	}
	if _, body := s.via("web", "/whoami"); body != "1000\n" {
		t.Fatalf("workload uid = %q, want 1000 (non-root)", body)
	}

	// A stopped machine is started by the first request.
	s.lifecycle("web", m.ID, "stop", flaps.StateStopped)
	if code, body := s.via("web", "/"); code != 200 || body != hello {
		t.Fatalf("waking a stopped machine = %d %q", code, body)
	}
	// A suspended one is resumed.
	s.lifecycle("web", m.ID, "suspend", flaps.StateSuspended)
	if code, body := s.via("web", "/"); code != 200 || body != hello {
		t.Fatalf("resuming a suspended machine = %d %q", code, body)
	}

	// Concurrent requests to a stopped machine start it once.
	s.lifecycle("web", m.ID, "stop", flaps.StateStopped)
	before := countEvents(s.waitFor("web", m.ID, flaps.StateStopped), flaps.EventStart)
	var wg sync.WaitGroup
	failures := make(chan string, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, body := s.via("web", "/"); code != 200 || body != hello {
				failures <- fmt.Sprintf("%d %q", code, body)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for f := range failures {
		t.Fatalf("a concurrent request during the wake: %s", f)
	}
	if after := countEvents(s.waitFor("web", m.ID, flaps.StateStarted), flaps.EventStart); after != before+1 {
		t.Fatalf("start events went from %d to %d, want exactly one more", before, after)
	}

	// /.fly/api: the machine's own app is served, others are refused.
	if _, body := s.via("web", "/flyapi?path=/v1/apps/web/machines/"+m.ID); !strings.HasPrefix(body, "200 ") || !strings.Contains(body, m.ID) {
		t.Fatalf("own machine through /.fly/api = %q", body)
	}
	if _, body := s.via("web", "/flyapi?path=/v1/apps/other/machines"); !strings.HasPrefix(body, "403 ") {
		t.Fatalf("another app through /.fly/api = %q, want 403", body)
	}

	// The machine suspends itself through /.fly/api; the next request wakes it.
	if code, _ := s.via("web", "/suspend-self"); code != http.StatusAccepted {
		t.Fatalf("suspend-self = %d", code)
	}
	s.waitFor("web", m.ID, flaps.StateSuspended)
	if code, body := s.via("web", "/"); code != 200 || body != hello {
		t.Fatalf("waking the self-suspended machine = %d %q", code, body)
	}
}

// TestIntegrationAutostop: a machine without traffic is suspended by the
// autostop pass, and woken again by a request.
func TestIntegrationAutostop(t *testing.T) {
	s := startStack(t, 2*time.Second)
	m := s.app("idle", `, "autostop": "suspend", "autostart": true, "min_machines_running": 0`)
	if code, _ := s.via("idle", "/"); code != 200 {
		t.Fatalf("first request = %d", code)
	}
	// Two passes (first notice, then a full idle period) at most.
	got := s.waitFor("idle", m.ID, flaps.StateSuspended)
	if got.Events[0].Type != flaps.EventSuspend {
		t.Fatalf("events = %+v, want a suspend first", got.Events)
	}
	if code, body := s.via("idle", "/"); code != 200 || !strings.Contains(body, m.ID) {
		t.Fatalf("request after autostop = %d %q", code, body)
	}
}
