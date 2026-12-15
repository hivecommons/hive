package review

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// A reviewer that filed a bead or opened a PR copies its title into the
// verdict. That title's length is set by bd or GitHub, not by the reviewer, so
// one over 200 characters used to refuse the whole verdict — and the reviewer,
// resubmitting the title it copied, was refused again (hivecommons/hive#23988).
func TestValidateReportClampsBookkeepingTitles(t *testing.T) {
	long := strings.Repeat("é", outputschema.MaxTitleLength+57)
	filled := strings.Replace(VerdictSchemaExample, `"prs_opened":[],"beads_filed":[]`,
		`"prs_opened":[{"repo":"owner/repo","number":456,"title":"`+long+`"}],`+
			`"beads_filed":[{"id":"bead-id","type":"task","title":"  `+long+`  "}]`, 1)

	reports, err := ValidateReportsFor([]byte(filled), PerspectiveSet{})
	if err != nil {
		t.Fatalf("an over-long bookkeeping title must not refuse the verdict: %v", err)
	}
	r := reports[0]
	for name, got := range map[string]string{
		"prs_opened[0].title":  r.PRsOpened[0].Title,
		"beads_filed[0].title": r.BeadsFiled[0].Title,
	} {
		if n := utf8.RuneCountInString(got); n != outputschema.MaxTitleLength {
			t.Errorf("%s has %d runes, want %d", name, n, outputschema.MaxTitleLength)
		}
		if !strings.HasPrefix(got, "éé") || !strings.HasSuffix(got, titleEllipsis) {
			t.Errorf("%s = %q, want the title's leading runes ending in %q", name, got, titleEllipsis)
		}
	}
	if r.Verdict != VerdictRequiresHuman || r.Number != 123 {
		t.Errorf("verdict/target changed: %q #%d", r.Verdict, r.Number)
	}
}

func TestValidateReportKeepsFittingBookkeepingTitles(t *testing.T) {
	exact := strings.Repeat("x", outputschema.MaxTitleLength)
	filled := strings.Replace(VerdictSchemaExample, `"beads_filed":[]`,
		`"beads_filed":[{"id":"bead-id","type":"task","title":"`+exact+`"}]`, 1)
	report, err := ValidateReport([]byte(filled))
	if err != nil {
		t.Fatalf("a %d-character title must validate: %v", outputschema.MaxTitleLength, err)
	}
	if got := report.BeadsFiled[0].Title; got != exact {
		t.Errorf("title at the limit was rewritten to %q", got)
	}
}

// Finding titles are the reviewer's own words: they stay strictly bounded.
func TestValidateReportStillRefusesOverlongFindingTitle(t *testing.T) {
	long := strings.Repeat("x", outputschema.MaxTitleLength+1)
	filled := strings.Replace(VerdictSchemaExample, `"title":"short finding title"`, `"title":"`+long+`"`, 1)
	if filled == VerdictSchemaExample {
		t.Fatal("VerdictSchemaExample no longer carries the finding title this test replaces")
	}
	if _, err := ValidateReport([]byte(filled)); err == nil || !strings.Contains(err.Error(), "findings[0].title") {
		t.Fatalf("ValidateReport error = %v, want a findings[0].title complaint", err)
	}
}
