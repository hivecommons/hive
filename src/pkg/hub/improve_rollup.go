package hub

import (
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Betty improvement rollup bounds: what one spoke may store. The spoke sends
// at most 5 deltas and 20 themes; the hub clips to the same caps so a hostile
// spoke cannot grow hub memory.
const (
	improveRollupPath = "/api/hub/improve"

	maxImproveDeltas      = 5
	maxImproveThemes      = 20
	maxImproveThemeRunes  = 160
	maxImproveCount       = 100_000
	maxImproveRecentFleet = 10
	// maxImproveDeltaPts bounds a measurement delta: rates are 0..1, so a
	// real delta is within +/-100 points.
	maxImproveDeltaPts = 100
)

// HeartbeatImprove is a spoke's Betty continual-improvement summary: open
// candidates, filed items still open, resolved items, the newest before/after
// measurements and the theme keys it reports. nil means the beat carried no
// improve data (old spoke, or the loop is off) and the stored summary is kept.
type HeartbeatImprove struct {
	Open     int                     `json:"open"`
	Filed    int                     `json:"filed"`
	Resolved int                     `json:"resolved"`
	Deltas   []HeartbeatImproveDelta `json:"deltas,omitempty"`
	Themes   []string                `json:"themes,omitempty"`
}

// HeartbeatImproveDelta is one filed item's latest before/after measurement.
// MeasuredAt is RFC3339 UTC.
type HeartbeatImproveDelta struct {
	Theme      string  `json:"theme"`
	MeasuredAt string  `json:"measuredAt,omitempty"`
	RateBefore float64 `json:"rateBefore"`
	RateAfter  float64 `json:"rateAfter"`
	DeltaPts   float64 `json:"deltaPts"`
}

// normalizeImproveTheme is the cross-hive identity of a theme: spokes already
// send a normalized key (sorted content words plus "|mode"), so the hub only
// lowercases and collapses whitespace so two hives reporting the same theme
// land on one row.
func normalizeImproveTheme(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func clampImproveRate(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// sanitizeImprove returns a bounded copy of a spoke-reported improve summary,
// never the raw payload. nil stays nil (no data).
func sanitizeImprove(in *HeartbeatImprove) *HeartbeatImprove {
	if in == nil {
		return nil
	}
	out := &HeartbeatImprove{
		Open:     clampInt(in.Open, 0, maxImproveCount),
		Filed:    clampInt(in.Filed, 0, maxImproveCount),
		Resolved: clampInt(in.Resolved, 0, maxImproveCount),
	}
	seen := map[string]bool{}
	for _, t := range in.Themes {
		t = truncateReachRunes(normalizeImproveTheme(sanitizeField(t)), maxImproveThemeRunes)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out.Themes = append(out.Themes, t)
		if len(out.Themes) == maxImproveThemes {
			break
		}
	}
	for _, d := range in.Deltas {
		sd := HeartbeatImproveDelta{
			Theme:      truncateReachRunes(normalizeImproveTheme(sanitizeField(d.Theme)), maxImproveThemeRunes),
			RateBefore: clampImproveRate(d.RateBefore),
			RateAfter:  clampImproveRate(d.RateAfter),
		}
		if math.IsNaN(d.DeltaPts) {
			continue
		}
		sd.DeltaPts = math.Max(-maxImproveDeltaPts, math.Min(maxImproveDeltaPts, d.DeltaPts))
		if t, err := time.Parse(time.RFC3339, d.MeasuredAt); err == nil {
			sd.MeasuredAt = t.UTC().Format(time.RFC3339)
		}
		out.Deltas = append(out.Deltas, sd)
		if len(out.Deltas) == maxImproveDeltas {
			break
		}
	}
	return out
}

// ImproveRollupDelta is one measurement in the fleet-wide recent list,
// attributed to the hive that measured it.
type ImproveRollupDelta struct {
	HiveID string `json:"hiveId"`
	HeartbeatImproveDelta
}

// ImproveRollupHive is one reporting hive's row in the rollup.
type ImproveRollupHive struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name,omitempty"`
	Online       bool                    `json:"online"`
	DashboardURL string                  `json:"dashboardUrl,omitempty"`
	Open         int                     `json:"open"`
	Filed        int                     `json:"filed"`
	Resolved     int                     `json:"resolved"`
	Deltas       []HeartbeatImproveDelta `json:"deltas"`
}

// ImproveRollupTheme is one improvement theme surfaced once across the fleet
// with the hives that reported it. The shape (key plus sorted hive IDs) is
// deliberately generic so the cross-hive gap aggregation deferred in #21292
// can share it instead of growing a parallel one.
type ImproveRollupTheme struct {
	Theme string   `json:"theme"`
	Hives []string `json:"hives"`
}

// ImproveRollup is the hub-wide, read-only aggregate of every spoke's Betty
// improvement summary. Filing stays per hive; the hub only collects.
type ImproveRollup struct {
	Spokes          int                  `json:"spokes"`
	ReportingSpokes int                  `json:"reportingSpokes"`
	Open            int                  `json:"open"`
	Filed           int                  `json:"filed"`
	Resolved        int                  `json:"resolved"`
	RecentDeltas    []ImproveRollupDelta `json:"recentDeltas"`
	Themes          []ImproveRollupTheme `json:"themes"`
	Hives           []ImproveRollupHive  `json:"hives"`
}

// buildImproveRollup aggregates the entries that report an improve summary.
// Spokes that never reported one are counted in Spokes only. With no data at
// all every list is empty (never nil) so the JSON shape is stable.
func buildImproveRollup(hives []RegistryEntry) ImproveRollup {
	out := ImproveRollup{
		RecentDeltas: []ImproveRollupDelta{},
		Hives:        []ImproveRollupHive{},
		Themes:       dedupeImproveThemes(hives),
	}
	for _, h := range hives {
		out.Spokes++
		im := h.Improve
		if im == nil {
			continue
		}
		out.ReportingSpokes++
		out.Open += im.Open
		out.Filed += im.Filed
		out.Resolved += im.Resolved
		row := ImproveRollupHive{
			ID: h.ID, Name: h.Name, Online: h.Online, DashboardURL: h.DashboardURL,
			Open: im.Open, Filed: im.Filed, Resolved: im.Resolved,
			Deltas: append([]HeartbeatImproveDelta{}, im.Deltas...),
		}
		for _, d := range im.Deltas {
			out.RecentDeltas = append(out.RecentDeltas, ImproveRollupDelta{HiveID: h.ID, HeartbeatImproveDelta: d})
		}
		out.Hives = append(out.Hives, row)
	}
	sort.Slice(out.Hives, func(i, j int) bool { return out.Hives[i].ID < out.Hives[j].ID })
	// RFC3339 UTC sorts lexically; an unparsed (empty) time sorts last.
	sort.SliceStable(out.RecentDeltas, func(i, j int) bool {
		a, b := out.RecentDeltas[i], out.RecentDeltas[j]
		if a.MeasuredAt != b.MeasuredAt {
			return a.MeasuredAt > b.MeasuredAt
		}
		return a.HiveID < b.HiveID
	})
	if len(out.RecentDeltas) > maxImproveRecentFleet {
		out.RecentDeltas = out.RecentDeltas[:maxImproveRecentFleet]
	}
	return out
}

// dedupeImproveThemes surfaces each improvement theme once across the fleet,
// listing every hive that reported it. A hive counts once per theme however
// many times it repeats it. Themes reported by more hives sort first, then by
// key, so the most widespread themes lead. Never nil.
func dedupeImproveThemes(hives []RegistryEntry) []ImproveRollupTheme {
	byTheme := map[string]map[string]bool{}
	for _, h := range hives {
		if h.Improve == nil {
			continue
		}
		for _, t := range h.Improve.Themes {
			t = normalizeImproveTheme(t)
			if t == "" {
				continue
			}
			if byTheme[t] == nil {
				byTheme[t] = map[string]bool{}
			}
			byTheme[t][h.ID] = true
		}
	}
	out := make([]ImproveRollupTheme, 0, len(byTheme))
	for t, ids := range byTheme {
		row := ImproveRollupTheme{Theme: t, Hives: make([]string, 0, len(ids))}
		for id := range ids {
			row.Hives = append(row.Hives, id)
		}
		sort.Strings(row.Hives)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Hives) != len(out[j].Hives) {
			return len(out[i].Hives) > len(out[j].Hives)
		}
		return out[i].Theme < out[j].Theme
	})
	return out
}

// registerRollupRoutes registers the admin-only, read-only fleet rollup
// exports. The Betty themes derive from attendee questions, so the improve
// rollup sits behind the same gate as the compliance one.
func (s *HubServer) registerRollupRoutes() {
	s.mux.HandleFunc("GET "+complianceRollupPath, s.requireAdmin(s.handleComplianceRollup))
	s.mux.HandleFunc("GET "+improveRollupPath, s.requireAdmin(s.handleImproveRollup))
}

// handleImproveRollup serves GET /api/hub/improve (admin only): the
// fleet-wide Betty improvement report.
func (s *HubServer) handleImproveRollup(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	rollup := buildImproveRollup(s.registry.Hives)
	s.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rollup)
}
