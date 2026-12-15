package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

func TestUpstreamWatchFork(t *testing.T) {
	tests := []struct {
		org, key    string
		owner, repo string
		ok          bool
	}{
		{"acme", "widgets", "acme", "widgets", true},
		{"acme", "acme/widgets", "acme", "widgets", true},
		{"", "other/widgets", "other", "widgets", true},
		{"", "widgets", "", "", false},
		{"acme", "a/b/c", "", "", false},
	}
	for _, tc := range tests {
		owner, repo, ok := upstreamWatchFork(tc.org, tc.key)
		if owner != tc.owner || repo != tc.repo || ok != tc.ok {
			t.Errorf("upstreamWatchFork(%q, %q) = %q %q %v, want %q %q %v", tc.org, tc.key, owner, repo, ok, tc.owner, tc.repo, tc.ok)
		}
	}
}

func TestRunUpstreamWatch_DisabledIsNoop(t *testing.T) {
	prev := upstreamWatchLastRun
	t.Cleanup(func() { upstreamWatchLastRun = prev })
	for _, cfg := range []*config.Config{
		nil,
		{},
		{UpstreamWatch: config.UpstreamWatchConfig{Enabled: true}},
		{UpstreamWatch: config.UpstreamWatchConfig{Repos: map[string]config.UpstreamWatchRepo{"widgets": {}}}},
	} {
		// A nil GitHub client would panic if the watch got past its gate.
		runUpstreamWatch(context.Background(), cfg, nil, slog.Default())
	}
	if !upstreamWatchLastRun.Equal(prev) {
		t.Fatal("a disabled watch recorded a run")
	}
}

func TestRunUpstreamWatch_SingleFlight(t *testing.T) {
	prev := upstreamWatchLastRun
	t.Cleanup(func() { upstreamWatchLastRun = prev })
	cfg := &config.Config{UpstreamWatch: config.UpstreamWatchConfig{
		Enabled: true,
		Repos:   map[string]config.UpstreamWatchRepo{"widgets": {}},
	}}
	upstreamWatchMu.Lock()
	defer upstreamWatchMu.Unlock()
	// A pass already in flight makes this call return before it reaches the
	// (nil) GitHub client or the timer.
	runUpstreamWatch(context.Background(), cfg, nil, slog.Default())
	if !upstreamWatchLastRun.Equal(prev) {
		t.Fatal("a concurrent call touched the pass timer")
	}
}

type recordingFiler struct{ got upstreamwatch.Issue }

func (r *recordingFiler) FindMarker(context.Context, string) (upstreamwatch.Existing, bool, error) {
	return upstreamwatch.Existing{}, false, nil
}

func (r *recordingFiler) File(_ context.Context, issue upstreamwatch.Issue) (int, error) {
	r.got = issue
	return 1, nil
}

func (r *recordingFiler) GetIssue(context.Context, int) (upstreamwatch.IssueOutcome, bool, error) {
	return upstreamwatch.IssueOutcome{}, false, nil
}

func (r *recordingFiler) UpdateIssue(_ context.Context, _ int, issue upstreamwatch.Issue) error {
	r.got = issue
	return nil
}

func (r *recordingFiler) CloseIssue(context.Context, int) error { return nil }

func TestUpstreamWatchFiler_NeutralizesMentions(t *testing.T) {
	rec := &recordingFiler{}
	f := upstreamWatchFiler{Filer: rec}
	marker := "<!-- upstream-ref: up/widgets@v1.0.0 -->"
	if _, err := f.File(context.Background(), upstreamwatch.Issue{Title: "upstream: thanks @alice", Body: "cc @bob\n" + marker}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.got.Title, " @alice") || strings.Contains(rec.got.Body, " @bob") {
		t.Fatalf("mentions survived: %+v", rec.got)
	}
	if !strings.Contains(rec.got.Body, marker) {
		t.Fatalf("marker was rewritten: %q", rec.got.Body)
	}
	if err := f.UpdateIssue(context.Background(), 7, upstreamwatch.Issue{Title: "upstream: sync @carol", Body: "thanks @dave\n" + marker}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.got.Title, " @carol") || strings.Contains(rec.got.Body, " @dave") {
		t.Fatalf("mentions survived an update: %+v", rec.got)
	}
	if !strings.Contains(rec.got.Body, marker) {
		t.Fatalf("marker was rewritten on update: %q", rec.got.Body)
	}
}

func TestUpstreamWatchTruncatedAdvice(t *testing.T) {
	first := upstreamWatchTruncatedAdvice("widgets", true)
	if !strings.Contains(first, "upstream_watch.repos.widgets.start_from") || strings.Contains(first, upstreamWatchStatePath) {
		t.Errorf("first-pass advice = %q", first)
	}
	later := upstreamWatchTruncatedAdvice("widgets", false)
	if !strings.Contains(later, "upstream_watch.repos.widgets.start_from") || !strings.Contains(later, upstreamWatchStatePath) {
		t.Errorf("advice with history = %q", later)
	}
}

// The upstream-port kick reads the presence verdict the watch recorded in its
// state file for the issue's own repo, upstream ref and issue number
// (hivecommons/hive#20911); a short or full repo name both resolve, and
// anything it cannot read is unknown.
func TestUpstreamPresenceLookup(t *testing.T) {
	v := &upstreamwatch.PresenceVerdict{Present: true, ForkSHA: "f1b2c3d4e5f60718", How: "same patch, matched by subject",
		CheckedAt: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}
	store := upstreamwatch.NewFileStore(filepath.Join(t.TempDir(), "upstream-watch.json"))
	if err := store.Save(upstreamwatch.State{"widgets": {Upstream: "up/widgets", Refs: map[string]*upstreamwatch.RefRecord{
		"upstream#41": {Ref: "upstream#41", Status: upstreamwatch.StatusFiled, IssueNumber: 7, Presence: v},
	}}}); err != nil {
		t.Fatal(err)
	}
	lookup := upstreamPresenceLookup("acme", store.Load)
	for _, repo := range []string{"acme/widgets", "widgets", "ACME/Widgets"} {
		if got, ok := lookup(repo, 7, "up/widgets#41"); !ok || got.ForkSHA != v.ForkSHA || !got.Present || !got.CheckedAt.Equal(v.CheckedAt) {
			t.Errorf("lookup(%q) = %+v %v, want the recorded verdict", repo, got, ok)
		}
	}
	for _, tc := range []struct {
		repo   string
		number int
		marker string
	}{
		{"other/widgets", 7, "up/widgets#41"},
		{"acme/widgets", 8, "up/widgets#41"},
		{"acme/widgets", 7, "up/widgets#42"},
	} {
		if got, ok := lookup(tc.repo, tc.number, tc.marker); ok {
			t.Errorf("lookup(%+v) = %+v, want unknown", tc, got)
		}
	}
	broken := upstreamPresenceLookup("acme", func() (upstreamwatch.State, error) { return nil, errors.New("corrupt") })
	if _, ok := broken("acme/widgets", 7, "up/widgets#41"); ok {
		t.Error("an unreadable state file produced a verdict")
	}
}
