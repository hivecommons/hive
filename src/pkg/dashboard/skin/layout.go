package skin

import (
	"slices"
)

// layout.go compiles a skin's spec.layouts into the layout snapshot the
// dashboard applies (RFC #22969 S-17). Compile (compile.go) resolves a
// surface's base and form-factor blocks into one Layout; CompileLayout
// takes that the last mile: unknown sections drop, section aliases
// normalize, the hide denylist is enforced again (Validate already refuses
// it; compile stays safe for skins that were never validated) and the
// result is the snapshot shape dashboardApplySnapshotState in
// static-src/js/layout.js consumes — {v, layout:{v,main}, collapsed, hidden}
// plus the spans, regions and widget chart preferences the skin system
// adds. The snapshot is presentation only: it reorders, collapses and
// hides sections; it never changes permissions.

// SnapshotLayoutVersion mirrors DASHBOARD_LAYOUT_SNAPSHOT_VERSION in
// static-src/js/layout.js.
const SnapshotLayoutVersion = 1

// LayoutSnapshot is the compiled layout document GET /api/skin/layout serves
// and the browser applies with dashboardApplySnapshotState.
type LayoutSnapshot struct {
	V int `json:"v"`
	// Layout is the section order; unlisted sections keep template order
	// unless Only is set.
	Layout SnapshotMain `json:"layout"`
	// Collapsed names the sections that start collapsed.
	Collapsed map[string]bool `json:"collapsed"`
	// Hidden names the sections hidden from the dashboard.
	Hidden map[string]bool `json:"hidden"`
	// Spans maps a section to its grid span (full, half, third).
	Spans map[string]string `json:"spans,omitempty"`
	// Regions maps a region name (aside) to the sections placed in it.
	Regions map[string][]string `json:"regions,omitempty"`
	// Widgets carries the widget choices (chart kinds, tiles, ranges) the
	// browser resolves through the widget registry.
	Widgets map[string]Widget `json:"widgets,omitempty"`
	// Only reports that the skin listed the only sections that show.
	Only bool `json:"only,omitempty"`
}

// SnapshotMain is the order list inside a LayoutSnapshot.
type SnapshotMain struct {
	V    int      `json:"v"`
	Main []string `json:"main"`
}

// CompileLayout merges a skin's base and form-factor layouts for surface
// into the snapshot the dashboard applies. A skin with no layout for the
// surface compiles to the template order with nothing hidden, collapsed,
// spanned or regioned — the identity snapshot, so applying it changes
// nothing (gate G1).
func CompileLayout(s Skin, surface, ff string) LayoutSnapshot {
	return compileMerged(ResolveLayout(s.Spec.Layouts[surface], ff))
}

// FullWidthSections are ids the layout compiler always resolves to a full
// span, whatever a skin's spans map requests. The Control panel (agents-section)
// carries the per-agent tile strip in its collapsed header; a half or third
// span squeezes the header until the tiles overflow and paint over the title,
// so full width is a layout invariant, not a per-skin choice. The browser
// renderer repeats the guard for snapshots persisted by older skins.
var FullWidthSections = []string{"agents-section"}

// SpanColumns is the number of grid columns a span occupies on the dashboard's
// twelve-column grid. Anything else (including an unset span) is a full row.
var SpanColumns = map[string]int{"half": 6, "third": 4, "full": 12}

// fillRowSpans promotes a half or third section to full when the run of
// sections starting with it cannot fill its row exactly: a half needs another
// half behind it, a third needs a third and a half (or two more thirds), and a
// full section always starts a new row. A lone half (or a pair of thirds)
// would leave an empty gap, which wastes the row, so every section in that
// incomplete run becomes full. The grouping is deterministic: walk the order,
// start a row at each half/third, and consume following sections until the row
// reaches twelve columns, a full section appears, or the order ends.
//
// Regions place sections in their own container (the aside column), so ids in
// an aside region are left alone here; their geometry is the region's, not the
// main grid's row flow.
func fillRowSpans(order []string, spans map[string]string, aside, hidden map[string]bool) map[string]string {
	if len(spans) == 0 {
		return spans
	}
	out := make(map[string]string, len(spans))
	for id, span := range spans {
		out[id] = span
	}
	columnOf := func(id string) (int, bool) {
		span, ok := out[id]
		if !ok || span == "" {
			return SpanColumns["full"], false
		}
		cols, ok := SpanColumns[span]
		return cols, ok
	}
	for i := 0; i < len(order); {
		if hidden[order[i]] || aside[order[i]] {
			i++
			continue
		}
		cols, partial := columnOf(order[i])
		if !partial {
			i++
			continue
		}
		end := i + 1
		total := cols
		for end < len(order) && total < SpanColumns["full"] {
			// Hidden sections are not painted, so they neither fill a row nor
			// end one; skip over them without consuming a column.
			if hidden[order[end]] {
				end++
				continue
			}
			if aside[order[end]] {
				break
			}
			sibling, siblingPartial := columnOf(order[end])
			if !siblingPartial {
				break // a full section ends the row
			}
			total += sibling
			end++
		}
		if total == SpanColumns["full"] {
			i = end // the row is complete: keep every span as asked
			continue
		}
		// The row cannot be filled: promote its members so it spans the grid
		// instead of leaving a gap.
		for k := i; k < end; k++ {
			if !hidden[order[k]] && !aside[order[k]] {
				out[order[k]] = "full"
			}
		}
		i = end
	}
	return out
}

// hasLayout reports whether a merged layout expresses anything at all. The
// zero Layout is the identity snapshot and must stay empty (gate G1).
func hasLayout(l Layout) bool {
	return len(l.Order) > 0 || len(l.Spans) > 0 || len(l.Collapse) > 0 ||
		len(l.Hide) > 0 || len(l.Regions) > 0 || l.Only
}

func compileMerged(l Layout) LayoutSnapshot {
	snap := LayoutSnapshot{
		V:         SnapshotLayoutVersion,
		Layout:    SnapshotMain{V: SnapshotLayoutVersion},
		Collapsed: map[string]bool{},
		Hidden:    map[string]bool{},
	}
	order := make([]string, 0, len(l.Order))
	seen := map[string]bool{}
	for _, id := range l.Order {
		if !knownSection(id) || seen[id] {
			continue
		}
		seen[id] = true
		order = append(order, aliasSection(id))
	}
	for _, id := range SectionTemplate {
		if seen[id] {
			continue
		}
		seen[id] = true
		// With only:true the sections a skin lists are the ones that show;
		// everything else stays in template order for the viewer's own
		// tweaks but is hidden below.
		if !l.Only {
			order = append(order, id)
		}
	}
	snap.Layout.Main = order
	snap.Only = l.Only
	for _, id := range l.Collapse {
		if knownSection(id) {
			snap.Collapsed[aliasSection(id)] = true
		}
	}
	for _, id := range l.Hide {
		if !knownSection(id) || slices.Contains(hideDenylist, aliasSection(id)) || slices.Contains(alwaysVisible, id) {
			continue
		}
		snap.Hidden[aliasSection(id)] = true
	}
	if l.Only {
		// only:true hides every section the order does not list; the
		// denylist still wins.
		for _, id := range SectionTemplate {
			if !slices.Contains(order, id) && !slices.Contains(hideDenylist, id) {
				snap.Hidden[id] = true
			}
		}
	}
	for id, span := range l.Spans {
		if knownSection(id) && slices.Contains(spans, span) {
			if snap.Spans == nil {
				snap.Spans = map[string]string{}
			}
			snap.Spans[aliasSection(id)] = span
		}
	}
	// Reserved full-width sections win over any skin request (see
	// FullWidthSections). Applied before the row check so the row check sees
	// the span that will actually render: forcing agents-section to full can
	// orphan the half next to it, and that half must be promoted too.
	//
	// A skin with no layout at all compiles to the identity snapshot (gate G1:
	// nothing hidden, collapsed, spanned, regioned or configured), so both
	// passes only run once the skin has expressed a layout; the browser applies
	// the same reservation unconditionally when it renders the snapshot.
	if hasLayout(l) {
		for _, id := range FullWidthSections {
			if snap.Spans == nil {
				snap.Spans = map[string]string{}
			}
			snap.Spans[id] = "full"
		}
		// A half or third only makes sense when siblings fill the rest of its
		// row; promote the sections of any row that cannot be completed (see
		// fillRowSpans). Applied after the merge because base and form-factor
		// blocks contribute different neighbors.
		aside := map[string]bool{}
		for _, id := range l.Regions["aside"] {
			aside[aliasSection(id)] = true
		}
		snap.Spans = fillRowSpans(order, snap.Spans, aside, snap.Hidden)
	}
	for region, ids := range l.Regions {
		if !slices.Contains(regions, region) {
			continue
		}
		kept := make([]string, 0, len(ids))
		for _, id := range ids {
			if knownSection(id) {
				kept = append(kept, aliasSection(id))
			}
		}
		if len(kept) > 0 {
			if snap.Regions == nil {
				snap.Regions = map[string][]string{}
			}
			snap.Regions[region] = kept
		}
	}
	for id, prefs := range l.Widgets {
		// A widget the registry does not know, or a chart kind it cannot
		// show, drops at compile time — the widget default wins, the same
		// fallback the RFC defines for a disallowed chart kind.
		if prefs.Chart == "" || !WidgetChartAllowed(id, prefs.Chart) {
			continue
		}
		if snap.Widgets == nil {
			snap.Widgets = map[string]Widget{}
		}
		snap.Widgets[id] = prefs
	}
	return snap
}

// aliasSection applies the dashboard's section id aliases
// (dashboardAliasSectionId in static-src/js/layout.js) so a skin written
// against an older section name still compiles to the live one.
func aliasSection(id string) string {
	switch id {
	case "review-pipeline-section":
		return "review-queue-section"
	case "inception-section":
		return "sessions-section"
	}
	return id
}
