package scheduler

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func newBundleScheduler(buf *bytes.Buffer, enabled *bool) *Scheduler {
	cfg := &config.Config{
		Project:  config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}},
		Governor: config.GovernorConfig{BundleSameFileIssues: enabled},
	}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return New(cfg, logger)
}

func bundleTestIssues() []github.Issue {
	return []github.Issue{
		{Repo: "test-org/console", Number: 41, Title: "effective models: add column", AgeMinutes: 5,
			Body: "Edit src/pkg/dashboard/contribute_effective_models.go to add the column."},
		{Repo: "test-org/console", Number: 42, Title: "unrelated fix", AgeMinutes: 5,
			Body: "Change src/pkg/agent/runner.go only."},
		{Repo: "test-org/console", Number: 43, Title: "effective models: sort order", AgeMinutes: 5,
			Body: "In src/pkg/dashboard/contribute_effective_models.go:120 fix the sort."},
	}
}

// TestBundleSameFileIssues_GroupsOverlapKeepsUnrelatedApart pins #22364: two
// issues predicted to edit the same primary file form one bundle, an issue on
// a different file stays out of every bundle.
func TestBundleSameFileIssues_GroupsOverlapKeepsUnrelatedApart(t *testing.T) {
	bundles := bundleSameFileIssues(bundleTestIssues())
	if len(bundles) != 1 {
		t.Fatalf("bundles = %d, want 1: %+v", len(bundles), bundles)
	}
	g := bundles[0]
	if g.File != "src/pkg/dashboard/contribute_effective_models.go" {
		t.Errorf("bundle file = %q", g.File)
	}
	if len(g.Issues) != 2 || g.Issues[0].Number != 41 || g.Issues[1].Number != 43 {
		t.Errorf("bundle members = %+v, want #41 #43", g.Issues)
	}
}

func TestBundleSameFileIssues_DifferentReposNotBundled(t *testing.T) {
	issues := []github.Issue{
		{Repo: "o/a", Number: 1, Body: "pkg/x/y.go"},
		{Repo: "o/b", Number: 2, Body: "pkg/x/y.go"},
	}
	if got := bundleSameFileIssues(issues); len(got) != 0 {
		t.Errorf("issues in different repos must not bundle: %+v", got)
	}
}

func TestFormatIssueList_RendersBundleAndLogsDecision(t *testing.T) {
	var buf bytes.Buffer
	s := newBundleScheduler(&buf, nil)
	out, _ := s.formatIssueListWithPolicy(bundleTestIssues())

	want := "bundle: test-org/console#41 test-org/console#43 - shared file src/pkg/dashboard/contribute_effective_models.go"
	if !strings.Contains(out, want) {
		t.Errorf("kick missing bundle line %q:\n%s", want, out)
	}
	if strings.Count(out, "bundle: ") != 1 {
		t.Errorf("want exactly one bundle line:\n%s", out)
	}
	if strings.Contains(out, "bundle: test-org/console#42") || strings.Contains(out, "#42 test-org") {
		t.Errorf("unrelated issue must not be bundled:\n%s", out)
	}
	if !strings.Contains(out, "ONE PR") || !strings.Contains(out, "Closes #<n>") {
		t.Errorf("bundle note must ask for one PR with a Closes line per issue:\n%s", out)
	}
	for _, issueLine := range []string{"#41", "#42", "#43"} {
		if !strings.Contains(out, issueLine) {
			t.Errorf("issue %s must still be listed:\n%s", issueLine, out)
		}
	}

	log := buf.String()
	if !strings.Contains(log, "dispatch bundle") ||
		!strings.Contains(log, "issues=test-org/console#41,test-org/console#43") ||
		!strings.Contains(log, "file=src/pkg/dashboard/contribute_effective_models.go") {
		t.Errorf("bundle decision not logged:\n%s", log)
	}
}

func TestFormatIssueList_BundleDisabledByConfig(t *testing.T) {
	var buf bytes.Buffer
	off := false
	s := newBundleScheduler(&buf, &off)
	out, _ := s.formatIssueListWithPolicy(bundleTestIssues())
	if strings.Contains(out, "bundle: ") || strings.Contains(buf.String(), "dispatch bundle") {
		t.Errorf("bundling must be off when governor.bundle_same_file_issues is false:\n%s\n%s", out, buf.String())
	}
}
