package reviewfeedback

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The agent a kick went to is remembered, survives a restart, is matched
// case-insensitively, and stops counting once the window has passed or a
// later kick names no agent (hivecommons/hive#22880).
func TestRoutedAgentFor(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 5, 16, 29, 0, 0, time.UTC)
	items := []github.FeedbackItem{{ID: "inline:4810639703"}}
	if _, ok := s.RoutedAgentFor("o/r", 1, t0, time.Hour); ok {
		t.Fatal("a PR never kicked has no routed agent")
	}
	if err := s.RecordKickRouted("o/r#1", items, "sha", " scanner ", t0); err != nil {
		t.Fatal(err)
	}
	// The kicked comments are handled exactly as RecordKickHead marks them.
	if _, done := s.PRs["o/r#1"].Handled["inline:4810639703"]; !done || s.PRs["o/r#1"].LastKickHead != "sha" {
		t.Fatalf("kick not recorded: %+v", s.PRs["o/r#1"])
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		repo  string
		n     int
		now   time.Time
		want  string
		wantO bool
	}{
		{"fifty minutes later", "o/r", 1, t0.Add(50 * time.Minute), "scanner", true},
		{"repo case differs", "O/R", 1, t0.Add(time.Minute), "scanner", true},
		{"another PR", "o/r", 2, t0.Add(time.Minute), "", false},
		{"window passed", "o/r", 1, t0.Add(RoutedReplyWindow), "", false},
		{"record in the future", "o/r", 1, t0.Add(-time.Minute), "", false},
	} {
		got, ok := s2.RoutedAgentFor(tc.repo, tc.n, tc.now, RoutedReplyWindow)
		if got != tc.want || ok != tc.wantO {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.wantO)
		}
	}
	// A later kick that names no agent clears the record.
	if err := s2.RecordKickHead("o/r#1", items, "sha2", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, ok := s2.RoutedAgentFor("o/r", 1, t0.Add(time.Hour), RoutedReplyWindow); ok {
		t.Fatalf("record kept after an unnamed kick: %q", got)
	}
}
