package complexity

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// deltaFixture is a PR diff over pkg/a: F gains a branch and crosses the
// threshold, H is new and over it, K arrives in an added file, and R leaves
// with a removed file. The test file and non-Go paths are not measured.
func deltaFixture(t *testing.T) (baseDir, headDir string, touched []string) {
	t.Helper()
	baseDir, headDir = t.TempDir(), t.TempDir()
	writeFile(t, baseDir, "pkg/a/a.go", `package a

func F(x int) int {
	if x > 0 {
		return 1
	}
	return 0
}

func G() {}
`)
	writeFile(t, baseDir, "pkg/a/c.go", `package a

func R(x int) {
	if x > 0 {
	}
	if x > 1 {
	}
}
`)
	writeFile(t, headDir, "pkg/a/a.go", `package a

func F(x int) int {
	if x > 0 {
		return 1
	}
	if x < -1 {
		return 2
	}
	return 0
}

func G() {}

func H(x int) int {
	if x > 0 || x < -5 {
		return 1
	}
	return 0
}
`)
	writeFile(t, headDir, "pkg/a/b.go", "package a\n\nfunc K() {}\n")
	touched = TouchedGoFiles([]string{"pkg/a/a.go", "pkg/a/b.go", "pkg/a/c.go", "pkg/a/a_test.go", "README.md", "vendor/x/y.go", "pkg/a/a.go"})
	return baseDir, headDir, touched
}

func TestTouchedGoFiles(t *testing.T) {
	_, _, touched := deltaFixture(t)
	want := []string{"pkg/a/a.go", "pkg/a/b.go", "pkg/a/c.go"}
	if !reflect.DeepEqual(touched, want) {
		t.Fatalf("TouchedGoFiles = %v, want %v", touched, want)
	}
}

func TestComputeDeltaFixtureDiff(t *testing.T) {
	baseDir, headDir, touched := deltaFixture(t)
	vet := Analyzer{Tool: "go vet", Run: func(_ context.Context, dir string) (string, error) {
		if dir == baseDir {
			return "# example.com/a\npkg/a/a.go:3:2: base finding\nother/z.go:1:1: untouched file\n", nil
		}
		return "pkg/a/a.go:3:2: still there\npkg/a/a.go:12:1: new finding\n./pkg/a/b.go:3:1: added file finding\nother/z.go:1:1: untouched file\n", nil
	}}
	missing := Analyzer{Tool: "staticcheck", Run: func(context.Context, string) (string, error) {
		return "", ErrAnalyzerUnavailable
	}}
	d := ComputeDelta(context.Background(), baseDir, headDir, touched, 2, []Analyzer{vet, missing})

	if d.Threshold != 2 || d.Files != 3 {
		t.Fatalf("threshold/files = %d/%d, want 2/3", d.Threshold, d.Files)
	}
	if d.BaseMaxCyclo != 3 || d.HeadMaxCyclo != 3 || d.MaxCycloDelta != 0 {
		t.Fatalf("max cyclomatic base/head/delta = %d/%d/%d, want 3/3/0", d.BaseMaxCyclo, d.HeadMaxCyclo, d.MaxCycloDelta)
	}
	// Base: R over the threshold. Head: F and H. R's removal offsets one.
	if d.OverThresholdDelta != 1 {
		t.Fatalf("over-threshold delta = %d, want 1", d.OverThresholdDelta)
	}
	wantCrossed := []Function{{File: "pkg/a/a.go", Name: "F", Cyclo: 3}, {File: "pkg/a/a.go", Name: "H", Cyclo: 3}}
	if !reflect.DeepEqual(d.Crossed, wantCrossed) {
		t.Fatalf("crossed = %+v, want %+v", d.Crossed, wantCrossed)
	}
	if d.WarningsDelta == nil || *d.WarningsDelta != 2 {
		t.Fatalf("warnings delta = %v, want 2", d.WarningsDelta)
	}
	if want := map[string]int{"go vet": 2}; !reflect.DeepEqual(d.WarningsDeltaByTool, want) {
		t.Fatalf("warnings by tool = %v, want %v (an unavailable tool is left out)", d.WarningsDeltaByTool, want)
	}

	section := d.Section()
	for _, want := range []string{
		"## Complexity delta (advisory)",
		"3 touched Go files, cyclomatic threshold 2",
		"Advisory only: nothing blocks on it.",
		"- Max cyclomatic: 3 -> 3 (+0)",
		"- Functions over threshold: +1",
		"- Static warnings: +2 (go vet +2)",
		"- Crossed the threshold: pkg/a/a.go F (cyclomatic 3)",
		"- Crossed the threshold: pkg/a/a.go H (cyclomatic 3)",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("section missing %q:\n%s", want, section)
		}
	}
}

func TestComputeDeltaWithoutAnalyzers(t *testing.T) {
	baseDir, headDir, touched := deltaFixture(t)
	d := ComputeDelta(context.Background(), baseDir, headDir, touched, 0, nil)
	if d.Threshold != DefaultThreshold {
		t.Fatalf("threshold = %d, want default %d", d.Threshold, DefaultThreshold)
	}
	if d.OverThresholdDelta != 0 || len(d.Crossed) != 0 {
		t.Fatalf("nothing crosses the default threshold, got delta %d crossed %v", d.OverThresholdDelta, d.Crossed)
	}
	if d.WarningsDelta != nil || d.WarningsDeltaByTool != nil {
		t.Fatalf("no analyzer ran, want nil warnings, got %v %v", d.WarningsDelta, d.WarningsDeltaByTool)
	}
	if section := d.Section(); !strings.Contains(section, "- Static warnings: not measured (static analysis is off)") {
		t.Fatalf("section should say warnings were not measured:\n%s", section)
	}
}

func TestDeltaSectionEmpty(t *testing.T) {
	var d *Delta
	if got := d.Section(); got != "" {
		t.Fatalf("nil delta section = %q, want empty", got)
	}
	if got := (&Delta{Threshold: 15}).Section(); got != "" {
		t.Fatalf("no-files delta section = %q, want empty", got)
	}
}

func TestCountFindingsIn(t *testing.T) {
	out := "src/pkg/a/a.go:1:2: rooted\npkg/a/a.go:3:4: module-relative\n./c.go:5:6: other file\npkg/b/b.go:1:1: untouched\nnot a diagnostic\n"
	if got := CountFindingsIn(out, []string{"pkg/a/a.go"}); got != 2 {
		t.Fatalf("CountFindingsIn = %d, want 2", got)
	}
}

func TestUntrustedToolEnvWithholdsHostEnvironment(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	t.Setenv("HTTPS_PROXY", "http://user:pw@proxy.example")
	t.Setenv("GOPROXY", "https://proxy.example")
	home := t.TempDir()
	env := "\n" + strings.Join(untrustedToolEnv(home), "\n") + "\n"
	for _, banned := range []string{"GITHUB_TOKEN", "secret", "user:pw"} {
		if strings.Contains(env, banned) {
			t.Errorf("environment leaks %q", banned)
		}
	}
	for _, want := range []string{"\nHOME=" + home + "\n", "\nGOPROXY=https://proxy.example\n", "\nGOWORK=off\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("environment missing %q", want)
		}
	}
}

// UntrustedAnalyzers runs the same tools as DefaultAnalyzers, and its
// environment falls back to default Go paths under the host's HOME, never
// under the empty one.
func TestUntrustedAnalyzers(t *testing.T) {
	host := t.TempDir()
	t.Setenv("HOME", host)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("GOPATH", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOCACHE", "")
	home := t.TempDir()
	env := strings.Join(untrustedToolEnv(home), "\n")
	if want := "GOPATH=" + filepath.Join(host, "go"); !strings.Contains(env, want) {
		t.Errorf("environment missing %q:\n%s", want, env)
	}

	analyzers := UntrustedAnalyzers(home)
	if len(analyzers) != len(DefaultAnalyzers()) {
		t.Fatalf("analyzers = %d, want %d", len(analyzers), len(DefaultAnalyzers()))
	}
	for i, a := range analyzers {
		if a.Tool != DefaultAnalyzers()[i].Tool {
			t.Errorf("tool %d = %q", i, a.Tool)
		}
		// A checkout without a go.mod (or a missing binary) is an error.
		if _, err := a.Run(context.Background(), t.TempDir()); err == nil {
			t.Errorf("%s: want an error on an empty checkout", a.Tool)
		}
	}
}
