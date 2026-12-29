package dashboard

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// fakeSharedFiles answers from fixed file lists and records what it was
// asked, so the test sees that only the train's members were compared.
type fakeSharedFiles struct {
	files   map[int][]string
	why     string
	asked   []map[int]string
	askedOf string
}

func (f *fakeSharedFiles) SharedFiles(repo string, heads map[int]string) ([]TrainSharedFile, []TrainUnreadFiles, bool) {
	f.asked, f.askedOf = append(f.asked, heads), repo
	var known []proverlap.Head
	var unread []TrainUnreadFiles
	for n := range heads {
		paths, ok := f.files[n]
		if !ok {
			unread = append(unread, TrainUnreadFiles{PR: n, Why: f.why})
			continue
		}
		h := proverlap.Head{Number: n}
		for _, p := range paths {
			h.Files = append(h.Files, proverlap.FileChange{Path: p})
		}
		known = append(known, h)
	}
	var files []TrainSharedFile
	for _, f := range proverlap.SharedFiles(known) {
		files = append(files, TrainSharedFile{Path: f.Path, PRs: f.PRs})
	}
	return files, unread, true
}

func trainRow(n int, base string) StageTrackerItem {
	return StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: n, BaseRef: base, Head: fmt.Sprintf("h%d", n), Simple: &StageTrackerSimple{Stage: simpleStageMerge}}
}

func trainLine(owner int, waiting ...int) StageTrackerPreparationQueue {
	q := StageTrackerPreparationQueue{Repo: "acme/api", BaseRef: "v6", State: "observed", Owner: &StageTrackerPreparation{Number: owner, State: "current"}}
	for _, n := range waiting {
		q.Waiting = append(q.Waiting, StageTrackerPreparation{Number: n, State: "current"})
	}
	return q
}

// The files are compared for exactly the pull requests drawn in the group,
// in every train mode (hivecommons/hive#27841).
func TestTrainOverlapOfDrawnMembers(t *testing.T) {
	const missing = "GitHub answered 404"
	tests := []struct {
		name  string
		files map[int][]string
		want  StageTrackerTrainOverlap
	}{
		{"a shared file names its members", map[int][]string{27813: {"src/a.go", "own.go"}, 27753: {"src/a.go"}, 27792: {"src/a.go", "x.go"}},
			StageTrackerTrainOverlap{PRs: []int{27813, 27753, 27792}, Members: 3, Total: 1, Files: []TrainSharedFile{{Path: "src/a.go", PRs: []int{27753, 27792, 27813}}}}},
		{"no shared file", map[int][]string{27813: {"a"}, 27753: {"b"}, 27792: {"c"}},
			StageTrackerTrainOverlap{PRs: []int{27813, 27753, 27792}, Members: 3, Files: []TrainSharedFile{}}},
		{"an unread member is named", map[int][]string{27813: {"a"}, 27753: {"b"}},
			StageTrackerTrainOverlap{PRs: []int{27813, 27753, 27792}, Members: 3, Files: []TrainSharedFile{}, Unread: []TrainUnreadFiles{{PR: 27792, Why: missing}}}},
	}
	for _, mode := range []string{mergeTrainModeOneAtATime, mergeTrainModeBatch, mergeTrainModeBatchWaiting} {
		for _, tc := range tests {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				items := []StageTrackerItem{trainRow(27753, "v6"), trainRow(27792, "v6"), trainRow(27813, "v6"), trainRow(1, "v6"), trainRow(2, "v5")}
				queues := []StageTrackerPreparationQueue{trainLine(27813, 27753, 27792)}
				modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6", Mode: mode}, {Repo: "acme/api", BaseRef: "v5"}}
				src := &fakeSharedFiles{files: tc.files, why: missing}
				stageTrackerSettleTrains(modes, queues, items, src, func(r string) string { return "qualified/" + r })
				if !reflect.DeepEqual(*modes[0].Overlap, tc.want) {
					t.Fatalf("overlap = %+v, want %+v", *modes[0].Overlap, tc.want)
				}
				if !reflect.DeepEqual(queues[0].Train, modes[0].Overlap.PRs) || src.askedOf != "qualified/acme/api" || len(src.asked[0]) != 3 {
					t.Fatalf("drawn %v, compared %v (asked %v of %q): they must be the same pull requests", queues[0].Train, modes[0].Overlap.PRs, src.asked, src.askedOf)
				}
				if modes[1].Overlap != nil {
					t.Fatalf("v5 overlap = %+v, want none: no train is drawn there", modes[1].Overlap)
				}
			})
		}
	}
	// With no source every member is named with the reason, never "shares none".
	modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}}
	stageTrackerSettleTrains(modes, []StageTrackerPreparationQueue{trainLine(7, 8)}, []StageTrackerItem{trainRow(7, "v6"), trainRow(8, "v6")}, nil, nil)
	if got := modes[0].Overlap.Unread; len(got) != 2 || got[0] != (TrainUnreadFiles{PR: 7, Why: trainNoFileSource}) {
		t.Fatalf("unread without a source = %+v", got)
	}
}

// A ticket whose checks run or are red is not drawn in the train, nor is one
// that left, is on hold, is not at the merge queue, or rides its own train.
func TestTrainMembersWaitToMerge(t *testing.T) {
	row := func(n int, change func(*StageTrackerItem)) StageTrackerItem {
		it := trainRow(n, "v6")
		if change != nil {
			change(&it)
		}
		return it
	}
	items := []StageTrackerItem{
		row(1, func(it *StageTrackerItem) { it.ciChecking = true }),
		row(2, nil),
		row(3, func(it *StageTrackerItem) { it.Simple = &StageTrackerSimple{Stage: simpleStageCI, Fact: "88/89"} }),
		row(4, func(it *StageTrackerItem) { it.ciRed = true }),
		row(5, func(it *StageTrackerItem) { it.CIActivity = &StageTrackerActivity{Head: "h5", State: "running"} }),
		row(6, nil),
		row(7, func(it *StageTrackerItem) { it.MergeTrain = &StageTrackerMergeTrain{ID: "v6#7", Position: 1} }),
		row(8, func(it *StageTrackerItem) { it.OnHold = true }),
		row(9, nil),
		// Waits for a person, not for the train.
		row(11, func(it *StageTrackerItem) { it.Simple.Outcome = &StageTrackerOutcome{State: "asks"} }),
		row(12, func(it *StageTrackerItem) { it.Simple.NeedsDecision = true }),
	}
	q := trainLine(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	q.Waiting[7].State = "inactive"
	queues := []StageTrackerPreparationQueue{q}
	modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}}
	stageTrackerSettleTrains(modes, queues, items, &fakeSharedFiles{}, nil)
	if want := []int{2, 6}; !reflect.DeepEqual(queues[0].Train, want) || modes[0].Overlap.Members != len(want) {
		t.Fatalf("train = %v with %d compared, want %v", queues[0].Train, modes[0].Overlap.Members, want)
	}
}

// The front the hive just updated onto the base leads the train while its
// checks run once more, and its row says so; any other pull request in CI
// reads CI and is no member.
func TestTrainFrontBeingReCheckedLeads(t *testing.T) {
	now := time.Now()
	in := func(n int) StageTrackerItem {
		it := trainRow(n, "v6")
		it.Stage, it.Simple = 50, nil
		it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "running", ChecksPassed: 52, ChecksTotal: 65}
		it.ciChecking = true
		return it
	}
	ready := trainRow(27832, "v6")
	items := []StageTrackerItem{in(27825), ready, in(27839)}
	for _, refreshed := range []string{"h27825", ""} {
		items := append([]StageTrackerItem(nil), items...)
		owner := automerge.BasePreparationMember{Number: 27825, HeadSHA: "before", RefreshedHead: refreshed, Since: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
		ticket := func(n int) automerge.BasePreparationMember {
			return automerge.BasePreparationMember{Number: n, HeadSHA: fmt.Sprintf("h%d", n), Since: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
		}
		cfg := &config.Config{}
		cfg.AutoMerge.RequireCurrentBase = []string{"acme/api"}
		s := &Server{deps: &Dependencies{Config: cfg, BasePreparation: func(string, string) (automerge.BasePreparationSnapshot, error) {
			return automerge.BasePreparationSnapshot{Enabled: true, Present: true, ObservedAt: now, Owner: &owner, Waiting: []automerge.BasePreparationMember{ticket(27832), ticket(27839)}}, nil
		}}}
		queues := s.stageTrackerPreparation(items, now)
		for i := range items {
			if items[i].Simple == nil {
				row, _ := stageTrackerResolveRow(items[i])
				items[i].Simple = &row
			}
		}
		stageTrackerSettleTrains(nil, queues, items, nil, nil)
		want, stage, fact := []int{27832}, simpleStageCI, "52/65"
		if refreshed != "" {
			// In CI like any other, and still first: the ready one behind it
			// does not jump it, and it keeps its refresh slot.
			want = []int{27825, 27832}
			if f, next := items[0].Preparation, items[1].Preparation; !stageTrackerReChecked(items[0]) || next == nil || next.Role != preparationRoleWaiting {
				t.Errorf("the front holds %+v and the next one %+v, want the slot kept and the next one waiting", f, next)
			}
			if o := queues[0].Owner; o == nil || o.Number != 27825 {
				t.Errorf("the slot's owner = %+v, want #27825", o)
			}
		}
		if !reflect.DeepEqual(queues[0].Train, want) {
			t.Errorf("refreshed %q: train = %v, want %v", refreshed, queues[0].Train, want)
		}
		if got := items[0].Simple; got.Stage != stage || got.Fact != fact {
			t.Errorf("refreshed %q: #27825 reads %q %q, want %q %q", refreshed, got.Stage, got.Fact, stage, fact)
		}
	}
}

// The board at 03:23 UTC on 2026-12-29: #27852 was approved and being
// re-checked on the hive's update of the base; #27854 and #27858 were green
// and reviewed and waited for the owner's approval, an outside contributor's
// pull requests, yet they were drawn behind it. They wait for a person, so
// they are in no train until they are approved.
func TestUnapprovedPullRequestsRideNoTrain(t *testing.T) {
	now := time.Now()
	row := func(n int, approved bool) StageTrackerItem {
		it := readyContributorPR()
		it.Repo, it.Number, it.BaseRef, it.Head = "acme/api", n, "v6", fmt.Sprintf("h%d", n)
		it.CIActivity.Head, it.ReviewActivity.Head = it.Head, it.Head
		if approved {
			it.HumanApprover = "ann"
		}
		return it
	}
	ticket := func(n int) automerge.BasePreparationMember {
		return automerge.BasePreparationMember{Number: n, HeadSHA: fmt.Sprintf("h%d", n), Since: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
	}
	owner := ticket(27852)
	owner.HeadSHA, owner.RefreshedHead = "before", "h27852"
	for _, mode := range []string{config.OneRuleModeOff, config.OneRuleModeReport, config.OneRuleModeEnforce} {
		for _, approved := range []bool{false, true} {
			front := row(27852, true)
			front.CIActivity.State, front.CIActivity.ChecksPassed, front.CIActivity.ChecksTotal = "running", 85, 86
			items := []StageTrackerItem{front, row(27854, approved), row(27858, approved)}
			cfg := &config.Config{}
			cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: mode}
			cfg.AutoMerge.RequireCurrentBase = []string{"acme/api"}
			s := &Server{deps: &Dependencies{Config: cfg, BasePreparation: func(string, string) (automerge.BasePreparationSnapshot, error) {
				return automerge.BasePreparationSnapshot{Enabled: true, Present: true, ObservedAt: now, Owner: &owner, Waiting: []automerge.BasePreparationMember{ticket(27854), ticket(27858)}}, nil
			}}}
			resp := StageTrackerResponse{GeneratedAt: now, Items: items}
			resp.BasePreparation = s.stageTrackerPreparation(resp.Items, now)
			s.stageTrackerApplyConsistency(&resp)
			stageTrackerSettleTrains(nil, resp.BasePreparation, resp.Items, nil, nil)
			want := []int{27852}
			if approved {
				want = []int{27852, 27854, 27858}
			}
			if got := resp.BasePreparation[0].Train; !reflect.DeepEqual(got, want) {
				t.Errorf("mode %s, approved %v: train = %v, want %v (#27854 reads %+v)", mode, approved, got, want, *resp.Items[1].Simple)
			}
			if f := resp.Items[0].Simple; f.Stage != simpleStageCI || f.Fact != "85/86" {
				t.Errorf("mode %s: the front reads %q %q", mode, f.Stage, f.Fact)
			}
		}
	}
}

// The same holds for a train of overlapping pull requests: the one that waits
// for approval leaves it, its issue's row included, and the next one leads.
func TestUnapprovedPullRequestLeavesItsOverlapTrain(t *testing.T) {
	ride := func(n, pos int, state string) StageTrackerItem {
		it := trainRow(n, "v6")
		it.Stage = 80
		it.MergeTrain = &StageTrackerMergeTrain{ID: "v6#1", State: state, Front: 1, Position: pos, Size: 3, Members: []int{1, 2, 3}}
		return it
	}
	items := []StageTrackerItem{ride(1, 1, MergeGateStateTrainFront), ride(2, 2, MergeGateStateQueuedBehind), ride(3, 3, MergeGateStateQueuedBehind),
		{Kind: "issue", Repo: "acme/api", Number: 9}}
	items[0].Simple.Outcome = &StageTrackerOutcome{State: "asks"}
	items[3].LinkedPRs = []StageTrackerLinkedPR{{Number: 1, MergeTrain: items[0].MergeTrain}}
	stageTrackerTrainsWithoutAsks(items, mergeTrainQueueOptions{}, nil)
	if items[0].MergeTrain != nil || items[0].LeftTrain == nil || items[0].LeftTrain.Why != leftTrainWaitsForPerson || items[3].LinkedPRs[0].MergeTrain != nil {
		t.Fatalf("#1 still rides: %+v, left %+v", items[0].MergeTrain, items[0].LeftTrain)
	}
	if a, b := items[1].MergeTrain, items[2].MergeTrain; a.State != MergeGateStateTrainFront || a.Front != 2 || a.Size != 2 || b.Position != 2 || !reflect.DeepEqual(b.Members, []int{2, 3}) || !reflect.DeepEqual(b.Ahead, []int{2}) {
		t.Fatalf("the others did not close ranks: %+v %+v", a, b)
	}
}

// A train of overlapping pull requests is compared on its own riders.
func TestTrainOverlapOfOverlappingFilesTrain(t *testing.T) {
	a, b := trainRow(3, "v6"), trainRow(4, "v6")
	a.MergeTrain, b.MergeTrain = &StageTrackerMergeTrain{ID: "v6#4", Position: 2}, &StageTrackerMergeTrain{ID: "v6#4", Position: 1}
	modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}}
	stageTrackerSettleTrains(modes, nil, []StageTrackerItem{a, b, trainRow(5, "v6")}, &fakeSharedFiles{files: map[int][]string{3: {"x"}, 4: {"x"}, 5: {"x"}}}, nil)
	want := []StageTrackerDrawnTrain{{ID: "v6#4", Overlap: &StageTrackerTrainOverlap{PRs: []int{4, 3}, Members: 2, Total: 1, Files: []TrainSharedFile{{Path: "x", PRs: []int{3, 4}}}}}}
	if !reflect.DeepEqual(modes[0].Trains, want) || modes[0].Overlap != nil {
		t.Fatalf("trains = %+v, overlap = %+v", modes[0].Trains, modes[0].Overlap)
	}
}

// A seat the planner gave a pull request whose checks run is not drawn.
func TestMergeTrainPostPassLeavesRunningChecksOut(t *testing.T) {
	ride := func(n, pos int) StageTrackerItem {
		it := trainRow(n, "v6")
		it.Stage = 80
		it.MergeTrain = &StageTrackerMergeTrain{ID: "v6#1", State: MergeGateStateQueuedBehind, Front: 1, Position: pos, Size: 4}
		return it
	}
	items := []StageTrackerItem{trainRow(1, "v6"), ride(2, 2), ride(3, 3), ride(4, 4)}
	items[0].Stage, items[0].ciChecking, items[2].ciChecking = 80, true, true
	stageTrackerMergeTrainPostPass(items, mergeTrainQueueOptions{}, nil)
	if items[0].MergeTrain != nil || items[2].MergeTrain != nil {
		t.Fatalf("running rows ride: #1 %+v, #3 %+v", items[0].MergeTrain, items[2].MergeTrain)
	}
	for _, i := range []int{1, 3} {
		if mt := items[i].MergeTrain; mt == nil || mt.Size != 2 || !reflect.DeepEqual(mt.Members, []int{2, 4}) {
			t.Fatalf("#%d train = %+v, want 2 members", items[i].Number, mt)
		}
	}
}

// The list is cut at the cap and keeps the full count; no shared file is an
// empty list, not an absent one, so the page can say "none"; and the cap
// bounds the bytes a base adds.
func TestMergeTrainOverlapOfCap(t *testing.T) {
	var files []TrainSharedFile
	for i := 0; i < mergeTrainOverlapFilesShown+7; i++ {
		files = append(files, TrainSharedFile{Path: fmt.Sprintf("src/pkg/dashboard/some_long_file_name_for_the_test_%03d.go", i), PRs: []int{27606, 27637}})
	}
	o := mergeTrainOverlapOf([]int{1, 2, 3, 4, 5, 6, 7, 8}, files, nil)
	if len(o.Files) != mergeTrainOverlapFilesShown || o.Total != mergeTrainOverlapFilesShown+7 || o.Files[0].Path != files[0].Path {
		t.Fatalf("overlap = %d files of total %d, want the first %d of %d", len(o.Files), o.Total, mergeTrainOverlapFilesShown, mergeTrainOverlapFilesShown+7)
	}
	const mostBytesPerBase = 3 * 1024
	if body, err := json.Marshal(o); err != nil || len(body) > mostBytesPerBase {
		t.Fatalf("a full list is %d bytes (err %v), want at most %d", len(body), err, mostBytesPerBase)
	}
	none := mergeTrainOverlapOf([]int{1, 2}, nil, nil)
	if body, _ := json.Marshal(none); string(body) != `{"prs":[1,2],"members":2,"total":0,"files":[]}` {
		t.Fatalf("no shared file marshals as %s, want an empty list", body)
	}
}
