package scheduler

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/knowledge"
)

// A hivecommons/forager review kick touching the hivectl client carries the
// shipped "check hivectl calls against the real hivectl" entry
// (hivecommons/hive#24804).
func TestPrimeReviewKick_ForagerHivectlEntry(t *testing.T) {
	dir := t.TempDir()
	// Exercise the shipped entry, not a second copy of its frontmatter.
	const name = "forager-hivectl-real-interface.md"
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "knowledge", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := knowledge.NewFileStore(dir, "hive-repo-knowledge", logger)
	if err != nil {
		t.Fatal(err)
	}
	s := newScheduler()
	p := knowledge.NewPrimer(nil, knowledge.PrimerConfig{MaxFacts: 25, MaxBytes: 4096}, logger)
	p.AddFileStore("hive-repo-knowledge", store, knowledge.LayerProject)

	msg := KickMessage{Agent: "reviewer", Message: "Review hivecommons/forager#68"}
	files := func(paths ...string) func() ([]string, bool) {
		return func() ([]string, bool) { return paths, true }
	}
	const want = "check every hivectl call against the real hivectl"

	// No primer: the PR's files are not read and the kick is unchanged.
	read := false
	if got := s.PrimeReviewKick(msg, "hivecommons/forager", 68, func() ([]string, bool) { read = true; return nil, true }); got.Message != msg.Message || read {
		t.Fatalf("PrimeReviewKick without a primer changed the kick or read files (read=%v): %q", read, got.Message)
	}

	s.SetPrimer(p)
	got := s.PrimeReviewKick(msg, "hivecommons/forager", 68, files("crates/forager-core/src/hive/hivectl.rs"))
	for _, w := range []string{"# Relevant Knowledge", want, "is a blocker"} {
		if !strings.Contains(got.Message, w) {
			t.Errorf("review kick touching hivectl.rs is missing %q:\n%s", w, got.Message)
		}
	}
	if !strings.HasSuffix(got.Message, msg.Message) || got.Agent != msg.Agent {
		t.Fatalf("priming changed the review instructions or agent: %+v", got)
	}
	if got := s.PrimeReviewKick(msg, "hivecommons/forager", 68, files("src-tauri/src/setup/join.rs")); !strings.Contains(got.Message, want) {
		t.Error("review kick touching src-tauri/src/setup is missing the hivectl entry")
	}
	if got := s.PrimeReviewKick(msg, "hivecommons/forager", 68, files("README.md")); strings.Contains(got.Message, want) {
		t.Error("hivectl entry primed for a PR that touches none of its paths")
	}
	if got := s.PrimeReviewKick(msg, "hivecommons/forager", 68, func() ([]string, bool) { return nil, false }); got.Message != msg.Message {
		t.Error("unknown changed files changed the kick")
	}
}
