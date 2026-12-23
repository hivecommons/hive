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
		if !strings.HasPrefix(got, "éé") || !strings.HasSuffix(got, clampEllipsis) {
			t.Errorf("%s = %q, want the title's leading runes ending in %q", name, got, clampEllipsis)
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

// A reviewer that spells out a finding's mechanism and consequence past the
// 2000-rune cap produced a thorough review, not a malformed one. The whole
// request used to be refused before anything was posted, and the agent read
// "must be at most 2000 characters", resubmitted the same detail, and was
// refused again — six times in ten minutes on one PR
// (hivecommons/hive#26417).
func TestValidateReportClampsOverlongFindingSummary(t *testing.T) {
	long := strings.Repeat("é", outputschema.MaxFindingBodyLength+113)
	filled := strings.Replace(VerdictSchemaExample, `"summary":"mechanism and consequence"`, `"summary":"`+long+`"`, 1)
	if filled == VerdictSchemaExample {
		t.Fatal("VerdictSchemaExample no longer carries the finding summary this test replaces")
	}

	reports, err := ValidateReportsFor([]byte(filled), PerspectiveSet{})
	if err != nil {
		t.Fatalf("an over-long finding summary must not refuse the verdict: %v", err)
	}
	r := reports[0]
	got := r.Findings[0].Summary
	if n := utf8.RuneCountInString(got); n != outputschema.MaxFindingBodyLength {
		t.Errorf("findings[0].summary has %d runes, want %d", n, outputschema.MaxFindingBodyLength)
	}
	if !strings.HasPrefix(got, "éé") || !strings.HasSuffix(got, clampEllipsis) {
		t.Errorf("findings[0].summary = %q…, want the summary's leading runes ending in %q", got[:40], clampEllipsis)
	}
	if r.Verdict != VerdictRequiresHuman || r.Number != 123 {
		t.Errorf("verdict/target changed: %q #%d", r.Verdict, r.Number)
	}
}

func TestValidateReportClampsOverlongReportSummary(t *testing.T) {
	long := strings.Repeat("x", outputschema.MaxSummaryLength+1)
	filled := strings.Replace(VerdictSchemaExample, `"summary":"one paragraph: the judgement and why"`, `"summary":"`+long+`"`, 1)
	if filled == VerdictSchemaExample {
		t.Fatal("VerdictSchemaExample no longer carries the report summary this test replaces")
	}

	report, err := ValidateReport([]byte(filled))
	if err != nil {
		t.Fatalf("an over-long report summary must not refuse the verdict: %v", err)
	}
	if n := utf8.RuneCountInString(report.Summary); n != outputschema.MaxSummaryLength {
		t.Errorf("summary has %d runes, want %d", n, outputschema.MaxSummaryLength)
	}
	if !strings.HasPrefix(report.Summary, "xx") || !strings.HasSuffix(report.Summary, clampEllipsis) {
		t.Errorf("summary = %q, want the summary's leading runes ending in %q", report.Summary[:40], clampEllipsis)
	}
}

func TestValidateReportKeepsFittingSummaries(t *testing.T) {
	exactFinding := strings.Repeat("f", outputschema.MaxFindingBodyLength)
	exactReport := strings.Repeat("r", outputschema.MaxSummaryLength)
	filled := strings.Replace(VerdictSchemaExample, `"summary":"mechanism and consequence"`, `"summary":"`+exactFinding+`"`, 1)
	filled = strings.Replace(filled, `"summary":"one paragraph: the judgement and why"`, `"summary":"`+exactReport+`"`, 1)
	report, err := ValidateReport([]byte(filled))
	if err != nil {
		t.Fatalf("summaries at the limit must validate: %v", err)
	}
	if got := report.Findings[0].Summary; got != exactFinding {
		t.Errorf("finding summary at the limit was rewritten to %d runes", utf8.RuneCountInString(got))
	}
	if got := report.Summary; got != exactReport {
		t.Errorf("report summary at the limit was rewritten to %d runes", utf8.RuneCountInString(got))
	}
}
