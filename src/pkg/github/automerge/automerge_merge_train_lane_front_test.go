package automerge

import (
	"context"
	"reflect"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// laneFrontTrain plans the incident: #877 is seated first, #872 becomes ready
// two minutes later, and the serialized lane answers that laneFront holds it.
func laneFrontTrain(t *testing.T, strategy string, laneFront int) (*mergeTrainPlan, *laneGate) {
	t.Helper()
	t0 := time.Date(2026, 12, 25, 19, 16, 0, 0, time.UTC)
	srv := newMergeTrainServer(t, &mergeTrainAPI{
		files: map[int][]string{872: {"section-map.txt"}, 877: {"section-map.txt"}},
		state: map[int]string{872: "clean", 877: "clean"},
	})
	t.Cleanup(srv.Close)
	g := &laneGate{answer: func(context.Context, hgithub.LaneMergeRequest) (hgithub.LaneMergeResult, error) {
		return hgithub.LaneMergeResult{Outcome: hgithub.LaneOutcomeWaiting, FrontPR: laneFront}, nil
	}}
	c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	c.transport.(*hgithub.Client).SetSerializedLane(func(string) string { return strategy }, g.gate)
	now := t0
	c.mergeTrainNow = func() time.Time { return now }
	prs := []*gh.PullRequest{mtPR(872, t0.Add(-3*time.Hour), ""), mtPR(877, t0.Add(-time.Hour), "")}
	c.noteMergeTrainOutcome("self", "acme", "widget", 872, "sha872", "required-check-pending:Shell tests and coverage")
	c.noteMergeTrainOutcome("self", "acme", "widget", 877, "sha877", "")
	first := plan0(c, prs)
	if !first.isFront(877) || !first.isCandidate(872) {
		t.Fatalf("setup: want #877 seated and #872 a candidate, got %+v", first.groups)
	}
	now = now.Add(2 * time.Minute)
	c.noteMergeTrainOutcome("self", "acme", "widget", 872, "sha872", c.mergeTrainCandidateReason(first, 872))
	return plan0(c, prs), g
}

// On a hive-serialized repository only the lane front may merge. The train must
// not park that pull request behind another one: each then waited for the
// other until the 60-minute front timeout.
func TestMergeTrainLeadsWithTheSerializedLaneFront(t *testing.T) {
	plan, g := laneFrontTrain(t, config.MergeStrategyHiveSerialized, 872)
	group, ok := plan.group(872)
	if !ok {
		t.Fatalf("#872 has no train seat: %+v", plan.groups)
	}
	if !reflect.DeepEqual(group.Order, []int{872, 877}) {
		t.Fatalf("train order = %v, want [872 877]: the lane front leads", group.Order)
	}
	if !plan.isFront(872) || !plan.isSibling(877) {
		t.Fatalf("front872=%v sibling877=%v, want both", plan.isFront(872), plan.isSibling(877))
	}
	if len(g.reqs) != 1 || !g.reqs[0].ReadFront || g.reqs[0].Repo != "acme/widget" || g.reqs[0].Branch != "v5" || g.reqs[0].Number != 0 {
		t.Fatalf("lane requests = %+v, want one front read for acme/widget v5", g.reqs)
	}
}

// Without a lane front in the train, and on a direct repository, the merge
// order stands: the older pull request leads.
func TestMergeTrainKeepsItsOrderWithoutALaneFront(t *testing.T) {
	for _, tc := range []struct {
		name      string
		strategy  string
		laneFront int
	}{
		{"empty lane", config.MergeStrategyHiveSerialized, 0},
		{"lane front outside the train", config.MergeStrategyHiveSerialized, 999},
		{"lane front already leads", config.MergeStrategyHiveSerialized, 872},
		{"direct repository", config.MergeStrategyDirect, 872},
	} {
		plan, g := laneFrontTrain(t, tc.strategy, tc.laneFront)
		group, ok := plan.group(872)
		if !ok {
			t.Fatalf("%s: #872 has no train seat: %+v", tc.name, plan.groups)
		}
		if !reflect.DeepEqual(group.Order, []int{872, 877}) {
			t.Errorf("%s: train order = %v, want [872 877]", tc.name, group.Order)
		}
		if tc.strategy == config.MergeStrategyDirect && len(g.reqs) != 0 {
			t.Errorf("%s: the lane was asked: %+v", tc.name, g.reqs)
		}
	}
}
