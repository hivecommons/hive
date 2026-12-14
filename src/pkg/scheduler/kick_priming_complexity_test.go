package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/evidence/complexity"
)

// A reviewer or author kick carries the complexity delta of a fixture diff
// ahead of its own text (hivecommons/hive#21516).
func TestPrimeComplexityDeltaFixtureDiff(t *testing.T) {
	baseDir, headDir := t.TempDir(), t.TempDir()
	write := func(dir, body string) {
		p := filepath.Join(dir, "pkg", "a", "a.go")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(baseDir, "package a\n\nfunc F(x int) int {\n\tif x > 0 {\n\t\treturn 1\n\t}\n\treturn 0\n}\n")
	write(headDir, "package a\n\nfunc F(x int) int {\n\tif x > 0 && x < 9 {\n\t\treturn 1\n\t}\n\treturn 0\n}\n")
	d := complexity.ComputeDelta(context.Background(), baseDir, headDir, []string{"pkg/a/a.go"}, 2, nil)

	const kick = "Review PR o/r#7 at head h1."
	got := PrimeComplexityDelta(kick, &d)
	if !strings.HasSuffix(got, kick) {
		t.Fatalf("kick text not kept at the end:\n%s", got)
	}
	for _, want := range []string{
		"## Complexity delta (advisory)",
		"Advisory only: nothing blocks on it.",
		"- Max cyclomatic: 2 -> 3 (+1)",
		"- Functions over threshold: +1",
		"- Static warnings: not measured (static analysis is off)",
		"- Crossed the threshold: pkg/a/a.go F (cyclomatic 3)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("primed kick missing %q:\n%s", want, got)
		}
	}
}

func TestPrimeComplexityDeltaWithoutDelta(t *testing.T) {
	const kick = "Address the review on o/r#7."
	if got := PrimeComplexityDelta(kick, nil); got != kick {
		t.Fatalf("nil delta changed the kick: %q", got)
	}
	if got := PrimeComplexityDelta(kick, &complexity.Delta{Threshold: 15}); got != kick {
		t.Fatalf("delta with no measured files changed the kick: %q", got)
	}
}
