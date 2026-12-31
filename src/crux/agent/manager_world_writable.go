package agent

import (
	"io/fs"
	"os"
)

// ensureWorldWritable walks the tree and sets dirs to 0o777, files to 0o666.
//
// SECURITY (audit F12, CWE-59/CWE-61): this walk must never follow a symlink.
//
// The tree it repairs is an agent's own HOME and is world-writable by design,
// so the agent can plant entries in it. os.Chmod FOLLOWS symlinks, so a link
// planted here pointed the hive's own chmod at any file the hive user can
// reach — hive.yaml, key files, state — and turned it 0666. The agent supplies
// the link; the hive supplies the privilege. Verified: a 0600 file outside the
// tree became 0666 through a planted link, and stays 0600 with this guard.
//
// SECURITY (#29219, CWE-367): the symlink skip above is evaluated when the
// entry is read, while os.Chmod acted on the pathname afterwards — two
// operations on a name in a tree the agent UID can write, so a rename racing
// between them could swap a walked regular entry for a symlink and redirect
// the hive's chmod outside the tree even with the skip in place. The whole
// walk therefore runs through an os.Root opened at the tree root: every
// ReadDir and every chmod resolves inside that one descriptor, and os.Root
// refuses any path or symlink that leaves it, so a won race can at worst
// chmod another entry INSIDE the agent's own tree — never outside it. This is
// the same descriptor discipline the permissions watcher's pinEntry follows.
//
// Non-regular files (fifos, sockets, devices) are skipped for the same
// reason: chmod on them is never something this repair loop intends.
func (m *Manager) ensureWorldWritable(root string) {
	// The root itself must be a real directory, never a symlink to one —
	// os.OpenRoot follows links in the name it is given. A missing or linked
	// root was a no-op for the old filepath.WalkDir walk too (Lstat reports
	// the link, the callback skips it, nothing is descended).
	if fi, err := os.Lstat(root); err != nil || !fi.IsDir() {
		return
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer func() { _ = r.Close() }() // directory fd; nothing to lose on close error
	_ = fs.WalkDir(r.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		widenWalkedEntry(r, rel, d)
		return nil
	})
}

// widenWalkedEntry repairs one entry the widening walk visited: directories
// to 0o777, regular files to 0o666. rel is the entry's path relative to the
// walk's os.Root, and every chmod goes through that root, so the change
// cannot leave the tree (#29219, CWE-367) — see ensureWorldWritable.
func widenWalkedEntry(r *os.Root, rel string, d fs.DirEntry) {
	if d.Type()&os.ModeSymlink != 0 {
		return
	}
	info, ierr := d.Info()
	if ierr != nil {
		return
	}
	if d.IsDir() {
		if info.Mode().Perm() != 0o777 {
			_ = r.Chmod(rel, 0o777)
		}
	} else if info.Mode().IsRegular() {
		if info.Mode().Perm() != 0o666 {
			_ = r.Chmod(rel, 0o666)
		}
	}
}
