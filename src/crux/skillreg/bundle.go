package skillreg

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Skill bundles (#24446): a directory "<name>/SKILL.md" with scripts and
// references beside it, the layout Bob and other agents already use. A bundle
// is copied byte for byte from its git source into the registry directory, so
// the same SKILL.md works unmodified; the registry loads its SKILL.md as the
// skill body and tells the agent where the rest of the bundle lives.

const (
	// BundleFile is the file that makes a directory a skill bundle.
	BundleFile = "SKILL.md"
	// sourcesWorkDir holds clones inside the registry directory. The leading
	// dot keeps it out of the loader, which only reads "<name>/SKILL.md".
	sourcesWorkDir = ".sources"
	// DefaultSyncTimeout bounds one source clone.
	DefaultSyncTimeout = 2 * time.Minute

	dirMode = 0o750
)

// Source is a git location whose skill directories are imported (skills.sources).
type Source struct {
	// Name labels the source and its clone directory.
	Name string `yaml:"name" json:"name"`
	// URL is the git remote.
	URL string `yaml:"url" json:"url"`
	// Ref is a branch or tag; empty means the remote default branch.
	Ref string `yaml:"ref,omitempty" json:"ref,omitempty"`
	// Path is the directory inside the repository whose subdirectories are
	// bundles; empty means the repository root.
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
}

// loadBundle reads "<dir>/<name>/SKILL.md" as a skill. ok is false when the
// directory is not a usable bundle (logged, never fatal).
func loadBundle(dir, name string, lg *slog.Logger) (Skill, bool) {
	if strings.HasPrefix(name, ".") {
		return Skill{}, false
	}
	bundleDir := filepath.Join(dir, name)
	path := filepath.Join(bundleDir, BundleFile)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return Skill{}, false
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- registry entries are local operator-managed skill files.
	if err != nil {
		lg.Warn("skillreg: cannot read skill bundle, skipping", "dir", name, "error", err)
		return Skill{}, false
	}
	skill, err := Parse(name+SkillFileExt, string(raw))
	if err != nil {
		lg.Warn("skillreg: skipping skill bundle", "dir", name, "error", err)
		return Skill{}, false
	}
	if abs, aErr := filepath.Abs(bundleDir); aErr == nil {
		bundleDir = abs
	}
	skill.Dir = bundleDir
	return skill, true
}

// Validate reports whether the source can be synced.
func (s Source) Validate() error {
	if err := ValidateSkillName(s.Name); err != nil {
		return fmt.Errorf("skills source name: %w", err)
	}
	u := strings.TrimSpace(s.URL)
	if u == "" || strings.HasPrefix(u, "-") {
		return fmt.Errorf("skills source %q: url is required and must not start with '-'", s.Name)
	}
	if strings.HasPrefix(strings.TrimSpace(s.Ref), "-") {
		return fmt.Errorf("skills source %q: ref must not start with '-'", s.Name)
	}
	clean := filepath.Clean(filepath.FromSlash(s.Path))
	if s.Path != "" && (filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))) {
		return fmt.Errorf("skills source %q: path must stay inside the repository", s.Name)
	}
	return nil
}

// Sync clones the source and copies each "<path>/<bundle>/SKILL.md" directory
// into dest/<bundle>, replacing an earlier copy. It returns the bundle names
// imported. A bundle whose name is not a valid skill name is skipped.
func (s Source) Sync(ctx context.Context, dest string, lg *slog.Logger) ([]string, error) {
	lg = logger(lg)
	if err := s.Validate(); err != nil {
		return nil, err
	}
	work := filepath.Join(dest, sourcesWorkDir, s.Name)
	if err := os.RemoveAll(work); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(work), dirMode); err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	ctx, cancel := context.WithTimeout(ctx, DefaultSyncTimeout)
	defer cancel()
	args := []string{"clone", "--depth", "1", "--quiet"}
	if ref := strings.TrimSpace(s.Ref); ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, "--", strings.TrimSpace(s.URL), work)
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- url and ref are validated not to start with '-'.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git clone %s: %w: %s", s.Name, err, strings.TrimSpace(string(out)))
	}

	root := filepath.Join(work, filepath.FromSlash(s.Path))
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("skills source %q: path %q: %w", s.Name, s.Path, err)
	}
	var imported []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		src := filepath.Join(root, e.Name())
		if _, statErr := os.Stat(filepath.Join(src, BundleFile)); statErr != nil {
			continue
		}
		if ValidateSkillName(e.Name()) != nil {
			lg.Warn("skillreg: skipping bundle with an invalid name", "source", s.Name, "dir", e.Name())
			continue
		}
		if err := replaceTree(src, filepath.Join(dest, e.Name())); err != nil {
			return imported, fmt.Errorf("skills source %q bundle %q: %w", s.Name, e.Name(), err)
		}
		imported = append(imported, e.Name())
	}
	return imported, nil
}

// replaceTree copies src over dst byte for byte (symlinks are skipped), via a
// sibling directory so a failed copy leaves the previous bundle intact.
func replaceTree(src, dst string) error {
	next := dst + ".new"
	if err := os.RemoveAll(next); err != nil {
		return err
	}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(next, rel)
		switch {
		case d.IsDir():
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return os.MkdirAll(target, dirMode)
		case d.Type().IsRegular():
			return copyFile(path, target)
		default:
			return nil
		}
	})
	if err != nil {
		_ = os.RemoveAll(next)
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return os.Rename(next, dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- walking a fresh clone.
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm()) // #nosec G302,G304 -- preserves the source mode so scripts stay executable.
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
