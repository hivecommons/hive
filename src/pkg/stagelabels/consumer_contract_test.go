package stagelabels_test

import (
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hivelitequeue"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stagelabels cannot import prstage (prstage imports this package), so the
// fence's file list exists twice. The two copies must stay equal: a PR held
// only for a rule file or a golden file is told the same classes wherever
// the fence is named (hivecommons/hive#28724).
func TestFencedFileListMatchesPrstage(t *testing.T) {
	if stagelabels.FencedFileList != prstage.FencedFileList {
		t.Fatalf("stagelabels.FencedFileList = %q, prstage.FencedFileList = %q: the two copies of the fence's file list drifted", stagelabels.FencedFileList, prstage.FencedFileList)
	}
}

func TestClaimLabelsMatchStages(t *testing.T) {
	if got := stagelabels.Claimed.Label(); got != claims.LabelClaimed {
		t.Fatalf("claims.LabelClaimed = %q, stage table says %q", claims.LabelClaimed, got)
	}
	if got := stagelabels.PRInProgress.Label(); got != claims.LabelPRInProgress {
		t.Fatalf("claims.LabelPRInProgress = %q, stage table says %q", claims.LabelPRInProgress, got)
	}
	for _, l := range []string{claims.LegacyLabelClaimed, claims.LegacyLabelInProgress, stagelabels.LegacyCoveredByPR, stagelabels.LegacyCoveredByPRASCII, "CLAIMED"} {
		if !stagelabels.IsLegacy(l) || !stagelabels.Owned(l) {
			t.Errorf("%q should be a retired, owned label", l)
		}
	}
	if stagelabels.IsLegacy(claims.LabelClaimed) || stagelabels.IsLegacy("hive/claimed-by-bob") {
		t.Fatal("live stage label / who-modifier must not be legacy")
	}
	if !stagelabels.CarriesStageAtLeast([]string{"bug", stagelabels.MergeQueue.Label()}, stagelabels.CoveredByPR) {
		t.Fatal("mirrored PR stage should count as covered")
	}
	if stagelabels.CarriesStageAtLeast([]string{stagelabels.Claimed.Label()}, stagelabels.CoveredByPR) || stagelabels.CarriesStageAtLeast(nil, stagelabels.Actionable) {
		t.Fatal("claimed / no stage must not count as covered")
	}
}

func TestNeedsDecisionLabelMatchesConfigDefault(t *testing.T) {
	if stagelabels.IssueNeedsDecision.Label() != config.DefaultNeedsDecisionLabel {
		t.Fatalf("stage label %q != config.DefaultNeedsDecisionLabel %q", stagelabels.IssueNeedsDecision.Label(), config.DefaultNeedsDecisionLabel)
	}
	if stagelabels.NeedsDecision.Label() != config.PRNeedsDecisionStageLabel {
		t.Fatalf("stage label %q != config.PRNeedsDecisionStageLabel %q", stagelabels.NeedsDecision.Label(), config.PRNeedsDecisionStageLabel)
	}
	if stagelabels.StageBySlugFor("needs-decision", stagelabels.IssueItem) != stagelabels.IssueNeedsDecision || stagelabels.StageBySlugFor("needs-decision", stagelabels.PRItem) != stagelabels.NeedsDecision {
		t.Fatal("StageBySlugFor must resolve the shared slug per kind")
	}
}

// CoversIssue is identity, not ordinal: the parking stages sort past 040 but
// say nobody has a PR yet.
func TestCoversIssueExcludesParkingStages(t *testing.T) {
	for _, s := range []stagelabels.Stage{stagelabels.CoveredByPR, stagelabels.ReviewPending, stagelabels.Fixing, stagelabels.ReadyForHumanMerge, stagelabels.MergeQueue} {
		if !s.CoversIssue() {
			t.Errorf("%s should cover an issue", s.Label())
		}
	}
	for _, s := range []stagelabels.Stage{stagelabels.None, stagelabels.Actionable, stagelabels.TriageNeeded, stagelabels.Claimed, stagelabels.PRInProgress, stagelabels.IssueNeedsDecision, stagelabels.NeedsDecision} {
		if s.CoversIssue() {
			t.Errorf("%s must not cover an issue", s.Label())
		}
	}
	if !stagelabels.IssueCoveredByPR([]string{"bug", " Stage/040-Covered-By-PR "}) {
		t.Error("040 with stray case/space should read as covered")
	}
	if stagelabels.IssueCoveredByPR([]string{stagelabels.IssueNeedsDecision.Label(), "needs-human", "stage/055-not-a-stage"}) {
		t.Error("a parked issue with an unknown stage label must not read as covered")
	}
}

// TestConsumerStageLabelsDeriveFromTable pins every consumer's stage-label
// constant to its Table derivation (hivecommons/hive#28716): the Table is
// THE owner of the stage vocabulary, so a Table edit that renames or
// renumbers a stage must not leave a consumer package compiling green with
// a stale hand copy. askpolicy, delegatedecision, github, gfi and
// hivelitequeue now derive their constants from the table the way claims
// does; this test is the tripwire that keeps them derived.
func TestConsumerStageLabelsDeriveFromTable(t *testing.T) {
	checks := []struct {
		consumer string
		got      string
		want     string
	}{
		{"askpolicy.LabelPRDecision", askpolicy.LabelPRDecision, stagelabels.NeedsDecision.Label()},
		{"askpolicy.LabelIssueDecision", askpolicy.LabelIssueDecision, stagelabels.IssueNeedsDecision.Label()},
		{"delegatedecision.LabelNeedsDecision", delegatedecision.LabelNeedsDecision, stagelabels.NeedsDecision.Label()},
		{"delegatedecision.LabelIssueNeedsDecision", delegatedecision.LabelIssueNeedsDecision, stagelabels.IssueNeedsDecision.Label()},
		{"github.CoveredByPRLabel", github.CoveredByPRLabel, stagelabels.CoveredByPR.Label()},
		{"hivelitequeue.StageActionableLabel", hivelitequeue.StageActionableLabel, stagelabels.Actionable.Label()},
		{"hivelitequeue.StageClaimedLabel", hivelitequeue.StageClaimedLabel, stagelabels.Claimed.Label()},
		{"hivelitequeue.StageNeedsHumanLabel", hivelitequeue.StageNeedsHumanLabel, stagelabels.ReadyForHumanMerge.Label()},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %q, want the table's %q", c.consumer, c.got, c.want)
		}
	}
	contains := func(list []string, want string) bool {
		for _, l := range list {
			if l == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{stagelabels.IssueNeedsDecision.Label(), stagelabels.NeedsDecision.Label()} {
		if !contains(gfi.AlwaysExcludeLabels, want) {
			t.Errorf("gfi.AlwaysExcludeLabels must exclude the decision park %q", want)
		}
	}
	for _, want := range []string{
		stagelabels.Claimed.Label(), stagelabels.PRInProgress.Label(), stagelabels.CoveredByPR.Label(),
		stagelabels.LegacyInProgress, stagelabels.LegacyCoveredByPRASCII, stagelabels.LegacyCoveredByPR,
	} {
		if !contains(gfi.DefaultExcludeLabels, want) {
			t.Errorf("gfi.DefaultExcludeLabels must exclude %q", want)
		}
	}
}

// TestPossiblyExistingLabelMatchesConfig pins the prior-art park signal
// (hivecommons/hive#13575): config's hard-suppress reader and the stage
// table must spell stage/017 the same way, or a parked issue would be
// claimable.
func TestPossiblyExistingLabelMatchesConfig(t *testing.T) {
	if stagelabels.PossiblyExisting.Label() != config.PossiblyExistsStageLabel {
		t.Fatalf("stage label %q != config.PossiblyExistsStageLabel %q", stagelabels.PossiblyExisting.Label(), config.PossiblyExistsStageLabel)
	}
	if got := (config.IssueFilterConfig{}).HardSuppressIssueBucket([]string{"bug", stagelabels.PossiblyExisting.Label()}); got != config.PossiblyExistsStageLabel {
		t.Fatalf("HardSuppressIssueBucket = %q, want the 017 label", got)
	}
}

// TestPossiblyExistingStage: 017 is an issue-only parking bay between 015
// and 020; leaving it is never a regression.
func TestPossiblyExistingStage(t *testing.T) {
	s := stagelabels.PossiblyExisting
	if s.Number() != 17 || s.Slug() != "possible-existing" || s.String() != "017-possible-existing" {
		t.Fatalf("017 identity: %d %q %q", s.Number(), s.Slug(), s.String())
	}
	if !s.Applies(stagelabels.IssueItem) || s.Applies(stagelabels.PRItem) {
		t.Fatal("017 must be issue-only")
	}
	if !stagelabels.TriageNeeded.Before(s) || !s.Before(stagelabels.Claimed) {
		t.Fatal("017 sits between 015 and 020")
	}
	if s.Dwell() != 0 {
		t.Fatalf("017 is open-ended (parked on the author), dwell %v", s.Dwell())
	}
	for _, to := range []stagelabels.Stage{stagelabels.Actionable, stagelabels.TriageNeeded} {
		if stagelabels.IsRegression(s, to) {
			t.Errorf("017 → %v flagged as regression", to)
		}
	}
	if stagelabels.IsRegression(stagelabels.Claimed, s) {
		t.Fatal("020 → 017 is a lapsed reservation, not a regression (like → 010)")
	}
	if !stagelabels.IsRegression(stagelabels.PRInProgress, s) {
		t.Fatal("030 → 017 must be a regression, like → 010")
	}
}
