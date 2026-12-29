package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
)

// The merge train's length over time, as the header's sparkline draws it
// (hivecommons/hive#27656). The engine keeps a sample every few minutes for
// a day (automerge.TrainLengthSampleEvery, TrainLengthRetention); the payload
// carries that day in mergeTrainHistoryPoints steps, which is all a
// fixed-width sparkline can show, so a base adds about 300 bytes.
const (
	// mergeTrainHistoryWindow is the time the sparkline covers.
	mergeTrainHistoryWindow = automerge.TrainLengthRetention
	// mergeTrainHistoryPoints is how many steps the window is drawn in.
	mergeTrainHistoryPoints = 72
	// mergeTrainHistoryNoSample marks a step with no sample.
	mergeTrainHistoryNoSample = -1
	// mergeTrainTrendLookback is how far back "rising" and "falling" compare.
	mergeTrainTrendLookback = time.Hour

	mergeTrainTrendRising  = "rising"
	mergeTrainTrendFalling = "falling"
	mergeTrainTrendFlat    = "flat"
)

// StageTrackerTrainHistory is one base's train length over the window.
type StageTrackerTrainHistory struct {
	WindowS int `json:"window_s"`
	StepS   int `json:"step_s"`
	// N is the length at each step, oldest first; -1 where no sample fell.
	N   []int `json:"n"`
	Now int   `json:"now"`
	Min int   `json:"min"`
	Max int   `json:"max"`
	// Trend is rising, falling or flat: now against an hour ago.
	Trend string `json:"trend"`
	// Merged is the pull requests merged in the repository in the window.
	Merged int `json:"merged"`
	// Alt is the sparkline's text alternative and Title its hover.
	Alt   string `json:"alt"`
	Title string `json:"title"`
}

// mergeTrainHistoryOf folds the engine's samples into the window's steps.
// It returns nil when no sample falls inside the window.
func mergeTrainHistoryOf(samples []automerge.TrainLengthSample, merged int, repo string, now time.Time) *StageTrackerTrainHistory {
	window := int64(mergeTrainHistoryWindow / time.Second)
	step := window / mergeTrainHistoryPoints
	start := now.Unix() - window
	h := &StageTrackerTrainHistory{WindowS: int(window), StepS: int(step), N: make([]int, mergeTrainHistoryPoints), Merged: merged}
	for i := range h.N {
		h.N[i] = mergeTrainHistoryNoSample
	}
	known, before := false, mergeTrainHistoryNoSample
	lookback := now.Add(-mergeTrainTrendLookback).Unix()
	for _, sm := range samples {
		if sm.T < start || sm.T > now.Unix() {
			continue
		}
		at := (sm.T - start) / step
		if at >= mergeTrainHistoryPoints {
			at = mergeTrainHistoryPoints - 1
		}
		h.N[at] = sm.N // the last sample of a step stands for it
		if !known || sm.N < h.Min {
			h.Min = sm.N
		}
		if !known || sm.N > h.Max {
			h.Max = sm.N
		}
		known, h.Now = true, sm.N
		if sm.T <= lookback || before == mergeTrainHistoryNoSample {
			before = sm.N
		}
	}
	if !known {
		return nil
	}
	h.Trend = mergeTrainTrendFlat
	switch {
	case h.Now > before:
		h.Trend = mergeTrainTrendRising
	case h.Now < before:
		h.Trend = mergeTrainTrendFalling
	}
	hours := int(mergeTrainHistoryWindow / time.Hour)
	h.Alt = fmt.Sprintf("Merge queue length over %dh: now %d, min %d, max %d, %s", hours, h.Now, h.Min, h.Max, h.Trend)
	h.Title = fmt.Sprintf("%s · %d merged in %s in that time", h.Alt, merged, repo)
	return h
}

// stageTrackerAttachTrainHistory gives each mode the length history of its
// base, from the queue the preparation pass already read, and the number of
// pull requests merged in its repository in the window.
func stageTrackerAttachTrainHistory(modes []StageTrackerMergeTrainMode, queues []StageTrackerPreparationQueue, merged []StageTrackerMerged, now time.Time) {
	since := now.Add(-mergeTrainHistoryWindow)
	for i := range modes {
		m := &modes[i]
		for _, q := range queues {
			if !strings.EqualFold(q.Repo, m.Repo) || q.BaseRef != m.BaseRef || len(q.history) == 0 {
				continue
			}
			count := 0
			for _, pr := range merged {
				if strings.EqualFold(pr.Repo, m.Repo) && !pr.MergedAt.Before(since) {
					count++
				}
			}
			m.History = mergeTrainHistoryOf(q.history, count, m.Repo, now)
			break
		}
	}
}
