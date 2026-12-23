package review

import (
	"strings"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// clampEllipsis marks text the relay shortened.
const clampEllipsis = "…"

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

// clampReviewerProse shortens an over-long report summary and
// findings[].summary to their outputschema caps instead of letting them fail
// the whole verdict (hivecommons/hive#26417).
//
// A summary is prose the model wrote to length: a reviewer that names the
// mechanism and consequence of a finding in 2,500 runes produced a complete
// review, not a malformed one. Refusing it discards the whole verdict, and
// the loop that follows is the one clampBookkeepingTitles closed for titles:
// the watcher refuses the request before anything is posted, the agent reads
// "findings[0].summary: must be at most 2000 characters", resubmits the same
// review with the same detail, and is refused again — six refusals in ten
// minutes on one PR in the fleet report. The tail past the cap is the cheapest
// thing in the verdict to lose; the alternative loses all of it, every time.
// Titles stay strictly bounded (see clampBookkeepingTitles): a 200-rune title
// is a malformed subject line, not thoroughness.
func clampReviewerProse(r *outputschema.AgentReport) {
	r.Summary = clampBoundedText(r.Summary, outputschema.MaxSummaryLength)
	for i := range r.Findings {
		r.Findings[i].Summary = clampBoundedText(r.Findings[i].Summary, outputschema.MaxFindingBodyLength)
	}
}

// clampTitle returns title unchanged when it fits outputschema.MaxTitleLength
// runes once trimmed, and otherwise its leading runes plus clampEllipsis,
// at most MaxTitleLength runes long.
func clampTitle(title string) string {
	return clampBoundedText(title, outputschema.MaxTitleLength)
}

// clampBoundedText returns text unchanged when it fits max runes once
// trimmed, and otherwise its leading runes plus clampEllipsis, at most max
// runes long.
func clampBoundedText(text string, max int) string {
	trimmed := strings.TrimSpace(text)
	if utf8.RuneCountInString(trimmed) <= max {
		return text
	}
	keep := max - utf8.RuneCountInString(clampEllipsis)
	cut := 0
	for n := range trimmed {
		if keep == 0 {
			cut = n
			break
		}
		keep--
	}
	return strings.TrimSpace(trimmed[:cut]) + clampEllipsis
}
