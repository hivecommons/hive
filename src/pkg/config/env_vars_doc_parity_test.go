package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// envVarsDocPath is the hand-maintained environment variable reference this
// guard polices. It lives under src/, which matters: v2-tests.yml gates PRs on
// `paths: ['src/**', ...]`, so both this test and the file it checks are inside
// the filter. The #5077 post-mortem (#5388) found two guards that could never
// run because the artifact they checked sat outside their workflow's path
// filter — dashboard/openapi.json and the repo-root NOTICE. This one does not
// have that hole, and an env-vars.md-only PR does run this test.
const envVarsDocPath = "../../docs/env-vars.md"

// envVarsDocScanRoots are the trees searched for evidence that a documented
// variable is real. Env vars in this repo are consumed from Go, from the
// deployment/entrypoint shell, from the Justfile, and from config templates, so
// all of them count as an implementation. Paths are relative to this package
// (src/pkg/config).
var envVarsDocScanRoots = []string{
	"../..", // the whole src/ tree: Go, src/deploy/entrypoint.sh, manifests
	"../../../bin",
	"../../../config",
	"../../../dashboard",
	"../../../Justfile",
	"../../../install.sh",
	"../../../uninstall.sh",
}

// cruxModuleScanRoot returns the directory of the external Crux module in the
// module cache, or "" when it cannot be resolved. Crux runs in the shipped
// image and reads HIVE_* variables, so it is part of the implementation this
// guard must see; it is no longer a subtree of src/ on this line.
func cruxModuleScanRoot() string {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/hivecommons/crux").Output()
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(string(out))
	if st, statErr := os.Stat(dir); statErr != nil || !st.IsDir() {
		return ""
	}
	return dir
}

// envVarScanRoots is envVarsDocScanRoots plus the external Crux module when it
// can be located.
func envVarScanRoots() []string {
	roots := append([]string(nil), envVarsDocScanRoots...)
	if dir := cruxModuleScanRoot(); dir != "" {
		roots = append(roots, dir)
	}
	return roots
}

// TestEnvVarsDocDocumentsOnlyRealVariables is the #5407 guard.
//
// src/docs/env-vars.md is a hand-compiled reference whose own header says "the
// code is authoritative". Nothing kept it honest. That is the same shape of
// artifact as dashboard/openapi.json before #5077: a published reference
// consumers are told to trust, with no mechanical tie to the thing it
// describes. In #5077 the spec had drifted into documenting fields the server
// never sent, and three downstream client tasks carried the acceptance
// criterion "mirror the spec, do not invent fields" — mirroring the drift would
// have produced a wrong client.
//
// DIRECTION, and why this one.
//
// This guard is deliberately one-directional: it forbids the reference from
// documenting a variable that nothing reads. It does NOT require the converse
// (every variable read anywhere is documented). That choice is forced by what
// the source actually looks like, not by convenience:
//
//  1. Env var names reach os.Getenv through at least four indirections that no
//     static extractor here can follow — package constants (EnvBucket,
//     envOCICompartmentID), struct fields resolved from config at runtime
//     (gw.APIKeyEnv, c.APIKeyEnv), injected getenv func(string) string
//     parameters (src/cmd/apiproxy/main.go), and local helpers that wrap the
//     lookup (getEnvOrDefault in src/pkg/hub/oci_fss.go). An AST pass over
//     call sites resolves ~105 names; grepping every ALLCAPS string literal in
//     src/ yields ~311 candidates, most of which are not env vars at all.
//     There is no rule separating the two sets that does not itself need
//     hand-maintenance — which is the very failure mode being fixed.
//  2. So a "must be documented" guard would open red against a set of names it
//     cannot enumerate correctly, and would demand a large permanent exception
//     list of things that merely LOOK like env vars. Per #5384's reasoning, a
//     guard that cannot be made green gets skipped or deleted, and then it
//     protects nothing.
//
// The direction kept is the one that is both decidable and the one that
// actually bit in #5077: a reference entry that corresponds to nothing real.
// Deciding it needs only "does this exact name appear anywhere in the
// implementation?", which is exact, cheap, and has no false positives that
// require excusing.
//
// The other direction, a newly added env var silently going undocumented, is
// gated separately by TestEnvVarsDocDocumentsEveryLiteralLookup below (#22290).
// That gate sidesteps point 1 by checking only names read through a literal
// lookup, so it never needs the full set; names reached through indirection
// remain the responsibility of the "Keeping this reference current" section of
// env-vars.md and of review.
func TestEnvVarsDocDocumentsOnlyRealVariables(t *testing.T) {
	documented, proposed := documentedEnvVars(t)
	if len(documented) == 0 {
		t.Fatalf("%s yielded no documented variable rows; the table format changed and this "+
			"guard is no longer reading it — fix the parser, do not delete the test",
			envVarsDocPath)
	}

	corpus := envVarNameCorpus(t)
	if len(corpus) == 0 {
		t.Fatalf("scanned %v and found no identifier tokens at all; the scan roots are wrong "+
			"and this guard would vacuously pass", envVarsDocScanRoots)
	}

	var problems []string
	for _, name := range documented {
		if corpus[name] {
			continue
		}
		if _, ok := proposed[name]; ok {
			// A row explicitly marked "proposed"/"not implemented" is an
			// honest reservation of a name, not a claim that the code reads
			// it. Documenting a name as unimplemented is the opposite of the
			// #5077 defect, so it is allowed — but only when the row says so
			// in the Required column, which is why this is derived from the
			// table rather than from a hand-kept list that could go stale.
			continue
		}
		problems = append(problems, name+" is documented in "+envVarsDocPath+
			" but the name appears nowhere in the implementation "+
			"(no Go source, entrypoint/helper shell, Justfile, or config template reads it) — "+
			"remove the row, correct a typo in the name, or, if the variable is planned but "+
			"not yet wired, mark its Required column \"proposed\" the way the Credly rows do")
	}

	// A row marked "proposed" that the code now DOES read is stale bookkeeping
	// pointing operators at a variable the reference still calls unimplemented.
	// Failing on it mirrors how openapi_route_parity_test.go fails on stale
	// exceptions rather than letting them rot into cover for real drift.
	for name := range proposed {
		if corpus[name] {
			problems = append(problems, name+" is marked \"proposed\"/not-implemented in "+
				envVarsDocPath+" but the implementation now references it — the feature shipped; "+
				"move the row into the section for the component that reads it and give it a "+
				"real Required/Default")
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("%s has drifted from the implementation (%d documented, %d marked proposed, "+
			"%d problem(s)):\n  %s",
			envVarsDocPath, len(documented), len(proposed), len(problems),
			strings.Join(problems, "\n  "))
	}
}

// envVarDocRowPattern matches a markdown table row whose first cell is a
// backticked ALLCAPS identifier — the shape every variable row in env-vars.md
// uses. Prose mentions of a variable elsewhere in the file are deliberately not
// matched: only a table row is a claim that the variable exists.
var envVarDocRowPattern = regexp.MustCompile("^\\|\\s*`([A-Z][A-Z0-9_]{2,})`\\s*\\|(.*)$")

// proposedMarker identifies the Required-column text env-vars.md uses for a
// name that is reserved but not yet implemented.
const proposedMarker = "proposed"

// documentedEnvVars returns every variable named in a table row of
// env-vars.md, plus the subset whose Required column marks them as proposed
// (mapped to the raw Required cell, for failure messages).
func documentedEnvVars(t *testing.T) (all []string, proposed map[string]string) {
	t.Helper()

	raw, err := os.ReadFile(envVarsDocPath)
	if err != nil {
		t.Fatalf("reading %s: %v", envVarsDocPath, err)
	}
	proposed = map[string]string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		m := envVarDocRowPattern.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		name := m[1]
		if !seen[name] {
			seen[name] = true
			all = append(all, name)
		}
		// m[2] is the remainder of the row; its first cell is Required.
		required, _, _ := strings.Cut(m[2], "|")
		if strings.Contains(strings.ToLower(required), proposedMarker) {
			proposed[name] = strings.TrimSpace(required)
		}
	}
	sort.Strings(all)
	return all, proposed
}

// envVarNameCorpus returns the set of ALLCAPS identifier tokens appearing
// anywhere in the implementation trees. Membership is the test's definition of
// "this variable is real": it is intentionally permissive, because a false
// "real" only weakens the guard for one name, while a false "fictional" would
// fail a PR over a lookup this scanner could not follow. Markdown is excluded
// so documentation cannot vouch for itself, and so are `examples/` trees and
// `*.env.example` files: they are shipped documentation of what an operator
// may set, not code that reads anything (#28362 found AGENT_READY_MARKER
// surviving this guard purely on its own mention in agent.env.example).
func envVarNameCorpus(t *testing.T) map[string]bool {
	t.Helper()

	tokenPattern := regexp.MustCompile(`[A-Z][A-Z0-9_]{2,}`)
	corpus := map[string]bool{}
	for _, root := range envVarScanRoots() {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				// A missing optional root (e.g. a trimmed checkout) must not
				// silently shrink the corpus into false failures.
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if info.IsDir() {
				switch info.Name() {
				case ".git", "node_modules", "examples":
					return filepath.SkipDir
				}
				return nil
			}
			if strings.EqualFold(filepath.Ext(path), ".md") {
				return nil
			}
			if strings.HasSuffix(path, ".env.example") {
				return nil
			}
			if info.Size() > maxEnvCorpusFileBytes {
				return nil
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil
			}
			for _, tok := range tokenPattern.FindAllString(string(data), -1) {
				corpus[tok] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scanning %s for env var references: %v", root, err)
		}
	}
	return corpus
}

// maxEnvCorpusFileBytes skips vendored blobs and build artifacts that would
// slow the scan without containing env var lookups. It is generous enough to
// cover every hand-written source file in the repo, including
// src/cmd/hive/main.go.
const maxEnvCorpusFileBytes = 4 << 20 // 4 MiB

// envVarLookupScanRoot is the tree TestEnvVarsDocDocumentsEveryLiteralLookup
// walks for lookups, relative to this package: the whole src/ tree (the root
// module). The external Crux module is scanned separately, from the module
// cache; see cruxModuleScanRoot.
const envVarLookupScanRoot = "../.."

// envVarLookupCallPattern matches a lookup whose argument is a HIVE_* string
// literal: os.Getenv("HIVE_X") or os.LookupEnv("HIVE_X").
var envVarLookupCallPattern = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\(\s*"(HIVE_[A-Z0-9_]+)"\s*\)`)

// envVarLookupConstPattern matches a declaration line binding an identifier
// (optionally typed) to a HIVE_* string literal, e.g. `EnvFoo = "HIVE_FOO"` in
// a const block or `const envBar string = "HIVE_BAR"`. Only identifiers that
// contain "Env" count; see envVarLookupConstMarker.
var envVarLookupConstPattern = regexp.MustCompile(`(?m)^[ \t]*(?:const[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)(?:[ \t]+[A-Za-z_][A-Za-z0-9_.]*)?[ \t]*=[ \t]*"(HIVE_[A-Z0-9_]+)"`)

// envVarLookupConstMarker is the case-sensitive substring an identifier must
// contain for envVarLookupConstPattern to treat its value as an env var name.
const envVarLookupConstMarker = "Env"

// envVarDocCellNamePattern matches one backticked ALLCAPS name.
var envVarDocCellNamePattern = regexp.MustCompile("`([A-Z][A-Z0-9_]{2,})`")

// TestEnvVarsDocDocumentsEveryLiteralLookup is the #22290 gate: the direction
// TestEnvVarsDocDocumentsOnlyRealVariables leaves open. A HIVE_* name read
// through a literal lookup in non-test Go under src/ must have a table row in
// src/docs/env-vars.md.
//
// It answers the #5407 objection by not trying to enumerate every variable.
// It collects names from exactly two literal shapes, os.Getenv/os.LookupEnv
// with a "HIVE_..." argument and an identifier containing "Env" bound to a
// "HIVE_..." literal, and follows no indirection (struct fields, injected
// getenv funcs, wrapper helpers). A name reached only by indirection is not
// checked, the same as before; a name it does collect is unambiguously an env
// var, so there are no look-alikes to excuse.
//
// Names that already lacked a row when the gate landed are grandfathered in
// envVarsUndocumentedBaseline, each with its justification. That list is a
// ratchet: an entry that gains a row or stops being read fails the test until
// it is deleted, the same way openapi_route_parity_test.go fails on stale
// exceptions, so the backlog can only shrink.
func TestEnvVarsDocDocumentsEveryLiteralLookup(t *testing.T) {
	documented := envVarsDocRowNames(t)
	if len(documented) == 0 {
		t.Fatalf("%s yielded no table-row variable names; the table format changed and this "+
			"gate is no longer reading it. Fix the parser, do not delete the test", envVarsDocPath)
	}

	read := literalEnvVarLookups(t)
	if len(read) == 0 {
		t.Fatalf("found no literal HIVE_* lookups under %s; the scan root or patterns are wrong "+
			"and this gate would vacuously pass", envVarLookupScanRoot)
	}

	var problems []string
	for name, file := range read {
		if documented[name] {
			continue
		}
		if _, ok := envVarsUndocumentedBaseline[name]; ok {
			continue
		}
		problems = append(problems, name+" is read in "+file+" but has no row in "+envVarsDocPath+
			": add one table row (| `"+name+"` | Required | Default | Purpose |) to the section "+
			"for the component that reads it, as \"Keeping this reference current\" in that file describes")
	}
	for name := range envVarsUndocumentedBaseline {
		switch {
		case documented[name]:
			problems = append(problems, name+" now has a row in "+envVarsDocPath+
				"; delete its entry from envVarsUndocumentedBaseline "+
				"(src/pkg/config/env_vars_doc_undocumented_baseline_test.go) so the ratchet tightens")
		case read[name] == "":
			problems = append(problems, name+" is no longer read by a literal lookup under src/; "+
				"delete its stale entry from envVarsUndocumentedBaseline "+
				"(src/pkg/config/env_vars_doc_undocumented_baseline_test.go)")
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("env var lookups and %s disagree (%d literal lookups, %d grandfathered, "+
			"%d problem(s)):\n  %s",
			envVarsDocPath, len(read), len(envVarsUndocumentedBaseline), len(problems),
			strings.Join(problems, "\n  "))
	}
}

// envVarsDocRowNames returns every backticked ALLCAPS name in the first cell
// of a markdown table row in env-vars.md. Unlike envVarDocRowPattern it also
// accepts rows that document several names in one cell
// (`HIVE_JEV_MODE`, `HIVE_JEV_ENDPOINT`), since each of those is documented.
func envVarsDocRowNames(t *testing.T) map[string]bool {
	t.Helper()

	raw, err := os.ReadFile(envVarsDocPath)
	if err != nil {
		t.Fatalf("reading %s: %v", envVarsDocPath, err)
	}
	names := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		first, _, ok := strings.Cut(line[1:], "|")
		if !ok {
			continue
		}
		for _, m := range envVarDocCellNamePattern.FindAllStringSubmatch(first, -1) {
			names[m[1]] = true
		}
	}
	return names
}

// literalEnvVarLookups maps each HIVE_* name found by the two literal
// patterns in non-test Go files under envVarLookupScanRoot to one file that
// reads it (the first in walk order), for failure messages.
func literalEnvVarLookups(t *testing.T) map[string]string {
	t.Helper()

	found := map[string]string{}
	scanRoot := func(root, labelPrefix string) {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				// A missing optional root (e.g. a trimmed checkout) must not
				// silently shrink the scan into a vacuous pass.
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if info.IsDir() {
				switch info.Name() {
				case ".git", "node_modules", "vendor", "testdata":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil
			}
			rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
			rel = labelPrefix + rel
			note := func(name string) {
				if _, ok := found[name]; !ok {
					found[name] = rel
				}
			}
			src := string(data)
			for _, m := range envVarLookupCallPattern.FindAllStringSubmatch(src, -1) {
				note(m[1])
			}
			for _, m := range envVarLookupConstPattern.FindAllStringSubmatch(src, -1) {
				if strings.Contains(m[1], envVarLookupConstMarker) {
					note(m[2])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scanning %s for env var lookups: %v", root, err)
		}
	}

	scanRoot(envVarLookupScanRoot, "src/")
	if dir := cruxModuleScanRoot(); dir != "" {
		scanRoot(dir, "github.com/hivecommons/crux/")
	}
	return found
}
