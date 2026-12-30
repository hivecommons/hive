package dashboard

import (
	"slices"
	"strings"
)

// What waits to merge on one base, as it is (hivecommons/hive#28277). The
// header above the base's line read "Merge train · one at a time · 22 PRs",
// but those 22 were every pull request waiting there: most shared no file
// with another, and several refresh side by side. A train is a group of pull
// requests that share files and so go one after another; the rest are on
// their own.

// Files listed in the hover: mergeTrainOverlapFilesShown over all trains, and
// never fewer than this for one train.
const mergeWaitingTrainFilesMin = 3

// StageTrackerMergeWaiting is everything that waits to merge on one base.
type StageTrackerMergeWaiting struct {
	// PRs counts the pull requests that wait to merge on the base.
	PRs int `json:"prs"`
	// Refreshing are the pull requests that hold a refresh slot now, and
	// Slots how many may hold one at a time (0: not known).
	Refreshing []int `json:"refreshing"`
	Slots      int   `json:"slots,omitempty"`
	// Trains are the groups that share files, the largest first.
	Trains []StageTrackerWaitingTrain `json:"trains"`
	// Alone are the pull requests that share no file with another one here.
	Alone []int `json:"alone"`
	// Unread are the ones whose files are not known, so neither can be said.
	Unread []TrainUnreadFiles `json:"unread,omitempty"`
}

// StageTrackerWaitingTrain is one group of waiting pull requests whose files
// overlap, directly or through another member (the engine's own rule,
// groupMergeTrains). Total counts the shared files; Files are the first.
type StageTrackerWaitingTrain struct {
	PRs   []int             `json:"prs"`
	Total int               `json:"total"`
	Files []TrainSharedFile `json:"files"`
}

// stageTrackerMergeWaitingOf reads the finished rows: line leads, in its
// order, then every other row that waits to merge on the base.
func stageTrackerMergeWaitingOf(q StageTrackerPreparationQueue, line []*StageTrackerItem, items []StageTrackerItem, repo string, src TrainSharedFilesSource) *StageTrackerMergeWaiting {
	members := slices.Clone(line)
	for i := range items {
		it := &items[i]
		if it.BaseRef == q.BaseRef && strings.EqualFold(it.Repo, q.Repo) && stageTrackerWaitsToMerge(it) && !slices.Contains(members, it) {
			members = append(members, it)
		}
	}
	files, unread := stageTrackerSharedFilesOf(repo, members, src)
	w := &StageTrackerMergeWaiting{PRs: len(members), Refreshing: append([]int{}, q.refreshing...), Slots: q.slots,
		Trains: []StageTrackerWaitingTrain{}, Alone: []int{}, Unread: unread}
	// group maps a pull request to the first member of its train.
	group := map[int]int{}
	for _, f := range files {
		for _, n := range f.PRs {
			if _, ok := group[n]; !ok {
				group[n] = n
			}
		}
		to := group[f.PRs[0]]
		for _, n := range f.PRs[1:] {
			if from := group[n]; from != to {
				for k, v := range group {
					if v == from {
						group[k] = to
					}
				}
			}
		}
	}
	at := map[int]int{}
	for _, n := range stageTrackerMemberNumbers(members) {
		root, shares := group[n]
		if !shares {
			if !slices.ContainsFunc(unread, func(u TrainUnreadFiles) bool { return u.PR == n }) {
				w.Alone = append(w.Alone, n)
			}
			continue
		}
		if _, ok := at[root]; !ok {
			at[root] = len(w.Trains)
			w.Trains = append(w.Trains, StageTrackerWaitingTrain{Files: []TrainSharedFile{}})
		}
		w.Trains[at[root]].PRs = append(w.Trains[at[root]].PRs, n)
	}
	if len(w.Trains) == 0 {
		return w
	}
	shown := max(mergeWaitingTrainFilesMin, mergeTrainOverlapFilesShown/len(w.Trains))
	for _, f := range files {
		t := &w.Trains[at[group[f.PRs[0]]]]
		if t.Total++; len(t.Files) < shown {
			t.Files = append(t.Files, f)
		}
	}
	slices.SortStableFunc(w.Trains, func(a, b StageTrackerWaitingTrain) int { return len(b.PRs) - len(a.PRs) })
	return w
}
