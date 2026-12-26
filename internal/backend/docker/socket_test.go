package docker

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// TestFlyAPISocketLongPath: a machine gets its socket, at its own path, also
// where that path is longer than a Unix socket's may be.
func TestFlyAPISocketLongPath(t *testing.T) {
	tmp, err := os.MkdirTemp("", "mf") // t.TempDir's path is long itself
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("TMPDIR", tmp)
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	cfg := testConfig(fd)
	cfg.DataDir = filepath.Join(tmp, strings.Repeat("d", 100))
	app := strings.Repeat("a", 63)
	st := store.New()
	if _, err := st.CreateApp(flaps.App{Name: app}); err != nil {
		t.Fatal(err)
	}
	b, err := Open(t.Context(), cfg, st, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	b.SetAPIHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") }))
	for range 2 { // a second boot replaces the socket
		if err := b.api.open(app, "m1"); err != nil {
			t.Fatalf("a socket at a long path: %v", err)
		}
	}
	sock := filepath.Join(cfg.DataDir, "test", "flyapi", app+"-m1", "api")
	if info, err := os.Lstat(sock); err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o755 {
		t.Fatalf("socket = %v, %v; want a 0755 socket at its own path", info, err)
	}
	if code, body := socketDo(t, sock, http.MethodGet, "/v1/apps/"+app+"/secrets"); code != http.StatusOK || body != "api" {
		t.Fatalf("the socket at a long path = %d %q, want it served", code, body)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "mf-*")); len(left) != 0 {
		t.Fatalf("links left behind: %v", left)
	}
}
