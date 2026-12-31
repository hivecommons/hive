package automerge

import (
	"fmt"
	"slices"
	"strings"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// Trains or one at a time (hivecommons/hive#28920). One train is open per base,
// so while it is tested everything else waits. On the evening of 2026-12-30
// about twenty ready pull requests stood behind a train of two whose checks
// took 22 minutes, beside a merger that lands one a minute. So with the setting
// on, the engine serves a base with trains only while its own recent numbers
// say a train lands the ready pull requests sooner. Otherwise the base is not
// served, and every path behaves as with trains off.

const (
	// trainChoiceSamples is how many recent CI times are kept per base.
	trainChoiceSamples = 10
	// trainChoiceMinSamples is how many are needed to judge.
	trainChoiceMinSamples = 3
)

// ciWallSample is how long CI took on one green head.
type ciWallSample struct {
	head string
	took time.Duration
}

// trainReadySet is one lane's ready pull requests on a base.
type trainReadySet struct {
	at time.Time
	// ready counts them; chain is the largest group of them that shares files,
	// so that each but the first needs its own CI run on the others' merge.
	ready, chain int
}

// trainForecast is what the choice is made from.
type trainForecast struct {
	Ready, Chain, Batch int
	// Checks is the base's typical CI time, zero when not measured yet, and
	// Samples how many green pull requests it was read from.
	Checks  time.Duration
	Samples int
	// LabelMerger is true where another merger (Prow Tide) lands ready pull
	// requests as they are, with no CI run of its own.
	LabelMerger bool
	// SingleMerge is how long one merge takes when nothing has to be tested
	// again, and MinSaving how much sooner a train must be.
	SingleMerge, MinSaving time.Duration
}

// trainTime is how long trains need for the ready set: one after another.
func (f trainForecast) trainTime() time.Duration {
	if f.Batch <= 0 {
		return 0
	}
	return time.Duration((f.Ready+f.Batch-1)/f.Batch) * f.Checks
}

// singleTime is how long the same set needs one at a time. Without a label
// merger each pull request that shares files with one before it is tested again
// on that merge first.
func (f trainForecast) singleTime() time.Duration {
	d := time.Duration(f.Ready) * f.SingleMerge
	if !f.LabelMerger && f.Chain > 1 {
		d += time.Duration(f.Chain-1) * f.Checks
	}
	return d
}

// choose reports whether a train is the faster way, and says it in one
// sentence with where the number comes from.
func (f trainForecast) choose() (train bool, sentence string) {
	switch {
	case f.Samples < trainChoiceMinSamples || f.Checks <= 0:
		return false, "Merging one at a time: the hive has not measured yet how long checks take on this base."
	case f.Ready < 2:
		return false, "Merging one at a time: fewer than two pull requests are ready, so there is nothing to combine."
	// A train pull request is built from one group of ready pull requests
	// that share files, and a group of one is dropped, so where nothing is
	// shared no train can form however long the queue is. Holding every
	// ready pull request the partner wait for a train that never comes
	// would be slower than trains off, the thing this setting prevents.
	case f.Chain < 2:
		return false, "Merging one at a time: no two ready pull requests share files, so no train can form."
	}
	minutes := max(1, int(f.Checks.Round(time.Minute)/time.Minute))
	unit := "minutes"
	if minutes == 1 {
		unit = "minute"
	}
	source := fmt.Sprintf(" (measured on the last %d green pull requests).", f.Samples)
	if f.trainTime()+f.MinSaving <= f.singleTime() {
		return true, fmt.Sprintf("Merging in trains: %d pull requests are ready and checks take about %d %s, so a train is faster", f.Ready, minutes, unit) + source
	}
	return false, fmt.Sprintf("Merging one at a time: checks take about %d %s, so a train would be slower", minutes, unit) + source
}

// noteCIWallTime keeps how long CI took on a green head of base, once per head,
// and that another merger reports on the repository.
func (c *Engine) noteCIWallTime(owner, repo, base, head string, st hgithub.CommitCIState) {
	if base == "" || head == "" {
		return
	}
	mem := &c.memory().trainPR
	mem.mu.Lock()
	defer mem.mu.Unlock()
	if st.Observed[prowTideContext] {
		if mem.labelMerger == nil {
			mem.labelMerger = map[string]bool{}
		}
		mem.labelMerger[strings.ToLower(owner+"/"+repo)] = true
	}
	key := trainPRSessionKey(owner, repo, base)
	if !st.Green || st.WallTime <= 0 || slices.ContainsFunc(mem.ciWall[key], func(s ciWallSample) bool { return s.head == head }) {
		return
	}
	if mem.ciWall == nil {
		mem.ciWall = map[string][]ciWallSample{}
	}
	list := append(mem.ciWall[key], ciWallSample{head: head, took: st.WallTime})
	mem.ciWall[key] = list[max(0, len(list)-trainChoiceSamples):]
}

// noteTrainReadyMembers keeps how many of a lane's members are ready per base:
// the ones a train could carry, by the lane's own verdict, whether or not trains
// serve the base now.
func (c *Engine) noteTrainReadyMembers(lane, owner, repo string, members []mergeTrainMember) {
	landable := map[string][]int{}
	for i, m := range members {
		if m.Number <= 0 || m.Base == "" {
			continue
		}
		if _, ok := landable[m.Base]; !ok {
			landable[m.Base] = nil // counted, also when none is ready
		}
		if v, ok := c.mergeTrainVerdictFor(lane, owner, repo, m.Number, m.HeadSHA); ok && v.landable && !m.Blocked && !m.Fork &&
			!mergeTrainDirty(m.MergeableState) && !strings.HasPrefix(m.Head, hgithub.TrainPRBranchPrefix) {
			landable[m.Base] = append(landable[m.Base], i)
		}
	}
	mem := &c.memory().trainPR
	for base, list := range landable {
		set := trainReadySet{at: c.clock(), ready: len(list)}
		plain := make([]mergeTrainMember, 0, len(list))
		for _, i := range list {
			m := members[i]
			m.TrainPR = false
			plain = append(plain, m)
		}
		for _, g := range groupMergeTrains(plain) {
			set.chain = max(set.chain, len(g.Order))
		}
		key := trainPRSessionKey(owner, repo, base)
		mem.mu.Lock()
		if mem.ready == nil {
			mem.ready = map[string]map[string]trainReadySet{}
		}
		if mem.ready[key] == nil {
			mem.ready[key] = map[string]trainReadySet{}
		}
		mem.ready[key][lane] = set
		mem.mu.Unlock()
	}
}

// trainForecastFor reads the numbers for a base. A train carries one lane's
// pull requests, so the lane with the most ready ones counts.
func (c *Engine) trainForecastFor(owner, repo, base string) trainForecast {
	p := c.trainPRPolicy()
	f := trainForecast{Batch: p.batchSize(), SingleMerge: p.SingleMergeTime, MinSaving: p.MinSaving}
	key, now := trainPRSessionKey(owner, repo, base), c.clock()
	mem := &c.memory().trainPR
	mem.mu.Lock()
	defer mem.mu.Unlock()
	f.LabelMerger = mem.labelMerger[strings.ToLower(owner+"/"+repo)]
	for _, set := range mem.ready[key] {
		if now.Sub(set.at) <= hgithub.TrainServingTTL && set.ready > f.Ready {
			f.Ready, f.Chain = set.ready, set.chain
		}
	}
	var took []time.Duration
	for _, s := range mem.ciWall[key] {
		took = append(took, s.took)
	}
	if f.Samples = len(took); f.Samples > 0 {
		slices.Sort(took)
		f.Checks = took[f.Samples/2]
	}
	return f
}

// trainChoice is whether a train is the faster way on a base the setting
// covers, with the sentence the board shows. A change of mind is logged with
// the numbers behind it.
func (c *Engine) trainChoice(owner, repo, base string) (train bool, sentence string) {
	if !c.trainPRPolicy().OnlyWhenFaster {
		return true, ""
	}
	f := c.trainForecastFor(owner, repo, base)
	train, sentence = f.choose()
	key := trainPRSessionKey(owner, repo, base)
	mem := &c.memory().trainPR
	mem.mu.Lock()
	changed := mem.choice[key] != sentence
	if mem.choice == nil {
		mem.choice = map[string]string{}
	}
	mem.choice[key] = sentence
	mem.mu.Unlock()
	if changed {
		c.info("merge train: trains or one at a time", "repo", owner+"/"+repo, "base", base, "trains", train, "why", sentence,
			"ready", f.Ready, "share_files", f.Chain, "batch", f.Batch, "checks", f.Checks, "samples", f.Samples, "label_merger", f.LabelMerger,
			"by_train", f.trainTime(), "one_at_a_time", f.singleTime(), "min_saving", f.MinSaving)
	}
	return train, sentence
}
