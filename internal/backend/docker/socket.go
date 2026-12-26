package docker

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// maxSocketPath is the longest path a Unix socket is bound or dialed at
// everywhere: macOS has room for 104 bytes with the final zero, Linux for 108.
const maxSocketPath = 103

// listenUnix listens on a Unix socket at path, however long path is. The limit
// is on the path given to the kernel, not on the file's: a longer one is
// bound through a short symbolic link to its directory.
func listenUnix(path string) (*net.UnixListener, error) {
	short, done, err := shortSocketPath(path)
	if err != nil {
		return nil, err
	}
	defer done()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: short, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// The name it was bound by does not last; the caller removes the file.
	ln.SetUnlinkOnClose(false)
	return ln, nil
}

// shortSocketPath returns a name of path that fits a Unix socket address: path
// itself or, if it is too long, one through a link that lasts until done.
func shortSocketPath(path string) (short string, done func(), err error) {
	if len(path) <= maxSocketPath {
		return path, func() {}, nil
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return "", nil, err
	}
	tmp, err := os.MkdirTemp("", "mf-")
	if err != nil {
		return "", nil, err
	}
	link := filepath.Join(tmp, "l")
	done = func() {
		_ = os.Remove(link)
		_ = os.Remove(tmp)
	}
	if err := os.Symlink(dir, link); err != nil {
		done()
		return "", nil, err
	}
	short = filepath.Join(link, filepath.Base(path))
	if len(short) > maxSocketPath {
		done()
		return "", nil, fmt.Errorf("socket path %s has %d bytes, more than the %d a Unix socket may have, and so has one under %s",
			path, len(path), maxSocketPath, os.TempDir())
	}
	return short, done, nil
}
