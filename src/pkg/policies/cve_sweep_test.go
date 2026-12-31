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
			t.Errorf("the cve-sweep sections of %s and clanker-producer/prompts/sec-check.md differ; edit all five", name)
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
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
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
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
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
		"go.mod":            "module example.com/m\n\ngo 1.24\n\nrequire (\n\texample.org/bad v1.0.0\n\texample.org/side v2.0.0 // indirect\n)\n",
		"package-lock.json": `{"packages":{"":{},"node_modules/left":{"version":"1.2.3","dev":true}}}`,
		"yarn.lock":         "# yarn lockfile v1\n\n'@scope/pkg@^1.0.0':\n  version \"1.2.3\"\n  resolved \"https://registry.npmjs.org/@scope/pkg/-/pkg-1.2.3.tgz#abc\"\n",
		"Cargo.lock":        "[[package]]\nname = \"crab\"\nversion = \"0.1.0\"\nsource = \"registry+https://x\"\n",
		"uv.lock":           "[[package]]\nname = \"snake\"\nversion = \"3.0\"\nsource = { registry = \"https://pypi.org/simple\" }\n",
		"sub/Gemfile":       "gem 'x'\n",
		"Dockerfile":        "FROM alpine:3.1 AS base\nFROM base\nRUN base=\"https://dl.example.net/tool\"; \\\n    curl -fsSL \"$base\" -o /t\n",
		".nvmrc":            "22.4.0\n",
		"vendor/a/a.go":     "package a\n",
		"osv-scanner.toml":  "[[IgnoredVulns]]\nid = \"GHSA-aaaa-bbbb-cccc\"\nignoreUntil = " + soon + "\nreason = \"x\"\n",
		".github/workflows/ci.yml": "jobs:\n  a:\n    steps:\n" +
			"      - uses: actions/checkout@0123456789012345678901234567890123456789 # v4.1.0\n" +
			"      - uses: acme/thing@main\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			pkg, fixed, bound, eco := "example.org/bad", "1.0.1", "", "Go"
			switch id {
			case "GO-STD":
				pkg, fixed = "stdlib", "1.26.9"
			case "GHSA-old":
				pkg, fixed, bound = "example.org/side", "", "< 1.3.0"
			case "GHSA-yarn":
				pkg, fixed, eco = "@scope/pkg", "1.2.4", "npm"
			}
			events := []map[string]string{{"introduced": "0"}}
			if fixed != "" {
				events = append(events, map[string]string{"fixed": fixed})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-1"}, "summary": "a flaw",
				"affected": []any{map[string]any{
					"package":           map[string]string{"ecosystem": eco, "name": pkg},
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
			ids := map[string][]string{"example.org/bad": {"GHSA-one", "GO-one"}, "stdlib": {"GO-STD"}, "example.org/side": {"GHSA-old"}, "@scope/pkg": {"GHSA-yarn"}}[q.Package.Name]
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
		"FINDING unknown npm @scope/pkg 1.2.3 [CVE-2026-1 GHSA-yarn] fixed in 1.2.4",
		"go 1.24: 1 standard library advisories that no 1.24 release fixes",
		"IMAGE Dockerfile:1 alpine:3.1",
		"DOWNLOAD Dockerfile:3 https://dl.example.net/tool",
		"TOOLCHAIN .nvmrc 22.4.0",
		"VENDORED vendor 1 files",
		"UNLOCKED sub/Gemfile dependencies and no lockfile",
		"UNLOCKED .github/workflows/ci.yml:5 action acme/thing@main names no release",
		"EXCEPTION osv-scanner.toml 1 expire " + soon + " EXPIRES IN",
		"SCANNER none",
		"GitHub Actions=1, Go=3, PyPI=1, crates.io=1, npm=2",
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

// An OSV record is third-party data: a null where a detail field belongs must
// cost the detail, not the finding and not the whole sweep.
func TestCVESweepToleratesNullDetailFields(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.24\n\nrequire example.org/bad v1.0.0\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": nil, "summary": nil, "details": nil,
				"affected": nil, "database_specific": nil,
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
			var vulns []map[string]string
			if q.Package.Name == "example.org/bad" {
				vulns = []map[string]string{{"id": "GHSA-one"}}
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
	if !strings.Contains(out, "FINDING unknown Go example.org/bad 1.0.0 [GHSA-one] fixed in NO FIX") {
		t.Errorf("a null detail field hid the finding:\n%s", out)
	}
	if strings.Contains(out, "OSV NOT ASKED") {
		t.Error("a null detail field read as a database the sweep could not ask")
	}
}

// A record shaped so oddly that no guard knows it must fail closed - the
// sweep says OSV was not asked and exits 3 - never a traceback and exit 1.
func TestCVESweepFailsClosedOnARecordItCannotParse(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.24\n\nrequire example.org/bad v1.0.0\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "affected": []any{nil}})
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
			var vulns []map[string]string
			if q.Package.Name == "example.org/bad" {
				vulns = []map[string]string{{"id": "GHSA-one"}}
			}
			results[i] = map[string]any{"vulns": vulns}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer osv.Close()

	out, code := runCVESweep(t, dir, "--osv", osv.URL)
	if code != cveSweepIncomplete || !strings.Contains(out, "OSV NOT ASKED") {
		t.Errorf("unparsable record: exit %d, want %d:\n%s", code, cveSweepIncomplete, out)
	}
	if strings.Contains(out, "Traceback") {
		t.Error("a malformed record crashed the sweep instead of failing closed")
	}
}

// A symlink committed to a repository can point anywhere in the container:
// the sweep must not read through one, whatever it is named after.
func TestCVESweepDoesNotReadSymlinks(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(target, []byte("SYMLINK-TARGET-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := gitCheckout(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.24\n"})
	for _, name := range []string{".nvmrc", "requirements.txt", "package-lock.json"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", dir, "add", "-A").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	out, code := runCVESweep(t, dir, "--inventory")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if strings.Contains(out, "SYMLINK-TARGET-CONTENT") {
		t.Error("the sweep read a file outside the checkout through a committed symlink")
	}
}

// Two owners can name a repository the same: one owner's fresh report must not
// be handed back as the other owner's sweep.
func TestCVESweepKeysAReportByOwnerAndName(t *testing.T) {
	root := t.TempDir()
	for _, repo := range []struct{ name, module string }{
		{"org1/tool", "example.org/one"},
		{"org2/tool", "example.org/two"},
	} {
		src := gitCheckout(t, map[string]string{
			"go.mod": "module example.com/m\n\ngo 1.24\n\nrequire " + repo.module + " v1.0.0\n",
		})
		if out, err := exec.Command("git", "-C", src,
			"-c", "user.email=sec-check@test", "-c", "user.name=sec-check",
			"commit", "-q", "-m", "init").CombinedOutput(); err != nil {
			t.Fatalf("git commit %s: %v\n%s", repo.name, err, out)
		}
		bare := filepath.Join(root, repo.name+".git")
		if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "clone", "-q", "--bare", src, bare).CombinedOutput(); err != nil {
			t.Fatalf("git clone --bare %s: %v\n%s", repo.name, err, out)
		}
	}
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-9"}, "summary": "a flaw",
				"affected": []any{map[string]any{
					"package": map[string]string{"ecosystem": "Go", "name": map[string]string{
						"GHSA-one": "example.org/one", "GHSA-two": "example.org/two"}[id]},
					"ranges": []any{map[string]any{"type": "SEMVER", "events": []any{map[string]string{"introduced": "0"}, map[string]string{"fixed": "1.0.1"}}}},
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
			var vulns []map[string]string
			if id, ok := map[string]string{"example.org/one": "GHSA-one", "example.org/two": "GHSA-two"}[q.Package.Name]; ok {
				vulns = []map[string]string{{"id": id}}
			}
			results[i] = map[string]any{"vulns": vulns}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer osv.Close()

	work := t.TempDir()
	out, code := runCVESweep(t, "--repos", "org1/tool,org2/tool", "--work", work,
		"--osv", osv.URL, "--origin", "file://"+root)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"SWEPT org1/tool", "SWEPT org2/tool",
		"FINDING unknown Go example.org/one 1.0.0",
		"FINDING unknown Go example.org/two 1.0.0",
		"COVERAGE: 2 of 2 repositories swept",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	// The saved report of each repository holds that repository's own finding,
	// not the other same-named repository's.
	for repo, module := range map[string]string{"org1/tool": "example.org/one", "org2/tool": "example.org/two"} {
		body, err := os.ReadFile(filepath.Join(work, filepath.FromSlash(repo)+".txt"))
		if err != nil {
			t.Fatalf("report of %s: %v", repo, err)
		}
		if !strings.Contains(string(body), module) {
			t.Errorf("the saved report of %s holds no finding of its own", repo)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
}

// A repository the sweep cannot clone is named NOT SWEPT, the sweep keeps
// going with the rest, the exit code says the answer is incomplete, and the
// failure is never remembered as a result: a failure must not read as clean.
func TestCVESweepNamesARepositoryItCouldNotClone(t *testing.T) {
	root := t.TempDir()
	src := gitCheckout(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.24\n"})
	if out, err := exec.Command("git", "-C", src,
		"-c", "user.email=sec-check@test", "-c", "user.name=sec-check",
		"commit", "-q", "-m", "init").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	// org/there clones from this bare repository; org/gone has no origin at all.
	bare := filepath.Join(root, "org", "there.git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "clone", "-q", "--bare", src, bare).CombinedOutput(); err != nil {
		t.Fatalf("git clone --bare: %v\n%s", err, out)
	}
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []struct {
				Package struct{ Name string }
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		results := make([]map[string]any, len(body.Queries))
		for i := range results {
			results[i] = map[string]any{"vulns": []map[string]string{}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer osv.Close()

	work := t.TempDir()
	out, code := runCVESweep(t, "--repos", "org/gone,org/there", "--work", work,
		"--osv", osv.URL, "--origin", "file://"+root)
	if code != cveSweepIncomplete {
		t.Errorf("exit %d, want %d:\n%s", code, cveSweepIncomplete, out)
	}
	for _, want := range []string{
		"NOT SWEPT org/gone",
		"SWEPT org/there",
		"COVERAGE: 1 of 2 repositories swept; NOT SWEPT: org/gone",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(work, "org", "gone.txt")); !os.IsNotExist(err) {
		t.Error("a repository that was not swept is remembered as swept")
	}
	if t.Failed() {
		t.Log(out)
	}
}

// A credential riding in a committed URL must not reach the report, whatever
// line of it quotes the URL: the report lands in the agent transcript, and a
// token echoed there is a leak. Both shapes a credential takes - the userinfo
// part and the query string (a presigned URL's signature, a ?token=) - and
// every note kind that quotes one: a download, a requirements line, a
// submodule URL.
func TestCVESweepRedactsACredentialBearingURL(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"Dockerfile": "FROM alpine:3.1\n" +
			"RUN curl -fsSL https://deploy:s3cret-pw@dl.example.net/tool -o /t\n" +
			"RUN curl -fsSL 'https://dl.example.net/tool2.bin?X-Amz-Signature=deadbeef&token=s3cret-qs' -o /t2\n",
		"requirements.txt": "--extra-index-url https://deploy:s3cret-ix@pypi.corp/simple?token=s3cret-ix\n",
		".gitmodules":      "[submodule \"private\"]\n\tpath = private\n\turl = https://deploy:s3cret-sub@github.com/corp/private.git?token=s3cret-sub\n",
	})
	out, code := runCVESweep(t, dir, "--inventory")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"DOWNLOAD Dockerfile:2 https://dl.example.net/tool",
		"DOWNLOAD Dockerfile:3 https://dl.example.net/tool2.bin?...",
		"UNLOCKED requirements.txt:1 not pinned: --extra-index-url https://pypi.corp/simple?...",
		"VENDORED .gitmodules submodule https://github.com/corp/private.git?...",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks the redacted line %q:\n%s", want, out)
		}
	}
	for _, leak := range []string{"s3cret-pw", "s3cret-qs", "deadbeef", "X-Amz-Signature", "s3cret-ix", "s3cret-sub"} {
		if strings.Contains(out, leak) {
			t.Errorf("a credential riding in a committed URL reached the report: %q", leak)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
}

// Input the sweep half understands must be named for a person to read, never
// dropped: an older lockfile format, an action pinned to a bare commit, an
// expiry no calendar has, and a requirements line that names no pinned version.
func TestCVESweepNamesWhatItCannotRead(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"pnpm-lock.yaml":   "lockfileVersion: 5.4\n\npackages:\n\n  /left/1.2.3:\n    dev: true\n",
		"osv-scanner.toml": "[[IgnoredVulns]]\nid = \"GHSA-aaaa-bbbb-cccc\"\nignoreUntil = 2027-02-31\nreason = \"x\"\n",
		"requirements.txt": "requests==2.31.0\n-e git+https://github.com/corp/private.git#egg=private\n--index-url https://pypi.example/simple\n",
		".github/workflows/ci.yml": "jobs:\n  a:\n    steps:\n" +
			"      - uses: acme/thing@0123456789012345678901234567890123456789\n",
	})
	out, code := runCVESweep(t, dir, "--inventory")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"UNLOCKED pnpm-lock.yaml no package found in it",
		"UNLOCKED requirements.txt:2 not pinned: -e git+https://github.com/corp/private.git?...",
		"UNLOCKED requirements.txt:3 not pinned: --index-url https://pypi.example/simple",
		"UNLOCKED .github/workflows/ci.yml:4 action acme/thing@012345678901 names no release",
		"EXCEPTION osv-scanner.toml 1 expire 2027-02-31 EXPIRED (not a real date)",
		"PACKAGES PyPI=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

// An exclude block's entries are indented exactly like a require block's, and
// an exclude names modules the build must not use: sweeping one would have the
// agent file a CVE for a version nobody builds.
func TestCVESweepDoesNotSweepGoModExcludes(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.24\n\nrequire (\n\texample.org/kept v1.0.0\n)\n\n" +
			"exclude (\n\texample.org/dropped v9.9.9\n)\n\nretract v0.0.1\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-2"}, "summary": "a flaw",
				"affected": []any{map[string]any{
					"package": map[string]string{"ecosystem": "Go", "name": id},
					"ranges":  []any{map[string]any{"type": "SEMVER", "events": []any{map[string]string{"introduced": "0"}, map[string]string{"fixed": "9.9.10"}}}},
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
			var vulns []map[string]string
			if q.Package.Name == "example.org/kept" || q.Package.Name == "example.org/dropped" {
				vulns = []map[string]string{{"id": q.Package.Name}}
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
	if !strings.Contains(out, "FINDING unknown Go example.org/kept 1.0.0") {
		t.Errorf("report lacks the required module's finding:\n%s", out)
	}
	if strings.Contains(out, "example.org/dropped") {
		t.Error("an excluded module was swept and reported as a finding")
	}
	if t.Failed() {
		t.Log(out)
	}
}

// A tracked file the sweep cannot read is named UNLOCKED and the sweep keeps
// going: one unreadable file must not cost the whole report, neither as a
// traceback with exit 1 nor as the whole repository turning NOT SWEPT.
func TestCVESweepNamesAFileItCannotRead(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"go.mod":           "module example.com/m\n\ngo 1.24\n\nrequire example.org/bad v1.0.0\n",
		"requirements.txt": "requests==2.31.0\n",
	})
	unreadable := filepath.Join(dir, "requirements.txt")
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	// A root user reads through chmod 000: the guard under test never fires.
	if f, err := os.Open(unreadable); err == nil {
		f.Close()
		if err := os.Chmod(unreadable, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Skip("running as root: an unreadable file cannot be simulated")
	}
	defer os.Chmod(unreadable, 0o600)
	out, code := runCVESweep(t, dir, "--inventory")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "UNLOCKED requirements.txt could not be read (PermissionError)") {
		t.Errorf("report lacks the unreadable file:\n%s", out)
	}
	if !strings.Contains(out, "PACKAGES Go=2") {
		t.Errorf("an unreadable file cost the rest of the sweep:\n%s", out)
	}
	if strings.Contains(out, "Traceback") {
		t.Error("an unreadable file crashed the sweep instead of being named")
	}
	if t.Failed() {
		t.Log(out)
	}
}

// A lockfile that pins a package to a git commit or a direct URL is supply
// chain the registry may not carry: the pin is swept at its recorded version
// and named for where it came from, never dropped without a word. The
// repository's own code (a path or virtual entry) is not a dependency.
func TestCVESweepSweepsGitAndURLPinnedPythonDeps(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"poetry.lock": "[[package]]\nname = \"left\"\nversion = \"1.2.3\"\nsource = { registry = \"https://pypi.org/simple\" }\n\n" +
			"[[package]]\nname = \"forked\"\nversion = \"2.0.0\"\nsource = { git = \"https://github.com/corp/forked#abcdef\" }\n\n" +
			"[[package]]\nname = \"wheeled\"\nversion = \"3.1.4\"\nsource = { url = \"https://dl.corp/wheeled-3.1.4-py3-none-any.whl\" }\n\n" +
			"[[package]]\nname = \"zz-own-code\"\nversion = \"0.0.1\"\nsource = { virtual = \".\" }\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-4"}, "summary": "a flaw",
				"affected": []any{map[string]any{
					"package": map[string]string{"ecosystem": "PyPI", "name": "forked"},
					"ranges":  []any{map[string]any{"type": "SEMVER", "events": []any{map[string]string{"introduced": "0"}, map[string]string{"fixed": "2.0.1"}}}},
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
			var vulns []map[string]string
			if q.Package.Name == "forked" {
				vulns = []map[string]string{{"id": "GHSA-git"}}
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
		"FINDING unknown PyPI forked 2.0.0 [CVE-2026-4 GHSA-git] fixed in 2.0.1",
		"    poetry.lock (git)",
		"PACKAGES PyPI=3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "UNLOCKED poetry.lock") {
		t.Error("a parsed lockfile was named as one the sweep cannot read")
	}
	if strings.Contains(out, "zz-own-code") {
		t.Error("the repository's own code was swept as a dependency")
	}
	if t.Failed() {
		t.Log(out)
	}
}

// GitHub's database closes some ranges only in a side field, and one advisory
// record can name the same package in several ecosystems: only a bound on the
// finding's own ecosystem may suppress it, or a same-named package elsewhere
// hides a real finding.
func TestCVESweepDoesNotLetAnotherEcosystemSuppressAFinding(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"requirements.txt": "flask==1.0\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-5"}, "summary": "a flaw",
				"affected": []any{
					map[string]any{
						"package": map[string]string{"ecosystem": "PyPI", "name": "flask"},
						"ranges":  []any{map[string]any{"type": "SEMVER", "events": []any{map[string]string{"introduced": "0"}, map[string]string{"fixed": "2.0"}}}},
					},
					map[string]any{
						"package":           map[string]string{"ecosystem": "npm", "name": "flask"},
						"database_specific": map[string]string{"last_known_affected_version_range": "< 0.5"},
					},
				},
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
			var vulns []map[string]string
			if q.Package.Name == "flask" {
				vulns = []map[string]string{{"id": "GHSA-cross"}}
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
	if !strings.Contains(out, "FINDING unknown PyPI flask 1.0") {
		t.Errorf("a same-named package in another ecosystem suppressed a real finding:\n%s", out)
	}
	if t.Failed() {
		t.Log(out)
	}
}

// The database answers a page at a time: an advisory on a later page is as
// real as one on the first, so every page token is followed.
func TestCVESweepFollowsEveryOSVAnswerPage(t *testing.T) {
	dir := gitCheckout(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.24\n\nrequire example.org/bad v1.0.0\n",
	})
	osv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/vulns/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "aliases": []string{"CVE-2026-6"}, "summary": "a flaw",
				"affected": []any{map[string]any{
					"package": map[string]string{"ecosystem": "Go", "name": "example.org/bad"},
					"ranges":  []any{map[string]any{"type": "SEMVER", "events": []any{map[string]string{"introduced": "0"}, map[string]string{"fixed": "1.0.1"}}}},
				}},
			})
			return
		}
		var body struct {
			Queries []struct {
				Package   struct{ Name string }
				PageToken string `json:"page_token"`
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		results := make([]map[string]any, len(body.Queries))
		for i, q := range body.Queries {
			var vulns []map[string]string
			next := ""
			if q.Package.Name == "example.org/bad" {
				if q.PageToken == "" {
					vulns, next = []map[string]string{{"id": "GHSA-page1"}}, "page2"
				} else {
					vulns = []map[string]string{{"id": "GHSA-page2"}}
				}
			}
			results[i] = map[string]any{"vulns": vulns, "next_page_token": next}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer osv.Close()

	out, code := runCVESweep(t, dir, "--osv", osv.URL)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{"GHSA-page1", "GHSA-page2"} {
		if !strings.Contains(out, want) {
			t.Errorf("an advisory on a later answer page was dropped (%q):\n%s", want, out)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
}
