package dashboard

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
)

var rhNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// rhEligible is a verified, zero-findings requires_human head by a trusted
// author, green and DCO-signed, whose verdict stood for 2h.
func rhEligible() requiresHumanEligibility {
	return requiresHumanEligibility{
		Verdict: review.Aggregate{
			Repo: "hivecommons/hive", Number: 21972, HeadSHA: "abc123", Verdict: review.VerdictRequiresHuman, RequiresHuman: true,
			HumanSummaries: []string{"verified every digest against Docker Hub and go.dev; CODEOWNERS-covered paths"},
			Perspectives:   map[review.Perspective]review.Verdict{"correctness": review.VerdictApprove},
			RecordedAt:     rhNow.Add(-2 * time.Hour),
		},
		VerdictKnown:  true,
		Head:          "abc123",
		Labels:        []string{"role/trusted", "dco", "stage/085-needs-decision"},
		CIGreen:       true,
		Now:           rhNow,
		Soak:          config.DefaultRequiresHumanDefaultApproveSoak,
		SensitiveSoak: config.DefaultRequiresHumanDefaultApproveSensitiveSoak,
	}
}

func TestRequiresHumanDefaultApproveEligibleAfterSoak(t *testing.T) {
	ok, why := requiresHumanDefaultApproveEligible(rhEligible())
	if !ok {
		t.Fatalf("verified requires_human head past the soak must be eligible, got %q", why)
	}
	if !strings.Contains(why, "verified requires_human") {
		t.Errorf("audit reason = %q, want it to name the rule", why)
	}
}

func TestRequiresHumanDefaultApproveSensitiveSoak(t *testing.T) {
	e := rhEligible()
	e.Sensitive = true
	if ok, why := requiresHumanDefaultApproveEligible(e); ok || !strings.Contains(why, "soak") {
		t.Errorf("sensitive head at 2h must wait for the 4h soak, got ok=%v %q", ok, why)
	}
	e.Verdict.RecordedAt = rhNow.Add(-5 * time.Hour)
	if ok, why := requiresHumanDefaultApproveEligible(e); !ok || !strings.Contains(why, "sensitive") {
		t.Errorf("sensitive head past the 4h soak must be eligible, got ok=%v %q", ok, why)
	}
}

func TestRequiresHumanDefaultApproveStaysHuman(t *testing.T) {
	cases := map[string]func(*requiresHumanEligibility){
		"before soak": func(e *requiresHumanEligibility) { e.Verdict.RecordedAt = rhNow.Add(-10 * time.Minute) },
		"no soak start": func(e *requiresHumanEligibility) {
			e.Verdict.RecordedAt = time.Time{}
			e.Since = time.Time{}
		},
		"sentinel alert": func(e *requiresHumanEligibility) { e.SentinelAlert = true },
		"open question": func(e *requiresHumanEligibility) {
			e.Verdict.DecisionQuestion = "should this merge ahead of the workflow edit?"
		},
		"question in notes": func(e *requiresHumanEligibility) {
			e.Verdict.HumanSummaries = []string{"is the new digest the upstream one?"}
		},
		"licence call": func(e *requiresHumanEligibility) {
			e.Verdict.HumanSummaries = []string{"the vendored file changes its license header"}
		},
		"provenance call": func(e *requiresHumanEligibility) {
			e.Verdict.Reasons = []string{"provenance of the binary is not established"}
		},
		"non-trusted author": func(e *requiresHumanEligibility) {
			e.Labels = []string{"role/contributor", "dco"}
		},
		"red checks":  func(e *requiresHumanEligibility) { e.CIGreen = false },
		"dco missing": func(e *requiresHumanEligibility) { e.Labels = []string{"role/trusted", "no-dco"} },
		"dco unknown": func(e *requiresHumanEligibility) { e.Labels = []string{"role/trusted"} },
		"findings": func(e *requiresHumanEligibility) {
			e.Verdict.Findings = []review.PerspectiveFinding{{Perspective: "correctness", Finding: outputschema.Finding{Title: "wrong digest", Severity: outputschema.SeverityHigh}}}
		},
		"changes requested": func(e *requiresHumanEligibility) {
			e.Verdict.Perspectives = map[review.Perspective]review.Verdict{"correctness": review.VerdictChangesRequested}
		},
		"security routed to person": func(e *requiresHumanEligibility) { e.Verdict.SecurityRoutedToPerson = true },
		"verdict on old head":       func(e *requiresHumanEligibility) { e.Head = "def456" },
		"no verdict":                func(e *requiresHumanEligibility) { e.VerdictKnown = false },
		"not requires_human": func(e *requiresHumanEligibility) {
			e.Verdict.Verdict, e.Verdict.RequiresHuman = review.VerdictApprove, false
		},
	}
	for name, mut := range cases {
		e := rhEligible()
		mut(&e)
		if ok, why := requiresHumanDefaultApproveEligible(e); ok {
			t.Errorf("%s: must stay human, got eligible (%q)", name, why)
		}
	}
}

func TestRequiresHumanCandidatesPicksRequiresHumanParks(t *testing.T) {
	since := rhNow.Add(-3 * time.Hour)
	reason := stageengine.StageReasonVerdictRequiresHuman
	items := []StageTrackerItem{
		{Kind: "pr", Repo: "hivecommons/hive", Number: 1, Head: "a", Author: "someone", Stage: trackerNumberNeedsDecision, Reason: reason, StageSince: &since, Labels: []string{"role/trusted"}},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 2, Head: "b", Stage: trackerNumberNeedsDecision, Reason: reason, ciRed: true},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 3, Head: "c", Stage: trackerNumberNeedsDecision, Reason: reason, ciChecking: true},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 4, Head: "d", Stage: trackerNumberNeedsDecision, Reason: reason, OnHold: true},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 5, Head: "e", Stage: trackerNumberNeedsDecision, Reason: "sentinel"},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 6, Head: "", Stage: trackerNumberNeedsDecision, Reason: reason},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 7, Head: "g", Stage: 70, Reason: reason},
		{Kind: "pr", Repo: "hivecommons/hive", Number: 8, Head: "h", Stage: trackerNumberNeedsDecision, Reason: reason, SentinelAlert: true},
	}
	got := requiresHumanCandidates(items, nil)
	if len(got) != 2 {
		t.Fatalf("candidates = %+v, want #1 and #8", got)
	}
	if got[0].Number != 1 || got[0].Author != "someone" || !got[0].StageSince.Equal(since) || got[0].SentinelAlert {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Number != 8 || !got[1].SentinelAlert {
		t.Errorf("second = %+v, want #8 carrying its sentinel alert", got[1])
	}
}

func TestRequiresHumanDefaultApproveOffByDefault(t *testing.T) {
	cands := []requiresHumanCandidate{{Repo: "hivecommons/hive", Number: 21972, Head: "abc123", Labels: []string{"role/trusted", "dco"}}}
	lookup := func(string, int, string) (review.Aggregate, bool) { return rhEligible().Verdict, true }
	for name, srv := range map[string]*Server{
		"nil server config": {},
		"default config":    {deps: &Dependencies{Config: &config.Config{}}},
	} {
		srv.reviewQuestionAuto.path = filepath.Join(t.TempDir(), "markers.json")
		if srv.requiresHumanDefaultApproveEnabled() {
			t.Errorf("%s: rule must be off unless opted in", name)
		}
		if n := srv.autoApproveRequiresHuman(context.Background(), cands, lookup, rhNow, 3); n != 0 {
			t.Errorf("%s: off rule started %d decisions", name, n)
		}
		if srv.reviewQuestionAuto.seen("hivecommons/hive", 21972, "abc123") {
			t.Errorf("%s: off rule must not touch the ledger", name)
		}
	}
}

func TestRequiresHumanDefaultApproveOnKeepsIneligibleHead(t *testing.T) {
	on := true
	cfg := &config.Config{}
	cfg.Decisions.Delegate.RequiresHumanDefaultApprove = &config.RequiresHumanDefaultApproveConfig{Enabled: &on}
	srv := &Server{deps: &Dependencies{Config: cfg}}
	srv.reviewQuestionAuto.path = filepath.Join(t.TempDir(), "markers.json")
	if !srv.requiresHumanDefaultApproveEnabled() {
		t.Fatal("enabled: true must turn the rule on")
	}
	cands := []requiresHumanCandidate{{Repo: "hivecommons/hive", Number: 21972, Head: "abc123", Labels: []string{"role/trusted", "dco"}, SentinelAlert: true}}
	lookup := func(string, int, string) (review.Aggregate, bool) { return rhEligible().Verdict, true }
	if n := srv.autoApproveRequiresHuman(context.Background(), cands, lookup, rhNow, 3); n != 0 {
		t.Errorf("a sentinel-alert head started %d decisions", n)
	}
	if srv.reviewQuestionAuto.seen("hivecommons/hive", 21972, "abc123") {
		t.Error("a head kept for a person must not be marked decided")
	}
}

// The owner's own answer never clears the question for the delegate on the
// owner's own PR: GitHub refuses that login's Approve review, so the
// delegate default-approving would stand in as the second trusted account
// with no second human involved. The ownership pass waits on a person
// instead (hivecommons/hive#25460).
func TestRequiresHumanDefaultApproveKeepsOwnerAuthoredAnswerForAPerson(t *testing.T) {
	e := rhEligible()
	e.Verdict.DecisionQuestion = "should this merge ahead of the workflow edit?"
	e.OwnerAuthored = true
	store := review.NewHumanChangeRequests("")
	previous := ownershipDecisionAnswers
	ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { ownershipDecisionAnswers = previous })
	pr := github.PullRequest{Repo: e.Verdict.Repo, Number: e.Verdict.Number}
	if err := store.Record(decisionAnswer(pr, e.Head, review.HumanChangeRequestKindApprove, e.Now.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	e.Answered = requiresHumanQuestionAnswered([]string{e.Verdict.Repo}, e.Verdict.Number, e.Head, "someone-else", e.Verdict)
	if !e.Answered {
		t.Fatal("the recorded approval must read as answered")
	}
	ok, why := requiresHumanDefaultApproveEligible(e)
	if ok {
		t.Fatalf("an owner-authored answered head must stay a person's, got eligible (%q)", why)
	}
	if !strings.Contains(why, "owner's own pull request") {
		t.Errorf("reason = %q, want it to name the owner's own pull request", why)
	}
	// The same answered head by anybody else stays eligible: the exclusion
	// is the owner-authored case only.
	e.OwnerAuthored = false
	if ok, why := requiresHumanDefaultApproveEligible(e); !ok {
		t.Fatalf("a contributor-authored answered head must stay eligible, got %q", why)
	}
}

// The author's own answer never clears the question either, on a PR the
// owner did NOT author: a merger-tier entry in dashboard.authorized_users is
// a trusted merger but not an owner, and GitHub refuses an author's Approve
// review of their own pull request just the same, so counting a self-answer
// would let the delegate admit the head with no second human — the exact
// invariant the OwnerAuthored rule states (hivecommons/hive#25460).
func TestRequiresHumanDefaultApproveKeepsSelfAnsweredQuestionForAPerson(t *testing.T) {
	for _, tc := range []struct {
		name   string
		author string
		want   bool
	}{
		{name: "answered by somebody else", author: "someone-else", want: true},
		{name: "answered by the author", author: "Danathar"},
		{name: "answered by the author, @-spelled", author: "@danathar"},
		{name: "answered by the author, differently cased", author: "DANATHAR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := rhEligible()
			e.Verdict.DecisionQuestion = "should this merge ahead of the workflow edit?"
			store := review.NewHumanChangeRequests("")
			previous := ownershipDecisionAnswers
			ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return store }
			t.Cleanup(func() { ownershipDecisionAnswers = previous })
			pr := github.PullRequest{Repo: e.Verdict.Repo, Number: e.Verdict.Number}
			// decisionAnswer records the approval as @Danathar's.
			if err := store.Record(decisionAnswer(pr, e.Head, review.HumanChangeRequestKindApprove, e.Now.Add(-time.Hour))); err != nil {
				t.Fatal(err)
			}
			e.Answered = requiresHumanQuestionAnswered([]string{e.Verdict.Repo}, e.Verdict.Number, e.Head, tc.author, e.Verdict)
			if e.Answered != tc.want {
				t.Fatalf("Answered = %v, want %v", e.Answered, tc.want)
			}
			ok, why := requiresHumanDefaultApproveEligible(e)
			if ok != tc.want {
				t.Fatalf("eligible = %v (%q), want %v", ok, why, tc.want)
			}
			if !tc.want && !strings.Contains(why, "open question") {
				t.Errorf("reason = %q, want it to name the open question", why)
			}
		})
	}
}

// The owner exclusion is not scoped to questions: an owner-authored
// requires_human head with no detectable question at all stays a person's
// too, because GitHub refuses the owner's own Approve review just the same
// and the delegate must not stand in as the second trusted account
// (hivecommons/hive#25460).
func TestRequiresHumanDefaultApproveKeepsOwnerAuthoredHeadWithoutQuestion(t *testing.T) {
	e := rhEligible()
	e.OwnerAuthored = true
	ok, why := requiresHumanDefaultApproveEligible(e)
	if ok {
		t.Fatalf("an owner-authored head with no question must stay a person's, got eligible (%q)", why)
	}
	if !strings.Contains(why, "owner's own pull request") {
		t.Errorf("reason = %q, want it to name the owner's own pull request", why)
	}
	// The same head by anybody else stays eligible: the exclusion is the
	// owner-authored case only.
	e.OwnerAuthored = false
	if ok, why := requiresHumanDefaultApproveEligible(e); !ok {
		t.Fatalf("a contributor-authored head with no question must stay eligible, got %q", why)
	}
}

// The sweep skips an owner-authored head end to end: no delegated decision
// starts and the head is not marked decided. The captured DEBUG log is what
// keeps the test honest: without the isOwnerLogin wiring the sweep would
// bail one step later at the PR read (no GitHub client in this server) and
// the counters below would look identical, so the test asserts the skip
// came from the owner gate and that the PR read was never reached.
func TestRequiresHumanDefaultApproveSkipsOwnerAuthoredHead(t *testing.T) {
	on := true
	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{"owner"}
	cfg.Decisions.Delegate.RequiresHumanDefaultApprove = &config.RequiresHumanDefaultApproveConfig{Enabled: &on}
	srv := &Server{deps: &Dependencies{Config: cfg}}
	srv.reviewQuestionAuto.path = filepath.Join(t.TempDir(), "markers.json")
	var logs bytes.Buffer
	srv.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if !srv.isOwnerLogin("owner") {
		t.Fatal("the sweep's owner wiring must read dashboard.authorized_users")
	}
	answered := rhEligible().Verdict
	answered.DecisionQuestion = "should this merge ahead of the workflow edit?"
	plain := rhEligible().Verdict
	plain.HeadSHA = "def456"
	store := review.NewHumanChangeRequests("")
	previous := ownershipDecisionAnswers
	ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { ownershipDecisionAnswers = previous })
	pr := github.PullRequest{Repo: answered.Repo, Number: answered.Number}
	if err := store.Record(decisionAnswer(pr, "abc123", review.HumanChangeRequestKindApprove, rhNow.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	cands := []requiresHumanCandidate{
		{Repo: "hivecommons/hive", Number: 21972, Head: "abc123", Author: "owner", Labels: []string{"role/trusted", "dco"}},
		{Repo: "hivecommons/hive", Number: 21973, Head: "def456", Author: "owner", Labels: []string{"role/trusted", "dco"}},
	}
	lookup := func(_ string, number int, _ string) (review.Aggregate, bool) {
		if number == 21973 {
			return plain, true
		}
		return answered, true
	}
	if n := srv.autoApproveRequiresHuman(context.Background(), cands, lookup, rhNow, 3); n != 0 {
		t.Errorf("owner-authored heads started %d decisions", n)
	}
	if srv.reviewQuestionAuto.seen("hivecommons/hive", 21972, "abc123") || srv.reviewQuestionAuto.seen("hivecommons/hive", 21973, "def456") {
		t.Error("an owner-authored head must not be marked decided")
	}
	logged := logs.String()
	if !strings.Contains(logged, "owner's own pull request") {
		t.Errorf("the owner gate must be what skips the heads, log = %q", logged)
	}
	if strings.Contains(logged, "PR read failed") {
		t.Errorf("the sweep must not reach the PR read on an owner-authored head, log = %q", logged)
	}
}
