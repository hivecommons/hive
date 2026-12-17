package testutil

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The bin/ node tests are listed in the CI workflows one by one (or globbed
// per directory), and nothing enforced that a new test file joined a list:
// bin/lib/test-agent-pane-guard.test.js (#24886) merged with no workflow
// running it, so a regression in the node side of the agent-pane guard would
// have merged green (#24949). This test fails in the PR that adds a bin/
// node test without wiring it into a workflow.

// nodeTestExemptFiles are bin/ test files that deliberately run through a
// plain `node <file>` invocation instead of `node --test`; each still has to
// be mentioned by some workflow run line or the exemption is stale and this
// test fails so it gets removed.
var nodeTestExemptFiles = map[string]string{
	"bin/contributor-relay.test.js":  "own harness, run via `node bin/contributor-relay.test.js`",
	"bin/vibe-kanban-mirror.test.js": "own harness, run via `node bin/vibe-kanban-mirror.test.js`",
}

// binNodeTestFiles walks bin/ and returns every *.test.js path relative to
// the repository root (for example "bin/mlx-backend.test.js" or
// "bin/lib/test-agent-pane-guard.test.js").
func binNodeTestFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join("..", "..", "..")
	var files []string
	err := filepath.WalkDir(filepath.Join(root, "bin"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".test.js") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walk bin/ for node tests: %v", err)
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatal("no bin/**/*.test.js found: the walk root moved; update this test")
	}
	return files
}

// workflowFiles returns the .github/workflows/*.yml bodies.
func workflowFiles(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join("..", "..", "..", ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workflows dir: %v", err)
	}
	var bodies []string
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read workflow %s: %v", entry.Name(), err)
		}
		bodies = append(bodies, string(body))
	}
	if len(bodies) == 0 {
		t.Fatal("no workflow files found: the workflows dir moved; update this test")
	}
	return bodies
}

// nodeTestCoveredPaths returns every path a workflow `node --test` invocation
// names, with shell globs expanded against the checkout (the CI shell expands
// them before node sees them).
func nodeTestCoveredPaths(t *testing.T) map[string]bool {
	t.Helper()
	root := filepath.Join("..", "..", "..")
	covered := make(map[string]bool)
	for _, body := range workflowFiles(t) {
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			marker := "node --test "
			idx := strings.Index(trimmed, marker)
			if idx < 0 {
				continue
			}
			for _, field := range strings.Fields(trimmed[idx+len(marker):]) {
				if strings.HasPrefix(field, "-") {
					continue
				}
				if !strings.Contains(field, "*") {
					covered[filepath.ToSlash(field)] = true
					continue
				}
				matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(field)))
				if err != nil {
					t.Fatalf("glob %q: %v", field, err)
				}
				for _, match := range matches {
					rel, err := filepath.Rel(root, match)
					if err != nil {
						t.Fatalf("rel %q: %v", match, err)
					}
					covered[filepath.ToSlash(rel)] = true
				}
			}
		}
	}
	return covered
}

// TestBinNodeTestsAreWiredIntoCI fails when a bin/**/*.test.js file is named
// by no workflow `node --test` invocation and is not exempt.
func TestBinNodeTestsAreWiredIntoCI(t *testing.T) {
	covered := nodeTestCoveredPaths(t)
	bodies := workflowFiles(t)
	mentioned := func(file string) bool {
		for _, body := range bodies {
			if strings.Contains(body, file) {
				return true
			}
		}
		return false
	}
	for _, file := range binNodeTestFiles(t) {
		if covered[file] {
			continue
		}
		if reason, exempt := nodeTestExemptFiles[file]; exempt {
			if !mentioned(file) {
				t.Errorf("%s is exempt (%s) but no workflow mentions it: remove the stale exemption", file, reason)
			}
			continue
		}
		t.Errorf("%s is run by no CI workflow: add it to a `node --test` step in .github/workflows/v2-ci.yml (a directory glob beats a one-by-one list), or add it to nodeTestExemptFiles with a reason", file)
	}
}
