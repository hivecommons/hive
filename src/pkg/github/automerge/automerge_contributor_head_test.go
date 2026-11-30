package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#20604: the head signals the hub counts reworks from.
func TestContributorHeadSignals(t *testing.T) {
	blocked := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"}}
	cases := []struct {
		name string
		obs  stageObservation
		want contributorHeadSignalSet
	}{
		{name: "lane past its CI gate is green", obs: stageObservation{LaneReason: contributorLaneReasonNoVerdict}, want: contributorHeadSignalSet{ciGreen: true}},
		{name: "soaking is green", obs: stageObservation{LaneReason: contributorLaneReasonSoaking}, want: contributorHeadSignalSet{ciGreen: true}},
		{name: "a non-CI stop says nothing about CI", obs: stageObservation{LaneReason: "contributor-lane:no-claim"}},
		{name: "required check red", obs: stageObservation{LaneReason: "required-check-failing:unit"}, want: contributorHeadSignalSet{ciFailed: true}},
		{name: "check red named only on Reason", obs: stageObservation{Reason: "check-failing:lint"}, want: contributorHeadSignalSet{ciFailed: true}},
		{name: "optional check red", obs: stageObservation{LaneReason: stageReasonOptionalCheckFailing + "e2e"}, want: contributorHeadSignalSet{ciFailed: true}},
		{name: "red check behind a non-CI reason", obs: stageObservation{HeadSHA: "aaa", LaneReason: contributorLaneReasonNoVerdict, Detail: stageDetail{RedChecks: []string{"e2e"}, RedChecksHead: "aaa"}}, want: contributorHeadSignalSet{ciFailed: true}},
		{name: "red check recorded for an older head", obs: stageObservation{HeadSHA: "bbb", LaneReason: contributorLaneReasonNoVerdict, Detail: stageDetail{RedChecks: []string{"e2e"}, RedChecksHead: "aaa"}}, want: contributorHeadSignalSet{ciGreen: true}},
		{name: "pending", obs: stageObservation{LaneReason: "required-check-pending:unit"}, want: contributorHeadSignalSet{ciPending: true}},
		{name: "red on the base is not the author's", obs: stageObservation{LaneReason: stageReasonBaseBranchRed + "unit"}},
		{name: "base-red checks excuse the head", obs: stageObservation{LaneReason: "check-failing:unit", BaseRedChecks: []string{"unit"}}},
		{name: "fork guard excuses the head", obs: stageObservation{LaneReason: "check-failing:unit", ForkGuardChecks: []string{"unit"}}},
		{name: "shared CI incident excuses the head", obs: stageObservation{LaneReason: "check-failing:unit", SharedCIIncident: 42}},
		{name: "standing GitHub change request, head unknown", obs: stageObservation{Reason: "changes-requested"}, want: contributorHeadSignalSet{kickback: true}},
		{name: "person's change request names its head", obs: stageObservation{HeadSHA: "bbb", Reason: "changes-requested", Detail: stageDetail{HumanChangeRequestHead: "aaa"}}, want: contributorHeadSignalSet{kickback: true, kickbackHead: "aaa"}},
		{name: "swarm verdict reason", obs: stageObservation{Reason: stagelabels.LaneReasonChangesRequested}, want: contributorHeadSignalSet{kickback: true}},
		{name: "swarm verdict on the detail is this head's", obs: stageObservation{HeadSHA: "ccc", Detail: blocked}, want: contributorHeadSignalSet{kickback: true, kickbackHead: "ccc"}},
		{name: "conflict is not a review kickback", obs: stageObservation{Reason: "conflicting"}},
		{name: "red and kicked back", obs: stageObservation{LaneReason: "check-failing:unit", Reason: "changes-requested"}, want: contributorHeadSignalSet{ciFailed: true, kickback: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := contributorHeadSignals(tc.obs); got != tc.want {
				t.Fatalf("signals = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The stage pass reports each observed clanker head to the sink, with the
// CI state of that head.
func TestStagePassReportsContributorHeads(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "spawn", Online: true}, adoptPolicy())
	defer done()
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	if len(h.sink.heads) == 0 {
		t.Fatal("no head reported")
	}
	got := h.sink.heads[len(h.sink.heads)-1]
	if got.Repo != "acme/widget" || got.Number != 7 || got.HeadSHA != "aaa" || got.Author != "mallory" || !got.CIFailed || got.HivePushed || got.At.IsZero() {
		t.Fatalf("head = %+v", got)
	}
}

func TestObserveContributorHeadReportsAndSkips(t *testing.T) {
	sink := &fakeNudgeSink{}
	e := &Engine{contributorNudge: sink}
	store := stagelabels.NewStore("", time.Now)
	key := stageKey("acme", "widget", 7)
	obs := stageObservation{Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "hive1", Author: "mallory"}
	e.observeContributorHead(context.Background(), store, key, obs, time.Now())
	if len(sink.heads) != 1 || sink.heads[0].HivePushed {
		t.Fatalf("heads = %+v", sink.heads)
	}
	// Merged, errored or authorless observations are not reported.
	for _, skip := range []stageObservation{
		{Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "x", Author: "mallory", Merged: true},
		{Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "x", Author: "mallory", Err: true},
		{Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "x"},
		{Owner: "acme", Repo: "widget", Number: 7, Author: "mallory"},
	} {
		e.observeContributorHead(context.Background(), store, key, skip, time.Now())
	}
	if len(sink.heads) != 1 {
		t.Fatalf("skipped observations reported: %+v", sink.heads)
	}
	e.noteHiveBranchUpdate(context.Background(), "acme", "widget", 7, "aaa")
	e.noteHiveBranchUpdate(context.Background(), "acme", "widget", 7, "")
	if len(sink.branchUpdates) != 1 || sink.branchUpdates[0] != "acme/widget#7@aaa" {
		t.Fatalf("branch updates = %v", sink.branchUpdates)
	}
	// A sink without the head face is left alone.
	plain := &Engine{contributorNudge: nudgeOnlySink{inner: sink}}
	plain.observeContributorHead(context.Background(), store, key, obs, time.Now())
	plain.noteHiveBranchUpdate(context.Background(), "acme", "widget", 7, "aaa")
	if len(sink.heads) != 1 || len(sink.branchUpdates) != 1 {
		t.Fatal("a nudge-only sink received head calls")
	}
}
