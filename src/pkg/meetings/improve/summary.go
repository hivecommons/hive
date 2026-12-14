package improve

import (
	"sort"
	"time"
)

// Summary bounds: the summary rides every hub heartbeat, so it carries
// counts, a few recent measurements and the theme keys, never samples.
const (
	MaxSummaryDeltas = 5
	MaxSummaryThemes = 20
)

// SummaryDelta is one filed item's latest before/after measurement.
type SummaryDelta struct {
	Theme      string    `json:"theme"`
	MeasuredAt time.Time `json:"measured_at"`
	RateBefore float64   `json:"rate_before"`
	RateAfter  float64   `json:"rate_after"`
	DeltaPts   float64   `json:"delta_pts"`
}

// Summary is the compact, read-only per-hive rollup input the hub
// aggregates across the fleet: open candidates (not yet filed), filed items
// still open, filed items resolved, the newest measurements and the themes
// this hive currently reports (open candidates plus filed items, deduped).
type Summary struct {
	Open     int            `json:"open"`
	Filed    int            `json:"filed"`
	Resolved int            `json:"resolved"`
	Deltas   []SummaryDelta `json:"deltas,omitempty"`
	Themes   []string       `json:"themes,omitempty"`
}

// Summary builds the heartbeat summary without filing anything.
func (s *Service) Summary() Summary {
	now := s.pass.opts.Now()
	filed := s.store.Filed()
	var out Summary
	seen := map[string]bool{}
	addTheme := func(t string) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out.Themes = append(out.Themes, t)
	}
	for _, c := range s.pass.Candidates(now) {
		if !s.pass.blocked(c.Theme, filed, now) {
			out.Open++
			addTheme(c.Theme)
		}
	}
	for _, f := range filed {
		if f.ClosedAt != nil {
			out.Resolved++
		} else {
			out.Filed++
		}
		addTheme(f.Theme)
		if m := f.Measurement; m != nil {
			out.Deltas = append(out.Deltas, SummaryDelta{
				Theme: f.Theme, MeasuredAt: m.MeasuredAt,
				RateBefore: m.RateBefore, RateAfter: m.RateAfter, DeltaPts: m.DeltaPts,
			})
		}
	}
	sort.SliceStable(out.Deltas, func(i, j int) bool { return out.Deltas[i].MeasuredAt.After(out.Deltas[j].MeasuredAt) })
	if len(out.Deltas) > MaxSummaryDeltas {
		out.Deltas = out.Deltas[:MaxSummaryDeltas]
	}
	sort.Strings(out.Themes)
	if len(out.Themes) > MaxSummaryThemes {
		out.Themes = out.Themes[:MaxSummaryThemes]
	}
	return out
}
