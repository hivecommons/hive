package dashboard

import (
	"reflect"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// fakeHeadOverlapSource records what the tracker asks and answers from a
// table.
type fakeHeadOverlapSource struct {
	off     bool
	asked   map[string][]HeadOverlapPR
	merged  map[string][]HeadOverlapMerged
	answers map[string]map[int]*StageTrackerHeadOverlap
}

func (f *fakeHeadOverlapSource) HeadOverlaps(repo string, prs []HeadOverlapPR, merged []HeadOverlapMerged) (map[int]*StageTrackerHeadOverlap, StageTrackerHeadOverlapRepo, bool) {
	if f.asked == nil {
		f.asked, f.merged = map[string][]HeadOverlapPR{}, map[string][]HeadOverlapMerged{}
	}
	f.asked[repo], f.merged[repo] = prs, merged
	if f.off {
		return nil, StageTrackerHeadOverlapRepo{}, false
	}
	return f.answers[repo], StageTrackerHeadOverlapRepo{Compared: len(f.answers[repo]), Pending: len(prs) - len(f.answers[repo])}, true
}

func headOverlapQualify(repo string) string {
	if repo == "widget" {
		return "acme/widget"
	}
	return repo
}

// The tracker hands the source each repository's open PR rows with the
// facts that order a train, and writes the answer on the row whose head the
// answer was made for.
func TestStageTrackerApplyHeadOverlap(t *testing.T) {
	created := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	mergedAt := created.Add(time.Hour)
	resp := StageTrackerResponse{
		Items: []StageTrackerItem{
			{Repo: "widget", Number: 1, Kind: "pr", Head: "h1", BaseRef: "v6", Stage: stagelabels.AwaitingMergeAdmission.Number(), CreatedAt: &created,
				AuthorKind: authorKindClanker, LinkedIssues: []StageTrackerLinkedIssue{{Number: 7}, {Number: 9}}},
			{Repo: "widget", Number: 2, Kind: "pr", Head: "h2", BaseRef: "v6", Stage: stagelabels.ReviewPending.Number()},
			{Repo: "widget", Number: 3, Kind: "pr", Head: "h3-new", BaseRef: "v6", Stage: stagelabels.AwaitingMergeAdmission.Number(), Reason: "required-check-failing:build"},
			{Repo: "widget", Number: 4, Kind: "issue"},
			{Repo: "widget", Number: 5, Kind: "pr", Head: " "},
			{Repo: "acme/other", Number: 1, Kind: "pr", Head: "o1", BaseRef: "main", Stage: stagelabels.NeedsDecision.Number()},
		},
		RecentlyMerged: []StageTrackerMerged{{Repo: "widget", Number: 90, MergedAt: mergedAt}, {Repo: "acme/other", Number: 91, MergedAt: mergedAt}},
	}
	src := &fakeHeadOverlapSource{answers: map[string]map[int]*StageTrackerHeadOverlap{
		"acme/widget": {
			1: {Head: "h1", With: []StageTrackerHeadOverlapPair{{Number: 2, Level: "same-lines"}}, Train: &StageTrackerHeadOverlapSeat{ID: "v6#1", Position: 1, Size: 2}, ForcesRebaseOf: []int{2}},
			2: {Head: "H2", With: []StageTrackerHeadOverlapPair{{Number: 1, Level: "same-lines"}}, Train: &StageTrackerHeadOverlapSeat{ID: "v6#1", Position: 2, Size: 2}, RebaseAfter: []int{1}},
			3: {Head: "h3-old"},
			5: {Head: "x"},
			8: nil,
		},
	}}
	s := &Server{}
	s.stageTrackerApplyHeadOverlap(&resp, headOverlapQualify)
	if resp.HeadOverlap != nil || resp.Items[0].HeadOverlap != nil {
		t.Fatal("no source installed: the payload must carry no head_overlap")
	}
	s.SetHeadOverlapSource(src)
	s.stageTrackerApplyHeadOverlap(&resp, headOverlapQualify)

	wantAsked := []HeadOverlapPR{
		{Number: 1, Head: "h1", Base: "v6", Ready: true, CreatedAt: created, Issues: []int{7, 9}, AuthorKind: authorKindClanker},
		{Number: 2, Head: "h2", Base: "v6"},
		{Number: 3, Head: "h3-new", Base: "v6"},
	}
	if !reflect.DeepEqual(src.asked["acme/widget"], wantAsked) {
		t.Fatalf("asked for acme/widget = %+v\nwant %+v", src.asked["acme/widget"], wantAsked)
	}
	if got := src.asked["acme/other"]; len(got) != 1 || got[0].Ready {
		t.Fatalf("asked for acme/other = %+v, want one row that is not ready (085)", got)
	}
	if !reflect.DeepEqual(src.merged["acme/widget"], []HeadOverlapMerged{{Number: 90, MergedAt: mergedAt}}) || len(src.merged["acme/other"]) != 1 {
		t.Fatalf("merged passed on = %+v", src.merged)
	}
	first, second := resp.Items[0].HeadOverlap, resp.Items[1].HeadOverlap
	if first == nil || first.Note != "overlaps #2; position 1 of 2 in merge train v6#1; merging this PR will require #2 to rebase" {
		t.Fatalf("row #1 = %+v", first)
	}
	if second == nil || second.Note != "overlaps #1; position 2 of 2 in merge train v6#1; merging #1 will require this PR to rebase" {
		t.Fatalf("row #2 = %+v", second)
	}
	if resp.Items[2].HeadOverlap != nil {
		t.Fatal("an answer made for an earlier head must not be written on the row")
	}
	if resp.Items[4].HeadOverlap != nil || resp.Items[5].HeadOverlap != nil {
		t.Fatal("a row without a head, or without an answer, carries no head_overlap")
	}
	want := &StageTrackerHeadOverlapSummary{Repos: []StageTrackerHeadOverlapRepo{{Repo: "acme/widget", Compared: 5, Pending: -2}, {Repo: "acme/other", Compared: 0, Pending: 1}}}
	if !reflect.DeepEqual(resp.HeadOverlap, want) {
		t.Fatalf("summary = %+v\nwant %+v", resp.HeadOverlap, want)
	}

	// Switched off at the source: nothing on the payload.
	off := StageTrackerResponse{Items: []StageTrackerItem{{Repo: "widget", Number: 1, Kind: "pr", Head: "h1"}}}
	s.SetHeadOverlapSource(&fakeHeadOverlapSource{off: true})
	s.stageTrackerApplyHeadOverlap(&off, headOverlapQualify)
	if off.HeadOverlap != nil || off.Items[0].HeadOverlap != nil {
		t.Fatalf("switched off: payload = %+v", off.HeadOverlap)
	}
	s.stageTrackerApplyHeadOverlap(nil, headOverlapQualify)
	s.SetHeadOverlapSource(nil)
	if s.headOverlapSourceRef() != nil {
		t.Fatal("nil must remove the source")
	}
	var none *Server
	none.SetHeadOverlapSource(src)
	if none.headOverlapSourceRef() != nil {
		t.Fatal("a nil server has no source")
	}
}

// Ready means at the merge gate on this head: 080 or beyond, not parked on
// a decision, not under repair, checks not red.
func TestStageTrackerHeadOverlapReady(t *testing.T) {
	for _, tc := range []struct {
		name string
		it   StageTrackerItem
		want bool
	}{
		{"awaiting merge admission", StageTrackerItem{Stage: stagelabels.AwaitingMergeAdmission.Number()}, true},
		{"below the merge queue", StageTrackerItem{Stage: stagelabels.ReviewPending.Number()}, false},
		{"needs a decision", StageTrackerItem{Stage: stagelabels.NeedsDecision.Number()}, false},
		{"required check failing", StageTrackerItem{Stage: stagelabels.AwaitingMergeAdmission.Number(), Reason: "required-check-failing:build"}, false},
		{"listing says CI is red", StageTrackerItem{Stage: stagelabels.AwaitingMergeAdmission.Number(), ciRed: true}, false},
	} {
		if got := stageTrackerHeadOverlapReady(&tc.it); got != tc.want {
			t.Errorf("%s: ready = %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := stageTrackerHeadOverlapPriority(&StageTrackerItem{}); got != 0 {
		t.Fatalf("priority of an ordinary row = %d, want 0", got)
	}
}

// The priority rank is the row's priority_reasons, the one definition the
// lanes order by (github.PriorityItemClassifier, hivecommons/hive#26224):
// any reason ranks 1 — a starred item and an end-user item are one class —
// and no reason ranks 0 (hivecommons/hive#26260).
func TestStageTrackerHeadOverlapPriority(t *testing.T) {
	for _, tc := range []struct {
		name string
		item StageTrackerItem
		want int
	}{
		{"no reasons", StageTrackerItem{}, 0},
		{"starred", StageTrackerItem{PriorityReasons: []string{ghpkg.PriorityReasonStarred}}, 1},
		{"end user", StageTrackerItem{PriorityReasons: []string{ghpkg.PriorityReasonEndUser}}, 1},
		{"high priority", StageTrackerItem{PriorityReasons: []string{ghpkg.PriorityReasonHighPriority}}, 1},
		{"every reason at once is still one class", StageTrackerItem{PriorityReasons: []string{ghpkg.PriorityReasonStarred, ghpkg.PriorityReasonEndUser, ghpkg.PriorityReasonHighPriority}}, 1},
	} {
		if got := stageTrackerHeadOverlapPriority(&tc.item); got != tc.want {
			t.Errorf("%s: priority = %d, want %d", tc.name, got, tc.want)
		}
	}
	if got := stageTrackerHeadOverlapPriority(nil); got != 0 {
		t.Fatalf("priority of no row = %d, want 0", got)
	}
}

// A row carrying priority_reasons hands its priority to the comparison
// source, so the train order ranks it ahead of an equally ready ordinary
// member (hivecommons/hive#26260).
func TestStageTrackerApplyHeadOverlapPassesPriority(t *testing.T) {
	resp := StageTrackerResponse{Items: []StageTrackerItem{
		{Repo: "widget", Number: 1, Kind: "pr", Head: "h1", BaseRef: "v6", Stage: stagelabels.ReviewPending.Number()},
		{Repo: "widget", Number: 2, Kind: "pr", Head: "h2", BaseRef: "v6", Stage: stagelabels.ReviewPending.Number(), PriorityReasons: []string{ghpkg.PriorityReasonStarred}},
	}}
	src := &fakeHeadOverlapSource{}
	s := &Server{}
	s.SetHeadOverlapSource(src)
	s.stageTrackerApplyHeadOverlap(&resp, headOverlapQualify)
	asked := src.asked["acme/widget"]
	if len(asked) != 2 {
		t.Fatalf("asked for %d rows, want 2", len(asked))
	}
	for _, pr := range asked {
		want := 0
		if pr.Number == 2 {
			want = 1
		}
		if pr.Priority != want {
			t.Fatalf("#%d priority = %d, want %d", pr.Number, pr.Priority, want)
		}
	}
}

func TestStageTrackerHeadOverlapNote(t *testing.T) {
	pairs := func(numbers ...int) []StageTrackerHeadOverlapPair {
		var out []StageTrackerHeadOverlapPair
		for _, n := range numbers {
			out = append(out, StageTrackerHeadOverlapPair{Number: n})
		}
		return out
	}
	for _, tc := range []struct {
		name string
		in   *StageTrackerHeadOverlap
		want string
	}{
		{"nil", nil, "no open pull request changes the same files"},
		{"alone", &StageTrackerHeadOverlap{}, "no open pull request changes the same files"},
		{"same file only", &StageTrackerHeadOverlap{With: pairs(8)}, "overlaps #8"},
		{"long list", &StageTrackerHeadOverlap{With: pairs(1, 2, 3, 4, 5, 6)}, "overlaps #1, #2, #3, #4 and 2 more"},
		{"exactly the bound", &StageTrackerHeadOverlap{With: pairs(1, 2, 3, 4)}, "overlaps #1, #2, #3, #4"},
		{"may rebase", &StageTrackerHeadOverlap{With: pairs(3), Train: &StageTrackerHeadOverlapSeat{ID: "v6#3", Position: 2, Size: 2}, MayRebaseAfter: []int{3}},
			"overlaps #3; position 2 of 2 in merge train v6#3; merging #3 may require this PR to rebase"},
		{"will rebase wins over may", &StageTrackerHeadOverlap{With: pairs(3, 4), Train: &StageTrackerHeadOverlapSeat{ID: "v6#3", Position: 3, Size: 3, ConsolidationCandidate: true}, RebaseAfter: []int{3}, MayRebaseAfter: []int{4}, ForcesRebaseOf: []int{9}},
			"overlaps #3, #4; position 3 of 3 in merge train v6#3 (consolidation candidate); merging #3 will require this PR to rebase; merging this PR will require #9 to rebase"},
	} {
		if got := stageTrackerHeadOverlapNote(tc.in); got != tc.want {
			t.Errorf("%s: note = %q\nwant %q", tc.name, got, tc.want)
		}
	}
}
