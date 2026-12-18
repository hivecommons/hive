// Clanker resolution stats (hivecommons/hive#20604): MTTR, the median time
// from a clanker's grab of an issue to the merge of its PR, and rework, how
// many times the clanker pushed again because CI failed on its previous head
// or a review sent the PR back. Pure: the wire shape shared by the spoke's
// dashboard APIs, the heartbeat and the hub leaderboard, plus the arithmetic
// over per-PR samples. Recording is pkg/dashboard/clanker_resolution.go.

package spoke

import (
	"math"
	"sort"
	"time"
)

const (
	// ClankerLowSampleN is the sample size below which a window's value is shown
	// with a "low sample" hint instead of being hidden.
	ClankerLowSampleN = 5
	// ClankerRecentWindow is the length of the short window the stats report next
	// to all-time.
	ClankerRecentWindow = 30 * 24 * time.Hour
)

// PR outcomes a sample can carry.
const (
	// ClankerOutcomeMerged: the PR merged. Only merged PRs count toward MTTR and
	// the rework aggregates.
	ClankerOutcomeMerged = "merged"
	// ClankerOutcomeClosed: the PR closed without merging, or the hive adopted it
	// (the clanker abandoned it). Counted separately, never in the median.
	ClankerOutcomeClosed = "closed"
)

// ClankerSample is one resolved PR of a clanker.
type ClankerSample struct {
	Outcome    string
	ResolvedAt time.Time
	// MTTR is grab-to-merge; meaningful only for ClankerOutcomeMerged.
	MTTR time.Duration
	// ReworkTracked is false for PRs whose pushes were never observed (they
	// were backfilled from records that predate rework tracking); such a PR
	// counts toward MTTR but not toward the rework aggregates.
	ReworkTracked bool
	ReworkCI      int
	ReworkReview  int
}

// ClankerStatsWindow is a clanker's stats over one time window. Every value carries its
// sample size so a reader can judge it; LowSample / ReworkLowSample are set
// when that size is under ClankerLowSampleN.
type ClankerStatsWindow struct {
	// N is the number of merged PRs: the MTTR sample size.
	N int `json:"n"`
	// MTTRMedianSeconds is the median grab-to-merge time (0 when N is 0).
	MTTRMedianSeconds int64 `json:"mttr_median_s"`
	LowSample         bool  `json:"low_sample"`
	// ReworkN is the number of merged PRs whose pushes were tracked: the
	// rework sample size.
	ReworkN          int     `json:"rework_n"`
	ReworkMedian     float64 `json:"rework_median"`
	ReworkMean       float64 `json:"rework_mean"`
	ReworkCIMean     float64 `json:"rework_ci_mean"`
	ReworkReviewMean float64 `json:"rework_review_mean"`
	// ReworkCI / ReworkReview are the totals over the ReworkN PRs.
	ReworkCI        int  `json:"rework_ci"`
	ReworkReview    int  `json:"rework_review"`
	ReworkLowSample bool `json:"rework_low_sample"`
	// Closed counts PRs that closed without merging or that the hive
	// adopted. They are never part of the median.
	Closed int `json:"closed"`
	// Approximate is set by Merge when the window combines more than one
	// hive's medians: the combined median is the n-weighted mean of the
	// per-hive medians, not a median over the pooled samples.
	Approximate bool `json:"approximate,omitempty"`
}

// ClankerStats is the all-time and recent windows for one clanker.
type ClankerStats struct {
	AllTime ClankerStatsWindow `json:"all_time"`
	Last30d ClankerStatsWindow `json:"last_30d"`
	// ReworkSince is when rework tracking began on the hive (RFC3339):
	// pushes before it were never observed.
	ReworkSince string `json:"rework_since,omitempty"`
}

// Empty reports whether s carries no resolved PR at all.
func (s ClankerStats) Empty() bool {
	return s.AllTime.N == 0 && s.AllTime.Closed == 0
}

// Median returns the median of xs (the mean of the two middle values for an
// even count); 0 for an empty slice. xs is not modified.
func ClankerMedian(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]float64(nil), xs...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// Summarize builds the all-time and last-30-days windows from samples. A
// sample falls in the recent window when it resolved within ClankerRecentWindow
// before now.
func SummarizeClankerStats(samples []ClankerSample, now time.Time, reworkSince time.Time) ClankerStats {
	cutoff := now.Add(-ClankerRecentWindow)
	var recent []ClankerSample
	for _, s := range samples {
		if !s.ResolvedAt.Before(cutoff) {
			recent = append(recent, s)
		}
	}
	out := ClankerStats{AllTime: summarizeClankerWindow(samples), Last30d: summarizeClankerWindow(recent)}
	if !reworkSince.IsZero() {
		out.ReworkSince = reworkSince.UTC().Format(time.RFC3339)
	}
	return out
}

func summarizeClankerWindow(samples []ClankerSample) ClankerStatsWindow {
	var w ClankerStatsWindow
	var mttr, rework []float64
	for _, s := range samples {
		switch s.Outcome {
		case ClankerOutcomeMerged:
			mttr = append(mttr, math.Max(0, s.MTTR.Seconds()))
			if s.ReworkTracked {
				rework = append(rework, float64(s.ReworkCI+s.ReworkReview))
				w.ReworkCI += s.ReworkCI
				w.ReworkReview += s.ReworkReview
			}
		case ClankerOutcomeClosed:
			w.Closed++
		}
	}
	w.N = len(mttr)
	w.MTTRMedianSeconds = int64(math.Round(ClankerMedian(mttr)))
	w.ReworkN = len(rework)
	if w.ReworkN > 0 {
		w.ReworkMedian = ClankerMedian(rework)
		w.ReworkMean = clankerRound2(float64(w.ReworkCI+w.ReworkReview) / float64(w.ReworkN))
		w.ReworkCIMean = clankerRound2(float64(w.ReworkCI) / float64(w.ReworkN))
		w.ReworkReviewMean = clankerRound2(float64(w.ReworkReview) / float64(w.ReworkN))
	}
	w.LowSample = w.N < ClankerLowSampleN
	w.ReworkLowSample = w.ReworkN < ClankerLowSampleN
	return w
}

// Merge combines the same clanker's stats from two hives (the hub
// leaderboard). Counts and means are exact; a median combined from two
// non-empty sides is the n-weighted mean of the two medians and the window
// is marked Approximate, because the hub never receives per-PR samples.
func MergeClankerStats(a, b ClankerStats) ClankerStats {
	out := ClankerStats{AllTime: mergeClankerWindow(a.AllTime, b.AllTime), Last30d: mergeClankerWindow(a.Last30d, b.Last30d)}
	out.ReworkSince = a.ReworkSince
	if out.ReworkSince == "" || (b.ReworkSince != "" && b.ReworkSince < out.ReworkSince) {
		out.ReworkSince = b.ReworkSince
	}
	return out
}

func mergeClankerWindow(a, b ClankerStatsWindow) ClankerStatsWindow {
	w := ClankerStatsWindow{
		N:            a.N + b.N,
		ReworkN:      a.ReworkN + b.ReworkN,
		ReworkCI:     a.ReworkCI + b.ReworkCI,
		ReworkReview: a.ReworkReview + b.ReworkReview,
		Closed:       a.Closed + b.Closed,
		Approximate:  a.Approximate || b.Approximate,
	}
	switch {
	case a.N > 0 && b.N > 0:
		w.MTTRMedianSeconds = int64(math.Round((float64(a.MTTRMedianSeconds)*float64(a.N) + float64(b.MTTRMedianSeconds)*float64(b.N)) / float64(w.N)))
		w.Approximate = true
	case a.N > 0:
		w.MTTRMedianSeconds = a.MTTRMedianSeconds
	case b.N > 0:
		w.MTTRMedianSeconds = b.MTTRMedianSeconds
	}
	switch {
	case a.ReworkN > 0 && b.ReworkN > 0:
		w.ReworkMedian = clankerRound2((a.ReworkMedian*float64(a.ReworkN) + b.ReworkMedian*float64(b.ReworkN)) / float64(w.ReworkN))
		w.Approximate = true
	case a.ReworkN > 0:
		w.ReworkMedian = a.ReworkMedian
	case b.ReworkN > 0:
		w.ReworkMedian = b.ReworkMedian
	}
	if w.ReworkN > 0 {
		w.ReworkMean = clankerRound2(float64(w.ReworkCI+w.ReworkReview) / float64(w.ReworkN))
		w.ReworkCIMean = clankerRound2(float64(w.ReworkCI) / float64(w.ReworkN))
		w.ReworkReviewMean = clankerRound2(float64(w.ReworkReview) / float64(w.ReworkN))
	}
	w.LowSample = w.N < ClankerLowSampleN
	w.ReworkLowSample = w.ReworkN < ClankerLowSampleN
	return w
}

// clankerTwoDecimalScale is the factor clankerRound2 rounds to (two decimal places).
const clankerTwoDecimalScale = 100

func clankerRound2(x float64) float64 {
	return math.Round(x*clankerTwoDecimalScale) / clankerTwoDecimalScale
}
