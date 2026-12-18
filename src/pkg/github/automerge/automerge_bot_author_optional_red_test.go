package automerge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A dependency bot's PR that a person merges (needs-owner-merge), with
// every required check green and one check the base does not require
// failed. The human route read the red check and sent it to the
// self-authored lane's fixing stage, 070 "the hive fixing this head",
// though the hive never fixes a bot's PR. The stage pass now parks it at
// 085 with the check named, once per head, keeps it there while the check
// re-runs on that head, and lets it go on a green or a new head.

const botOptionalRedReason = "bot-author:optional-red:e2e (utah)"

// botOptionalRedHarness is a stage engine whose base branch `main` requires
// ShellCheck and Python Unit Tests when protected is set (else the branch
// is unprotected: a known, empty required set), with the head's checks in
// checks and review.bot_authors at its default ("*[bot]").
type botOptionalRedHarness struct {
	e      *Engine
	api    *stageAPI
	clock  *contributorLaneClock
	checks hgithub.CommitChecksSummary
	// digestErr fails the check digest read; requiredDown fails every
	// required-set read (protection, branch and rules endpoints).
	digestErr    error
	requiredDown bool
	// reason is the lane's reason; "" is human-merge-required.
	reason string
}

func newBotOptionalRedHarness(t *testing.T, verdict *ContributorLaneVerdict, protected bool) *botOptionalRedHarness {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	t.Cleanup(closeAPI)
	h := &botOptionalRedHarness{api: api, clock: &contributorLaneClock{at: time.Date(2026, 11, 29, 17, 1, 0, 0, time.UTC)}}
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/repos/acme/widget/") {
			return false
		}
		if h.requiredDown && (strings.HasPrefix(r.URL.Path, "/repos/acme/widget/branches/") || strings.HasPrefix(r.URL.Path, "/repos/acme/widget/rules/branches/")) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"upstream failed"}`))
			return true
		}
		// The 090 route reads the base's protection once the head is green.
		if protected && r.URL.Path == "/repos/acme/widget/branches/main/protection" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"required_status_checks":        map[string]any{"strict": false, "contexts": []string{"ShellCheck", "Python Unit Tests"}},
				"required_pull_request_reviews": map[string]any{"required_approving_review_count": 0},
				"allow_force_pushes":            map[string]any{"enabled": false},
			})
			return true
		}
		if protected && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"strict":   false,
				"contexts": []string{"ShellCheck", "Python Unit Tests"},
				"checks":   []map[string]any{{"context": "ShellCheck"}, {"context": "Python Unit Tests"}},
			})
			return true
		}
		return false
	}
	if verdict == nil {
		verdict = &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	}
	h.e, _ = humanStageEngine(t, api.url, h.clock, verdict, 0)
	h.e.reviewBotAuthors = func() []string { return config.DefaultReviewBotAuthors }
	h.e.checkSummary = func(context.Context, string, string, string) (hgithub.CommitChecksSummary, error) {
		return h.checks, h.digestErr
	}
	h.optionalRed()
	return h
}

// optionalRed: three checks green, e2e (utah) failed.
func (h *botOptionalRedHarness) optionalRed() {
	h.checks = hgithub.CommitChecksSummary{Total: 4, Green: 3, Red: []string{"e2e (utah)"}, Failed: []string{"e2e (utah)"}, DCO: 1}
}

// rerunning: e2e (utah) re-runs, nothing red.
func (h *botOptionalRedHarness) rerunning() {
	h.checks = hgithub.CommitChecksSummary{Total: 4, Green: 3, Pending: 1, DCO: 1}
}

// green: every check passed.
func (h *botOptionalRedHarness) green() {
	h.checks = hgithub.CommitChecksSummary{Total: 4, Green: 4, DCO: 1}
}

// sweep records the self-authored lane's human-merge refusal for PR 9 on
// head (the lane that sweeps trusted bots) and runs one pass, past the
// check digest's cache.
func (h *botOptionalRedHarness) sweep(t *testing.T, login, head, body string, labels ...string) stagelabels.Record {
	t.Helper()
	h.clock.advance(humanChecksTTL + time.Minute)
	h.api.reset()
	pr := stagePR(9, append([]string{"needs-owner-merge"}, labels...)...)
	pr.Head.SHA = gh.Ptr(head)
	pr.User = &gh.User{Login: gh.Ptr(login)}
	if strings.HasSuffix(login, "[bot]") {
		pr.User.Type = gh.Ptr("Bot")
	}
	if body != "" {
		pr.Body = gh.Ptr(body)
	}
	pr.Base = &gh.PullRequestBranch{Ref: gh.Ptr("main")}
	reason := h.reason
	if reason == "" {
		reason = autoMergeReasonHumanMergeRequired
	}
	h.e.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", pr, reason, false, nil)
	if _, err := h.e.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 9))
	return rec
}

// stageLabelWrites lists the stage/* labels the last pass added or removed.
func (h *botOptionalRedHarness) stageLabelWrites() []string {
	var out []string
	for _, batch := range h.api.added {
		for _, l := range batch {
			if strings.HasPrefix(l, "stage/") {
				out = append(out, "+"+l)
			}
		}
	}
	for _, l := range h.api.removed {
		if strings.HasPrefix(l, "stage/") {
			out = append(out, "-"+l)
		}
	}
	return out
}

func TestBotAuthorOptionalRedParksAndHoldsThroughReRuns(t *testing.T) {
	h := newBotOptionalRedHarness(t, nil, true)

	rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/060-reviewed")
	if rec.Stage != stagelabels.NeedsDecision || rec.Reason != botOptionalRedReason {
		t.Fatalf("record = %s (%q), want 085 %q", rec.Stage, rec.Reason, botOptionalRedReason)
	}
	comments := decisionComments(h.api)
	if len(comments) != 1 {
		t.Fatalf("decision comments = %q, want one", h.api.comments)
	}
	for _, s := range []string{
		"the non-required check `e2e (utah)` failed",
		"this PR needs a person to merge it, the merge-request relay refuses a PR with any failed check",
		"**Merge it by hand**",
		"**Close or hold it**",
	} {
		if !strings.Contains(comments[0], s) {
			t.Fatalf("decision comment lacks %q:\n%s", s, comments[0])
		}
	}

	// The check re-runs on the same head, then fails again: the park
	// stands throughout, with no stage label written and no second comment.
	for _, step := range []struct {
		name string
		set  func()
	}{
		{"re-running", h.rerunning},
		{"red again", h.optionalRed},
	} {
		step.set()
		rec = h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/085-needs-decision")
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != botOptionalRedReason {
			t.Fatalf("%s: record = %s (%q), want the park to stand", step.name, rec.Stage, rec.Reason)
		}
		if w := h.stageLabelWrites(); len(w) != 0 {
			t.Fatalf("%s: stage labels written %v, want none", step.name, w)
		}
		if n := len(decisionComments(h.api)); n != 0 {
			t.Fatalf("%s: decision comment repeated on the same head: %q", step.name, h.api.comments)
		}
	}
}

func TestBotAuthorOptionalRedExits(t *testing.T) {
	t.Run("green head", func(t *testing.T) {
		h := newBotOptionalRedHarness(t, nil, true)
		if rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/060-reviewed"); rec.Reason != botOptionalRedReason {
			t.Fatalf("not parked first: %s (%q)", rec.Stage, rec.Reason)
		}
		h.green()
		if rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/085-needs-decision"); rec.Stage == stagelabels.NeedsDecision || strings.HasPrefix(rec.Reason, "bot-author:optional-red:") {
			t.Fatalf("green head kept the park: %s (%q)", rec.Stage, rec.Reason)
		}
	})
	t.Run("new head re-running", func(t *testing.T) {
		h := newBotOptionalRedHarness(t, nil, true)
		if rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/060-reviewed"); rec.Reason != botOptionalRedReason {
			t.Fatalf("not parked first: %s (%q)", rec.Stage, rec.Reason)
		}
		h.rerunning()
		if rec := h.sweep(t, "mergeraptor[bot]", "sha2", "", "stage/085-needs-decision"); rec.Stage == stagelabels.NeedsDecision || strings.HasPrefix(rec.Reason, "bot-author:optional-red:") {
			t.Fatalf("a new head kept the park: %s (%q)", rec.Stage, rec.Reason)
		}
	})
}

// A park on a head is kept when a read fails on that head: the check
// digest, or the base's required set. Only positive evidence ends it.
func TestBotAuthorOptionalRedKeptThroughReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*botOptionalRedHarness)
	}{
		{"check digest unread", func(h *botOptionalRedHarness) { h.digestErr = errors.New("checks unreadable") }},
		{"required set unread", func(h *botOptionalRedHarness) { h.requiredDown = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBotOptionalRedHarness(t, nil, true)
			if rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/060-reviewed"); rec.Reason != botOptionalRedReason {
				t.Fatalf("not parked first: %s (%q)", rec.Stage, rec.Reason)
			}
			tc.fail(h)
			rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/085-needs-decision")
			if rec.Stage != stagelabels.NeedsDecision || rec.Reason != botOptionalRedReason {
				t.Fatalf("read failure ended the park: %s (%q)", rec.Stage, rec.Reason)
			}
			if w := h.stageLabelWrites(); len(w) != 0 {
				t.Fatalf("stage labels written %v, want none", w)
			}
		})
	}
}

// Two optional checks failed, then one re-runs, then both are red again:
// the comment is built from the recorded reason, so it is posted once and
// never edited while the park is kept.
func TestBotAuthorOptionalRedCommentNotEditedOnReRun(t *testing.T) {
	h := newBotOptionalRedHarness(t, nil, true)
	h.api.statefulComments = true
	twoRed := func() {
		h.checks = hgithub.CommitChecksSummary{Total: 5, Green: 3, Red: []string{"docs", "e2e (utah)"}, Failed: []string{"docs", "e2e (utah)"}, DCO: 1}
	}
	twoRed()
	rec := h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/060-reviewed")
	if rec.Stage != stagelabels.NeedsDecision || rec.Reason != "bot-author:optional-red:docs" {
		t.Fatalf("record = %s (%q)", rec.Stage, rec.Reason)
	}
	if n := len(decisionComments(h.api)); n != 1 {
		t.Fatalf("decision comments = %d, want one", n)
	}
	edits := len(h.api.commentEdits)
	for _, step := range []func(){
		func() {
			h.checks = hgithub.CommitChecksSummary{Total: 5, Green: 3, Pending: 1, Red: []string{"docs"}, Failed: []string{"docs"}, DCO: 1}
		},
		twoRed,
	} {
		step()
		rec = h.sweep(t, "mergeraptor[bot]", "sha", "", "stage/085-needs-decision")
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != "bot-author:optional-red:docs" {
			t.Fatalf("park moved: %s (%q)", rec.Stage, rec.Reason)
		}
		if n := len(decisionComments(h.api)); n != 0 || len(h.api.commentEdits) != edits {
			t.Fatalf("comment posted again (%d) or edited (%q)", n, h.api.commentEdits[edits:])
		}
	}
}

func TestBotAuthorOptionalRedLeavesOtherPRsAlone(t *testing.T) {
	requiresHuman := &ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionQuestion: "Is the Ubuntu 26.04 bump wanted yet?"}
	cases := []struct {
		name    string
		login   string
		body    string
		labels  []string
		verdict *ContributorLaneVerdict
		unknown bool
		// approvalReleasesFence turns on the contributor-lane policy under
		// which an owner's approval releases a workflow-path fence.
		approvalReleasesFence bool
		reason                string
		setChecks             func(*botOptionalRedHarness)
	}{
		// A workflow-path fence a trusted merger's approval releases: after
		// that approval the lane merges past a red optional check itself.
		{name: "workflow-path fence an approval releases", login: "mergeraptor[bot]", reason: contributorLaneReasonWorkflowPath, approvalReleasesFence: true},
		// A contributor agent posting as an App, with no origin marker: the
		// review.bot_authors "*[bot]" pattern does not make it another bot.
		{name: "a contributor agent's App with no marker", login: "contrib-agent[bot]"},
		// A red required check is the repair stage it always was.
		{name: "required check red", login: "mergeraptor[bot]", setChecks: func(h *botOptionalRedHarness) {
			h.checks = hgithub.CommitChecksSummary{Total: 4, Green: 2, Red: []string{"ShellCheck", "e2e (utah)"}, Failed: []string{"ShellCheck", "e2e (utah)"}, DCO: 1}
		}},
		// A cancelled or approval-held run is red but is not a failure.
		{name: "red only by cancellation", login: "mergeraptor[bot]", setChecks: func(h *botOptionalRedHarness) {
			h.checks = hgithub.CommitChecksSummary{Total: 4, Green: 3, Red: []string{"e2e (utah)"}, DCO: 1}
		}},
		{name: "checks still running", login: "mergeraptor[bot]", setChecks: func(h *botOptionalRedHarness) {
			h.checks = hgithub.CommitChecksSummary{Total: 4, Green: 2, Pending: 1, Red: []string{"e2e (utah)"}, Failed: []string{"e2e (utah)"}, DCO: 1}
		}},
		{name: "required set unknown or empty", login: "mergeraptor[bot]", unknown: true},
		{name: "held", login: "mergeraptor[bot]", labels: []string{"hold"}},
		{name: "sentinel alert", login: "mergeraptor[bot]", labels: []string{"sentinel-alert"}},
		{name: "reviewer asked for a person", login: "mergeraptor[bot]", verdict: requiresHuman},
		{name: "conflict", login: "mergeraptor[bot]", labels: []string{"needs-rebase"}},
		{name: "adopted by the hive", login: "mergeraptor[bot]", labels: []string{stagelabels.AdoptedByHive.Label()}},
		{name: "a contributor agent's PR", login: "contrib-agent[bot]", body: "<!-- hive:origin hive=another-hive -->"},
		{name: "the hive's own PR", login: testHiveAppBotLogin},
		{name: "a person's PR", login: "octocat", labels: []string{"author/human"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newBotOptionalRedHarness(t, c.verdict, !c.unknown)
			h.reason = c.reason
			if c.approvalReleasesFence {
				h.e.contributorLanePolicy = func() ContributorLanePolicy {
					return ContributorLanePolicy{Enabled: true, OwnerApprovalReleasesWorkflowFence: true}
				}
			}
			if c.setChecks != nil {
				c.setChecks(h)
			}
			rec := h.sweep(t, c.login, "sha", c.body, append([]string{"stage/060-reviewed"}, c.labels...)...)
			if strings.HasPrefix(rec.Reason, "bot-author:optional-red:") {
				t.Fatalf("parked as a bot's optional red: %s (%q)", rec.Stage, rec.Reason)
			}
		})
	}
}
