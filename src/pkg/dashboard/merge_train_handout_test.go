package dashboard

import (
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

var handoutTestNow = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

func handoutServer(mutate func(*config.PROverlapAutoMergeConfig)) *Server {
	cfg := &config.Config{}
	if mutate != nil {
		mutate(&cfg.AutoMerge.PROverlap)
	}
	return &Server{deps: &Dependencies{Config: cfg}}
}

func handoutSeat(position, size int) *StageTrackerHeadOverlap {
	return &StageTrackerHeadOverlap{Train: &StageTrackerHeadOverlapSeat{ID: "main#10", Position: position, Size: size}}
}

// handoutTracker is one repository: a train of four (#10 front and ready,
// #11 only behind, #12 with a failing check of its own, #13 starred and
// only conflicting), two pull requests outside trains (#20 in rework, #21
// at review), one head not compared yet (#30) and one issue.
func handoutTracker(outsideInRework bool) *StageTrackerResponse {
	since := handoutTestNow.Add(-time.Hour)
	outsideStage := stagelabels.ReviewPending.Number()
	if outsideInRework {
		outsideStage = stagelabels.Fixing.Number()
	}
	return &StageTrackerResponse{
		HeadOverlap: &StageTrackerHeadOverlapSummary{Repos: []StageTrackerHeadOverlapRepo{{Repo: "acme/widget", Trains: []StageTrackerHeadOverlapTrain{{ID: "main#10"}}}}},
		Items: []StageTrackerItem{
			{Repo: "acme/widget", Number: 10, Kind: "pr", Stage: stagelabels.AwaitingMergeAdmission.Number(), StageSince: &since, HeadOverlap: handoutSeat(1, 4)},
			{Repo: "acme/widget", Number: 11, Kind: "pr", Stage: stagelabels.Fixing.Number(), Reason: "label:needs-rebase", StageSince: &since, HeadOverlap: handoutSeat(2, 4)},
			{Repo: "acme/widget", Number: 12, Kind: "pr", Stage: stagelabels.Fixing.Number(), Reason: "required-check-failing:build", Labels: []string{"needs-rebase"}, StageSince: &since, HeadOverlap: handoutSeat(3, 4)},
			{Repo: "acme/widget", Number: 13, Kind: "pr", Stage: stagelabels.Fixing.Number(), Reason: "conflicting", StageSince: &since, HeadOverlap: handoutSeat(4, 4), PriorityReasons: []string{ghpkg.PriorityReasonStarred}},
			{Repo: "acme/widget", Number: 20, Kind: "pr", Stage: outsideStage, HeadOverlap: &StageTrackerHeadOverlap{}},
			{Repo: "acme/widget", Number: 21, Kind: "pr", Stage: stagelabels.ReviewPending.Number(), HeadOverlap: &StageTrackerHeadOverlap{}},
			{Repo: "acme/widget", Number: 30, Kind: "pr", Stage: stagelabels.ReviewPending.Number()},
			{Repo: "acme/widget", Number: 40, Kind: "issue"},
		},
	}
}

func handoutIdentity(repo string) string { return repo }

// The tracker row says why a train member waits, and /api/status counts the
// pull requests in and outside trains.
func TestStageTrackerApplyTrainHandout(t *testing.T) {
	s := handoutServer(nil)
	if s.MergeTrainStatusBlock() != nil {
		t.Fatal("no status block before the first tracker build")
	}
	resp := handoutTracker(true)
	s.stageTrackerApplyTrainHandout(resp, handoutIdentity, handoutTestNow)
	want := map[int]*StageTrackerHeadOverlapHandout{
		10: {Front: true, OutsideWaiting: 1, Waiting: ghpkg.MergeTrainHandoutAfterOutside, Note: "merge train · worked after 1 pull request outside trains"},
		11: {BaseOnly: true, OutsideWaiting: 1, Waiting: ghpkg.MergeTrainHandoutWaitsForFront, Note: "merge train · 2nd of 4 · rebased when it reaches the front"},
		12: {OutsideWaiting: 1, Waiting: ghpkg.MergeTrainHandoutAfterOutside, NoRebase: true, Note: "merge train · worked after 1 pull request outside trains"},
		13: {BaseOnly: true, OutsideWaiting: 1},
	}
	for i := range resp.Items {
		it := resp.Items[i]
		var got *StageTrackerHeadOverlapHandout
		if it.HeadOverlap != nil {
			got = it.HeadOverlap.Handout
		}
		if !reflect.DeepEqual(got, want[it.Number]) {
			t.Errorf("#%d handout = %+v\nwant %+v", it.Number, got, want[it.Number])
		}
	}
	block := s.MergeTrainStatusBlock()
	wantBlock := &MergeTrainStatus{OutsideTrainsFirst: true, OutsideTrainsThreshold: 0, TrainMemberMaxWaitMinutes: config.DefaultPROverlapTrainMemberMaxWaitMinutes, GeneratedAt: handoutTestNow,
		Repos: []MergeTrainRepoCounts{{Repo: "acme/widget", Trains: 1, InTrains: 4, OutsideTrains: 2, Uncompared: 1, OutsideWaiting: 1, Withheld: 1, Deferred: 2}}}
	if !reflect.DeepEqual(block, wantBlock) {
		t.Fatalf("status block = %+v\nwant %+v", block, wantBlock)
	}

	// Nothing waiting outside trains: the trains are worked. The member that
	// is only behind still waits for the front; the one with its own defect
	// may be fixed and not rebased.
	quiet := handoutTracker(false)
	s.stageTrackerApplyTrainHandout(quiet, handoutIdentity, handoutTestNow)
	if h := quiet.Items[0].HeadOverlap.Handout; h.Waiting != "" || h.Note != "" {
		t.Fatalf("front with nothing outside = %+v, want handed out as usual", h)
	}
	if h := quiet.Items[1].HeadOverlap.Handout; h.Waiting != ghpkg.MergeTrainHandoutWaitsForFront {
		t.Fatalf("waiting member that is only behind = %+v, want withheld for the front", h)
	}
	if h := quiet.Items[2].HeadOverlap.Handout; h.Waiting != "" || !h.NoRebase || h.Note != "merge train · 3rd of 4 · may be fixed, not rebased before its turn" {
		t.Fatalf("waiting member with its own defect = %+v", h)
	}
	if got := s.MergeTrainStatusBlock().Repos[0]; got.OutsideWaiting != 0 || got.Deferred != 0 || got.Withheld != 1 {
		t.Fatalf("quiet counts = %+v", got)
	}

	// Past the maximum wait the withhold is lifted and the row says so.
	late := handoutTracker(true)
	s.stageTrackerApplyTrainHandout(late, handoutIdentity, handoutTestNow.Add(4*time.Hour))
	if h := late.Items[1].HeadOverlap.Handout; h.Waiting != "" || !h.Starved || h.Note != "merge train · 2nd of 4 · waited past the limit, handed out now" {
		t.Fatalf("after the maximum wait = %+v", h)
	}

	// A threshold of one leaves one outside pull request waiting without
	// putting the train after it.
	one := 1
	raised := handoutServer(func(p *config.PROverlapAutoMergeConfig) { p.OutsideTrainsThreshold = &one })
	resp = handoutTracker(true)
	raised.stageTrackerApplyTrainHandout(resp, handoutIdentity, handoutTestNow)
	if h := resp.Items[0].HeadOverlap.Handout; h.Waiting != "" {
		t.Fatalf("at the threshold the front = %+v, want handed out as usual", h)
	}

	// Mode off: the rows carry the facts and no wait.
	off := false
	disabled := handoutServer(func(p *config.PROverlapAutoMergeConfig) { p.OutsideTrainsFirst = &off })
	resp = handoutTracker(true)
	disabled.stageTrackerApplyTrainHandout(resp, handoutIdentity, handoutTestNow)
	if h := resp.Items[1].HeadOverlap.Handout; h == nil || h.Waiting != "" || !h.BaseOnly {
		t.Fatalf("mode off: #11 = %+v, want facts without a wait", h)
	}
	if disabled.MergeTrainStatusBlock().OutsideTrainsFirst || disabled.mergeTrainHandoutFacts(handoutTestNow) != nil {
		t.Fatal("mode off: the hand-out points must get no facts")
	}

	// No comparison on the payload: nothing is written or kept.
	none := handoutServer(nil)
	bare := &StageTrackerResponse{Items: []StageTrackerItem{{Repo: "acme/widget", Number: 1, Kind: "pr"}}}
	none.stageTrackerApplyTrainHandout(bare, handoutIdentity, handoutTestNow)
	none.stageTrackerApplyTrainHandout(nil, handoutIdentity, handoutTestNow)
	if none.MergeTrainStatusBlock() != nil {
		t.Fatal("without head_overlap there is no status block")
	}
	var nilServer *Server
	if nilServer.MergeTrainStatusBlock() != nil || nilServer.mergeTrainHandoutFacts(handoutTestNow) != nil {
		t.Fatal("a nil server has nothing")
	}
}

func TestStageTrackerBaseOnlyAndOutsideWaiting(t *testing.T) {
	for _, tc := range []struct {
		name string
		it   StageTrackerItem
		want bool
	}{
		{"conflicting", StageTrackerItem{Reason: "conflicting"}, true},
		{"conflicting a human approved", StageTrackerItem{Reason: "conflicting:human-approved@octocat"}, true},
		{"conflicting a human approved, with red CI", StageTrackerItem{Reason: "conflicting:human-approved@octocat", ciRed: true}, false},
		{"needs-rebase modifier", StageTrackerItem{Modifiers: []string{modNeedsRebase}}, true},
		{"needs-rebase label", StageTrackerItem{Labels: []string{"Needs-Rebase"}}, true},
		{"nothing wrong", StageTrackerItem{Reason: "soaking"}, false},
		{"conflicting with red CI", StageTrackerItem{Reason: "conflicting", ciRed: true}, false},
		{"needs-rebase with changes requested", StageTrackerItem{Reason: "contributor-lane:changes-requested", Labels: []string{"needs-rebase"}}, false},
		{"needs-rebase with the reviewer's changes_requested verdict", StageTrackerItem{Reason: stagelabels.LaneReasonChangesRequested, Modifiers: []string{modNeedsRebase}}, false},
		{"needs-rebase with the reviewer's request_changes verdict", StageTrackerItem{Reason: humanNeedReasonVerdictChangesAlt, Labels: []string{"needs-rebase"}}, false},
		{"needs-rebase with a person's change request", StageTrackerItem{Reason: stagelabels.LaneReasonHumanChangesRequested, Labels: []string{"needs-rebase"}}, false},
		{"needs-rebase with a stalled adoption's verdict", StageTrackerItem{Reason: "adoption-stalled:" + stagelabels.LaneReasonChangesRequested, Labels: []string{"needs-rebase"}}, false},
		{"needs-rebase with an optional check failing", StageTrackerItem{Reason: "optional-check-failing:lint", Labels: []string{"needs-rebase"}}, false},
		{"needs-rebase with a failing check", StageTrackerItem{Reason: "check-failing:lint", Labels: []string{"needs-rebase"}}, false},
	} {
		if got := stageTrackerBaseOnly(&tc.it); got != tc.want {
			t.Errorf("%s: base only = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		it   StageTrackerItem
		want bool
	}{
		{"ready, in no train", StageTrackerItem{Kind: "pr", Stage: stagelabels.AwaitingMergeAdmission.Number(), HeadOverlap: &StageTrackerHeadOverlap{}}, true},
		{"in rework, not compared yet", StageTrackerItem{Kind: "pr", Stage: stagelabels.Fixing.Number()}, true},
		{"at review", StageTrackerItem{Kind: "pr", Stage: stagelabels.ReviewPending.Number()}, false},
		{"ready train member", StageTrackerItem{Kind: "pr", Stage: stagelabels.AwaitingMergeAdmission.Number(), HeadOverlap: handoutSeat(1, 2)}, false},
		{"issue", StageTrackerItem{Kind: "issue", Stage: stagelabels.Fixing.Number()}, false},
	} {
		if got := stageTrackerOutsideWaiting(&tc.it); got != tc.want {
			t.Errorf("%s: outside waiting = %v, want %v", tc.name, got, tc.want)
		}
	}
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 112: "112th"} {
		if got := stageTrackerOrdinal(n); got != want {
			t.Errorf("ordinal(%d) = %q, want %q", n, got, want)
		}
	}
}

// A waiting member whose reviewer asked for changes stays on the rework lane.
func TestArrangeLaneTrainsKeepsReviewerBlockedMember(t *testing.T) {
	for _, reason := range []string{stagelabels.LaneReasonChangesRequested, humanNeedReasonVerdictChangesAlt} {
		s := handoutServer(nil)
		resp := handoutTracker(true)
		resp.Items[1].Reason, resp.Items[1].Modifiers = reason, []string{modNeedsRebase}
		s.stageTrackerApplyTrainHandout(resp, handoutIdentity, handoutTestNow)
		items, withheld := s.arrangeLaneTrains(handoutLaneItems(), nil, true, handoutTestNow)
		if len(withheld) != 0 || len(items) != len(handoutLaneItems()) {
			t.Errorf("%s: offered %v withheld %v, want nothing withheld", reason, handoutLaneNumbers(items), withheld)
		}
	}
}

// A member with no stage record waits from when the hive first saw it, so
// its withhold ends as well.
func TestStageTrackerTrainHandoutBoundsUnknownWait(t *testing.T) {
	s := handoutServer(nil)
	build := func(now time.Time, inTrain bool) *StageTrackerHeadOverlapHandout {
		resp := handoutTracker(true)
		resp.Items[1].StageSince = nil
		if !inTrain {
			resp.Items[1].HeadOverlap = &StageTrackerHeadOverlap{}
		}
		s.stageTrackerApplyTrainHandout(resp, handoutIdentity, now)
		return resp.Items[1].HeadOverlap.Handout
	}
	maxWait := config.DefaultPROverlapTrainMemberMaxWaitMinutes * time.Minute
	if h := build(handoutTestNow, true); h.Waiting != ghpkg.MergeTrainHandoutWaitsForFront {
		t.Fatalf("first sight = %+v, want withheld for the front", h)
	}
	if h := build(handoutTestNow.Add(time.Hour), false); h != nil {
		t.Fatalf("outside trains = %+v, want no hand-out block", h)
	}
	if h := build(handoutTestNow.Add(maxWait-time.Second), true); h.Waiting != ghpkg.MergeTrainHandoutWaitsForFront {
		t.Fatalf("just short of the bound = %+v, want still withheld", h)
	}
	if h := build(handoutTestNow.Add(maxWait), true); h.Waiting != "" || !h.Starved {
		t.Fatalf("at the bound = %+v, want handed out", h)
	}
}

// A tracker rebuilt less often than every ten minutes keeps the rule on.
func TestMergeTrainHandoutFactsAgeFollowsTrackerCache(t *testing.T) {
	const cacheTTL = 30 * time.Minute
	s := handoutServer(nil)
	if got := s.mergeTrainHandoutFactsAge(); got != mergeTrainHandoutMaxAge {
		t.Fatalf("default facts age = %v, want %v", got, mergeTrainHandoutMaxAge)
	}
	s.deps.Config.Dashboard.StageTracker.CacheTTLS = int(cacheTTL / time.Second)
	s.stageTrackerApplyTrainHandout(handoutTracker(true), handoutIdentity, handoutTestNow)
	if s.mergeTrainHandoutFacts(handoutTestNow.Add(cacheTTL)) == nil {
		t.Fatal("facts of the current build must be used for the whole cache lifetime")
	}
	if s.mergeTrainHandoutFacts(handoutTestNow.Add(mergeTrainHandoutMaxBuilds*cacheTTL+time.Second)) != nil {
		t.Fatal("facts older than two cache lifetimes must not be used")
	}
}

func handoutLaneItems() []clankerRoleWorkItem {
	pr := func(n int, priority bool) clankerRoleWorkItem {
		return clankerRoleWorkItem{Repo: "acme/widget", Number: n, HeadSHA: "h", PriorityTier: prPriorityTier, Priority: priority}
	}
	// The lane's own order: the priority item first, then oldest first.
	return []clankerRoleWorkItem{pr(13, true), pr(10, false), pr(11, false), pr(12, false), pr(20, false), {Repo: "acme/widget", Number: 40}}
}

func handoutLaneNumbers(items []clankerRoleWorkItem) []int {
	out := []int{}
	for _, it := range items {
		out = append(out, it.Number)
	}
	return out
}

// The rework lanes: the priority item in a train first, then the items
// outside trains, then the train members; the waiting member that is only
// behind is on the withheld list with the merge-train reason.
func TestArrangeLaneTrainsOrdersAndWithholds(t *testing.T) {
	s := handoutServer(nil)
	items, withheld := s.arrangeLaneTrains(handoutLaneItems(), nil, true, handoutTestNow)
	if got := handoutLaneNumbers(items); !reflect.DeepEqual(got, []int{13, 10, 11, 12, 20, 40}) || len(withheld) != 0 {
		t.Fatalf("before any tracker build the lane is untouched, got %v withheld %v", got, withheld)
	}
	s.stageTrackerApplyTrainHandout(handoutTracker(true), handoutIdentity, handoutTestNow)
	items, withheld = s.arrangeLaneTrains(handoutLaneItems(), []clankerRoleWorkWithheld{{Number: 99}}, true, handoutTestNow)
	if got := handoutLaneNumbers(items); !reflect.DeepEqual(got, []int{13, 20, 40, 10, 12}) {
		t.Fatalf("lane order = %v, want priority #13, outside #20 and issue #40, then train members #10 and #12", got)
	}
	if len(withheld) != 2 || withheld[0].Number != 99 || withheld[1].Number != 11 || withheld[1].Reason != withheldReasonMergeTrainWaits ||
		withheld[1].Short != "merge train · 2nd of 4 · rebased when it reaches the front" || withheld[1].Filtered != filterExcluded || withheld[1].Detail == "" {
		t.Fatalf("withheld = %+v, want the earlier row kept and #11 with the merge-train reason", withheld)
	}
	if items[0].MergeTrainNoRebase || !items[4].MergeTrainNoRebase || items[4].MergeTrainNote == "" || items[1].MergeTrainNote != "" {
		t.Fatalf("no-rebase marks = %+v", items)
	}

	// The reviewer lane orders and withholds nothing.
	review, withheld := s.arrangeLaneTrains(handoutLaneItems(), nil, false, handoutTestNow)
	if got := handoutLaneNumbers(review); !reflect.DeepEqual(got, []int{13, 20, 40, 10, 11, 12}) || len(withheld) != 0 {
		t.Fatalf("reviewer lane = %v withheld %v, want order only", got, withheld)
	}

	// Past the maximum wait #11 is offered again, in the lane's own order.
	s.mergeTrains.handoutAt = handoutTestNow.Add(4 * time.Hour)
	late, withheld := s.arrangeLaneTrains(handoutLaneItems(), nil, true, handoutTestNow.Add(4*time.Hour))
	s.mergeTrains.handoutAt = handoutTestNow
	if got := handoutLaneNumbers(late); len(withheld) != 0 || !reflect.DeepEqual(got, []int{13, 10, 11, 12, 20, 40}) {
		t.Fatalf("after the maximum wait = %v withheld %v, want nobody withheld or put after", got, withheld)
	}

	// Facts older than the limit are not used.
	stale, withheld := s.arrangeLaneTrains(handoutLaneItems(), nil, true, handoutTestNow.Add(mergeTrainHandoutMaxAge+time.Second))
	if got := handoutLaneNumbers(stale); len(withheld) != 0 || !reflect.DeepEqual(got, []int{13, 10, 11, 12, 20, 40}) {
		t.Fatalf("stale facts = %v withheld %v, want the lane untouched", got, withheld)
	}

	// Nothing outside trains is waiting: train members are not put after,
	// the base-only waiting member is still withheld.
	s.stageTrackerApplyTrainHandout(handoutTracker(false), handoutIdentity, handoutTestNow)
	quiet, withheld := s.arrangeLaneTrains(handoutLaneItems(), nil, true, handoutTestNow)
	if got := handoutLaneNumbers(quiet); !reflect.DeepEqual(got, []int{13, 10, 12, 20, 40}) || len(withheld) != 1 {
		t.Fatalf("quiet lane = %v withheld %v", got, withheld)
	}
	empty, _ := s.arrangeLaneTrains(nil, nil, true, handoutTestNow)
	if len(empty) != 0 {
		t.Fatalf("empty lane = %v", empty)
	}
}

// The relay's fix selection follows the same rule: the waiting member that
// is only behind is not takeable, and train members are left out while a
// fix outside trains can be taken.
func TestWithoutTrainWaitingFixes(t *testing.T) {
	s := handoutServer(nil)
	h := &ContributeWSHub{server: s}
	queued := []fixqueue.Item{
		{Repo: "acme/widget", Number: 10}, {Repo: "acme/widget", Number: 11}, {Repo: "acme/widget", Number: 12},
		{Repo: "acme/widget", Number: 13}, {Repo: "acme/widget", Number: 20}, {Repo: "acme/widget", Number: 50},
	}
	all := func(numbers ...int) map[string]fixTake {
		out := map[string]fixTake{}
		for _, n := range numbers {
			out[fixqueue.Key("acme/widget", n)] = fixTakeOwn
		}
		return out
	}
	keys := func(numbers ...int) map[string]fixTake { return all(numbers...) }
	if got := h.withoutTrainWaitingFixes(all(10, 11, 12, 13, 20), queued, handoutTestNow); !reflect.DeepEqual(got, keys(10, 11, 12, 13, 20)) {
		t.Fatalf("before any tracker build = %v, want everything takeable", got)
	}
	s.stageTrackerApplyTrainHandout(handoutTracker(true), handoutIdentity, handoutTestNow)
	if got := h.withoutTrainWaitingFixes(all(10, 11, 12, 13, 20), queued, handoutTestNow); !reflect.DeepEqual(got, keys(13, 20)) {
		t.Fatalf("takeable = %v, want the starred member #13 and the outside fix #20", got)
	}
	// Only train members can be taken: they are, except the one waiting for
	// the front.
	if got := h.withoutTrainWaitingFixes(all(10, 11, 12), queued, handoutTestNow); !reflect.DeepEqual(got, keys(10, 12)) {
		t.Fatalf("train members only = %v, want #10 and #12 taken, #11 withheld", got)
	}
	// The clock is the caller's: past the longest wait the same members are
	// handed out like fixes outside trains.
	late := handoutTestNow.Add(4 * time.Hour)
	s.mergeTrains.handoutAt = late
	if got := h.withoutTrainWaitingFixes(all(10, 11, 12, 13, 20), queued, late); !reflect.DeepEqual(got, keys(10, 11, 12, 13, 20)) {
		t.Fatalf("past the longest wait = %v, want every member takeable", got)
	}
	s.mergeTrains.handoutAt = handoutTestNow
	// Changes requested on a waiting member is its own defect, not its base.
	queued[1].HumanChangesRequested = true
	if got := h.withoutTrainWaitingFixes(all(11), queued, handoutTestNow); !reflect.DeepEqual(got, keys(11)) {
		t.Fatalf("waiting member with changes requested = %v, want takeable", got)
	}
	if got := h.withoutTrainWaitingFixes(map[string]fixTake{}, queued, handoutTestNow); len(got) != 0 {
		t.Fatalf("nothing takeable = %v", got)
	}
	var none *ContributeWSHub
	if got := none.withoutTrainWaitingFixes(all(10), queued, handoutTestNow); len(got) != 1 {
		t.Fatalf("nil hub = %v", got)
	}
}
