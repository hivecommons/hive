package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// ${PR_LIST} must mark a PR whose current head already carries a hive verdict,
// keyed exactly as the dispatch lane keys it: fully-qualified repo + number +
// head SHA. The enumeration may carry the bare governor repo name while the
// verdict artifact always carries owner/name (#8133), and a pushed head must
// clear the mark.
func TestReviewedAnnotation(t *testing.T) {
	verdicts := review.Artifact{Items: []review.Aggregate{
		{Repo: "projectbluefin/actions", Number: 548, HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981", Verdict: review.VerdictApprove},
	}}
	cases := []struct {
		name string
		pr   github.PullRequest
		want string
	}{
		{"bare repo, same head", github.PullRequest{Repo: "actions", Number: 548, HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981"}, " [hive-reviewed: approve@fc92b3a]"},
		{"qualified repo, same head", github.PullRequest{Repo: "projectbluefin/actions", Number: 548, HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981"}, " [hive-reviewed: approve@fc92b3a]"},
		{"new head keeps the prior head as an earlier mark", github.PullRequest{Repo: "actions", Number: 548, HeadSHA: "0000000000000000000000000000000000000000"}, " [hive-reviewed-earlier: approve@fc92b3a]"},
		{"other PR", github.PullRequest{Repo: "actions", Number: 549, HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981"}, ""},
		{"no head known", github.PullRequest{Repo: "actions", Number: 548}, ""},
	}
	for _, tc := range cases {
		if got := reviewedAnnotation(verdicts, nil, tc.pr, "projectbluefin"); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	if got := reviewedAnnotation(review.Artifact{}, nil, cases[0].pr, "projectbluefin"); got != "" {
		t.Errorf("empty artifact must annotate nothing, got %q", got)
	}
}

// A prior reject judged the approach, not lines: a moved head gets no
// "earlier" mark, so the reviewer reads the rewrite in full.
func TestReviewedAnnotation_PriorRejectIsNotDeltaMarked(t *testing.T) {
	verdicts := review.Artifact{Items: []review.Aggregate{
		{Repo: "projectbluefin/actions", Number: 548, HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981", Verdict: review.VerdictReject},
	}}
	pr := github.PullRequest{Repo: "actions", Number: 548, HeadSHA: "0000000000000000000000000000000000000000"}
	if got := reviewedAnnotation(verdicts, nil, pr, "projectbluefin"); got != "" {
		t.Fatalf("prior reject must not become a delta mark, got %q", got)
	}
}

// The prior head is the most recently recorded OTHER head, not an arbitrary
// older one, so the delta compare is against the last thing the hive judged.
func TestReviewedAnnotation_EarlierMarkUsesLatestPriorHead(t *testing.T) {
	verdicts := review.Artifact{Items: []review.Aggregate{
		{Repo: "projectbluefin/actions", Number: 548, HeadSHA: "aaaaaaa1111111111111111111111111111111111", Verdict: review.VerdictApprove, RecordedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{Repo: "projectbluefin/actions", Number: 548, HeadSHA: "bbbbbbb2222222222222222222222222222222222", Verdict: review.VerdictChangesRequested, RecordedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
	}}
	pr := github.PullRequest{Repo: "actions", Number: 548, HeadSHA: "ccccccc3333333333333333333333333333333333"}
	if got := reviewedAnnotation(verdicts, nil, pr, "projectbluefin"); got != " [hive-reviewed-earlier: changes_requested@bbbbbbb]" {
		t.Fatalf("early mark must name the latest prior head/verdict, got %q", got)
	}
}

// A review the relay posted but whose verdict was discarded (no dispatch to
// bind to) must still mark the row, from the links ledger.
func TestReviewedAnnotation_FromLinksLedger(t *testing.T) {
	links := map[string]github.ReviewLink{
		"projectbluefin/server#234": {HeadSHA: "1de66eb000000000000000000000000000000000", State: "commented", HeadCount: 1},
	}
	pr := github.PullRequest{Repo: "server", Number: 234, HeadSHA: "1de66eb000000000000000000000000000000000"}
	if got := reviewedAnnotation(review.Artifact{}, links, pr, "projectbluefin"); got != " [hive-reviewed: commented@1de66eb]" {
		t.Fatalf("links-ledger mark: got %q", got)
	}
	pr.HeadSHA = "2222222000000000000000000000000000000000"
	if got := reviewedAnnotation(review.Artifact{}, links, pr, "projectbluefin"); got != " [hive-reviewed-earlier: commented@1de66eb]" {
		t.Fatalf("new head must downgrade the links mark to an earlier mark, got %q", got)
	}
	links["projectbluefin/server#234"] = github.ReviewLink{State: "commented", HeadCount: 3}
	pr.HeadSHA = "1de66eb000000000000000000000000000000000"
	if got := reviewedAnnotation(review.Artifact{}, links, pr, "projectbluefin"); got != "" {
		t.Fatalf("a legacy link with no head must not mark, got %q", got)
	}
}

func TestFormatPRList_CarriesReviewedAnnotation(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	s.cfg.Project.Org = "projectbluefin"
	dir := t.TempDir()
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = dir + "/review-verdicts.json"
	t.Cleanup(func() { review.ReviewVerdictsPath = orig })
	art := review.Artifact{Items: []review.Aggregate{{Repo: "projectbluefin/actions", Number: 548, HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981", Verdict: review.VerdictRequiresHuman}}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, art); err != nil {
		t.Fatal(err)
	}
	actionable := &github.ActionableResult{}
	actionable.PRs.Items = []github.PullRequest{
		{Repo: "actions", Number: 548, Title: "gate", Author: "a", HeadSHA: "fc92b3aa4c71a5b68f64f089c03a07f8af290981"},
		{Repo: "actions", Number: 554, Title: "gate too", Author: "b", HeadSHA: "1111111111111111111111111111111111111111"},
	}
	out, _ := s.formatPRListWithPolicyForAgent(actionable, "reviewer")
	if !strings.Contains(out, "#548") || !strings.Contains(out, "[hive-reviewed: requires_human@fc92b3a]") {
		t.Fatalf("reviewed PR not annotated: %q", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "#554") && strings.Contains(line, "hive-reviewed") {
			t.Fatalf("unreviewed PR must not be annotated: %q", line)
		}
	}
}

func TestReviewPerspectivesSection(t *testing.T) {
	s := &Scheduler{cfg: &config.Config{}}
	got := s.reviewPerspectivesSection()
	for _, want := range []string{"- `correctness` — ", "- `security` — ", "- `intent-alignment` — ", "- `style` — ", "- `docs-currency` — "} {
		if !strings.Contains(got, want) {
			t.Errorf("default section missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != 4 {
		t.Errorf("want 5 lines for the built-in set, got:\n%s", got)
	}

	s.cfg.Review.Perspectives = []string{"security", "api-compat"}
	s.cfg.Review.PerspectivePrompts = map[string]string{"api-compat": "wire and CLI compatibility with the previous minor"}
	got = s.reviewPerspectivesSection()
	if strings.Contains(got, "`correctness`") || !strings.Contains(got, "- `api-compat` — wire and CLI compatibility with the previous minor") {
		t.Errorf("configured set not rendered:\n%s", got)
	}

	// plan_match (#8317) is listed only when its toggle is on, after the
	// configured perspectives, with its built-in focus text.
	if strings.Contains(got, "`plan_match`") {
		t.Errorf("plan_match listed with the toggle off:\n%s", got)
	}
	s.cfg.Review.PlanMatch.Enabled = true
	got = s.reviewPerspectivesSection()
	lines := strings.Split(got, "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "- `plan_match` — "+review.DefaultFocus(review.PerspectivePlanMatch)) {
		t.Errorf("plan_match not appended with the toggle on:\n%s", got)
	}
}
