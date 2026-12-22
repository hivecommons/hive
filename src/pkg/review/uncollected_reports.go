package review

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// UncollectedReportArrival reports whether the report dir holds a
// perspective report for repo#number at head that review-verdicts.json has
// not folded in yet, and when the newest such report arrived.
//
// A recorded verdict is two records: the relay (or the off-pod verdict
// route) writes one review-report-*.json per perspective at once, and the
// governor's eval cycle later folds them into the aggregate in
// review-verdicts.json. The merge gate, the reviewer lane and the Review
// track all read the aggregate, so between the two writes a fully reviewed
// head still reads as not reviewed. Measured on 2026-12-22: five approving
// perspectives were on file for a head at 12:35:18 UTC and the gate held it
// as no-review-bundle at 12:42:00, 12:49:37 and 12:50:43
// (hivecommons/hive#26132). This is the test for that gap, so a reader of
// the aggregate can collect the head before concluding it has no verdict.
//
// A report is uncollected when it arrived (ReportArrival) after the newest
// aggregate for the head was recorded, or when the artifact holds no
// aggregate for the head at all. Every collect restamps RecordedAt, so a
// report an aggregate already carries never reads as uncollected again. An
// unreadable artifact reads as holding no aggregate; a missing report dir as
// holding no report.
func UncollectedReportArrival(dir, path, repo string, number int, head string) (time.Time, bool) {
	wantRepo, wantHead := strings.TrimSpace(repo), strings.TrimSpace(head)
	if wantRepo == "" || wantHead == "" {
		return time.Time{}, false
	}
	dir = ReportDir(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, false
	}
	var collected time.Time
	if artifact, loadErr := LoadArtifact(path); loadErr == nil {
		if agg, ok := artifact.AggregateFor(wantRepo, number, wantHead); ok {
			collected = agg.RecordedAt
		}
	}
	prefix := strings.ToLower(ReportFilePrefix(wantRepo, number))
	var newest time.Time
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(strings.ToLower(name), prefix) || !strings.HasSuffix(name, ReviewReportFileSuffix) {
			continue
		}
		report, arrived, ok := ReadReportFile(filepath.Join(dir, name))
		// The file prefix is a slug, so two repositories can share it:
		// the report's own repo and number decide.
		if !ok || report.Number != number || !strings.EqualFold(strings.TrimSpace(report.Repo), wantRepo) || !SameHeadSHA(report.HeadSHA, wantHead) {
			continue
		}
		if !collected.IsZero() && !arrived.After(collected) {
			continue
		}
		if !found || arrived.After(newest) {
			newest, found = arrived, true
		}
	}
	return newest, found
}
