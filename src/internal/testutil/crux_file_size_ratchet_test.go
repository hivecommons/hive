package testutil

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This file is the file-size ratchet for the Crux mirror (hivecommons/hive#15193).
// src/crux is published to hivecommons/crux by src/scripts/crux-publish.sh, and
// crux gates every commit with .github/scripts/check-file-size-ratchet.sh, but
// its .github/ is kept, not synced, so hive CI never measured those limits and
// growth merged green here and turned red only downstream, where PRs are
// refused. This test applies the same rule to src/crux so it fails in hive first:
//
//   - a non-test .go file listed in crux_file_size_ratchet.txt may not grow
//     past its recorded line count;
//   - an unlisted non-test .go file may not exceed cruxFileSizeLimit lines.
//
// Lines are counted like crux's `wc -l`: the number of newline bytes. Paths are
// relative to src/crux, which is crux's module root.
//
// crux_file_size_ratchet.txt is a verbatim copy of crux's
// .github/go-file-size-ratchet.txt ("<lines> <path>" per line, # comments and
// blank lines ignored). Never raise a number or add a file to it: split the
// file instead. Shrinking is always allowed, so a stale entry only needs
// lowering when crux's copy is next refreshed.

const (
	cruxFileSizeLimit    = 800
	cruxFileSizeBaseline = "crux_file_size_ratchet.txt"
)

// cruxFileSizeRoot is the Crux module root, relative to this package's
// directory (src/internal/testutil).
var cruxFileSizeRoot = filepath.Join("..", "..", "crux")

func TestCruxFileSizeRatchetRetainsV6ManagerCeiling(t *testing.T) {
	const retainedManagerCeiling = 1653
	ceiling, ok := loadCruxFileSizeBaseline(t)["agent/manager.go"]
	if !ok || ceiling > retainedManagerCeiling {
		t.Fatalf("manager ceiling = %d (listed=%v), must retain v6 ceiling <= %d", ceiling, ok, retainedManagerCeiling)
	}
}

// TestCruxFileSizeRatchet fails when a non-test Go file under src/crux is over
// its baseline, or over cruxFileSizeLimit when it is not in the baseline.
func TestCruxFileSizeRatchet(t *testing.T) {
	if _, err := os.Stat(cruxFileSizeRoot); err != nil {
		t.Skipf("Crux is consumed as the external module github.com/hivecommons/crux on this line; there is no in-tree %s to measure", cruxFileSizeRoot)
	}
	baseline := loadCruxFileSizeBaseline(t)
	sizes := measureCruxFileSizes(t)
	if len(sizes) == 0 {
		t.Fatalf("no non-test .go files found under %s — is the test running from src/internal/testutil?", cruxFileSizeRoot)
	}

	var failures []string
	for _, path := range sortedFileSizePaths(sizes) {
		got := sizes[path]
		if want, listed := baseline[path]; listed {
			if got > want {
				failures = append(failures, fmt.Sprintf(
					"%s has %d lines, over its ratchet baseline of %d.", path, got, want))
			}
			continue
		}
		if got > cruxFileSizeLimit {
			failures = append(failures, fmt.Sprintf(
				"%s has %d lines, over the %d-line limit for non-test Go files (not in the baseline).",
				path, got, cruxFileSizeLimit))
		}
	}

	if len(failures) > 0 {
		t.Fatalf("Crux file-size ratchet (hivecommons/hive#15193, mirrored from crux's check-file-size-ratchet.sh):\n\n%s\n\n"+
			"Split the file or move code out instead of growing it; new files are not added to "+
			"internal/testutil/%s.",
			strings.Join(failures, "\n"), cruxFileSizeBaseline)
	}
}

// loadCruxFileSizeBaseline parses the vendored baseline, failing on a
// malformed or duplicate entry the way crux's gate does.
func loadCruxFileSizeBaseline(t *testing.T) map[string]int {
	t.Helper()
	data, err := os.ReadFile(cruxFileSizeBaseline)
	if err != nil {
		t.Fatalf("reading %s: %v", cruxFileSizeBaseline, err)
	}
	baseline := map[string]int{}
	for i, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			t.Fatalf("%s:%d: malformed entry (want \"<lines> <path>\"): %s", cruxFileSizeBaseline, i+1, line)
		}
		n, err := strconv.Atoi(fields[0])
		if err != nil || n < 0 {
			t.Fatalf("%s:%d: malformed entry (want \"<lines> <path>\"): %s", cruxFileSizeBaseline, i+1, line)
		}
		if _, dup := baseline[fields[1]]; dup {
			t.Fatalf("%s:%d: duplicate entry for %s", cruxFileSizeBaseline, i+1, fields[1])
		}
		baseline[fields[1]] = n
	}
	return baseline
}

// measureCruxFileSizes returns the line count of every non-test Go file under
// src/crux, keyed by its slash path relative to the module root.
func measureCruxFileSizes(t *testing.T) map[string]int {
	t.Helper()
	sizes := map[string]int{}
	if err := filepath.WalkDir(cruxFileSizeRoot, goFileSizeWalkFunc(cruxFileSizeRoot, sizes)); err != nil {
		t.Fatalf("walking %s: %v", cruxFileSizeRoot, err)
	}
	return sizes
}

// goFileSizeWalkFunc records the newline count of each non-test .go file under
// root into sizes. It skips directories whose name starts with "." (.git, and
// the .lane-fixture-* JetStream stores lane tests create inside src/crux), and
// ignores an entry that disappears during the walk, because a concurrently
// running test may delete its fixture at any time (hivecommons/hive#25122).
// Any other error is returned.
func goFileSizeWalkFunc(root string, sizes map[string]int) fs.WalkDirFunc {
	return func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sizes[filepath.ToSlash(rel)] = bytes.Count(data, []byte{'\n'})
		return nil
	}
}

func sortedFileSizePaths(sizes map[string]int) []string {
	paths := make([]string, 0, len(sizes))
	for p := range sizes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

// hivecommons/hive#25122: a .go file inside a dot-directory (a lane test's
// .lane-fixture-* store, .git) is never measured.
func TestGoFileSizeWalkSkipsDotDirectories(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("lanes/keep.go", "a\nb\nc\n")
	write("lanes/keep_test.go", "a\n")
	write("lanes/.lane-fixture-x/jetstream/big.go", "a\nb\n")
	write(".hidden/x.go", "a\n")

	sizes := map[string]int{}
	if err := filepath.WalkDir(root, goFileSizeWalkFunc(root, sizes)); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 1 || sizes["lanes/keep.go"] != 3 {
		t.Fatalf("sizes = %v, want only lanes/keep.go = 3", sizes)
	}
}

// hivecommons/hive#25122: an entry deleted during the walk (a lane test's
// cleanup) is skipped, not a failure.
func TestGoFileSizeWalkToleratesVanishedEntries(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "gone.go")
	if err := os.WriteFile(p, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	sizes := map[string]int{}
	walk := goFileSizeWalkFunc(root, sizes)
	// The file was listed, then deleted before it was read.
	if err := walk(p, entries[0], nil); err != nil {
		t.Fatalf("vanished file: err = %v, want nil", err)
	}
	// The directory was listed, then deleted before it was opened.
	missing := &fs.PathError{Op: "open", Path: filepath.Join(root, "gone-dir"), Err: fs.ErrNotExist}
	if err := walk(missing.Path, nil, missing); err != nil {
		t.Fatalf("vanished directory: err = %v, want nil", err)
	}
	if len(sizes) != 0 {
		t.Fatalf("sizes = %v, want empty", sizes)
	}
}

// Errors other than "does not exist" still fail the ratchet.
func TestGoFileSizeWalkReturnsOtherErrors(t *testing.T) {
	walk := goFileSizeWalkFunc("root", map[string]int{})
	denied := &fs.PathError{Op: "open", Path: "root/x", Err: fs.ErrPermission}
	if err := walk("root/x", nil, denied); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("err = %v, want the permission error back", err)
	}
}
