package skillreg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxInjectionBytes is the most skill-body text one kick may carry. It is the
// cap the injector enforces (the scheduler's maxSkillsInjectionBytes), and the
// cap this package enforces on a skill written through the dashboard, so a
// skill that saves is a skill that can be injected.
const MaxInjectionBytes = 8192

// SkillNamePattern is the accepted shape of a skill name: a lowercase
// alphanumeric start, then lowercase alphanumerics and hyphens, at most 64
// characters. The name becomes a file name ("<name>.md"), so it deliberately
// excludes path separators and dots.
const SkillNamePattern = `^[a-z0-9][a-z0-9-]{0,63}$`

// SkillVersionPattern is the accepted shape of a skill version: one to three
// dotted numeric components. An empty version is also allowed and defaults to
// DefaultVersion. Missing parts read as zero, so "1" and "1.2" are equivalent
// to "1.0.0" and "1.2.0" for comparison.
const SkillVersionPattern = `^[0-9]+(\.[0-9]+){0,2}$`

var (
	skillNameRE    = regexp.MustCompile(SkillNamePattern)
	skillVersionRE = regexp.MustCompile(SkillVersionPattern)
)

// Errors returned by the file operations. Handlers map them to responses;
// callers should test with errors.Is.
var (
	// ErrInvalidSkillName means the name does not match SkillNamePattern.
	ErrInvalidSkillName = errors.New("invalid skill name")
	// ErrInvalidSkillVersion means the version is non-empty and does not match
	// SkillVersionPattern.
	ErrInvalidSkillVersion = errors.New("invalid version")
	// ErrSkillTooLarge means the body exceeds MaxInjectionBytes.
	ErrSkillTooLarge = errors.New("skill body exceeds the injection cap")
	// ErrUnsafePath means the resolved path would fall outside the skills dir.
	ErrUnsafePath = errors.New("resolved path is outside the skills directory")
	// ErrSymlink means the operation would read or write through a symlink.
	ErrSymlink = errors.New("refusing to operate through a symlink")
	// ErrNotRegular means the target exists but is not a regular file.
	ErrNotRegular = errors.New("not a regular file")
)

// ValidateSkillName reports nil when name is an acceptable skill name.
func ValidateSkillName(name string) error {
	if !skillNameRE.MatchString(name) {
		return fmt.Errorf("%w: %q must match %s", ErrInvalidSkillName, name, SkillNamePattern)
	}
	return nil
}

// ValidateSkillVersion reports nil when version is empty (the caller defaults
// it to DefaultVersion) or matches SkillVersionPattern.
func ValidateSkillVersion(version string) error {
	v := strings.TrimSpace(version)
	if v == "" || skillVersionRE.MatchString(v) {
		return nil
	}
	return fmt.Errorf("%w %q: expected 1, 1.2 or 1.2.3", ErrInvalidSkillVersion, v)
}

// FileEntry describes one file in a skills directory, whether or not the
// registry loader accepts it. Loaded is false for a file the loader would skip,
// with SkipReason saying why — the dashboard surfaces this instead of letting a
// malformed file vanish from a count.
type FileEntry struct {
	// File is the on-disk base name, including the ".md" extension.
	File string `json:"file"`
	// Name is the skill name (front-matter name, or the file base name).
	Name string `json:"name"`
	// Version is the skill version, or DefaultVersion.
	Version string `json:"version"`
	// Description is the one-line summary from front matter.
	Description string `json:"description"`
	// Tags are the free-form labels from front matter.
	Tags []string `json:"tags,omitempty"`
	// Size is the file size in bytes.
	Size int64 `json:"size"`
	// BodyBytes is the size of the skill body the injector would carry.
	BodyBytes int `json:"bodyBytes"`
	// Loaded reports whether the registry would load this file.
	Loaded bool `json:"loaded"`
	// SkipReason is why Loaded is false.
	SkipReason string `json:"skipReason,omitempty"`
}

// ListFiles reads dir and describes every "*.md" file in it, sorted by file
// name. A missing directory is an empty list, not an error, matching Load.
// Symlinks, unreadable files, malformed front matter, and invalid names are
// reported as not loaded with a reason rather than silently omitted.
func ListFiles(dir string) ([]FileEntry, error) {
	if err := refuseSymlinkDir(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []FileEntry{}, nil
		}
		return nil, err
	}
	out := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), SkillFileExt) {
			continue
		}
		out = append(out, describeFile(dir, e.Name()))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out, nil
}

// describeFile inspects one candidate file and never returns an error: any
// problem becomes a FileEntry with Loaded false and a SkipReason.
func describeFile(dir, fileName string) FileEntry {
	base := strings.TrimSuffix(fileName, SkillFileExt)
	entry := FileEntry{File: fileName, Name: base, Version: DefaultVersion}
	path := filepath.Join(dir, fileName)
	fi, err := os.Lstat(path)
	if err != nil {
		entry.SkipReason = "unreadable: " + err.Error()
		return entry
	}
	entry.Size = fi.Size()
	if fi.Mode()&os.ModeSymlink != 0 {
		entry.SkipReason = "not a regular file: symlink"
		return entry
	}
	if !fi.Mode().IsRegular() {
		entry.SkipReason = "not a regular file"
		return entry
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- dir is the operator-managed skills registry.
	if err != nil {
		entry.SkipReason = "unreadable: " + err.Error()
		return entry
	}
	skill, err := Parse(fileName, string(raw))
	if err != nil {
		entry.SkipReason = err.Error()
		return entry
	}
	entry.Name = skill.Name
	entry.Version = skill.Version
	entry.Description = skill.Description
	entry.Tags = skill.Tags
	entry.BodyBytes = len(skill.Body)
	entry.Loaded = true
	return entry
}

// WriteRequest is one skill file to create or replace.
type WriteRequest struct {
	Name        string
	Version     string
	Description string
	Tags        []string
	Body        string
}

// Write creates or replaces "<dir>/<name>.md" atomically: a temp file in the
// same directory is written, chmod 0644, then renamed over the target. The
// directory is created (0755) when absent. The name, the resolved path, the
// body size, and the target's file type are all checked before anything is
// written, so a rejected request leaves the registry untouched. Symlinks are
// refused rather than followed.
func Write(dir string, req WriteRequest) (FileEntry, error) {
	if err := ValidateSkillName(req.Name); err != nil {
		return FileEntry{}, err
	}
	if err := ValidateSkillVersion(req.Version); err != nil {
		return FileEntry{}, err
	}
	if len(req.Body) > MaxInjectionBytes {
		return FileEntry{}, fmt.Errorf("%w: body is %d bytes, cap is %d", ErrSkillTooLarge, len(req.Body), MaxInjectionBytes)
	}
	if err := ensureDir(dir); err != nil {
		return FileEntry{}, err
	}
	path, err := skillPath(dir, req.Name)
	if err != nil {
		return FileEntry{}, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return FileEntry{}, fmt.Errorf("%w: %s", ErrSymlink, path)
		}
		if !fi.Mode().IsRegular() {
			return FileEntry{}, fmt.Errorf("%w: %s", ErrNotRegular, path)
		}
	} else if !os.IsNotExist(err) {
		return FileEntry{}, err
	}

	content, err := RenderFile(req)
	if err != nil {
		return FileEntry{}, err
	}

	tmp, err := os.CreateTemp(dir, ".skill-*.tmp")
	if err != nil {
		return FileEntry{}, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.WriteString(content); err != nil {
		cleanup()
		return FileEntry{}, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return FileEntry{}, err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return FileEntry{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return FileEntry{}, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return FileEntry{}, err
	}
	return describeFile(dir, filepath.Base(path)), nil
}

// RenderFile renders a skill file's contents: YAML front matter (always
// emitted, so the declared name matches the file name) followed by the body.
func RenderFile(req WriteRequest) (string, error) {
	meta := skillFrontMatter{
		Name:        req.Name,
		Version:     strings.TrimSpace(req.Version),
		Description: strings.TrimSpace(req.Description),
		Tags:        normalizeTags(req.Tags),
	}
	fm, err := yaml.Marshal(meta)
	if err != nil {
		return "", err
	}
	return "---\n" + string(fm) + "---\n\n" + strings.TrimRight(req.Body, "\n") + "\n", nil
}

// ReadFile returns the parsed entry and the body of "<dir>/<name>.md", for an
// editor that must show the current text. A symlink is refused.
func ReadFile(dir, name string) (FileEntry, string, error) {
	if err := ValidateSkillName(name); err != nil {
		return FileEntry{}, "", err
	}
	path, err := skillPath(dir, name)
	if err != nil {
		return FileEntry{}, "", err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return FileEntry{}, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return FileEntry{}, "", fmt.Errorf("%w: %s", ErrSymlink, path)
	}
	if !fi.Mode().IsRegular() {
		return FileEntry{}, "", fmt.Errorf("%w: %s", ErrNotRegular, path)
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- path is validated against the skills dir.
	if err != nil {
		return FileEntry{}, "", err
	}
	skill, err := Parse(filepath.Base(path), string(raw))
	if err != nil {
		return FileEntry{}, "", err
	}
	return describeFile(dir, filepath.Base(path)), skill.Body, nil
}

// Delete removes "<dir>/<name>.md". A missing file is reported so the caller
// can answer 404; a symlink is refused rather than removed through.
func Delete(dir, name string) error {
	if err := ValidateSkillName(name); err != nil {
		return err
	}
	path, err := skillPath(dir, name)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotRegular, path)
	}
	return os.Remove(path)
}

// skillPath resolves dir/name.md and refuses anything that escapes dir.
func skillPath(dir, name string) (string, error) {
	if err := ValidateSkillName(name); err != nil {
		return "", err
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absDir, name+SkillFileExt)
	rel, err := filepath.Rel(absDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return target, nil
}

// ensureDir creates dir when absent and refuses a symlinked or non-directory
// path in its place.
func ensureDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlink, dir)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%w: %s", ErrNotRegular, dir)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// refuseSymlinkDir refuses a skills directory that is itself a symlink.
func refuseSymlinkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, dir)
	}
	return nil
}
