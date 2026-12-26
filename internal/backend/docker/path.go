package docker

import (
	"fmt"
	"path/filepath"
)

// pathInside is the path of name directly under root. The API validates app
// names, and mudflaps makes the other IDs itself; this holds even if a name
// comes by another way: one that would lead elsewhere is an error.
func pathInside(root, name string) (string, error) {
	if name == "" || name == "." || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", fmt.Errorf("%q cannot name a file under %s", name, root)
	}
	return filepath.Join(root, name), nil
}
