package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// The files more than one pull request of a merge train changes, for the
// hover on the train's header (hivecommons/hive#27656). The page draws two
// kinds of group: a base's line (the base-refresh tickets,
// StageTrackerPreparationQueue) and a train of pull requests whose files
// overlap (StageTrackerItem.MergeTrain). Each group has one member list, made
// here, and both the rows under the header and the comparison behind its
// hover read that list, so the hover can never speak about other pull
// requests than the ones drawn (hivecommons/hive#27841). At most
// mergeTrainOverlapFilesShown paths ride on a group, so one adds a few
// hundred bytes and at most about 3 KB.
const mergeTrainOverlapFilesShown = 30

// TrainSharedFile is one path that more than one pull request of a train
// changes. It mirrors pkg/proverlap's SharedFile; cmd/hive converts, so this
// package does not import the comparison (dashboard_import_allowlist.txt).
type TrainSharedFile struct {
	Path string `json:"path"`
	// PRs are the pull requests that change it, lowest number first.
	PRs []int `json:"prs"`
}

// TrainUnreadFiles is a member whose file list the hive does not have, and
// why in plain words ("GitHub answered 404").
type TrainUnreadFiles struct {
	PR  int    `json:"pr"`
	Why string `json:"why"`
}

// TrainSharedFilesSource is the optional second face of the head-overlap
// source cmd/hive installs. SharedFiles lists the paths that more than one
// of the pull requests in heads (number to head commit) changes, the most
// shared first; unread names those whose file list is not known, or is cut
// short, lowest number first. It never waits for GitHub: a list that is
// missing is read in the background and named in unread until it arrives.
type TrainSharedFilesSource interface {
	SharedFiles(repo string, heads map[int]string) (files []TrainSharedFile, unread []TrainUnreadFiles, ok bool)
}

// trainNoFileSource is why a member is unread on a server with no source.
const trainNoFileSource = "this hive has no file reader"

// StageTrackerTrainOverlap is one train's shared files.
type StageTrackerTrainOverlap struct {
	// PRs are the pull requests drawn in the group, in the order drawn, and
	// Members how many they are.
	PRs     []int `json:"prs"`
	Members int   `json:"members"`
	// Unread are the members whose files are not known, each with the reason.
	Unread []TrainUnreadFiles `json:"unread,omitempty"`
	// Total counts every shared file; Files are the first of them.
	Total int               `json:"total"`
	Files []TrainSharedFile `json:"files"`
}

// mergeTrainOverlapOf caps the list and keeps the full count.
func mergeTrainOverlapOf(prs []int, files []TrainSharedFile, unread []TrainUnreadFiles) *StageTrackerTrainOverlap {
	o := &StageTrackerTrainOverlap{PRs: prs, Members: len(prs), Unread: unread, Total: len(files), Files: []TrainSharedFile{}}
	if len(files) > mergeTrainOverlapFilesShown {
		files = files[:mergeTrainOverlapFilesShown]
	}
	o.Files = append(o.Files, files...)
	return o
}

// stageTrackerChecksRunning reports a pull request whose checks have not
// finished on its current head.
func stageTrackerChecksRunning(it *StageTrackerItem) bool {
	return it.ciChecking || (stageTrackerHumanGateOnHead(it.CIActivity, it.Head) && stageTrackerCIGateState(it.CIActivity) == gateCIRunning)
}

// stageTrackerWaitsForPerson reports a finished row that waits for somebody's
// answer, an outside contributor's pull request the owner has not approved
// included. The one rule is asked where the row does not carry its answer
// (decisions.one_rule.mode off).
func stageTrackerWaitsForPerson(it *StageTrackerItem) bool {
	s := it.Simple
	if s == nil {
		return false
	}
	if s.NeedsDecision {
		return true
	}
	if s.Outcome == nil {
		return askpolicy.Resolve(stageTrackerAskFacts(*it), stageTrackerAskTried(*it)).Asks()
	}
	return slices.Contains([]string{string(askpolicy.StateAsks), string(askpolicy.StateOwnerWait), string(askpolicy.StateParked)}, s.Outcome.State)
}

// stageTrackerWaitsToMerge reports a pull request that waits to merge on its
// base: its row stands at the merge queue, and no check on its head is
// running or red. A base-refresh ticket alone does not make one: the lane
// gives tickets to pull requests that are still in CI
// (hivecommons/hive#27841). The one exception is the front the hive just
// updated onto the base: it is in CI again and keeps its place. A
// pull request that waits for a person is not one either: the train is not
// what it waits for.
func stageTrackerWaitsToMerge(it *StageTrackerItem) bool {
	if it.Simple == nil || it.Simple.Marker != "" || stageTrackerWaitsForPerson(it) {
		return false
	}
	return it.Kind == "pr" && it.Stage < stageTrackerMergedStage && it.Hold == nil && !it.OnHold && !stageTrackerOnHold(*it) &&
		!it.ciRed && (it.Simple.Stage == simpleStageMerge && !stageTrackerChecksRunning(it) || it.Simple.Stage == simpleStageCI && stageTrackerReChecked(*it))
}

// stageTrackerLineMembers is the merge train drawn for one base: the front
// and the waiting tickets, in the store's order, whose pull request is open
// on the base and waits to merge. It runs on finished rows (Simple is set).
func stageTrackerLineMembers(q StageTrackerPreparationQueue, items []StageTrackerItem) []*StageTrackerItem {
	members := []*StageTrackerItem{}
	if q.State != "observed" {
		return members
	}
	var tickets []StageTrackerPreparation
	if q.Owner != nil {
		tickets = append(tickets, *q.Owner)
	}
	for _, t := range append(tickets, q.Waiting...) {
		if t.State == "inactive" {
			continue
		}
		i := slices.IndexFunc(items, func(it StageTrackerItem) bool {
			return it.Kind == "pr" && it.Number == t.Number && it.BaseRef == q.BaseRef && strings.EqualFold(it.Repo, q.Repo)
		})
		if i < 0 || items[i].MergeTrain != nil { // drawn in its own train
			continue
		}
		if stageTrackerWaitsToMerge(&items[i]) && !slices.Contains(members, &items[i]) {
			members = append(members, &items[i])
		}
	}
	return members
}

func stageTrackerMemberNumbers(members []*StageTrackerItem) []int {
	out := make([]int, 0, len(members))
	for _, it := range members {
		out = append(out, it.Number)
	}
	return out
}

// stageTrackerOverlapOfMembers compares exactly members.
func stageTrackerOverlapOfMembers(repo string, members []*StageTrackerItem, src TrainSharedFilesSource) *StageTrackerTrainOverlap {
	files, unread := stageTrackerSharedFilesOf(repo, members, src)
	return mergeTrainOverlapOf(stageTrackerMemberNumbers(members), files, unread)
}

// stageTrackerSharedFilesOf lists every file more than one of members
// changes, and the members whose files are not known.
func stageTrackerSharedFilesOf(repo string, members []*StageTrackerItem, src TrainSharedFilesSource) (files []TrainSharedFile, unread []TrainUnreadFiles) {
	heads := map[int]string{}
	for _, it := range members {
		if head := strings.TrimSpace(it.Head); head != "" {
			heads[it.Number] = head
		} else {
			unread = append(unread, TrainUnreadFiles{PR: it.Number, Why: "its head commit is not known"})
		}
	}
	answered := false
	if src != nil && len(heads) > 0 {
		var missing []TrainUnreadFiles
		if files, missing, answered = src.SharedFiles(repo, heads); answered {
			unread = append(unread, missing...)
		}
	}
	if !answered {
		for n := range heads {
			unread = append(unread, TrainUnreadFiles{PR: n, Why: trainNoFileSource})
		}
	}
	slices.SortFunc(unread, func(a, b TrainUnreadFiles) int { return a.PR - b.PR })
	return files, unread
}

// stageTrackerSettleTrains runs on the finished rows: it writes each base's
// drawn members on its line (Train), and gives every group the page draws the
// shared files of exactly those members: the base's line on the mode's
// Overlap, each overlapping-files train on its Trains.
func stageTrackerSettleTrains(modes []StageTrackerMergeTrainMode, queues []StageTrackerPreparationQueue, items []StageTrackerItem, src TrainSharedFilesSource, qualify func(string) string) {
	for i := range queues {
		queues[i].Train = stageTrackerMemberNumbers(stageTrackerLineMembers(queues[i], items))
	}
	for i := range modes {
		m := &modes[i]
		repo := m.Repo
		if qualify != nil {
			repo = qualify(repo)
		}
		for _, q := range queues {
			if !strings.EqualFold(q.Repo, m.Repo) || q.BaseRef != m.BaseRef {
				continue
			}
			if members := stageTrackerLineMembers(q, items); len(members) >= simpleTrainMin {
				m.Overlap = stageTrackerOverlapOfMembers(repo, members, src)
				m.Waiting = stageTrackerMergeWaitingOf(q, members, items, repo, src)
			}
			break
		}
		for _, id := range stageTrackerTrainIDs(items, m.Repo, m.BaseRef) {
			members := stageTrackerTrainRiders(items, m.Repo, m.BaseRef, id)
			if len(members) >= simpleTrainMin {
				m.Trains = append(m.Trains, StageTrackerDrawnTrain{ID: id, Overlap: stageTrackerOverlapOfMembers(repo, members, src)})
			}
		}
	}
}

// StageTrackerDrawnTrain is one train of pull requests whose files overlap,
// named by StageTrackerMergeTrain.ID.
type StageTrackerDrawnTrain struct {
	ID      string                    `json:"id"`
	Overlap *StageTrackerTrainOverlap `json:"overlap"`
}

func stageTrackerTrainIDs(items []StageTrackerItem, repo, base string) []string {
	var ids []string
	for i := range items {
		it := &items[i]
		if it.Kind == "pr" && it.MergeTrain != nil && it.BaseRef == base && strings.EqualFold(it.Repo, repo) && !slices.Contains(ids, it.MergeTrain.ID) {
			ids = append(ids, it.MergeTrain.ID)
		}
	}
	return ids
}

// stageTrackerTrainRiders are the rows riding train id, in merge order: the
// members stageTrackerMergeTrainPostPass left in it.
func stageTrackerTrainRiders(items []StageTrackerItem, repo, base, id string) []*StageTrackerItem {
	var riders []*StageTrackerItem
	for i := range items {
		it := &items[i]
		if it.Kind == "pr" && it.MergeTrain != nil && it.MergeTrain.ID == id && it.BaseRef == base && strings.EqualFold(it.Repo, repo) {
			riders = append(riders, it)
		}
	}
	slices.SortStableFunc(riders, func(a, b *StageTrackerItem) int { return a.MergeTrain.Position - b.MergeTrain.Position })
	return riders
}

// leftTrainWaitsForPerson and its note say why a pull request that waits for a
// person's answer rides no train (StageTrackerLeftTrain).
const (
	leftTrainWaitsForPerson     = "waits-for-a-person"
	leftTrainWaitsForPersonNote = "waits for a person's answer, not for the merge train; it joins the train once answered"
)

// stageTrackerTrainsWithoutAsks takes the pull requests that wait for a
// person out of the trains of overlapping pull requests, and lets the others
// close ranks: the next one leads. It runs on finished rows, because only
// they say who is asked (hivecommons/hive#27841).
func stageTrackerTrainsWithoutAsks(items []StageTrackerItem, opts mergeTrainQueueOptions, mem *mergeTrainMemory) {
	type train struct{ repo, base, id string }
	var changed []train
	for i := range items {
		it := &items[i]
		// One whose rebase failed twice sits at a decision by the train's own
		// doing and keeps its place, as stageTrackerMergeTrainPostPass has it.
		if it.Kind != "pr" || it.MergeTrain == nil || it.MergeTrain.State == MergeGateStateRebaseExhausted || !stageTrackerWaitsForPerson(it) {
			continue
		}
		t := train{it.Repo, it.BaseRef, it.MergeTrain.ID}
		stageTrackerLeaveMergeTrain(it, leftTrainWaitsForPerson)
		it.LeftTrain.Note = leftTrainWaitsForPersonNote
		if !slices.Contains(changed, t) {
			changed = append(changed, t)
		}
	}
	for _, t := range changed {
		riders := stageTrackerTrainRiders(items, t.repo, t.base, t.id)
		if len(riders) < simpleTrainMin {
			for _, it := range riders {
				stageTrackerLeaveMergeTrain(it, "")
			}
			continue
		}
		numbers := stageTrackerMemberNumbers(riders)
		for n, it := range riders {
			mt := it.MergeTrain
			mt.Position, mt.Size, mt.Front = n+1, len(riders), numbers[0]
			mt.Members, mt.Ahead = slices.Clone(numbers), slices.Clone(numbers[:n])
			switch {
			case n == 0:
				mt.State = MergeGateStateTrainFront
				stageTrackerMergeTrainFrontGate(it, mt.Size, mt.OverlapFiles, true)
			case mt.State == MergeGateStateQueuedBehind:
				stageTrackerMergeTrainRiderWords(it)
			}
			stageTrackerMergeTrainQueueFacts(it, riders[:n], riders[0], opts, mem)
		}
	}
	// An issue's row draws its pull request's train from its own copy.
	for i := range items {
		for j := range items[i].LinkedPRs {
			lp := &items[i].LinkedPRs[j]
			if lp.MergeTrain == nil {
				continue
			}
			for k := range items {
				if pr := &items[k]; pr.Kind == "pr" && pr.Number == lp.Number && strings.EqualFold(pr.Repo, items[i].Repo) {
					lp.MergeTrain, lp.LeftTrain = pr.MergeTrain, pr.LeftTrain
				}
			}
		}
	}
}

// trainSharedFilesSource is the installed head-overlap source when it can
// also list shared files, nil otherwise.
func (s *Server) trainSharedFilesSource() TrainSharedFilesSource {
	src, _ := s.headOverlapSourceRef().(TrainSharedFilesSource)
	return src
}
