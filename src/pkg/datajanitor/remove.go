package datajanitor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// withParent opens each component below the trusted data root without following
// symlinks. The final name is operated on relative to the pinned directory,
// even if an agent renames or replaces any of its ancestors afterwards.
func withParent(root, path string, remove Remover) error {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("path outside data root: %s", path)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	parent := os.NewFile(uintptr(fd), root)
	defer func() { parent.Close() }()
	for _, part := range parts[:len(parts)-1] {
		fd, err := unix.Openat(int(parent.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		parent.Close()
		parent = os.NewFile(uintptr(fd), part)
	}
	return remove(parent, parts[len(parts)-1])
}

func anchoredPath(parent *os.File, name string) string {
	return fmt.Sprintf("/dev/fd/%d/%s", parent.Fd(), name)
}

func removeAnchored(parent *os.File, name string) error {
	return os.RemoveAll(anchoredPath(parent, name))
}

func removeEmptyAnchored(parent *os.File, name string) error {
	return os.Remove(anchoredPath(parent, name))
}
