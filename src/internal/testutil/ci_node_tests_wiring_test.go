package testutil

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// #24972 wired the bin/ node test suites into CI and added
// bin/test_bin_js_suites_wired.sh, which fails when a bin/**/*.test.js file
// is run by no workflow. A raw grep over the workflow files is enough for
// that rule, but it cannot tell wiring that can fail CI from wiring that
// only looks like it. This test guards the guard: it fails when a workflow
// mentions a node test without a run that can fail, in the three ways the
// wiring actually rots —
//
//   - the shell guard's own CI step is commented out or deleted, so the
//     #24949 rule stops being enforced while the script still passes
//     locally (nothing else checks the checker);
//   - a node test invocation exists only in a YAML comment: commenting out
//     `node --test bin/lib/*.test.js` is exactly how wiring rots, and a raw
//     grep — the shell guard included — still counts the commented line;
//   - a live invocation swallows its exit status with `|| true` / `|| :`,
//     so the suite runs but can never turn the step red.
//
// Known limits, deliberate: a trailing `# comment` after a live invocation
// is not treated as commenting out (the whole-line form is how the drift
// has actually happened), and `continue-on-error` is not policed at all —
// reporting workflows (dashboard-render-evidence.yml, for example) soft-fail
// whole jobs on purpose and their flaky setup steps legitimately carry the
// step-level flag too, so a blanket ban would be noise. The `|| true` form
// has no such legitimate use on a test invocation. The every-suite-wired
// rule itself is NOT re-implemented here; it stays in the shell script,
// whose CI step the first check below keeps alive.

// shellGuardPath is the #24972 guard whose CI wiring this test protects.
const shellGuardPath = "bin/test_bin_js_suites_wired.sh"

// repoRoot and workflowDir are relative to this package's directory
// (src/internal/testutil).
var (
	repoRoot    = filepath.Join("..", "..", "..")
	workflowDir = filepath.Join(repoRoot, ".github", "workflows")
)

// testScriptSuffixes are the extensions a node test invocation names.
var testScriptSuffixes = []string{".test.js", ".test.cjs", ".test.mjs"}

// workflowLine is one line of one workflow file with its provenance.
type workflowLine struct {
	file    string
	num     int
	text    string
	comment bool
}

// workflowLines returns every line of every workflow file. It fails the
// test when the directory is missing or holds no workflow: the checks below
// are only sound when they can see every workflow.
func workflowLines(t *testing.T) []workflowLine {
	t.Helper()
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatalf("read %s: %v", workflowDir, err)
	}
	var lines []workflowLine
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(workflowDir, entry.Name()))
		if err != nil {
			t.Fatalf("read workflow %s: %v", entry.Name(), err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			lines = append(lines, workflowLine{
				file:    entry.Name(),
				num:     i + 1,
				text:    line,
				comment: strings.HasPrefix(strings.TrimSpace(line), "#"),
			})
		}
	}
	if len(lines) == 0 {
		t.Fatal("no workflow files found under .github/workflows: the directory moved; update this test")
	}
	return lines
}

// isTestScriptArg reports whether arg names a test file (for example
// bin/lib/test-agent-pane-guard.test.js).
func isTestScriptArg(arg string) bool {
	for _, suffix := range testScriptSuffixes {
		if strings.HasSuffix(arg, suffix) {
			return true
		}
	}
	return false
}

// nodeTestScriptArgs returns every test-file argument of every node
// invocation on the line: for `node --test a b` every non-flag token after
// --test, and for `node <path>` the path itself when it is a test file. It
// mirrors node_args in bin/test_bin_js_suites_wired.sh so the two agree on
// what counts as running a suite; `node --check x.js` and `node --version`
// contribute nothing — their first token is a flag, not a test being run.
func nodeTestScriptArgs(line string) []string {
	fields := strings.Fields(line)
	var args []string
	for i := 0; i < len(fields); i++ {
		if fields[i] != "node" {
			continue
		}
		if i+1 < len(fields) && fields[i+1] == "--test" {
			for _, field := range fields[i+2:] {
				if !strings.HasPrefix(field, "-") && isTestScriptArg(field) {
					args = append(args, strings.TrimPrefix(field, "./"))
				}
			}
		} else if i+1 < len(fields) && !strings.HasPrefix(fields[i+1], "-") && isTestScriptArg(fields[i+1]) {
			args = append(args, strings.TrimPrefix(fields[i+1], "./"))
		}
	}
	return args
}

// expandTestArg resolves arg against the repository root the way the CI
// shell does before node sees it: a literal path that exists returns itself,
// a glob returns its matches, and anything else (a glob with no matches, a
// path that is not checked in) returns nothing.
func expandTestArg(t *testing.T, arg string) []string {
	t.Helper()
	if !strings.Contains(arg, "*") {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(arg))); err != nil {
			return nil
		}
		return []string{arg}
	}
	matches, err := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(arg)))
	if err != nil {
		t.Fatalf("glob %q: %v", arg, err)
	}
	sort.Strings(matches)
	files := make([]string, 0, len(matches))
	for _, match := range matches {
		rel, err := filepath.Rel(repoRoot, match)
		if err != nil {
			t.Fatalf("rel %q: %v", match, err)
		}
		files = append(files, filepath.ToSlash(rel))
	}
	return files
}

// TestNodeTestWiringIsReal fails when a workflow mentions a node test
// without a run that can fail the CI step, or when the shell guard that
// enforces the every-suite-wired rule is itself no longer run by any
// workflow.
func TestNodeTestWiringIsReal(t *testing.T) {
	lines := workflowLines(t)

	// Live wiring: the test files every non-comment invocation runs.
	liveCoverage := make(map[string]bool)
	for _, line := range lines {
		if line.comment || len(nodeTestScriptArgs(line.text)) == 0 {
			continue
		}
		for _, arg := range nodeTestScriptArgs(line.text) {
			for _, file := range expandTestArg(t, arg) {
				liveCoverage[file] = true
			}
		}
		if strings.Contains(line.text, "|| true") || strings.Contains(line.text, "|| :") {
			t.Errorf("%s:%d: node test invocation swallows its exit status so it can never fail the step: %q — drop the `|| true`/`|| :`, or move the suite to a step whose failure is allowed", line.file, line.num, strings.TrimSpace(line.text))
		}
	}

	// The shell guard must exist and be run by a live workflow line. Without
	// this, deleting or commenting out its one CI step silently disables the
	// every-suite-wired rule while the script still passes locally.
	if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(shellGuardPath))); err != nil {
		t.Fatalf("%s is gone, so nothing enforces the bin/ node-test wiring rule it carries: restore it (from #24972) or update this test: %v", shellGuardPath, err)
	}
	guardWired := false
	for _, line := range lines {
		if !line.comment && strings.Contains(line.text, shellGuardPath) {
			guardWired = true
			break
		}
	}
	if !guardWired {
		t.Errorf("no workflow runs %s, so the bin/ node-test wiring rule it enforces is dead: run it next to its shell sibling, e.g. `run: bash %s`", shellGuardPath, shellGuardPath)
	}

	// A commented-out invocation is not wiring. A whole-line YAML comment
	// that names a test no live invocation runs still reads as wiring to a
	// raw grep — the shell guard included — so this is the drift it cannot
	// see.
	for _, line := range lines {
		if !line.comment {
			continue
		}
		for _, arg := range nodeTestScriptArgs(line.text) {
			var orphaned []string
			for _, file := range expandTestArg(t, arg) {
				if !liveCoverage[file] {
					orphaned = append(orphaned, file)
				}
			}
			if len(orphaned) > 0 {
				t.Errorf("%s:%d: commented-out node test invocation is the only wiring for %s: %q — uncomment it, delete it, or reword the comment so it does not read as a run line", line.file, line.num, strings.Join(orphaned, ", "), strings.TrimSpace(line.text))
			}
		}
	}
}
