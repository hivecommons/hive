package testutil

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The wire-contract ratchet (hivecommons/hive#28450).
//
// A wire contract is a literal two packages must agree on — an X-Hive-* HTTP
// header name, a /data/... file path, a runtime path under /tmp/.hive-*
// or /var/run/hive* (hivecommons/hive#28606), or a claim-marker comment
// literal such as "<!-- hive:claim" (hivecommons/hive#29271) — where one side
// writes it and the other reads it back. When each side re-declares the literal privately,
// every test on each side exercises only its own copy, so a rename on one
// side is CI-green and the miss surfaces at runtime as silent data loss or a
// fail-closed outage (skins refusing to install, relayed webhooks rejected,
// App auth dead, evidence panels reading "not recorded"). The import
// boundary ratchets govern Go imports, not literals; this test governs the
// literals.
//
// The rule: the same wire-contract string literal may not appear in
// non-test Go sources in more than one package, unless either
//
//   - every occurrence carries a "mirrors <pkg>" comment convention (the
//     word "mirror" on the literal's own line or the line above) naming the
//     other side it must not drift from, or
//   - the literal is listed in wire_contract_allowlist.txt beside this test,
//     the checked-in baseline of hand-copies this ratchet started from.
//
// The allowlist only tightens: converting a baseline entry to a shared
// constant (the SkinSigHeader pattern in pkg/spoke, internal/wirecontract,
// crux/metricscache) removes it from the list in the same PR; a new
// hand-copied contract fails here and must be shared, mirrored, or justified
// in review by adding it to the list. Stale entries — a literal that is no
// longer multi-package — fail too, so the baseline cannot outlive the
// hand-copies it names. The one exception is the v7 line, which has no
// src/crux: Crux is the external github.com/hivecommons/crux module there, so
// an entry whose other copy is in Crux looks stale. The list is maintained on
// v6, which has both sides, and v7 takes it unchanged through the forward
// merge, so v7 only logs those entries.
//
// Test files are out of scope: they pin behaviour, not package coupling,
// and several suites deliberately fake the far side. The scan covers both
// Go modules under src/ (the root module and the nested Crux module, whose
// cross-module contracts are exactly why the mirrors convention exists).
// Files that do not parse are skipped: they are in no build, so a literal in
// them is in no wire contract either.

const wireContractAllowlistFile = "wire_contract_allowlist.txt"

var (
	wireContractRoot = filepath.Join("..", "..")
	// wireContractHeaderRE matches the hive's HTTP header namespace. Anything
	// the browser, the Ingress, the hub or a spoke sets with this prefix is a
	// wire contract by construction.
	wireContractHeaderRE = regexp.MustCompile(`^X-Hive-[A-Za-z0-9-]+$`)
	// wireContractPathRE matches absolute file paths under the spoke's
	// persistent /data volume, including extension-less files (hive-id,
	// copilot-user-token) and dot-directories (.hive).
	wireContractPathRE = regexp.MustCompile(`^/data(/[A-Za-z0-9._-]+)+$`)
	// wireContractTmpRE matches the per-agent enforcement files and globs
	// under /tmp/.hive-* (the mode/caps files crux/agent writes and
	// crux/proxy reads, hivecommons/hive#28606), including bare prefixes
	// such as "/tmp/.hive-mode-" and globs such as "/tmp/.hive-caps-*".
	wireContractTmpRE = regexp.MustCompile(`^/tmp/\.hive-[A-Za-z0-9._*-]*(/[A-Za-z0-9._*-]+)*$`)
	// wireContractRunRE matches the container's runtime volumes:
	// /var/run/hive (uid map, ttyd socket) and /var/run/hive-<name>
	// (hive-metrics request spools, token caches, work files; hive-quorum).
	wireContractRunRE = regexp.MustCompile(`^/var/run/hive(-[A-Za-z0-9._-]+)?(/[A-Za-z0-9._-]+)*$`)
	// wireContractClaimMarkerRE matches the claim-marker comment literals
	// that carry issue claims between packages (hivecommons/hive#29271):
	// `<!-- <prefix>` openers whose name contains "claim", such as
	// "<!-- hive:claim", the legacy "<!-- hive-claim:" and
	// "<!-- contributor-claim:", with or without their trailing colon, and
	// whole markers such as "<!-- hive:issue-claim-ledger -->". One side
	// writes the comment and another scans issue bodies for it, so a
	// hand-copy that drifts silently releases or strands a live claim.
	wireContractClaimMarkerRE = regexp.MustCompile(`^<!-- [a-z][a-z0-9:-]*claim[a-z0-9-]*:?( -->)?$`)
)

// wireContractLiteral reports whether value is in one of the literal
// classes the ratchet governs.
func wireContractLiteral(value string) bool {
	return wireContractHeaderRE.MatchString(value) ||
		wireContractPathRE.MatchString(value) ||
		wireContractTmpRE.MatchString(value) ||
		wireContractRunRE.MatchString(value) ||
		wireContractClaimMarkerRE.MatchString(value)
}

// wireContractOccurrence is one string-literal appearance of a contract.
type wireContractOccurrence struct {
	dir    string // package directory, relative to the scan root
	file   string // path relative to the scan root
	line   int
	pinned bool // a "mirrors" comment covers this occurrence
}

// wireContractScan is the result of scanning one tree.
type wireContractScan struct {
	// violations: multi-package literals that are neither allowlisted nor
	// fully mirrored. Keyed by literal.
	violations map[string][]wireContractOccurrence
	// staleAllowlist: allowlist entries that no longer match a multi-package
	// literal (or never matched the scan patterns at all).
	staleAllowlist []string
	// scannedFiles is the number of non-test .go files parsed.
	scannedFiles int
}

// scanWireContracts parses every non-test .go file under root and groups the
// wire-contract literals it finds by package directory.
func scanWireContracts(t *testing.T, root string, allowlist map[string]bool) wireContractScan {
	t.Helper()

	byLiteral := map[string][]wireContractOccurrence{}
	scanned := 0
	err := filepath.WalkDir(root, ratchetWalk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			// Not in any build (a fixture, a template, a work-in-progress):
			// not in any wire contract either.
			return nil
		}
		scanned++
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			rel = path
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		lines := strings.Split(string(src), "\n")
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if !wireContractLiteral(value) {
				return true
			}
			line := fset.Position(lit.Pos()).Line
			byLiteral[value] = append(byLiteral[value], wireContractOccurrence{
				dir:    dir,
				file:   filepath.ToSlash(rel),
				line:   line,
				pinned: wireContractLineMirrored(lines, line),
			})
			return true
		})
		return nil
	}))
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}

	scan := wireContractScan{
		violations:     map[string][]wireContractOccurrence{},
		scannedFiles:   scanned,
		staleAllowlist: nil,
	}
	multi := map[string]bool{}
	for literal, occurrences := range byLiteral {
		dirs := map[string]bool{}
		for _, occ := range occurrences {
			dirs[occ.dir] = true
		}
		if len(dirs) < 2 {
			continue
		}
		multi[literal] = true
		if allowlist[literal] {
			continue
		}
		pinned := true
		for _, occ := range occurrences {
			if !occ.pinned {
				pinned = false
				break
			}
		}
		if pinned {
			continue
		}
		scan.violations[literal] = occurrences
	}
	for literal := range allowlist {
		if !multi[literal] {
			scan.staleAllowlist = append(scan.staleAllowlist, literal)
		}
	}
	sort.Strings(scan.staleAllowlist)
	return scan
}

// wireContractLineMirrored reports whether the literal on 1-based line is
// covered by the "mirrors <pkg>" comment convention: the word "mirror" on
// its own line or the line above (a doc comment, a trailing comment, or the
// declaration line itself).
func wireContractLineMirrored(lines []string, line int) bool {
	covered := func(text string) bool {
		return strings.Contains(strings.ToLower(text), "mirror")
	}
	if line >= 1 && line <= len(lines) && covered(lines[line-1]) {
		return true
	}
	return line >= 2 && line-2 < len(lines) && covered(lines[line-2])
}

// readWireContractAllowlist loads the baseline entries. Every entry must
// match one of the scan patterns, so a typo cannot silently widen the gate.
func readWireContractAllowlist(t *testing.T, path string) map[string]bool {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	allowlist := map[string]bool{}
	for i, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		for _, marker := range []string{"#", "//"} {
			if idx := strings.Index(line, marker); idx >= 0 {
				line = strings.TrimSpace(line[:idx])
			}
		}
		if line == "" {
			continue
		}
		if !wireContractLiteral(line) {
			t.Fatalf("%s:%d: allowlist entry %q must be an X-Hive-* header, a /data/..., /tmp/.hive-* or /var/run/hive* path literal, or a claim-marker comment literal", path, i+1, line)
		}
		if allowlist[line] {
			t.Fatalf("%s:%d: duplicate allowlist entry %q", path, i+1, line)
		}
		allowlist[line] = true
	}
	return allowlist
}

// TestWireContractRatchet is the gate over the real source tree.
func TestWireContractRatchet(t *testing.T) {
	allowlist := readWireContractAllowlist(t, wireContractAllowlistFile)
	scan := scanWireContracts(t, wireContractRoot, allowlist)
	if scan.scannedFiles == 0 {
		t.Fatalf("no non-test .go files scanned under %s — is the test running from src/internal/testutil?", wireContractRoot)
	}

	var b strings.Builder
	for _, literal := range sortedKeys(scan.violations) {
		occurrences := scan.violations[literal]
		fmt.Fprintf(&b, "wire contract %q is declared in %d packages:\n", literal, countDirs(occurrences))
		for _, occ := range occurrences {
			fmt.Fprintf(&b, "  - %s:%d\n", occ.file, occ.line)
		}
		b.WriteString("  Share one constant (the SkinSigHeader pattern), mirror the other side with a\n" +
			"  \"mirrors <pkg>\" comment on every occurrence, or justify the hand-copy in\n" +
			"  internal/testutil/wire_contract_allowlist.txt.\n")
	}
	if _, err := os.Stat(filepath.Join(wireContractRoot, "crux")); os.IsNotExist(err) {
		t.Logf("no src/crux on this line; allowlist entries not checked for staleness: %v", scan.staleAllowlist)
	} else if len(scan.staleAllowlist) > 0 {
		fmt.Fprintf(&b, "internal/testutil/wire_contract_allowlist.txt contains entries that are no longer\n"+
			"multi-package; remove them so the ratchet tightens:\n")
		for _, literal := range scan.staleAllowlist {
			fmt.Fprintf(&b, "  - %s\n", literal)
		}
	}
	if b.Len() > 0 {
		t.Fatal(strings.TrimSpace(b.String()))
	}
}

// The fixtures below pin the gate's own logic on a throwaway tree, so the
// ratchet cannot silently stop catching hand-copies.

// writeWireContractFixture writes a two-package tree under root: package a
// (the writer) and package b (the reader), each with one occurrence of
// literal, optionally carrying a mirrors comment.
func writeWireContractFixture(t *testing.T, root, literal string, mirrorA, mirrorB bool) {
	t.Helper()
	write := func(pkg, name string, mirror bool) {
		dir := filepath.Join(root, pkg)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		comment := ""
		if mirror {
			comment = "// mirrors the other side\n"
		}
		src := "package " + pkg + "\n\n" + comment + "const h = " + strconv.Quote(literal) + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "a.go", mirrorA)
	write("b", "b.go", mirrorB)
}

// TestWireContractScanDetectsHandCopiedLiteral: the same literal in two
// packages, unpinned and unlisted, is a violation.
func TestWireContractScanDetectsHandCopiedLiteral(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "X-Hive-Test-Contract", false, false)

	scan := scanWireContracts(t, root, map[string]bool{})
	occurrences, ok := scan.violations["X-Hive-Test-Contract"]
	if !ok {
		t.Fatal("hand-copied X-Hive-Test-Contract must be a violation")
	}
	if len(occurrences) != 2 {
		t.Fatalf("violations for the literal = %d occurrences, want 2", len(occurrences))
	}
	if len(scan.staleAllowlist) != 0 {
		t.Fatalf("staleAllowlist = %v, want none", scan.staleAllowlist)
	}
}

// TestWireContractScanDetectsHandCopiedPath: a /data path literal is scanned
// with the same rule as a header.
func TestWireContractScanDetectsHandCopiedPath(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "/data/test-contract.json", false, false)

	scan := scanWireContracts(t, root, map[string]bool{})
	if _, ok := scan.violations["/data/test-contract.json"]; !ok {
		t.Fatal("hand-copied /data/test-contract.json must be a violation")
	}
}

// TestWireContractScanDetectsHandCopiedRuntimePaths: /tmp/.hive-* and
// /var/run/hive* literals are scanned with the same rule
// (hivecommons/hive#28606) — the mode-file prefix crux/proxy once
// hand-copied from crux/agent is the case this class exists for.
func TestWireContractScanDetectsHandCopiedRuntimePaths(t *testing.T) {
	for _, literal := range []string{
		"/tmp/.hive-mode-",
		"/tmp/.hive-caps-*",
		"/var/run/hive/uid-map.json",
		"/var/run/hive-metrics",
		"/var/run/hive-metrics/agent-tokens",
	} {
		t.Run(literal, func(t *testing.T) {
			root := t.TempDir()
			writeWireContractFixture(t, root, literal, false, false)
			scan := scanWireContracts(t, root, map[string]bool{})
			if _, ok := scan.violations[literal]; !ok {
				t.Fatalf("hand-copied %s must be a violation", literal)
			}
		})
	}
}

// TestWireContractScanDetectsHandCopiedClaimMarkers: claim-marker comment
// literals are scanned with the same rule (hivecommons/hive#29271) — the
// hub and dashboard once hand-copied issueclaim.MarkerPrefix, and
// contributorqueue and hivelitequeue each declared the contributor-claim
// prefix.
func TestWireContractScanDetectsHandCopiedClaimMarkers(t *testing.T) {
	for _, literal := range []string{
		"<!-- hive:claim",
		"<!-- hive-claim:",
		"<!-- hive-claim",
		"<!-- contributor-claim:",
		"<!-- hive:issue-claim-ledger -->",
	} {
		t.Run(literal, func(t *testing.T) {
			root := t.TempDir()
			writeWireContractFixture(t, root, literal, false, false)
			scan := scanWireContracts(t, root, map[string]bool{})
			if _, ok := scan.violations[literal]; !ok {
				t.Fatalf("hand-copied %s must be a violation", literal)
			}
		})
	}
}

// TestWireContractClaimMarkerClass: the claim-marker class does not swallow
// other HTML comments or rendered markers carrying a record.
func TestWireContractClaimMarkerClass(t *testing.T) {
	for _, value := range []string{"<!--", "<!-- -->", "<!-- hive:blocked-on", "<!-- contributor-hive-lite-reported:", "<!-- hive:claim who=x -->", "hive:claim", "<!--hive:claim"} {
		if wireContractLiteral(value) {
			t.Errorf("wireContractLiteral(%q) = true, want false", value)
		}
	}
}

// TestWireContractLiteralClasses: the runtime path classes do not swallow
// neighbouring paths that are no hive contract.
func TestWireContractLiteralClasses(t *testing.T) {
	for _, value := range []string{"/tmp", "/tmp/hive-mode-x", "/tmp/.hivemind", "/var/run", "/var/run/hivemind", "/var/run/docker.sock", "/var/run/hive-"} {
		if wireContractLiteral(value) {
			t.Errorf("wireContractLiteral(%q) = true, want false", value)
		}
	}
}

// TestWireContractScanAcceptsSinglePackageDeclaration: a literal declared in
// one package only — the shared-constant pattern — is not a violation.
func TestWireContractScanAcceptsSinglePackageDeclaration(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "X-Hive-Test-Contract", false, false)
	if err := os.RemoveAll(filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}

	scan := scanWireContracts(t, root, map[string]bool{})
	if len(scan.violations) != 0 {
		t.Fatalf("violations = %v, want none", scan.violations)
	}
}

// TestWireContractScanAcceptsMirroredContract: a literal whose every
// occurrence carries the mirrors comment convention is pinned, not a
// violation — the escape hatch for cross-module contracts that cannot share
// a constant.
func TestWireContractScanAcceptsMirroredContract(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "X-Hive-Test-Contract", true, true)

	scan := scanWireContracts(t, root, map[string]bool{})
	if len(scan.violations) != 0 {
		t.Fatalf("violations = %v, want none: a fully mirrored contract is pinned", scan.violations)
	}
}

// TestWireContractScanRequiresBothSidesMirrored: a mirrors comment on one
// side only leaves the pair unpinned.
func TestWireContractScanRequiresBothSidesMirrored(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "X-Hive-Test-Contract", true, false)

	scan := scanWireContracts(t, root, map[string]bool{})
	if _, ok := scan.violations["X-Hive-Test-Contract"]; !ok {
		t.Fatal("a contract mirrored on one side only must stay a violation")
	}
}

// TestWireContractScanHonoursAllowlist: a listed literal is exempt, and a
// listed literal that is no longer multi-package is stale.
func TestWireContractScanHonoursAllowlist(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "X-Hive-Test-Contract", false, false)

	scan := scanWireContracts(t, root, map[string]bool{"X-Hive-Test-Contract": true})
	if len(scan.violations) != 0 {
		t.Fatalf("violations = %v, want none: the allowlist exempts the literal", scan.violations)
	}

	// Drop the second package: the allowlist entry must become stale.
	if err := os.RemoveAll(filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	scan = scanWireContracts(t, root, map[string]bool{"X-Hive-Test-Contract": true})
	if len(scan.violations) != 0 {
		t.Fatalf("violations = %v, want none", scan.violations)
	}
	if len(scan.staleAllowlist) != 1 || scan.staleAllowlist[0] != "X-Hive-Test-Contract" {
		t.Fatalf("staleAllowlist = %v, want [X-Hive-Test-Contract]", scan.staleAllowlist)
	}
}

// TestWireContractScanIgnoresTestFiles: _test.go files are not part of the
// package coupling the gate measures.
func TestWireContractScanIgnoresTestFiles(t *testing.T) {
	root := t.TempDir()
	writeWireContractFixture(t, root, "X-Hive-Test-Contract", false, false)
	if err := os.Rename(filepath.Join(root, "b", "b.go"), filepath.Join(root, "b", "b_test.go")); err != nil {
		t.Fatal(err)
	}

	scan := scanWireContracts(t, root, map[string]bool{})
	if len(scan.violations) != 0 {
		t.Fatalf("violations = %v, want none: test files are out of scope", scan.violations)
	}
}

func sortedKeys(m map[string][]wireContractOccurrence) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func countDirs(occurrences []wireContractOccurrence) int {
	dirs := map[string]bool{}
	for _, occ := range occurrences {
		dirs[occ.dir] = true
	}
	return len(dirs)
}
