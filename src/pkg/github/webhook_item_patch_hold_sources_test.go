package github

import (
	"reflect"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func heldWebhookPR(number int, updatedAt time.Time, labels ...string) *gh.PullRequest {
	pr := &gh.PullRequest{Number: gh.Ptr(number), Title: gh.Ptr("feat: a change"), State: gh.Ptr("open"),
		User:      &gh.User{Login: gh.Ptr(testHiveAppBotLogin)},
		Head:      &gh.PullRequestBranch{SHA: gh.Ptr("abc123"), Ref: gh.Ptr("feature")},
		Base:      &gh.PullRequestBranch{SHA: gh.Ptr("def456"), Ref: gh.Ptr("main")},
		CreatedAt: &gh.Timestamp{Time: updatedAt.Add(-time.Hour)}, UpdatedAt: &gh.Timestamp{Time: updatedAt}}
	for _, label := range labels {
		pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(label)})
	}
	return pr
}

// heldWebhookSnapshot is the governor-side re-read of a held PR, classified
// the way FetchWebhookItemSnapshot classifies it.
func heldWebhookSnapshot(c *Client, pr *gh.PullRequest, fetchedAt time.Time) WebhookItemSnapshot {
	labels := extractPRLabels(pr.Labels)
	return WebhookItemSnapshot{Repo: "acme/widget", Number: pr.GetNumber(), IsPR: true, State: "open", Title: pr.GetTitle(),
		Labels: labels, UpdatedAt: pr.GetUpdatedAt().Time, FetchedAt: fetchedAt,
		Patch: c.classifyWebhookPR("acme/widget", pr, labels, fetchedAt)}
}

func heldRowSources(t *testing.T, r *ActionableResult, number int) (hold, pr []string) {
	t.Helper()
	found := 0
	for _, h := range r.Hold.Items {
		if h.Type == HoldKindPR && h.Number == number {
			hold = h.HoldSources
			found++
		}
	}
	for _, p := range r.PRs.Held {
		if p.Number == number {
			pr = p.HoldSources
			found++
		}
	}
	if found != 2 {
		t.Fatalf("held PR #%d listed %d times across Hold.Items and PRs.Held, want once in each: %+v / %+v", number, found, r.Hold.Items, r.PRs.Held)
	}
	return hold, pr
}

// A webhook re-read of a PR that is still held kept none of the hold
// sources the enumeration found: the dashboard read the hold as "Held by
// Hive policy ()" and gave its reason the ACMM level-gate sentence, although
// the holdguard had re-held it. The re-read cannot see notices or hold-label
// events, so the previous held row's sources carry over; the re-read reads
// nothing from GitHub to get there.
func TestApplyWebhookItem_StillHeldPRKeepsHoldSources(t *testing.T) {
	for _, tc := range []struct {
		name   string
		known  []string
		record bool
		want   []string
	}{
		{name: "holdguard, record gone from this read", known: []string{HoldSourceHoldguard}, want: []string{HoldSourceHoldguard}},
		{name: "holdguard, record present", known: []string{HoldSourceHoldguard}, record: true, want: []string{HoldSourceHoldguard}},
		{name: "level gate from a notice", known: []string{HoldSourceLevelGate}, want: []string{HoldSourceLevelGate}},
		{name: "a person's hold beside the holdguard", known: []string{HoldSourcePerson}, record: true, want: []string{HoldSourceHoldguard, HoldSourcePerson}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newHoldSourceTest(t)
			if tc.record {
				if err := RecordHoldSource(HoldKindPR, "acme/widget", 7, HoldSourceHoldguard); err != nil {
					t.Fatal(err)
				}
			}
			listedAt := time.Now().Add(-time.Hour)
			r := &ActionableResult{
				GeneratedAt: listedAt,
				PRs:         PRResult{Held: []PullRequest{{Repo: "acme/widget", Number: 7, State: "open", Labels: []string{"hold"}, UpdatedAt: listedAt, HoldSources: tc.known}}},
				Hold:        HoldResult{PRs: 1, Total: 1, Items: []HoldItem{{Repo: "acme/widget", Number: 7, Type: HoldKindPR, Labels: []string{"hold"}, HoldSources: tc.known}}},
				TotalByRepo: map[string]RepoCounts{"acme/widget": {PRs: 1}},
			}
			snap := heldWebhookSnapshot(c, heldWebhookPR(7, listedAt.Add(time.Minute), "hold"), time.Now())
			if !r.ApplyWebhookItem(snap) {
				t.Fatal("expected the re-read to patch the held row")
			}
			hold, pr := heldRowSources(t, r, 7)
			if !reflect.DeepEqual(hold, tc.want) || !reflect.DeepEqual(pr, tc.want) {
				t.Fatalf("hold sources after re-read: hold item %v, held PR %v, want %v", hold, pr, tc.want)
			}
			if f.readCount() != 0 {
				t.Fatalf("the re-read's hold-source detection read GitHub %d times, want none", f.readCount())
			}
		})
	}
}

// A PR that goes from actionable to held on a webhook has no previous hold
// sources to carry: it gets what the re-read can tell (here `unknown`, the
// enumeration's own fallback for a hold label nothing explains), never an
// empty list and never the sources of an earlier hold that was released.
func TestApplyWebhookItem_ActionableToHeldPRGetsFreshHoldSources(t *testing.T) {
	_, c := newHoldSourceTest(t)
	start := time.Now().Add(-time.Hour)
	r := &ActionableResult{
		GeneratedAt: start,
		PRs:         PRResult{Held: []PullRequest{{Repo: "acme/widget", Number: 7, State: "open", Labels: []string{"hold"}, UpdatedAt: start, HoldSources: []string{HoldSourceLevelGate}}}},
		Hold:        HoldResult{PRs: 1, Total: 1, Items: []HoldItem{{Repo: "acme/widget", Number: 7, Type: HoldKindPR, Labels: []string{"hold"}, HoldSources: []string{HoldSourceLevelGate}}}},
		TotalByRepo: map[string]RepoCounts{"acme/widget": {PRs: 1}},
	}
	// The level-gate hold is released: the PR is actionable.
	released := heldWebhookPR(7, start.Add(time.Minute))
	labels := extractPRLabels(released.Labels)
	if !r.ApplyWebhookItem(WebhookItemSnapshot{Repo: "acme/widget", Number: 7, IsPR: true, State: "open", UpdatedAt: released.GetUpdatedAt().Time,
		Patch: c.classifyWebhookPR("acme/widget", released, labels, time.Now())}) {
		t.Fatal("expected the release to move the PR")
	}
	if len(r.PRs.Items) != 1 || len(r.PRs.Held) != 0 || r.Hold.Total != 0 {
		t.Fatalf("after release: items=%d held=%d hold=%d, want the PR actionable", len(r.PRs.Items), len(r.PRs.Held), r.Hold.Total)
	}
	// Held again by a label nothing in the re-read explains.
	if !r.ApplyWebhookItem(heldWebhookSnapshot(c, heldWebhookPR(7, start.Add(2*time.Minute), "hold"), time.Now())) {
		t.Fatal("expected the new hold to move the PR")
	}
	hold, pr := heldRowSources(t, r, 7)
	want := []string{HoldSourceUnknown}
	if !reflect.DeepEqual(hold, want) || !reflect.DeepEqual(pr, want) {
		t.Fatalf("hold sources after a new hold: hold item %v, held PR %v, want %v", hold, pr, want)
	}
}

// A reconcile pass that lists a held PR with its checked sources, then
// replays a webhook re-read newer than its listing (ReplayWebhookPatches),
// must publish those sources. The replay goes through the same upsert, so
// before the carry-over a re-read newer than the listing stripped the
// sources the pass had just checked from the snapshot it published.
func TestReplayWebhookPatches_HeldPRKeepsTheListingsHoldSources(t *testing.T) {
	_, c := newHoldSourceTest(t)
	started := time.Now().Add(-10 * time.Minute)
	listedAt := started.Add(-time.Hour)
	fresh := &ActionableResult{
		GeneratedAt: started,
		PRs:         PRResult{Held: []PullRequest{{Repo: "acme/widget", Number: 7, State: "open", Labels: []string{"hold"}, UpdatedAt: listedAt, HoldSources: []string{HoldSourceLevelGate}}}},
		Hold:        HoldResult{PRs: 1, Total: 1, Items: []HoldItem{{Repo: "acme/widget", Number: 7, Type: HoldKindPR, Labels: []string{"hold"}, HoldSources: []string{HoldSourceLevelGate}}}},
		TotalByRepo: map[string]RepoCounts{"acme/widget": {PRs: 1}},
	}
	prev := fresh.Clone()
	prev.GeneratedAt = started.Add(-time.Hour)
	// A comment on the held PR after this pass listed it.
	readAt := started.Add(time.Minute)
	if !prev.ApplyWebhookItem(heldWebhookSnapshot(c, heldWebhookPR(7, readAt, "hold"), readAt.Add(time.Second))) {
		t.Fatal("the re-read should patch the previous snapshot")
	}
	if n := fresh.ReplayWebhookPatches(prev); n != 1 {
		t.Fatalf("ReplayWebhookPatches = %d, want 1", n)
	}
	hold, pr := heldRowSources(t, fresh, 7)
	want := []string{HoldSourceLevelGate}
	if !reflect.DeepEqual(hold, want) || !reflect.DeepEqual(pr, want) {
		t.Fatalf("published hold sources: hold item %v, held PR %v, want the listing's %v", hold, pr, want)
	}
}

// The merge follows the re-read's labels: the pause source comes and goes
// with the pause label, and with no hold label but the pause left the
// previous row's sources explain nothing.
func TestMergeHoldSources(t *testing.T) {
	for _, tc := range []struct {
		name         string
		fresh, known []string
		want         []string
	}{
		{"pause label added", []string{HoldSourceDashboardPause, HoldSourceUnknown}, []string{HoldSourceHoldguard}, []string{HoldSourceHoldguard, HoldSourceDashboardPause}},
		{"pause label removed", []string{HoldSourceUnknown}, []string{HoldSourceHoldguard, HoldSourceDashboardPause}, []string{HoldSourceHoldguard}},
		{"generic hold removed, pause kept", []string{HoldSourceDashboardPause}, []string{HoldSourcePerson, HoldSourceDashboardPause}, []string{HoldSourceDashboardPause}},
		{"previous row only unknown", []string{HoldSourceUnknown}, []string{HoldSourceUnknown}, []string{HoldSourceUnknown}},
		{"previous row only the pause", []string{HoldSourceUnknown}, []string{HoldSourceDashboardPause}, []string{HoldSourceUnknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeHoldSources(tc.fresh, tc.known); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("mergeHoldSources(%v, %v) = %v, want %v", tc.fresh, tc.known, got, tc.want)
			}
		})
	}
}

// A PR the level gate has just held has no earlier held row to carry from:
// its `labeled` re-read names the level gate from the gate's own record, and
// only while the gate's label is on, so the record cannot outlive the
// release of that label when another hold label stays.
func TestClassifyWebhookPR_RecordedLevelGateFollowsItsLabel(t *testing.T) {
	f, c := newHoldSourceTest(t)
	if err := RecordHoldSource(HoldKindPR, "acme/widget", 7, HoldSourceLevelGate); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute)
	gated := heldWebhookSnapshot(c, heldWebhookPR(7, at, ReadyForReviewLabelName()), time.Now())
	if got, want := gated.Patch.Hold.HoldSources, []string{HoldSourceLevelGate}; !reflect.DeepEqual(got, want) {
		t.Fatalf("gate-held PR sources = %v, want %v", got, want)
	}
	if got := gated.Patch.PR.HoldSources; !reflect.DeepEqual(got, []string{HoldSourceLevelGate}) {
		t.Fatalf("gate-held PR row sources = %v, want the level gate", got)
	}
	released := heldWebhookSnapshot(c, heldWebhookPR(7, at.Add(time.Second), "hold"), time.Now())
	if got, want := released.Patch.Hold.HoldSources, []string{HoldSourceUnknown}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after the gate label went, another hold staying = %v, want %v", got, want)
	}
	if f.readCount() != 0 {
		t.Fatalf("the re-read's hold-source detection read GitHub %d times, want none", f.readCount())
	}
}
