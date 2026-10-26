package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// flyAPIMountPoint is where a machine finds its /.fly directory; the socket
// is /.fly/api inside it, as on Fly.
const flyAPIMountPoint = "/.fly"

// subpathAPIVersion is the first Engine API version with volume subpaths.
const subpathAPIVersion = "1.45"

// flyAPI serves each machine its own /.fly/api: a Unix socket in a directory
// of its own under root, mounted into the machine's container. Through it the
// machine reaches the Machines API, restricted to its own app.
type flyAPI struct {
	root   string // <dir>/<namespace>: one directory per machine below it
	volume string // the named volume holding dir, when mudflaps runs in a container
	log    func(msg string, args ...any)

	mu      sync.Mutex
	handler http.Handler
	sockets map[string]*apiSocket // by app/machine
}

type apiSocket struct {
	srv *http.Server
	dir string
}

// setupFlyAPI decides how machines get /.fly/api, or that they do not:
//
//   - mudflaps on the host: a bind mount of <dir>/<namespace>/<app>-<id>, dir
//     defaulting to a directory under the system temp dir;
//   - mudflaps in a container: the named volume cfg.FlyAPIVolume, which must be
//     mounted at cfg.FlyAPIDir in mudflaps' own container, mounted into each
//     machine with a subpath (Engine API 1.45+).
//
// It clears what an earlier run left under <dir>/<namespace>.
func (b *Backend) setupFlyAPI() error {
	dir, volume := b.cfg.FlyAPIDir, b.cfg.FlyAPIVolume
	if b.self != "" {
		if dir == "" || volume == "" {
			b.log.Warn("/.fly/api is off: mudflaps runs in a container; set MUDFLAPS_FLYAPI_VOLUME and MUDFLAPS_FLYAPI_DIR to the named volume mounted there")
			return nil
		}
		if compareVersions(b.client.APIVersion(), subpathAPIVersion) < 0 {
			b.log.Warn("/.fly/api is off: volume subpaths need Engine API " + subpathAPIVersion + ", negotiated " + b.client.APIVersion())
			return nil
		}
	} else {
		volume = ""
		if dir == "" {
			dir = filepath.Join(os.TempDir(), "mudflaps-flyapi")
		}
	}
	root := filepath.Join(dir, b.cfg.Namespace)
	if err := os.RemoveAll(root); err != nil {
		return fmt.Errorf("/.fly/api: clearing %s: %w", root, err)
	}
	// 0755 down the path: a machine process of any user must reach its socket.
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("/.fly/api: %w", err)
	}
	_ = os.Chmod(dir, 0o755)
	_ = os.Chmod(root, 0o755)
	b.api = &flyAPI{root: root, volume: volume, log: b.log.Debug, sockets: map[string]*apiSocket{}}
	return nil
}

// SetAPIHandler is how the server hands the backend its Machines API handler,
// which every /.fly/api socket serves (restricted to the machine's app).
func (b *Backend) SetAPIHandler(h http.Handler) {
	if b.api == nil {
		return
	}
	b.api.mu.Lock()
	b.api.handler = h
	b.api.mu.Unlock()
}

// machineDir is the directory holding one machine's socket, relative to root.
func machineDir(app, machineID string) string { return app + "-" + machineID }

// mount returns how a machine's container mounts its /.fly directory.
func (a *flyAPI) mount(namespace, app, machineID string) Mount {
	if a.volume != "" {
		return Mount{Type: "volume", Source: a.volume, Target: flyAPIMountPoint,
			VolumeOptions: &VolumeOptions{Subpath: namespace + "/" + machineDir(app, machineID)}}
	}
	return Mount{Type: "bind", Source: filepath.Join(a.root, machineDir(app, machineID)), Target: flyAPIMountPoint}
}

// open starts serving a machine's socket, if it is not already served.
func (a *flyAPI) open(app, machineID string) error {
	key := app + "/" + machineID
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.sockets[key]; ok {
		return nil
	}
	dir := filepath.Join(a.root, machineDir(app, machineID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o755)
	path := filepath.Join(dir, "api")
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("/.fly/api: %w", err)
	}
	// Any user in the container may talk to it, as on Fly.
	if err := os.Chmod(path, 0o666); err != nil {
		_ = ln.Close()
		return err
	}
	srv := &http.Server{Handler: a.scoped(app), ReadHeaderTimeout: 30 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log("/.fly/api socket stopped", "app", app, "machine", machineID, "err", err)
		}
	}()
	a.sockets[key] = &apiSocket{srv: srv, dir: dir}
	return nil
}

// close stops serving a machine's socket and removes its directory.
func (a *flyAPI) close(app, machineID string) {
	key := app + "/" + machineID
	a.mu.Lock()
	s, ok := a.sockets[key]
	delete(a.sockets, key)
	a.mu.Unlock()
	if ok {
		_ = s.srv.Close()
		_ = os.RemoveAll(s.dir)
	}
}

// closeApp closes the sockets of every machine of an app.
func (a *flyAPI) closeApp(app string) {
	a.mu.Lock()
	var ids []string
	for key := range a.sockets {
		if owner, id, ok := strings.Cut(key, "/"); ok && owner == app {
			ids = append(ids, id)
		}
	}
	a.mu.Unlock()
	for _, id := range ids {
		a.close(app, id)
	}
}

// closeAll closes every socket and removes the namespace's directory.
func (a *flyAPI) closeAll() {
	a.mu.Lock()
	sockets := a.sockets
	a.sockets = map[string]*apiSocket{}
	a.mu.Unlock()
	for _, s := range sockets {
		_ = s.srv.Close()
	}
	_ = os.RemoveAll(a.root)
}

// scoped serves the Machines API for one app only: /v1/apps/<app> and below.
// Anything else — another app, the app list, org-wide routes — is refused
// with 403, as a machine's own token would be on Fly.
func (a *flyAPI) scoped(app string) http.Handler {
	prefix := "/v1/apps/" + app
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != prefix && !strings.HasPrefix(p, prefix+"/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(flaps.ErrorResponse{Error: "this machine's /.fly/api only serves app " + app})
			return
		}
		a.mu.Lock()
		h := a.handler
		a.mu.Unlock()
		if h == nil {
			http.Error(w, "the Machines API is not wired to /.fly/api", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ensureFlyAPI opens the machine's socket before its container is built, and
// returns the mount for it (nil when /.fly/api is off).
func (b *Backend) ensureFlyAPI(_ context.Context, app, machineID string) (*Mount, error) {
	if b.api == nil {
		return nil, nil
	}
	if err := b.api.open(app, machineID); err != nil {
		return nil, err
	}
	m := b.api.mount(b.cfg.Namespace, app, machineID)
	return &m, nil
}
