package customers

import "time"

// Stats is the aggregate-only view of the people store the Customers widget
// renders (RFC #22969 S-51 follow-up). It is deliberately a bag of numbers and
// distributions: no name, identity, domain, repository or per-person row can
// reach it, so a surface that carries it stays inside the data-sharing rule
// (derived aggregates are fine and labelled; private domains never are).
//
// Nothing here is a viewer-scoped read — every field is a count over the whole
// store. Callers must therefore only expose it on a surface the owner minted
// (the widget token), which is exactly the focused Customers widget.
type Stats struct {
	// Total is every profile the store holds.
	Total int `json:"total"`
	// New7d / New30d count profiles created in the last 7 and 30 days.
	New7d  int `json:"new7d"`
	New30d int `json:"new30d"`
	// Previous30d is the count created in the 30 days before that window, so
	// a consumer can derive growth without a second read.
	Previous30d int `json:"previous30d"`
	// Active7d / Active30d count profiles updated in the last 7 and 30 days:
	// the activity level of the base.
	Active7d  int `json:"active7d"`
	Active30d int `json:"active30d"`
	// ByTag is how many profiles carry each tag set "on".
	ByTag map[string]int `json:"by_tag"`
	// Satisfaction is how many profiles sit at each satisfaction level.
	Satisfaction map[string]int `json:"satisfaction"`
	// PendingSuggestions is the open "same person?" question count.
	PendingSuggestions int `json:"pending_suggestions"`
	// NewPerDay is profiles created per UTC day for the last 14 days, oldest
	// first, for a sparkline.
	NewPerDay []int `json:"new_per_day"`
}

const (
	statsDay           = 24 * time.Hour
	statsShortWindow   = 7 * statsDay
	statsLongWindow    = 30 * statsDay
	statsSparklineDays = 14
)

// Stats computes the aggregate-only view over the whole store. It reads the
// profiles once and counts them; no profile is returned. The store is the same
// one every other read uses, so the aggregate cannot drift from the section.
func (s *Service) Stats() Stats {
	return s.statsAt(time.Now().UTC())
}

// statsAt is Stats with an explicit clock, so the windowed counts are
// deterministic in tests.
func (s *Service) statsAt(now time.Time) Stats {
	out := Stats{
		ByTag:        map[string]int{},
		Satisfaction: map[string]int{},
		NewPerDay:    make([]int, statsSparklineDays),
	}
	people := s.store.People()
	out.Total = len(people)
	sparklineStart := now.Truncate(statsDay).Add(-(statsSparklineDays - 1) * statsDay)
	for _, p := range people {
		created := p.CreatedAt.UTC()
		if !created.IsZero() {
			age := now.Sub(created)
			if age >= 0 && age < statsShortWindow {
				out.New7d++
			}
			if age >= 0 && age < statsLongWindow {
				out.New30d++
			} else if age >= statsLongWindow && age < 2*statsLongWindow {
				out.Previous30d++
			}
			if !created.Before(sparklineStart) {
				idx := int(created.Sub(sparklineStart) / statsDay)
				if idx >= 0 && idx < len(out.NewPerDay) {
					out.NewPerDay[idx]++
				}
			}
		}
		updated := p.UpdatedAt.UTC()
		if !updated.IsZero() {
			age := now.Sub(updated)
			if age >= 0 && age < statsShortWindow {
				out.Active7d++
			}
			if age >= 0 && age < statsLongWindow {
				out.Active30d++
			}
		}
		for _, t := range p.Tags {
			if t.State == TagOn {
				out.ByTag[t.Name]++
			}
		}
		level := string(p.Satisfaction.Level)
		if level == "" {
			level = string(LevelUnknown)
		}
		out.Satisfaction[level]++
	}
	out.PendingSuggestions = len(s.store.Suggestions())
	return out
}
