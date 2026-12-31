package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// How a base's merge train is merging right now, in the words the Activity
// Monitor's merge train header and Settings print (hivecommons/hive#27656).
// The header read "Merge train · 8 PRs · front #N" whether pull requests
// merged one at a time or a batch was tested together on a temporary branch,
// so the page could not answer "is the batch mode on". Every answer here
// comes from what the merge engine last reported for the base
// (github.Client.TrainLive), never from the saved setting alone: a setting
// the engine has not picked up reads as one at a time.
const (
	// mergeTrainModeOneAtATime: the front is refreshed, tested and merged
	// alone. mergeTrainModeBatch: a train pull request is open and its
	// members are under test together. mergeTrainModeBatchWaiting: the
	// engine serves the base with train pull requests and none is open.
	mergeTrainModeOneAtATime   = "one-at-a-time"
	mergeTrainModeBatch        = "batch"
	mergeTrainModeBatchWaiting = "batch-waiting"

	mergeTrainTextOneAtATime   = "one at a time"
	mergeTrainTextBatch        = "tested together on a temporary branch"
	mergeTrainTextBatchWaiting = mergeTrainTextBatch + " · no batch under test now"
)

// StageTrackerMergeTrainMode is one base's merge mode on the stage tracker.
type StageTrackerMergeTrainMode struct {
	Repo    string `json:"repo"`
	BaseRef string `json:"base_ref"`
	// Mode is one-at-a-time, batch or batch-waiting.
	Mode string `json:"mode"`
	// Text is the header's words for the mode, resolved here so every
	// surface prints the same ones.
	Text string `json:"text"`
	// Choice is the engine's sentence on why the base merges in trains or one
	// at a time now, with where its number comes from; absent with merge
	// trains off (hivecommons/hive#28920).
	Choice string `json:"choice,omitempty"`
	// TrainPR is the open train pull request and Members what it carries;
	// URL is where its combined CI run reports.
	TrainPR   int    `json:"train_pr,omitempty"`
	Members   []int  `json:"members,omitempty"`
	BatchSize int    `json:"batch_size,omitempty"`
	URL       string `json:"url,omitempty"`
	// History is the train's length over time, for the header's sparkline;
	// absent until the engine has sampled the base.
	History *StageTrackerTrainHistory `json:"history,omitempty"`
	// Waiting is everything that waits to merge on the base, split into the
	// trains it really forms, for the header above the base's line.
	Waiting *StageTrackerMergeWaiting `json:"waiting,omitempty"`
	// Overlap is the files more than one pull request of the base's line
	// changes, for the header's hover; absent where the page draws no line for
	// the base (stageTrackerLineMembers). Trains is the same for each train of
	// pull requests whose files overlap.
	Overlap *StageTrackerTrainOverlap `json:"overlap,omitempty"`
	Trains  []StageTrackerDrawnTrain  `json:"trains,omitempty"`
}

// mergeTrainModeOf turns the engine's report for one base into the mode.
func mergeTrainModeOf(live github.TrainLive) StageTrackerMergeTrainMode {
	m := StageTrackerMergeTrainMode{Repo: live.Repo, BaseRef: live.Base, Mode: mergeTrainModeOneAtATime, Text: mergeTrainTextOneAtATime, Choice: live.Choice}
	switch {
	case live.Train > 0:
		m.Mode, m.TrainPR, m.Members, m.BatchSize = mergeTrainModeBatch, live.Train, live.Members, len(live.Members)
		refs := make([]string, 0, len(live.Members))
		for _, n := range live.Members {
			refs = append(refs, "#"+strconv.Itoa(n))
		}
		m.Text = fmt.Sprintf("%s · batch of %d · testing %s", mergeTrainTextBatch, len(live.Members), strings.Join(refs, " + "))
	case live.Reported && live.Served:
		m.Mode, m.Text, m.BatchSize = mergeTrainModeBatchWaiting, mergeTrainTextBatchWaiting, live.BatchSize
	}
	return m
}

// stageTrackerMergeTrainModes lists the mode of every repository and base
// that has a pull request among items, and marks the members of a batch
// under test with the train pull request that carries them.
func (s *Server) stageTrackerMergeTrainModes(items []StageTrackerItem) []StageTrackerMergeTrainMode {
	if s == nil || s.deps == nil {
		return nil
	}
	var modes []StageTrackerMergeTrainMode
	index := map[string]int{}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || strings.TrimSpace(it.BaseRef) == "" {
			continue
		}
		repo := strings.ToLower(strings.TrimSpace(it.Repo))
		key := repo + "#" + it.BaseRef
		at, ok := index[key]
		if !ok {
			var live github.TrainLive
			if s.deps.GHClient != nil {
				live = s.deps.GHClient.TrainLive(s.canonicalLaneRepo(it.Repo), it.BaseRef)
			}
			live.Repo, live.Base = repo, it.BaseRef
			at = len(modes)
			index[key] = at
			modes = append(modes, mergeTrainModeOf(live))
		}
		m := &modes[at]
		if m.TrainPR == 0 {
			continue
		}
		if slices.Contains(m.Members, it.Number) {
			it.TrainBatch = m.TrainPR
		}
		// The train pull request is a pull request of the same repository:
		// its address is a sibling's with the number swapped.
		if m.URL == "" && it.URL != "" {
			if it.Number == m.TrainPR {
				m.URL = it.URL
			} else if cut := strings.LastIndex(it.URL, "/"); cut >= 0 && it.URL[cut+1:] == strconv.Itoa(it.Number) {
				m.URL = it.URL[:cut+1] + strconv.Itoa(m.TrainPR)
			}
		}
	}
	return modes
}
