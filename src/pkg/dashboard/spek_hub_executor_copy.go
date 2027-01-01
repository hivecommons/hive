package dashboard

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

func copyPreviousSpektacularProject(identity, runKey, worktree string) (bool, error) {
	runRoot := filepath.Join(currentAgentWorkspaceRoot(), identity, "runs", sanitizeRunPromptPath(runKey))
	entries, err := os.ReadDir(runRoot)
	if err != nil {
		return false, nil
	}
	type candidate struct {
		path string
		mt   time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "work" {
			continue
		}
		src := filepath.Join(runRoot, entry.Name(), ".spektacular")
		// Lstat: a .spektacular the CLI replaced with a symlink is not a
		// project to copy (#29344).
		info, statErr := os.Lstat(src)
		if statErr == nil && info.IsDir() {
			candidates = append(candidates, candidate{path: src, mt: info.ModTime()})
		}
	}
	if len(candidates) == 0 {
		return false, nil
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].mt.After(candidates[j].mt) })
	return true, copyDir(candidates[0].path, filepath.Join(worktree, ".spektacular"))
}

// copyDir copies the regular files and directories under src into dst. The
// source is a previous generation's stage worktree, which the executor user
// can write, while the copy runs as the hive uid; so a symlink the CLI planted
// there must never be followed (#29344). src itself is opened through a root
// on its parent, so a .spektacular that is (or is swapped for) a symlink
// leaving that parent is refused; every read and write goes through os.Root,
// and entries that are not regular files (symlinks, fifos, devices) are
// skipped.
func copyDir(src, dst string) error {
	parent, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer parent.Close()
	if info, err := parent.Lstat(filepath.Base(src)); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("copy %s: not a directory", src)
	}
	srcRoot, err := parent.OpenRoot(filepath.Base(src))
	if err != nil {
		return err
	}
	defer srcRoot.Close()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer dstRoot.Close()
	return fs.WalkDir(srcRoot.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "." {
				return nil
			}
			return dstRoot.MkdirAll(path, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, ok, err := copyDirReadRegular(srcRoot, path)
		if err != nil || !ok {
			return err
		}
		mode := os.FileMode(0o644)
		if info, statErr := d.Info(); statErr == nil {
			mode = info.Mode().Perm()
		}
		return dstRoot.WriteFile(path, data, mode)
	})
}

// copyDirReadRegular reads path inside root only if it is still a regular
// file once opened; an entry swapped for a fifo or device after the walk
// listed it is skipped (ok false) rather than read. O_NONBLOCK keeps such a
// fifo from stalling the open, and os.Root keeps a swapped-in symlink from
// leaving root.
func copyDirReadRegular(root *os.Root, path string) ([]byte, bool, error) {
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}
