package dashboard

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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
		{Kind: "pr", Repo: "hivecommons/hive", Number: 1, Head: "a", Stage: trackerNumberNeedsDecision, Reason: reason, StageSince: &since, Labels: []string{"role/trusted"}},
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
	if got[0].Number != 1 || !got[0].StageSince.Equal(since) || got[0].SentinelAlert {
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
