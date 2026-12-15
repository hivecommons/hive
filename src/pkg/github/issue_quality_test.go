package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func TestGradeIssueSpecification(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "empty body is bare",
			body: "",
			want: IssueSpecBare,
		},
		{
			name: "one-line request is bare",
			body: "Please fix the dashboard alignment on mobile.",
			want: IssueSpecBare,
		},
		{
			name: "headings and file refs without acceptance criteria is partial",
			body: "## Summary\nThe table in `src/pkg/dashboard/contribute_landing.go` wraps headers.\n- Fix alignment",
			want: IssueSpecPartial,
		},
		{
			name: "acceptance criteria heading is specified",
			body: "## Summary\nFix sorting.\n\n## Acceptance Criteria\n- Rows stay sorted on reload.",
			want: IssueSpecSpecified,
		},
		{
			name: "inline acceptance criteria phrase is specified",
			body: "Acceptance criteria: tests pass for zero-value rows.",
			want: IssueSpecSpecified,
		},
		{
			name: "blob permalink with line anchor is specified",
			body: "See https://github.com/hivecommons/hive/blob/v6/src/pkg/dashboard/contribute_effective_models.go#L42",
			want: IssueSpecSpecified,
		},
		{
			name: "commit-pinned blob permalink is specified",
			body: "Check https://github.com/hivecommons/hive/blob/4c209bc1234567/src/pkg/github/client.go",
			want: IssueSpecSpecified,
		},
		{
			name: "commit permalink is specified",
			body: "Regression introduced in https://github.com/hivecommons/hive/commit/4c209bc.",
			want: IssueSpecSpecified,
		},
		{
			name: "long single-line prose is partial",
			body: strings.Repeat("word ", 35),
			want: IssueSpecPartial,
		},
		{
			name: "three plain lines is partial",
			body: "First line\n\nSecond line\nThird line",
			want: IssueSpecPartial,
		},
		{
			name: "file path reference is partial",
			body: "Broken in src/pkg/github/client.go:42",
			want: IssueSpecPartial,
		},
	}
	for _, tc := range cases {
		if got := GradeIssueSpecification(tc.body); got != tc.want {
			t.Errorf("%s: GradeIssueSpecification = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestNormalizeIssueSpecification(t *testing.T) {
	cases := map[string]string{
		"specified":    IssueSpecSpecified,
		"  PARTIAL  ":  IssueSpecPartial,
		"Bare":         IssueSpecBare,
		"":             "",
		"unrecognized": "",
	}
	for in, want := range cases {
		if got := NormalizeIssueSpecification(in); got != want {
			t.Errorf("NormalizeIssueSpecification(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenIssueSnapshotsIssueQuality(t *testing.T) {
	var nilSnap *openIssueSnapshots
	nilSnap.storeIssueQualities("o/r", map[int]string{1: IssueSpecSpecified})
	if got := nilSnap.issueQuality("o/r", 1); got != "" {
		t.Fatalf("nil snapshot issueQuality = %q, want empty", got)
	}

	var snap openIssueSnapshots
	snap.storeIssueQualities("", map[int]string{1: IssueSpecBare})
	if got := snap.issueQuality("", 1); got != "" {
		t.Fatalf("empty repo issueQuality = %q, want empty", got)
	}
	if got := snap.issueQuality("o/missing", 1); got != "" {
		t.Fatalf("missing repo issueQuality = %q, want empty", got)
	}
	snap.storeIssueQualities("HiveCommons/Hive", map[int]string{42: IssueSpecSpecified})
	if got := snap.issueQuality("hivecommons/hive", 42); got != IssueSpecSpecified {
		t.Fatalf("issueQuality = %q, want %q", got, IssueSpecSpecified)
	}
	if got := snap.issueQuality("hivecommons/hive", 99); got != "" {
		t.Fatalf("unknown issue number = %q, want empty", got)
	}
}

func TestParseAttributionTrailerToolVersionAndMetadataKeys(t *testing.T) {
	body := "Summary\n\n-- hive: agent=contributor backend=claude model=claude-opus-5 session=abc123 requested_by=alice standby_lane=fast standby_tier=1 claude=2.1.337 hive_version=v6.1.0"
	meta, ok := ParseAttributionTrailer(body)
	if !ok {
		t.Fatal("ParseAttributionTrailer returned ok=false")
	}
	if meta.Tool != "claude" || meta.ToolVersion != "2.1.337" {
		t.Fatalf("tool = (%q, %q), want (claude, 2.1.337)", meta.Tool, meta.ToolVersion)
	}
	if meta.HiveVersion != "v6.1.0" {
		t.Fatalf("HiveVersion = %q, want v6.1.0", meta.HiveVersion)
	}
}

func TestAttributedPRHistoryPreservesIssueQualityAndVersions(t *testing.T) {
	now := time.Now().UTC()
	h := loadAttributedPRHistory(filepath.Join(t.TempDir(), AttributedPRHistoryFile), historyTestLogger())
	open := PullRequest{
		Repo:                 "o/r",
		Number:               7,
		HiveAttributed:       true,
		State:                "open",
		CreatedAt:            now.Add(-time.Hour),
		HiveTool:             "claude",
		HiveToolVersion:      "2.1.337",
		HiveVersion:          "v6.1.0",
		IssueQuality:         IssueSpecPartial,
		ReviewModel:          "claude-opus-5",
		ReviewHarnessName:    "claude",
		ReviewHarnessVersion: "2.1.337",
		ReviewHiveVersion:    "v6.1.0",
	}
	h.upsert([]PullRequest{open}, nil, now)

	upgraded := open
	upgraded.IssueQuality = IssueSpecSpecified
	h.upsert([]PullRequest{upgraded}, nil, now)
	if got := h.file.Records["o/r#7"].IssueQuality; got != IssueSpecSpecified {
		t.Fatalf("updated open IssueQuality = %q, want %q", got, IssueSpecSpecified)
	}

	closed := open
	closed.IssueQuality = ""
	closed.State, closed.MergedAt = "closed", now
	h.upsert([]PullRequest{closed}, nil, now)
	got := h.file.Records["o/r#7"].pullRequest()
	if got.IssueQuality != IssueSpecSpecified || got.HiveTool != "claude" || got.HiveToolVersion != "2.1.337" || got.ReviewModel != "claude-opus-5" {
		t.Fatalf("round-tripped PR = %+v, want preserved IssueQuality and version fields", got)
	}
}

func TestFetchPRsWithDetailsResolvesIssueQuality(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/acme/widget/pulls" && r.URL.Query().Get("state") == "open" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     10,
					"title":      "Fix #42",
					"body":       "Fixes #42\n\n-- hive: agent=contributor backend=claude model=claude-opus-5 claude=2.1.337 hive_version=v6.1.0",
					"state":      "open",
					"created_at": now,
					"updated_at": now,
					"html_url":   "https://github.com/acme/widget/pull/10",
					"user":       map[string]any{"login": "alice", "type": "User"},
					"head":       map[string]any{"sha": "sha10", "ref": "feat/10"},
					"base":       map[string]any{"ref": "main"},
				},
				{
					"number":     11,
					"title":      "Fix #43",
					"body":       "Fixes #43\n\n-- hive: agent=contributor backend=codex model=gpt-5.4",
					"state":      "open",
					"created_at": now,
					"updated_at": now,
					"html_url":   "https://github.com/acme/widget/pull/11",
					"user":       map[string]any{"login": "bob", "type": "User"},
					"head":       map[string]any{"sha": "sha11", "ref": "feat/11"},
					"base":       map[string]any{"ref": "main"},
				},
			})
			return
		}
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.openSnapshots.storeIssueQualities("acme/widget", map[int]string{
		42: IssueSpecSpecified,
		43: IssueSpecPartial,
	})

	_, _, _, _, attributed, _, _, _, err := c.fetchPRsWithDetails(context.Background(), "widget", nil)
	if err != nil {
		t.Fatalf("fetchPRsWithDetails: %v", err)
	}
	byNum := make(map[int]PullRequest, len(attributed))
	for _, pr := range attributed {
		byNum[pr.Number] = pr
	}
	if got := byNum[10]; got.IssueQuality != IssueSpecSpecified || got.HiveTool != "claude" || got.HiveToolVersion != "2.1.337" || got.HiveVersion != "v6.1.0" {
		t.Fatalf("PR #10 = %+v, want specified + claude 2.1.337 v6.1.0", got)
	}
	if got := byNum[11]; got.IssueQuality != IssueSpecPartial || got.HiveTool != "codex" {
		t.Fatalf("PR #11 = %+v, want partial + codex backend fallback", got)
	}
}

func TestAttributedPRHistoryStorePruneAndBackfillBranches(t *testing.T) {
	var nilClient *Client
	nilClient.SetAttributedPRHistoryPath(filepath.Join(t.TempDir(), "x.json"))
	nilClient.stampAttributedPRDiffSizes([]PullRequest{{Repo: "o/r", Number: 1, HiveAttributed: true}})
	if nilClient.attributedPRHistory() != nil {
		t.Fatal("nil client attributedPRHistory must be nil")
	}
	if attributedPRHistoryAt("   ", historyTestLogger()) != nil {
		t.Fatal("empty path attributedPRHistoryAt must be nil")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, AttributedPRHistoryFile)
	// Malformed JSON starts empty with warning.
	if err := os.WriteFile(path, []byte("{bad-json"), 0o644); err != nil {
		t.Fatalf("write malformed: %v", err)
	}
	c := &Client{logger: historyTestLogger(), prDetailTTL: func() time.Duration { return time.Minute }}
	c.SetAttributedPRHistoryPath(path)
	h1 := c.attributedPRHistory()
	if h1 == nil {
		t.Fatal("expected history store after SetAttributedPRHistoryPath")
	}
	// Second lookup returns cached instance from sync.Map.
	if h2 := attributedPRHistoryAt(path, historyTestLogger()); h2 != h1 {
		t.Fatal("attributedPRHistoryAt did not reuse cached store")
	}
	// Clean flush is a no-op.
	h1.flush(time.Now().UTC(), []string{"o/r"})

	// Refresh open PR LastSeenAt and preserve closed Rework.
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	openPR := PullRequest{Repo: "o/r", Number: 1, HiveAttributed: true, State: "open", CreatedAt: t0}
	h1.upsert([]PullRequest{openPR}, nil, t0)
	h1.upsert([]PullRequest{openPR}, nil, t0.Add(attributedPRHistoryOpenSeenRefresh+time.Minute))
	if !h1.file.Records["o/r#1"].LastSeenAt.Equal(t0.Add(attributedPRHistoryOpenSeenRefresh + time.Minute)) {
		t.Fatalf("LastSeenAt not refreshed: %v", h1.file.Records["o/r#1"].LastSeenAt)
	}
	// Transition to closed with rework, then upsert closed without rework to preserve it.
	closedPR := openPR
	closedPR.State, closedPR.MergedAt = "closed", t0.Add(2*time.Hour)
	h1.upsert([]PullRequest{closedPR}, map[string]PRReworkStats{
		"o/r#1": {ReviewRounds: 2, FollowUpCommits: 1},
	}, t0.Add(3*time.Hour))
	h1.upsert([]PullRequest{closedPR}, nil, t0.Add(4*time.Hour))
	if !h1.file.Records["o/r#1"].ReworkKnown || h1.file.Records["o/r#1"].Rework.ReviewRounds != 2 {
		t.Fatalf("closed rework not preserved: %+v", h1.file.Records["o/r#1"])
	}

	// Test pruneLocked cap pruning + equal-CreatedAt tie-breaker + open without LastSeenAt.
	pruneStore := loadAttributedPRHistory(filepath.Join(dir, "prune.json"), historyTestLogger())
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	pruneStore.file.Records["o/r#open-old"] = &attributedPRRecord{
		Repo:        "o/r",
		Number:      99999,
		State:       "open",
		FirstSeenAt: now.Add(-attributedPRHistoryRetention - time.Hour),
	}
	baseTime := now.Add(-24 * time.Hour)
	for i := 0; i < attributedPRHistoryMaxRecords+3; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Second)
		if i == 1 {
			ts = baseTime // equal CreatedAt tie-breaker
		}
		key := fmt.Sprintf("o/r#%d", i)
		pruneStore.file.Records[key] = &attributedPRRecord{
			Repo:      "o/r",
			Number:    i,
			State:     "closed",
			CreatedAt: ts,
			MergedAt:  ts.Add(time.Minute),
		}
	}
	pruneStore.pruneLocked(now, []string{"o/r"})
	if len(pruneStore.file.Records) != attributedPRHistoryMaxRecords {
		t.Fatalf("after cap prune len = %d, want %d", len(pruneStore.file.Records), attributedPRHistoryMaxRecords)
	}
	if pruneStore.file.PrunedThrough.IsZero() {
		t.Fatal("expected PrunedThrough to advance on cap prune")
	}

	// Test stampAttributedPRDiffSizes lookup path and stampPRDiffSize helper.
	add, del, files := 12, 4, 2
	full := &gh.PullRequest{Additions: &add, Deletions: &del, ChangedFiles: &files}
	c.storePRDetail("o/r", 55, full)
	prs := []PullRequest{
		{Repo: "o/r", Number: 55, HiveAttributed: true},
		{Repo: "o/r", Number: 56, HiveAttributed: false},
		{Repo: "o/r", Number: 57, HiveAttributed: true, DiffSizeKnown: true},
	}
	c.stampAttributedPRDiffSizes(prs)
	stampPRDiffSize(&prs[0], full)
	if !prs[0].DiffSizeKnown || prs[0].DiffAdditions != 12 || prs[0].DiffDeletions != 4 || prs[0].DiffChangedFiles != 2 {
		t.Fatalf("stamped diff size = %+v, want (12, 4, 2, known)", prs[0])
	}

	// Test backfillAttributedPRRework cached hit and budget==0 branches.
	bfStore := loadAttributedPRHistory(filepath.Join(dir, "bf.json"), historyTestLogger())
	bfStore.file.Records["o/r#1"] = &attributedPRRecord{Repo: "o/r", Number: 1, State: "closed", CreatedAt: now, MergedAt: now}
	bfStore.file.Records["o/r#2"] = &attributedPRRecord{Repo: "o/r", Number: 2, State: "closed", CreatedAt: now.Add(-time.Hour), MergedAt: now}
	left, stopped, changed := c.backfillAttributedPRRework(context.Background(), bfStore, "o/r", 0, map[string]PRReworkStats{
		"o/r#1": {ReviewRounds: 1},
	})
	if left != 0 || stopped || changed {
		t.Fatalf("backfillAttributedPRRework = (%d, %v, %v), want (0, false, false)", left, stopped, changed)
	}
	if !bfStore.file.Records["o/r#1"].ReworkKnown {
		t.Fatal("cached rework was not applied during backfill")
	}
}
