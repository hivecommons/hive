package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/repoweight"
)

// The Activity monitor's title bar: Produced, Moving and Merged
// (hivecommons/hive#28085).

func flowTestPath(t *testing.T) string {
	t.Helper()
	old := flowHistoryPath
	flowHistoryPath = filepath.Join(t.TempDir(), "flow-history.json")
	t.Cleanup(func() { flowHistoryPath = old })
	return flowHistoryPath
}

func flowIssue(number int, at time.Time) flowOpenedIssue {
	return flowOpenedIssue{Repo: "acme/console", Number: number, OpenedAt: at}
}

// Produced counts each issue once, by when it was opened, and survives a
// restart; the hourly line has the merge line's shape.
func TestFlowHistoryProducedSurvivesRestart(t *testing.T) {
	path := flowTestPath(t)
	now := mergedTestNow
	h := newFlowHistory(path)
	issues := []flowOpenedIssue{
		flowIssue(1, now.Add(-59*time.Minute)), flowIssue(2, now.Add(-time.Minute)),
		flowIssue(3, now.Add(-90*time.Minute)), flowIssue(4, now.Add(-flowHistoryRetention-time.Hour)),
	}
	if n := h.RecordOpened(issues, now); n != 3 {
		t.Fatalf("new issues = %d, want 3 (the one past the retention is left out)", n)
	}
	if n := h.RecordOpened(issues, now); n != 0 {
		t.Fatalf("the same issues counted again: %d", n)
	}
	if !h.Sample(flowMovingSample{Moving: 7}, now) || h.Sample(flowMovingSample{Moving: 9}, now.Add(flowMovingSampleInterval-time.Second)) {
		t.Fatal("Moving must be sampled once per interval")
	}
	count, series := newFlowHistory(path).Produced(now, time.Hour)
	if count != 2 || len(series) != hourlySeriesBuckets || series[hourlySeriesBuckets-1] != 2 || series[hourlySeriesBuckets-2] != 1 {
		t.Fatalf("after a restart: count = %d series = %v, want 2 in the last hour and 1 in the hour before", count, series)
	}
	if got := newFlowHistory(path).MovingSince(now.Add(-time.Hour)); len(got) != 1 || got[0].Moving != 7 {
		t.Fatalf("moving samples after a restart = %+v", got)
	}
	if err := os.WriteFile(path, []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	if count, _ := newFlowHistory(path).Produced(now, time.Hour); count != 0 {
		t.Fatalf("a torn file gave %d issues", count)
	}
}

func TestFlowHistorySavesHourlyRepoWeightComparison(t *testing.T) {
	path := flowTestPath(t)
	h := newFlowHistory(path)
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	heldRate, otherRate := 2.0, 5.0
	answer := repoweight.Answer{State: repoweight.StateOn, Repos: []repoweight.Repo{
		{Repo: "acme/slow", HeldBack: true, Inputs: []repoweight.Figure{{Key: "merges_per_hour", Value: &heldRate}}},
		{Repo: "acme/fast", Inputs: []repoweight.Figure{{Key: "merges_per_hour", Value: &otherRate}}},
	}}
	for hour := range producerWeightComparisonHours {
		at := start.Add(time.Duration(hour) * time.Hour)
		if !h.RecordRepoWeights(answer, at) {
			t.Fatalf("hour %d was not recorded", hour)
		}
		if h.RecordRepoWeights(answer, at.Add(30*time.Minute)) {
			t.Fatalf("hour %d was recorded twice", hour)
		}
	}
	comparison := newFlowHistory(path).RepoWeightComparison(start.Add((producerWeightComparisonHours - 1) * time.Hour))
	if comparison == nil || !comparison.Complete || comparison.Hours != producerWeightComparisonHours {
		t.Fatalf("comparison = %+v", comparison)
	}
	if comparison.HeldBackMergesPerHour != heldRate || comparison.OtherMergesPerHour != otherRate {
		t.Fatalf("merge rates = %+v, want held %.1f other %.1f", comparison, heldRate, otherRate)
	}
	if comparison.From != start.Format(time.RFC3339) {
		t.Fatalf("comparison starts at %s, want %s", comparison.From, start.Format(time.RFC3339))
	}
}

// A missing hour breaks the contiguous run instead of counting as zero, and
// an hour with no reading at all compares nothing.
func TestFlowHistoryRepoWeightComparisonStopsAtGap(t *testing.T) {
	path := flowTestPath(t)
	h := newFlowHistory(path)
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	rate := 2.0
	answer := repoweight.Answer{State: repoweight.StateOn, Repos: []repoweight.Repo{
		{Repo: "acme/slow", HeldBack: true, Inputs: []repoweight.Figure{{Key: repoweight.FigureKeyMergesPerHour, Value: &rate}}},
	}}
	// Hours 0 and 1 on record, hour 2 missing, hour 3 on record again.
	for _, hour := range []int{0, 1, 3} {
		if !h.RecordRepoWeights(answer, start.Add(time.Duration(hour)*time.Hour)) {
			t.Fatalf("hour %d was not recorded", hour)
		}
	}
	comparison := newFlowHistory(path).RepoWeightComparison(start.Add(3 * time.Hour))
	if comparison == nil || comparison.Complete || comparison.Hours != 1 {
		t.Fatalf("comparison = %+v, want the one contiguous hour after the gap, not complete", comparison)
	}
	if comparison.HeldBackMergesPerHour != rate {
		t.Fatalf("merge rate = %v, want %v over the hour that is on record", comparison.HeldBackMergesPerHour, rate)
	}
	if got := newFlowHistory(path).RepoWeightComparison(start.Add(5 * time.Hour)); got != nil {
		t.Fatalf("comparison with no reading at its own hour = %+v, want nil", got)
	}
}

// The tracker's flow block: Produced from the snapshot's open issues and the
// closed sweep, Merged from the merged ledger, Moving sampled from the
// health line's own count.
func TestStageTrackerFlowBlock(t *testing.T) {
	flowTestPath(t)
	s := closedRowsFixture(t)
	now := closedRowsViewedAt
	oldNow := mergedLedgerNow
	mergedLedgerNow = func() time.Time { return now }
	t.Cleanup(func() { mergedLedgerNow = oldNow })
	issue := s.status.Repos[0].ActionableIssues[0].(github.Issue)
	issue.CreatedAt = now.Add(-10 * time.Minute)
	s.status.Repos[0].ActionableIssues[0] = issue
	work := s.status.Repos[0].NonActionableIssues[0].(github.RepoWorkIssue)
	work.CreatedAt = now.Add(-20 * time.Minute)
	s.status.Repos[0].NonActionableIssues[0] = work
	s.closedSweep.list = func(context.Context, string, time.Time) ([]github.WebhookItemSnapshot, error) {
		return []github.WebhookItemSnapshot{
			{Repo: "hivecommons/hive", Number: 14200, State: "closed", CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now},
			{Repo: "hivecommons/hive", Number: 14201, State: "closed", IsPR: true, Merged: true, MergedAt: now.Add(-5 * time.Minute), CreatedAt: now.Add(-30 * time.Minute)},
		}, nil
	}
	if _, err := s.sweepClosedRows(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	resp := s.buildStageTracker(s.status, s.stageStore, now)
	if resp.Flow == nil {
		t.Fatal("no flow block")
	}
	if resp.Flow.Produced != 3 {
		t.Errorf("produced = %d, want 3: two open issues and one already closed, no pull request", resp.Flow.Produced)
	}
	if resp.Flow.WindowMinutes != 60 || resp.Merged.VelocityPerHour == nil || float64(resp.Flow.Merged) != *resp.Merged.VelocityPerHour || resp.Flow.Merged != 1 {
		t.Errorf("merged = %d over %d min, want the ledger's own %v", resp.Flow.Merged, resp.Flow.WindowMinutes, resp.Merged.VelocityPerHour)
	}
	if resp.Health != nil && (len(resp.Flow.MovingSeries) != 1 || resp.Flow.MovingSeries[0] != float64(resp.Health.Moving)) {
		t.Errorf("moving series = %v, want one sample of health.moving %d", resp.Flow.MovingSeries, resp.Health.Moving)
	}
	raw, err := json.Marshal(resp)
	if err != nil || !strings.Contains(string(raw), `"flow":{"window_minutes":60,"produced":3,"merged":1,"produced_series":[`) {
		t.Errorf("payload lacks the flow block (%v)", err)
	}
	if s.buildStageTracker(nil, s.stageStore, now).Flow != nil {
		t.Error("without a snapshot nothing is known, so nothing may read 0")
	}
}

func TestStageTrackerFlowAttention(t *testing.T) {
	flowTestPath(t)
	now := mergedTestNow
	build := func(moving []int, health int, produced []float64, merged []float64, ledger int) string {
		s := newTestServer()
		s.flow.once.Do(func() { s.flow.history = newFlowHistory("") })
		s.mergedOnce.Do(func() { s.merged = newMergedLedger("") })
		number := 0
		for i, n := range produced {
			for range int(n) {
				number++
				s.flowHistory().RecordOpened([]flowOpenedIssue{flowIssue(number, now.Add(-time.Duration(len(produced)-i)*time.Hour+time.Minute))}, now)
			}
		}
		for i := range ledger {
			s.merged.Record(mergedEntry("acme/console", i+1, now.Add(-time.Minute)), now)
		}
		for i, n := range moving {
			s.flowHistory().Sample(flowMovingSample{Moving: n}, now.Add(-time.Duration(len(moving)-i)*flowMovingSampleInterval))
		}
		resp := &StageTrackerResponse{Health: &askpolicy.Health{Moving: health}, Merged: StageTrackerMergedSummary{VelocitySeries: merged}}
		return s.stageTrackerFlow(resp, minimalPayload(), now).Attention
	}
	busy := []int{20, 20, 20, 20}
	for name, c := range map[string]struct {
		moving           []int
		health           int
		produced, merged []float64
		ledger           int
		want             string
	}{
		"healthy":                       {busy, 20, []float64{5, 5, 5}, []float64{5, 6, 5}, 5, ""},
		"much moves, nothing lands":     {busy, 20, nil, make([]float64, 24), 0, FlowAttentionMergesStalled},
		"moving only since a moment":    {[]int{0, 0, 0, 20}, 20, nil, make([]float64, 24), 0, ""},
		"little moves, nothing lands":   {[]int{3, 3, 3, 3}, 3, nil, make([]float64, 24), 0, ""},
		"produced ahead for 3 hours":    {busy, 20, []float64{9, 9, 9}, []float64{2, 2, 2}, 5, FlowAttentionProducedAhead},
		"produced ahead for one hour":   {busy, 20, []float64{2, 2, 25}, []float64{2, 2, 2}, 5, ""},
		"produced ahead, but only just": {busy, 20, []float64{3, 3, 3}, []float64{2, 2, 2}, 5, ""},
	} {
		if got := build(c.moving, c.health, c.produced, c.merged, c.ledger); got != c.want {
			t.Errorf("%s: attention = %q, want %q", name, got, c.want)
		}
	}
}

func TestStageTrackerFlowConfig(t *testing.T) {
	var none *config.Config
	if none.StageTrackerFlowWindow() != time.Hour || none.StageTrackerFlowSustainedHours() != 3 {
		t.Fatal("defaults are the last hour and three hours")
	}
	c := &config.Config{}
	c.Dashboard.StageTracker.FlowWindowM, c.Dashboard.StageTracker.FlowSustainedH = 30, 5
	if c.StageTrackerFlowWindow() != 30*time.Minute || c.StageTrackerFlowSustainedHours() != 5 {
		t.Fatal("the configured values are not used")
	}
	c.Dashboard.StageTracker.FlowWindowM, c.Dashboard.StageTracker.FlowSustainedH = 99999, 999
	if c.StageTrackerFlowWindow() != 24*time.Hour || c.StageTrackerFlowSustainedHours() != 24 {
		t.Fatal("a value past a day is capped at a day")
	}
}

// What the Flow card can be narrowed by is on every item of the long record
// (hivecommons/hive#28911).
func TestFlowRecordItems(t *testing.T) {
	simple := func(stage string) *StageTrackerSimple { return &StageTrackerSimple{Stage: stage} }
	resp := &StageTrackerResponse{
		Workflows: &StageTrackerWorkflows{Repos: map[string]StageTrackerWorkflow{"acme/docs": {Name: "docs", Version: "2"}, "acme/broken": {Name: "x", Version: "1", Error: "missing"}}},
		Items: []StageTrackerItem{
			{Kind: "issue", Repo: "acme/console", Number: 1, Author: "rita", AuthorKind: authorKindHuman, EndUserIssue: true, HealthGroup: askpolicy.GroupMoving, Simple: simple(simpleStageCI)},
			{Kind: "pr", Repo: "acme/console", Number: 2, NestedUnder: 1, Author: "hive[bot]", AuthorKind: authorKindHive, HealthGroup: askpolicy.GroupMoving, Simple: simple(simpleStageCI)},
			{Kind: "pr", Repo: "acme/docs", Number: 3, Author: "ben", AuthorKind: authorKindClanker, HealthGroup: askpolicy.GroupHeld, Simple: simple(simpleStageReview)},
			{Kind: "pr", Repo: "acme/broken", Number: 1, Author: "renovate[bot]", AuthorKind: authorKindHuman, Simple: simple(simpleStageReview)},
		}}
	got := flowRecordItems(resp)
	if len(got) != 4 {
		t.Fatalf("%d items, want every open item", len(got))
	}
	if g := got[0]; !g.Tags.EndUser || g.Tags.Author != autobalance.FlowAuthorContributor || !g.Working || g.Stage != simpleStageCI {
		t.Errorf("an end user's issue: %+v", g)
	}
	if g := got[1]; !g.Tags.EndUser || g.Tags.Author != autobalance.FlowAuthorHive || g.Working || g.Stage != "" {
		t.Errorf("the change drawn on its row: %+v, want it for the end user, with no stage of its own", g)
	}
	if g := got[2]; g.Tags.EndUser || g.Tags.Author != autobalance.FlowAuthorContributor || g.Tags.Workflow != "docs@2" || g.Working {
		t.Errorf("a contributor's worker, on hold: %+v", g)
	}
	if g := got[3]; g.Tags.EndUser || g.Tags.Author != "" || g.Tags.Workflow != got[0].Tags.Workflow || g.Tags.Workflow == "" {
		t.Errorf("another bot, in a repository whose workflow does not load: %+v, want no author and the default workflow", g)
	}
}

func TestFlowRecordAuthor(t *testing.T) {
	for name, c := range map[string]struct {
		it   StageTrackerItem
		want string
	}{
		"a producer under a person's account": {StageTrackerItem{Kind: "issue", Author: "rita", AuthorKind: authorKindHuman, Origin: "quality"}, autobalance.FlowAuthorHive},
		"a person":                            {StageTrackerItem{Kind: "issue", Author: "rita", AuthorKind: authorKindHuman}, autobalance.FlowAuthorContributor},
		"a person, on the dashboard":          {StageTrackerItem{Kind: "issue", Author: "hive[bot]", AuthorKind: authorKindHive, Origin: config.OriginSourceDashboard}, autobalance.FlowAuthorContributor},
		"another bot's issue":                 {StageTrackerItem{Kind: "issue", Author: "renovate[bot]", AuthorKind: authorKindHive}, ""},
		"the hive's change":                   {StageTrackerItem{Kind: "pr", Author: "rita", AuthorKind: authorKindHive}, autobalance.FlowAuthorHive},
		"a contributor's worker":              {StageTrackerItem{Kind: "pr", Author: "ben", AuthorKind: authorKindClanker}, autobalance.FlowAuthorContributor},
		"nobody knows":                        {StageTrackerItem{Kind: "pr", Author: "x"}, ""},
	} {
		if got := flowRecordAuthor(c.it); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
