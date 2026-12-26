package docker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathInside(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x", "a/b", "/etc", "a/..", "a/"} {
		if got, err := pathInside("/data", name); err == nil {
			t.Errorf("pathInside(%q) = %q, want an error", name, got)
		}
	}
	if got, err := pathInside("/data", "demo-1"); err != nil || got != filepath.Join("/data", "demo-1") {
		t.Fatalf("pathInside(demo-1) = %q, %v", got, err)
	}
}

// TestForgetAppStaysInside: forgetting an app whose name leads out of the
// snapshots removes nothing there.
func TestForgetAppStaysInside(t *testing.T) {
	b, _ := openBackend(t, newFakeDaemon(t))
	kept := filepath.Join(b.dataRoot, "kept")
	if err := os.Mkdir(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"../kept", "..", ""} {
		b.forgetApp(app)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("a directory outside the snapshots: %v, want it kept", err)
	}
}
