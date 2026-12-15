package review

import (
	"strings"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// titleEllipsis marks a bookkeeping title the relay shortened.
const titleEllipsis = "…"

// clampBookkeepingTitles shortens over-long prs_opened[].title and
// beads_filed[].title to outputschema.MaxTitleLength instead of letting them
// fail the whole verdict (hivecommons/hive#23988).
//
// Those titles are receipts: the reviewer copies them from a PR or bead it
// already opened, and the system that owns the object sets their length — a
// GitHub PR title may run to 256 characters, a bead title has no 200-rune cap.
// Nothing routes on them. Refusing the verdict over one discards a finished
// review, and the reviewer, told to "fix the JSON", resubmits the same title
// it copied, so the relay quarantined the same verdict again and again.
// Finding titles are the reviewer's own words and stay strictly bounded.
func clampBookkeepingTitles(r *outputschema.AgentReport) {
	for i := range r.PRsOpened {
		r.PRsOpened[i].Title = clampTitle(r.PRsOpened[i].Title)
	}
	for i := range r.BeadsFiled {
		r.BeadsFiled[i].Title = clampTitle(r.BeadsFiled[i].Title)
	}
}

// clampTitle returns title unchanged when it fits outputschema.MaxTitleLength
// runes once trimmed, and otherwise its leading runes plus titleEllipsis,
// at most MaxTitleLength runes long.
func clampTitle(title string) string {
	trimmed := strings.TrimSpace(title)
	if utf8.RuneCountInString(trimmed) <= outputschema.MaxTitleLength {
		return title
	}
	keep := outputschema.MaxTitleLength - utf8.RuneCountInString(titleEllipsis)
	cut := 0
	for n := range trimmed {
		if keep == 0 {
			cut = n
			break
		}
		keep--
	}
	return strings.TrimSpace(trimmed[:cut]) + titleEllipsis
}
