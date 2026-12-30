package policies

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	cveSweepBegin  = "<!-- cve-sweep:begin"
	cveSweepEnd    = "<!-- cve-sweep:end -->"
	cveSweepScript = "../../../bin/cve-sweep.py"
	// cveSweepIncomplete is the exit code for "not every answer is in".
	cveSweepIncomplete = 3
)

func cveSweepSection(t *testing.T, name, body string) string {
	t.Helper()
	start, end := strings.Index(body, cveSweepBegin), strings.Index(body, cveSweepEnd)
	if start < 0 || end < start {
		t.Fatalf("%s has no cve-sweep section", name)
	}
	return body[start:end]
}

// Sec-check runs as an in-pod agent at two levels and as a worker, from three
// prompts. What counts as a known vulnerability must be the same in all.
func TestSecCheckPromptsShareTheCVESweep(t *testing.T) {
	worker, err := os.ReadFile("../../deploy/clanker-producer/prompts/sec-check.md")
	if err != nil {
		t.Fatal(err)
	}
	section := cveSweepSection(t, "producer prompt", string(worker))
	for _, name := range []string{"sec-check-full.md", "sec-check-holdgated.md"} {
		_, body, ok := readPolicyPair(t, name)
		if !ok {
			continue
		}
		if cveSweepSection(t, name, body) != section {
			t.Errorf("the cve-sweep sections of %s and clanker-producer/prompts/sec-check.md differ; edit all three", name)
		}
		if !strings.Contains(body, `hive-cve-sweep --repos "$HIVE_REPOS"`) {
			t.Errorf("%s does not sweep every authorized repository", name)
		}
	}
	if !strings.Contains(string(worker), `--repos "@@REPOS@@"`) {
		t.Error("the producer prompt does not sweep every authorized repository")
	}
	if strings.Contains(string(worker), "your own knowledge") {
		t.Error("the producer prompt offers the model's memory as a source of CVEs")
	}
	for _, want := range []string{
		"**Your memory is not a source.**",
		"means unknown, not clean",
		"`DOWNLOAD` of a Go program",
		"| `IMAGE`", "| `TOOLCHAIN`", "| `VENDORED`", "| `UNLOCKED`", "| `EXCEPTION`", "| `SCANNER none`",
		"**Search first**, open and closed",
		"**Check the first fix.**",
		"**Fix by moving the package.**",
		"no upstream release carries the fix and the vulnerable code is shown not to be reachable",
		"limited to one file and one package version",
		"### Follow through",
		"### What stays private",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the cve-sweep section lost %q", want)
		}
	}
}

func gitCheckout(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func runCVESweep(t *testing.T, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("python3", append([]string{cveSweepScript}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatalf("run cve-sweep: %v", err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// Every kind of file that can carry a CVE must appear in the report: one the
// sweep drops is one no agent ever looks at.
func TestCVESweepReportsEveryKind(t *testing.T) {
	soon := time.Now().UTC().AddDate(0, 0, 3).Format(time.DateOnly)
	dir := gitCheckout(t, map[string]string{
		"go.mod":             "module example.com/m\n\ngo 1.24\n\nrequire (\n\texample.org/bad v1.0.0\n\texample.org/side v2.0.0 // indirect\n)\n",
		"package-lock.json":  `{"packages":{"":{},"node_modules/left":{"version":"1.2.3","dev":true}}}`,
		"Cargo.lock":         "[[package]]\nname = \"crab\"\nversion = \"0.1.0\"\nsource = \"registry+https://x\"\n",
		"uv.lock":            "[[package]]\nname = \"snake\"\nversion = \"3.0\"\nsource = { registry = \"https://pypi.org/simple\" }\n",
		"sub/pyproject.toml": "[project]\ndependencies = [\"x>1\"]\n",
		"Dockerfile":         "FROM alpine:3.1 AS base\nFROM base\nRUN base=\"https://dl.example.net/tool\"; \\\n    curl -fsSL \"$base\" -o /t\n",
		"vendor/a/a.go":      "package a\n",
		"osv-scanner.toml":   "[[IgnoredVulns]]\nid = \"GHSA-aaaa-bbbb-cccc\"\nignoreUntil = " + soon + "\nreason = \"x\"\n",
		".github/workflows/ci.yml": "jobs:\n  a:\n    steps:\n" +
			"      - uses: actions/checkout@0123456789012345678901234567890123456789 # v4.1.0\n" +
			"      - uses: acme/thing@main\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			pkg, fixed, bound := "example.org/bad", "1.0.1", ""
			switch id {
			case "GO-STD":
				pkg, fixed = "stdlib", "1.26.9"
			case "GHSA-old":
				pkg, fixed, bound = "example.org/side", "", "< 1.3.0"
			}
			events := []map[string]string{{"introduced": "0"}}
			if fixed != "" {
				events = append(events, map[string]string{"fixed": fixed})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-1"}, "summary": "a flaw",
				"affected": []any{map[string]any{
					"package":           map[string]string{"ecosystem": "Go", "name": pkg},
					"ranges":            []any{map[string]any{"type": "SEMVER", "events": events}},
					"database_specific": map[string]string{"last_known_affected_version_range": bound},
				}},
			})
			return
		}
		var body struct {
			Queries []struct {
				Package struct{ Name string }
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		results := make([]map[string]any, len(body.Queries))
		for i, q := range body.Queries {
			ids := map[string][]string{"example.org/bad": {"GHSA-one", "GO-one"}, "stdlib": {"GO-STD"}, "example.org/side": {"GHSA-old"}}[q.Package.Name]
			vulns := []map[string]string{}
			for _, id := range ids {
				vulns = append(vulns, map[string]string{"id": id})
			}
			results[i] = map[string]any{"vulns": vulns}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer osv.Close()

	out, code := runCVESweep(t, dir, "--osv", osv.URL)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"FINDING unknown Go example.org/bad 1.0.0 [CVE-2026-1 GHSA-one GO-one] fixed in 1.0.1",
		"go 1.24: 1 standard library advisories that no 1.24 release fixes",
		"IMAGE Dockerfile:1 alpine:3.1",
		"DOWNLOAD Dockerfile:3 https://dl.example.net/tool",
		"VENDORED vendor 1 files",
		"UNLOCKED sub/pyproject.toml dependencies and no lockfile",
		"UNLOCKED .github/workflows/ci.yml:5 action acme/thing@main names no release",
		"EXCEPTION osv-scanner.toml 1 expire " + soon + " EXPIRES IN",
		"SCANNER none",
		"GitHub Actions=1, Go=3, PyPI=1, crates.io=1, npm=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if strings.Contains(out, "example.org/side") {
		t.Error("a version above the advisory's last known affected range is reported")
	}
	if strings.Contains(out, "IMAGE Dockerfile:2") {
		t.Error("an earlier build stage is reported as an image")
	}
	if t.Failed() {
		t.Log(out)
	}
}

// No answer is not a clean result: a report without findings that exits 0
// would close the question for a database nobody reached.
func TestCVESweepDoesNotCallUnknownClean(t *testing.T) {
	dir := gitCheckout(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27.5\n"})
	down := httptest.NewServer(http.NotFoundHandler())
	defer down.Close()
	out, code := runCVESweep(t, dir, "--osv", down.URL)
	if code != cveSweepIncomplete || !strings.Contains(out, "OSV NOT ASKED") {
		t.Errorf("unreachable database: exit %d, want %d:\n%s", code, cveSweepIncomplete, out)
	}
}
