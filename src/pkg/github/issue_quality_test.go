package github

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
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
