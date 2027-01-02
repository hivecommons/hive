package dashboard

import (
	"time"

	"github.com/hivecommons/hive/pkg/repoweight"
)

// The producer weighting experiment's readings (hivecommons/hive#28991), kept
// in the Flow history file: one reading per clock hour, so the held-back
// comparison survives a restart. flowHistory owns the retention and the file;
// this file only records and compares the readings.

type flowRepoWeightReading struct {
	At    time.Time            `json:"at"`
	Repos []flowRepoWeightRepo `json:"repos"`
}

type flowRepoWeightRepo struct {
	Repo          string  `json:"repo"`
	HeldBack      bool    `json:"held_back"`
	MergesPerHour float64 `json:"merges_per_hour"`
}

const producerWeightComparisonHours = 24

// RecordRepoWeights saves one weighting reading per clock hour. The readings
// stay beside the Flow history so a restart does not restart the experiment.
func (h *flowHistory) RecordRepoWeights(answer repoweight.Answer, now time.Time) bool {
	if answer.State != repoweight.StateOn {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	at := now.UTC().Truncate(time.Hour)
	if n := len(h.weights); n > 0 && h.weights[n-1].At.Equal(at) {
		return false
	}
	reading := flowRepoWeightReading{At: at}
	for _, repo := range answer.Repos {
		row := flowRepoWeightRepo{Repo: repo.Repo, HeldBack: repo.HeldBack}
		for _, input := range repo.Inputs {
			if input.Key == repoweight.FigureKeyMergesPerHour && input.Value != nil {
				row.MergesPerHour = *input.Value
				break
			}
		}
		reading.Repos = append(reading.Repos, row)
	}
	h.weights = append(h.weights, reading)
	h.settleLocked(now)
	return true
}

// RepoWeightComparison compares the combined merge rate of the held-back
// repositories and the rest (each group's merges per hour, summed over its
// repositories) over the latest contiguous hourly readings. A full day is the
// stopping condition; missing hours never count as zero.
func (h *flowHistory) RepoWeightComparison(now time.Time) *repoweight.Comparison {
	h.mu.Lock()
	defer h.mu.Unlock()
	byHour := make(map[time.Time]flowRepoWeightReading, len(h.weights))
	for _, reading := range h.weights {
		byHour[reading.At.UTC().Truncate(time.Hour)] = reading
	}
	at := now.UTC().Truncate(time.Hour)
	var held, other float64
	hours := 0
	var first time.Time
	for ; hours < producerWeightComparisonHours; hours++ {
		reading, ok := byHour[at]
		if !ok {
			break
		}
		first = reading.At
		for _, repo := range reading.Repos {
			if repo.HeldBack {
				held += repo.MergesPerHour
			} else {
				other += repo.MergesPerHour
			}
		}
		at = at.Add(-time.Hour)
	}
	if hours == 0 {
		return nil
	}
	return &repoweight.Comparison{
		From: first.UTC().Format(time.RFC3339), Until: byHour[now.UTC().Truncate(time.Hour)].At.UTC().Format(time.RFC3339),
		Hours: hours, Complete: hours == producerWeightComparisonHours,
		HeldBackMergesPerHour: held / float64(hours), OtherMergesPerHour: other / float64(hours),
	}
}
