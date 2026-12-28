package dashboard

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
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
	pr := github.PullRequest{Repo: e.Verdict.Repo, Number: e.Verdict.Number}
	useDecisionAnswers(t, decisionAnswer(pr, e.Head, review.HumanChangeRequestKindApprove, e.Now.Add(-time.Hour)))
	e.Answered = requiresHumanQuestionAnswered([]string{e.Verdict.Repo}, e.Verdict.Number, e.Head, "contributor", e.Verdict)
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
	pr := github.PullRequest{Repo: answered.Repo, Number: answered.Number}
	useDecisionAnswers(t, decisionAnswer(pr, "abc123", review.HumanChangeRequestKindApprove, rhNow.Add(-time.Hour)))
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

// rhSecurityRouted is a head the security review routed to a person — the
// one shape the read-only workflow permission release may take
// (hivecommons/hive#27328): security is the sole holdout, every other
// perspective approved, no findings, trusted author, green, DCO, past the
// sensitive soak (.github/workflows is a sensitive path).
func rhSecurityRouted() requiresHumanEligibility {
	e := rhEligible()
	e.Verdict.SecurityRoutedToPerson = true
	e.Verdict.Perspectives = map[review.Perspective]review.Verdict{
		"correctness": review.VerdictApprove,
		"security":    review.VerdictRequiresHuman,
	}
	e.Verdict.RecordedAt = rhNow.Add(-5 * time.Hour)
	e.Sensitive = true
	return e
}

func TestRequiresHumanReadOnlyScopesEligible(t *testing.T) {
	e := rhSecurityRouted()
	e.ReadOnlyScopesCandidate = true
	// Before the files pass, the candidate is held only by the proof, not by
	// the security hand-off: it must reach the files pass.
	if ok, why := requiresHumanDefaultApproveEligible(e); !ok {
		t.Fatalf("a candidate past the soak must reach the files pass, got %q", why)
	}
	e.ReadOnlyScopes = []string{"actions: read"}
	e.ReadOnlyScopesKnown = true
	ok, why := requiresHumanDefaultApproveEligible(e)
	if !ok || !strings.Contains(why, "read-only workflow permissions") {
		t.Fatalf("a proved read-only addition must be eligible, got ok=%v %q", ok, why)
	}
	if !strings.Contains(why, "actions: read") {
		t.Errorf("the audit reason must name the exact permission lines: %q", why)
	}
}

func TestRequiresHumanReadOnlyScopesUnprovedStaysHuman(t *testing.T) {
	e := rhSecurityRouted()
	// The files pass ran and could not prove the diff: back to a person.
	e.ReadOnlyScopesCandidate = true
	e.ReadOnlyScopesKnown = true
	if ok, why := requiresHumanDefaultApproveEligible(e); ok || !strings.Contains(why, "read-only workflow permission") {
		t.Fatalf("an unproved diff must stay a person's, got ok=%v %q", ok, why)
	}
	// Without the opt-in the head was never a candidate.
	e.ReadOnlyScopesCandidate = false
	e.ReadOnlyScopesKnown = false
	if ok, why := requiresHumanDefaultApproveEligible(e); ok || !strings.Contains(why, "routed the head to a person") {
		t.Fatalf("without the opt-in the head stays a person's, got ok=%v %q", ok, why)
	}
}

// readOnlyScopeAdditions fails closed: a truncated listing (the forge caps
// the files endpoint) proves nothing.
func TestReadOnlyScopeAdditionsTruncatedListing(t *testing.T) {
	files := []*gh.CommitFile{{
		Filename: gh.String(".github/workflows/ci.yml"),
		Status:   gh.String("modified"),
		Patch:    gh.String("@@ -1,3 +1,4 @@\n permissions:\n   contents: read\n+  actions: read"),
	}}
	if got := readOnlyScopeAdditions(&gh.PullRequest{ChangedFiles: gh.Int(2)}, files); got != nil {
		t.Fatalf("a truncated listing must prove nothing, got %v", got)
	}
	if got := readOnlyScopeAdditions(nil, files); got != nil {
		t.Fatalf("a missing PR read must prove nothing, got %v", got)
	}
	want := []string{"actions: read"}
	if got := readOnlyScopeAdditions(&gh.PullRequest{ChangedFiles: gh.Int(1)}, files); !slices.Equal(got, want) {
		t.Fatalf("additions = %v, want %v", got, want)
	}
}

// The read-only release lifts the security hand-off and nothing else: a head
// any other gate refuses stays a person's, before the files pass and after it
// proved the change.
func TestRequiresHumanReadOnlyScopesKeepsEveryOtherGate(t *testing.T) {
	cases := []struct {
		name, want string
		tweak      func(e *requiresHumanEligibility)
	}{
		{"owner authored", "owner's own pull request", func(e *requiresHumanEligibility) { e.OwnerAuthored = true }},
		{"red checks", "checks are not green", func(e *requiresHumanEligibility) { e.CIGreen = false }},
		{"no DCO", "DCO does not pass", func(e *requiresHumanEligibility) { e.Labels = []string{"role/trusted"} }},
		{"untrusted author", "not role/trusted", func(e *requiresHumanEligibility) { e.Labels = []string{"dco"} }},
		{"finding", "findings on the head", func(e *requiresHumanEligibility) {
			e.Verdict.Findings = []review.PerspectiveFinding{{Finding: outputschema.Finding{Title: "unbounded retry", ReviewScope: "in-scope"}}}
		}},
		{"open question", "open question", func(e *requiresHumanEligibility) {
			e.Verdict.HumanSummaries = []string{"should this workflow read other runs?"}
		}},
		{"provenance call", "provenance", func(e *requiresHumanEligibility) {
			e.Verdict.HumanSummaries = []string{"the artifact provenance needs a person"}
		}},
		{"inside the soak", "soak", func(e *requiresHumanEligibility) { e.Verdict.RecordedAt = rhNow.Add(-2 * time.Hour) }},
	}
	for _, tc := range cases {
		for _, proved := range []bool{false, true} {
			e := rhSecurityRouted()
			e.ReadOnlyScopesCandidate = true
			if proved {
				e.ReadOnlyScopesKnown, e.ReadOnlyScopes = true, []string{"actions: read"}
			}
			tc.tweak(&e)
			if ok, why := requiresHumanDefaultApproveEligible(e); ok || !strings.Contains(why, tc.want) {
				t.Errorf("%s (proved=%v): got ok=%v %q, want a refusal naming %q", tc.name, proved, ok, why, tc.want)
			}
		}
	}
}

// The delegate's own gather applies the review's gates and the soak, so a
// decision an operator starts cannot skip what the sweep waits for.
func TestGatherRecordedParkSecurityHoldGates(t *testing.T) {
	on := true
	for _, tc := range []struct {
		name         string
		summary      string
		age          time.Duration
		bare, soaked bool
	}{
		{name: "bare hold past the soak", summary: "adds a workflow scope", age: 5 * time.Hour, bare: true, soaked: true},
		{name: "inside the soak", summary: "adds a workflow scope", age: 2 * time.Hour, bare: true},
		{name: "open question", summary: "is this scope wanted?", age: 5 * time.Hour, soaked: true},
		{name: "provenance call", summary: "the artifact provenance needs a person", age: 5 * time.Hour, soaked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reviewEvidenceTestEnv(t)
			if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{{
				Repo: "org/repo", Number: 8, HeadSHA: "abc123", Verdict: review.VerdictRequiresHuman, RequiresHuman: true,
				HiveAuthoredKnown: true, SecurityRoutedToPerson: true, HumanSummaries: []string{tc.summary},
				Owed: []review.Perspective{review.PerspectiveCorrectness, review.PerspectiveSecurity},
				Perspectives: map[review.Perspective]review.Verdict{
					review.PerspectiveCorrectness: review.VerdictApprove,
					review.PerspectiveSecurity:    review.VerdictRequiresHuman,
				},
				RecordedAt: time.Now().Add(-tc.age),
			}}}); err != nil {
				t.Fatal(err)
			}
			s := newFullServer(t)
			s.deps.Config.Decisions.Delegate.RequiresHumanDefaultApprove = &config.RequiresHumanDefaultApproveConfig{Enabled: &on, ReadOnlyScopes: &on}
			var in delegatedecision.Input
			s.gatherDelegatedRecordedPark("org/repo", 8, "abc123", &in)
			if !in.SecurityRequiresPerson {
				t.Fatalf("control: the head must be security-routed: %+v", in)
			}
			if in.SecuritySoleHoldout != tc.bare || in.SecurityHoldSoaked != tc.soaked {
				t.Fatalf("sole holdout = %v, soaked = %v, want %v, %v", in.SecuritySoleHoldout, in.SecurityHoldSoaked, tc.bare, tc.soaked)
			}
		})
	}
}

// The changed lines alone do not prove a release: the proof reads each
// workflow at the merge base and at the head, and any failed read refuses.
func TestProvedReadOnlyScopesReadsWholeWorkflow(t *testing.T) {
	const (
		before = "on: push\npermissions:\n  contents: read\njobs:\n  a:\n    runs-on: ubuntu-latest\n    env:\n      contents: write\n"
		scoped = "on: push\npermissions:\n  contents: read\n  actions: read\njobs:\n  a:\n    runs-on: ubuntu-latest\n    env:\n      contents: write\n"
		moved  = "on: push\npermissions:\n  contents: read\njobs:\n  a:\n    runs-on: ubuntu-latest\n    env:\n    permissions:\n      actions: read\n      contents: write\n"
	)
	for _, tc := range []struct {
		name, patch, after, failRef string
		want                        []string
	}{
		{name: "read scope added", patch: "@@ -2,2 +2,3 @@\n permissions:\n   contents: read\n+  actions: read", after: scoped, want: []string{"actions: read"}},
		{name: "header moves env entries into permissions", patch: "@@ -7,2 +7,4 @@\n     env:\n+    permissions:\n+      actions: read\n       contents: write", after: moved},
		{name: "merge base unreadable", patch: "@@ -2,2 +2,3 @@\n permissions:\n   contents: read\n+  actions: read", after: scoped, failRef: "mergebase"},
		{name: "head unreadable", patch: "@@ -2,2 +2,3 @@\n permissions:\n   contents: read\n+  actions: read", after: scoped, failRef: "headsha"},
		{name: "compare unreadable", patch: "@@ -2,2 +2,3 @@\n permissions:\n   contents: read\n+  actions: read", after: scoped, failRef: "compare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := map[string]string{"mergebase": before, "headsha": tc.after}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				ref := r.URL.Query().Get("ref")
				if strings.Contains(r.URL.Path, "/compare/") {
					ref = "compare"
				}
				body, known := bodies[ref]
				switch {
				case ref == tc.failRef:
					http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
				case ref == "compare":
					_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"mergebase"}}`))
				case known:
					_ = json.NewEncoder(w).Encode(map[string]string{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(body))})
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
				}
			}))
			defer server.Close()
			client := github.NewClient("token", "org", nil, slog.Default(), server.URL).GoGitHub()
			pr := &gh.PullRequest{
				ChangedFiles: gh.Int(1),
				Base:         &gh.PullRequestBranch{SHA: gh.String("basesha")},
				Head:         &gh.PullRequestBranch{SHA: gh.String("headsha")},
			}
			files := []*gh.CommitFile{{Filename: gh.String(".github/workflows/ci.yml"), Status: gh.String("modified"), Patch: gh.String(tc.patch)}}
			if lines := readOnlyScopeAdditions(pr, files); !slices.Equal(lines, []string{"actions: read"}) {
				t.Fatalf("control: the changed lines alone must look read-only, got %v", lines)
			}
			if got := provedReadOnlyScopes(context.Background(), client, "org", "repo", pr, files); !slices.Equal(got, tc.want) {
				t.Fatalf("proved scopes = %v, want %v", got, tc.want)
			}
		})
	}
}
