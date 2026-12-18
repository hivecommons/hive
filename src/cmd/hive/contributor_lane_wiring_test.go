package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

func TestContributorLanePolicyFuncReadsConfig(t *testing.T) {
	if contributorLanePolicyFunc(nil)().Enabled {
		t.Fatal("nil config must disable the tier")
	}
	cfg := &config.Config{HiveID: "hive-prod"}
	policy := contributorLanePolicyFunc(cfg)()
	if !policy.Enabled || policy.HiveID != "hive-prod" || policy.Soak != time.Duration(config.DefaultContributorLaneSoakMinutes)*time.Minute || !policy.RequireReviewerVerdict || policy.AutoPromoteAfterMergedPR != config.DefaultContributorTierAutoPromoteAfterMerged {
		t.Fatalf("default policy = %+v", policy)
	}
	for _, label := range config.DefaultContributorLaneExcludeLabels {
		if !policy.ExcludeLabels[label] {
			t.Fatalf("exclude labels %v missing %q", policy.ExcludeLabels, label)
		}
	}
	if !policy.RequireTiers["trusted"] || !policy.RequireTiers["merger"] || len(policy.RequireTiers) != 2 {
		t.Fatalf("default require tiers = %v, want trusted+merger", policy.RequireTiers)
	}
	off := false
	cfg.AutoMerge.ContributorLane = config.ContributorLaneAutoMergeConfig{Enabled: &off, SoakMinutes: 15, RequireReviewerVerdict: &off, Repos: []string{"Widget"}, RequireTiers: []string{"Advisor"}}
	cfg.AutoMerge.ContributorTier = config.ContributorTierAutoMergeConfig{AutoPromoteAfterMerged: 9}
	policy = contributorLanePolicyFunc(cfg)()
	if policy.Enabled || policy.Soak != 15*time.Minute || policy.RequireReviewerVerdict || !policy.Repos["widget"] || policy.AutoPromoteAfterMergedPR != 9 {
		t.Fatalf("explicit policy = %+v", policy)
	}
	if !policy.RequireTiers["advisor"] || len(policy.RequireTiers) != 1 {
		t.Fatalf("explicit require tiers = %v, want advisor", policy.RequireTiers)
	}
}

func TestContributorLaneReviewerConfigured(t *testing.T) {
	if contributorLaneReviewerConfigured(nil) {
		t.Fatal("nil config has no reviewer")
	}
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{
		Agents: map[string]config.AgentConfig{
			"coder":    {Enabled: true, Role: "implementer"},
			"disabled": {Enabled: false, Role: "reviewer"},
		},
	}}
	if contributorLaneReviewerConfigured(cfg) {
		t.Fatal("disabled reviewers must not count")
	}
	cfg.Agents["paused"] = config.AgentConfig{Enabled: true, Paused: true, Role: "reviewer"}
	if !contributorLaneReviewerConfigured(cfg) {
		t.Fatal("a paused reviewer is still configured")
	}
	cfg.Agents["critic"] = config.AgentConfig{Enabled: true, Role: "reviewer"}
	if !contributorLaneReviewerConfigured(cfg) {
		t.Fatal("enabled reviewer role should count")
	}
	cfg.Review.ReviewerAgents = []string{"coder"}
	if !contributorLaneReviewerConfigured(cfg) {
		t.Fatal("explicit reviewer_agents membership should count")
	}
	cfg.Review.ReviewerAgents = []string{"nobody"}
	if contributorLaneReviewerConfigured(cfg) {
		t.Fatal("explicit reviewer_agents list excludes every agent")
	}
}

func TestContributorLaneVerdictFuncPausedReviewers(t *testing.T) {
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(t.TempDir(), "verdicts", review.ReviewVerdictsFile)
	t.Cleanup(func() { review.ReviewVerdictsPath = orig })
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"reviewer": {Enabled: true, Role: "reviewer", Paused: true},
	}}}
	cfg.Review.RequireApproval = true
	gate := contributorLaneVerdictFunc(cfg, nil)
	if v := gate("acme/widget", 7, "sha7"); !v.Configured || !v.ReviewPaused || v.Approved || v.ReviewOff {
		t.Fatalf("paused reviewer without a verdict must wait, not become unconfigured: %+v", v)
	}
	artifact := review.Artifact{Items: []review.Aggregate{
		{Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Verdict: review.VerdictApprove, MergeEligible: true},
		{Repo: "acme/widget", Number: 8, HeadSHA: "sha8", Verdict: review.VerdictChangesRequested},
	}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, artifact); err != nil {
		t.Fatal(err)
	}
	if v := gate("acme/widget", 7, "sha7"); !v.Approved {
		t.Fatalf("pause must not erase a recorded approval: %+v", v)
	}
	if v := gate("acme/widget", 8, "sha8"); v.Approved || v.Verdict != string(review.VerdictChangesRequested) {
		t.Fatalf("pause must not erase a recorded change request: %+v", v)
	}
	cfg.Agents["other"] = config.AgentConfig{Enabled: true, Role: "reviewer"}
	if v := gate("acme/widget", 7, "newhead"); v.ReviewPaused || v.Approved {
		t.Fatalf("an available reviewer can review the new head: %+v", v)
	}
	cfg.Review.ReviewerAgents = []string{"reviewer"}
	if v := gate("acme/widget", 7, "newhead"); !v.ReviewPaused || v.Approved {
		t.Fatalf("an excluded reviewer cannot clear the pause: %+v", v)
	}
	cfg.Agents["reviewer"] = config.AgentConfig{Enabled: true, Role: "reviewer"}
	if v := gate("acme/widget", 7, "newhead"); v.ReviewPaused || !v.Configured || v.Approved {
		t.Fatalf("resume must clear the pause without approving an unreviewed head: %+v", v)
	}
}

func TestContributorLaneVerdictFunc(t *testing.T) {
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(t.TempDir(), "verdicts", review.ReviewVerdictsFile)
	defer func() { review.ReviewVerdictsPath = orig }()

	noReviewer := &config.Config{}
	if v := contributorLaneVerdictFunc(noReviewer, nil)("acme/widget", 7, "sha7"); v.Configured {
		t.Fatalf("no reviewer configured should be unconfigured: %+v", v)
	}
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}}}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 7, "sha7"); !v.Configured || v.Approved {
		t.Fatalf("missing artifact must fail closed: %+v", v)
	}
	artifact := review.Artifact{Items: []review.Aggregate{
		{Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Verdict: review.VerdictApprove, MergeEligible: true},
		{Repo: "acme/widget", Number: 8, HeadSHA: "sha8", Verdict: review.VerdictChangesRequested},
	}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, artifact); err != nil {
		t.Fatal(err)
	}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 7, "sha7"); !v.Configured || !v.Approved || v.Verdict != string(review.VerdictApprove) {
		t.Fatalf("approved head = %+v", v)
	}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 7, "sha9"); v.Approved || v.Verdict != "" {
		t.Fatalf("stale head must not be approved: %+v", v)
	}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 8, "sha8"); v.Approved || v.Verdict != string(review.VerdictChangesRequested) {
		t.Fatalf("request-changes = %+v", v)
	}
}

// A reviewer agent with the review swarm off (review.require_approval or
// review.fan_out unset) never produces a verdict: the planner only plans
// maintainer-answered heads. The gate must say so (ReviewOff) instead of
// reading as a verdict on its way (hive-wild-mole, Danathar/sensi#681).
func TestContributorLaneVerdictFuncReviewSwarmOff(t *testing.T) {
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(t.TempDir(), "verdicts", review.ReviewVerdictsFile)
	defer func() { review.ReviewVerdictsPath = orig }()

	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"reviewer": {Enabled: true, Role: "reviewer"}}}}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 7, "sha7"); !v.Configured || v.Approved || !v.ReviewOff {
		t.Fatalf("swarm off, no artifact: %+v, want Configured and ReviewOff", v)
	}
	artifact := review.Artifact{Items: []review.Aggregate{
		{Repo: "acme/widget", Number: 8, HeadSHA: "sha8", Verdict: review.VerdictChangesRequested},
	}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, artifact); err != nil {
		t.Fatal(err)
	}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 7, "sha7"); !v.ReviewOff {
		t.Fatalf("swarm off, unreviewed head: %+v, want ReviewOff", v)
	}
	if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 8, "sha8"); v.ReviewOff || v.Verdict != string(review.VerdictChangesRequested) {
		t.Fatalf("swarm off, recorded verdict: %+v, want the verdict and no ReviewOff", v)
	}
	for _, tc := range []struct {
		name                    string
		requireApproval, fanOut bool
		wantOff                 bool
	}{
		{"fan_out alone", false, true, true},
		// require_approval implies fan_out (hivecommons/hive#22933), so this
		// is no longer review-off and a verdict is on its way.
		{"require_approval alone", true, false, false},
		{"both on", true, true, false},
	} {
		cfg.Review.RequireApproval, cfg.Review.FanOut = tc.requireApproval, tc.fanOut
		if v := contributorLaneVerdictFunc(cfg, nil)("acme/widget", 7, "sha7"); v.ReviewOff != tc.wantOff {
			t.Fatalf("%s: ReviewOff = %v, want %v", tc.name, v.ReviewOff, tc.wantOff)
		}
	}
}

func TestContributorLaneVerdictFromArtifactNormalizesLegacyRequiresHuman(t *testing.T) {
	artifact := review.Artifact{Items: []review.Aggregate{{
		Repo:           "acme/widget",
		Number:         7,
		HeadSHA:        "sha7",
		Verdict:        review.VerdictRequiresHuman,
		RequiresHuman:  true,
		HumanSummaries: []string{"correctness requires human: field is plumbed but never populated; add the producer."},
		Perspectives:   map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictRequiresHuman},
	}}}

	got := contributorLaneVerdictFromArtifact(artifact, "acme/widget", 7, "sha7", false)

	if got.Verdict != string(review.VerdictChangesRequested) || got.Approved || got.DecisionRequested {
		t.Fatalf("verdict = %+v, want normalized changes_requested", got)
	}
}

func TestContributorLaneVerdictFromArtifactPrefersNewestHeadAggregate(t *testing.T) {
	old := time.Date(2026, 10, 17, 1, 0, 0, 0, time.UTC)
	newer := old.Add(time.Hour)
	artifact := review.Artifact{Items: []review.Aggregate{
		{
			Repo:           "acme/widget",
			Number:         7,
			HeadSHA:        "sha7",
			BodyDigest:     "old-body",
			Verdict:        review.VerdictRequiresHuman,
			HumanSummaries: []string{"security requires human: old body"},
			RecordedAt:     old,
		},
		{
			Repo:           "acme/widget",
			Number:         7,
			HeadSHA:        "sha7",
			BodyDigest:     "new-body",
			Verdict:        review.VerdictRequiresHuman,
			HumanSummaries: []string{"security requires human: current body"},
			RecordedAt:     newer,
		},
	}}

	got := contributorLaneVerdictFromArtifact(artifact, "acme/widget", 7, "sha7", false)

	if got.Verdict != string(review.VerdictRequiresHuman) || len(got.HumanSummaries) != 1 || got.HumanSummaries[0] != "security requires human: current body" {
		t.Fatalf("verdict = %+v, want newest body aggregate", got)
	}
}

// ReviewAskedAt is when the reviews behind an approving verdict for the head
// were asked for, the time the merge lanes compare with a PR author's reply
// in one of the hive's own review threads. It is the earliest dispatch, not
// when a report arrived or a collect merged the verdict: a review takes
// minutes, and a reply written while it ran would then look older than a
// review that never saw it. It is known only when every perspective the
// verdict holds has a report with a dispatch time for the head: with one
// missing, the earliest known time could be later than the true earliest.
// A verdict re-stamped from an earlier head with no session holds no report
// and has none, and neither has an advisory review or a verdict that is not
// an approve.
func TestContributorLaneVerdictFromArtifactReviewAskedAt(t *testing.T) {
	asked := time.Date(2026, 11, 27, 17, 3, 0, 0, time.UTC)
	received := asked.Add(6 * time.Minute)
	collected := received.Add(4 * time.Minute)
	// receipt is a report asked for at at and received six minutes later;
	// a zero at is a report with no dispatch of its own.
	receipt := func(p review.Perspective, at time.Time) review.ReportReceipt {
		r := review.ReportReceipt{Perspective: p, Agent: "reviewer", ReceivedAt: received}
		if !at.IsZero() {
			r.DispatchedAt, r.ReceivedAt = at, at.Add(6*time.Minute)
		}
		return r
	}
	both := map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove, review.PerspectiveSecurity: review.VerdictApprove}
	approve := func(mut func(*review.Aggregate)) review.Aggregate {
		agg := review.Aggregate{Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Verdict: review.VerdictApprove, MergeEligible: true,
			Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove},
			RecordedAt:   collected.Add(18 * time.Hour), FirstRecordedAt: collected,
			ReportReceipts: []review.ReportReceipt{receipt(review.PerspectiveCorrectness, asked)}}
		if mut != nil {
			mut(&agg)
		}
		return agg
	}
	for _, tc := range []struct {
		name string
		agg  review.Aggregate
		want time.Time
	}{
		{"reviewed head: when the review was asked for, not when it arrived", approve(nil), asked},
		{"two perspectives: the earliest dispatch", approve(func(a *review.Aggregate) {
			a.Perspectives = both
			a.ReportReceipts = []review.ReportReceipt{receipt(review.PerspectiveSecurity, asked.Add(3*time.Minute)), receipt(review.PerspectiveCorrectness, asked)}
		}), asked},
		{"two perspectives, one report with no dispatch of its own", approve(func(a *review.Aggregate) {
			a.Perspectives = both
			a.ReportReceipts = []review.ReportReceipt{receipt(review.PerspectiveSecurity, time.Time{}), receipt(review.PerspectiveCorrectness, asked)}
		}), time.Time{}},
		{"two perspectives, one with no report", approve(func(a *review.Aggregate) { a.Perspectives = both }), time.Time{}},
		{"no perspective recorded", approve(func(a *review.Aggregate) { a.Perspectives = nil }), time.Time{}},
		{"delta session", approve(func(a *review.Aggregate) {
			a.Delta = &review.DeltaReviewInfo{PreviousHead: "sha6", ChangedLines: 12}
		}), asked},
		{"re-stamped with no session", approve(func(a *review.Aggregate) {
			a.Delta = &review.DeltaReviewInfo{PreviousHead: "sha6", Trivial: true, BaseSync: true}
			a.ReportReceipts = nil
		}), time.Time{}},
		{"an advisory report: received, never dispatched", approve(func(a *review.Aggregate) {
			a.ReportReceipts = append(a.ReportReceipts, receipt(review.PerspectiveCorrectness, time.Time{}))
		}), time.Time{}},
		{"approve that is not merge-eligible", approve(func(a *review.Aggregate) { a.MergeEligible = false }), time.Time{}},
		{"changes requested", approve(func(a *review.Aggregate) { a.Verdict, a.MergeEligible = review.VerdictChangesRequested, false }), time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact := review.Artifact{Items: []review.Aggregate{tc.agg}}
			got := contributorLaneVerdictFromArtifact(artifact, "acme/widget", 7, "sha7", artifact.HasAggregateApproval("acme/widget", 7, "sha7"))
			if !got.ReviewAskedAt.Equal(tc.want) {
				t.Fatalf("ReviewAskedAt = %s, want %s (verdict %+v)", got.ReviewAskedAt, tc.want, got)
			}
		})
	}
	// An approve the caller could not confirm carries no time either.
	artifact := review.Artifact{Items: []review.Aggregate{approve(nil)}}
	if got := contributorLaneVerdictFromArtifact(artifact, "acme/widget", 7, "sha7", false); got.Approved || !got.ReviewAskedAt.IsZero() {
		t.Fatalf("unconfirmed approve: Approved=%v ReviewAskedAt=%s, want neither", got.Approved, got.ReviewAskedAt)
	}
}

// hivecommons/hive#13205: the reviewer wrote head_sha "98489e7" and the
// aggregate was keyed by it, so the lane's full-head lookup found nothing
// and logged contributor-lane:no-verdict every cycle although the swarm had
// approved the current head.
func TestContributorLaneVerdictFromArtifactMatchesAbbreviatedHead(t *testing.T) {
	const full = "98489e7ba141fc60c30c9aaf47774dc42f9b1c76"
	artifact := review.Artifact{Items: []review.Aggregate{{
		Repo:          "hivecommons/hive",
		Number:        13205,
		HeadSHA:       "98489e7",
		Verdict:       review.VerdictApprove,
		MergeEligible: true,
	}}}

	got := contributorLaneVerdictFromArtifact(artifact, "hivecommons/hive", 13205, full, artifact.HasAggregateApproval("hivecommons/hive", 13205, full))

	if !got.Configured || !got.Approved || got.Verdict != string(review.VerdictApprove) {
		t.Fatalf("verdict = %+v, want approved verdict found via the abbreviated head", got)
	}
}

// A missing artifact is normal before the first review, but malformed data
// remains actionable. Both cases must keep the contributor gate closed.
func TestContributorLaneVerdictArtifactLogging(t *testing.T) {
	dir := t.TempDir()
	old, legacy := review.ReviewVerdictsPath, review.LegacyReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(dir, "verdicts.json")
	review.LegacyReviewVerdictsPath = filepath.Join(dir, "legacy.json")
	t.Cleanup(func() { review.ReviewVerdictsPath, review.LegacyReviewVerdictsPath = old, legacy })
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}}}
	var logs bytes.Buffer
	gate := contributorLaneVerdictFunc(cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	for i := 0; i < 3; i++ {
		if got := gate("acme/widget", 7, "sha7"); !got.Configured || got.Approved {
			t.Fatalf("missing artifact: %+v", got)
		}
	}
	if logs.Len() != 0 {
		t.Fatalf("missing artifact logged: %s", logs.String())
	}
	if err := os.WriteFile(review.ReviewVerdictsPath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := gate("acme/widget", 7, "sha7"); !got.Configured || got.Approved {
		t.Fatalf("malformed artifact: %+v", got)
	}
	if !strings.Contains(logs.String(), "review-verdicts.json unavailable") {
		t.Fatalf("malformed artifact not logged: %s", logs.String())
	}
}

// The un-park sweep admits `/hive decision` on a PR whatever its stage
// label while the newest verdict recorded for it asks a person to decide:
// it reads the verdict the stage engine and the Decide card read.
func TestPRDecisionAskedFunc(t *testing.T) {
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(t.TempDir(), "verdicts", review.ReviewVerdictsFile)
	defer func() { review.ReviewVerdictsPath = orig }()

	if prDecisionAskedFunc(&config.Config{}, nil) != nil {
		t.Fatal("no reviewer configured: nothing is ever asked, want nil")
	}
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}}}
	if _, _, ok := prDecisionAskedFunc(cfg, nil)("acme/widget", 7); ok {
		t.Fatal("missing artifact must ask nothing")
	}
	t0 := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
	artifact := review.Artifact{Items: []review.Aggregate{
		// #7: approved, then a new head whose verdict asks a decision.
		{Repo: "acme/widget", Number: 7, HeadSHA: "sha7a", Verdict: review.VerdictApprove, MergeEligible: true, RecordedAt: t0},
		{Repo: "acme/widget", Number: 7, HeadSHA: "sha7b", Verdict: review.VerdictRequiresHuman, DecisionRequested: true, DecisionQuestion: "keep the old flag?", DecisionFinding: "risk-class question", RecordedAt: t0.Add(time.Hour)},
		// #8: the question was asked on an older head; the newest approves.
		{Repo: "acme/widget", Number: 8, HeadSHA: "sha8a", Verdict: review.VerdictRequiresHuman, RequiresHuman: true, RecordedAt: t0},
		{Repo: "acme/widget", Number: 8, HeadSHA: "sha8b", Verdict: review.VerdictApprove, MergeEligible: true, RecordedAt: t0.Add(time.Hour)},
		// #9: changes requested asks the author, not a person.
		{Repo: "acme/widget", Number: 9, HeadSHA: "sha9", Verdict: review.VerdictChangesRequested, RecordedAt: t0},
		// #10: a requires_human hold the Decide card renders.
		{Repo: "acme/widget", Number: 10, HeadSHA: "sha10", Verdict: review.VerdictRequiresHuman, RequiresHuman: true, RecordedAt: t0},
	}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, artifact); err != nil {
		t.Fatal(err)
	}
	asked := prDecisionAskedFunc(cfg, nil)
	for _, tc := range []struct {
		number   int
		wantHead string
		wantAt   time.Time
	}{
		{7, "sha7b", t0.Add(time.Hour)},
		{8, "", time.Time{}},
		{9, "", time.Time{}},
		{10, "sha10", t0},
		{11, "", time.Time{}},
	} {
		head, at, ok := asked("acme/widget", tc.number)
		if ok != (tc.wantHead != "") || head != tc.wantHead || !at.Equal(tc.wantAt) {
			t.Fatalf("#%d: asked = %q at %v, %v; want %q at %v", tc.number, head, at, ok, tc.wantHead, tc.wantAt)
		}
	}
	if _, _, ok := asked("acme/other", 7); ok {
		t.Fatal("another repository's PR must not match")
	}
}
