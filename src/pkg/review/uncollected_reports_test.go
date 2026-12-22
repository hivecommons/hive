package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The live record: hivecommons/hotshot#421 at 66b2412 on 2026-12-22. The
// off-pod verdict route recorded the five perspectives between 12:34:10 and
// 12:35:18 UTC; the merge gate read the artifact at 12:42:00, 12:49:37 and
// 12:50:43 and held the head as no-review-bundle each time.
const (
	uncollectedRepo = "hivecommons/hotshot"
	uncollectedPR   = 421
	uncollectedHead = "66b2412aa3ad42b54c5c1e3653fd2266afc5c858"
)

var uncollectedLastReport = time.Date(2026, 12, 22, 12, 35, 18, 0, time.UTC)

func uncollectedArrivals() map[Perspective]time.Time {
	return map[Perspective]time.Time{
		PerspectiveCorrectness:     time.Date(2026, 12, 22, 12, 34, 10, 0, time.UTC),
		PerspectiveSecurity:        time.Date(2026, 12, 22, 12, 34, 19, 0, time.UTC),
		PerspectiveIntentAlignment: time.Date(2026, 12, 22, 12, 34, 37, 0, time.UTC),
		PerspectiveStyle:           time.Date(2026, 12, 22, 12, 34, 46, 0, time.UTC),
		PerspectiveDocsCurrency:    uncollectedLastReport,
	}
}

func writeUncollectedReport(t *testing.T, dir, repo string, number int, head string, p Perspective, arrived time.Time) {
	t.Helper()
	report := baseReport(p, VerdictApprove)
	report.Repo, report.Number, report.HeadSHA, report.ReceivedAt = repo, number, head, arrived
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	name := ReportFilePrefix(repo, number) + string(p) + "-" + head[:7] + ReviewReportFileSuffix
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeHotshotReports(t *testing.T, dir string) {
	t.Helper()
	for p, at := range uncollectedArrivals() {
		writeUncollectedReport(t, dir, uncollectedRepo, uncollectedPR, uncollectedHead, p, at)
	}
}

func TestUncollectedReportArrivalFindsAVerdictTheArtifactHasNot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), ReviewVerdictsFile)
	writeHotshotReports(t, dir)

	// No artifact at all: every report is uncollected, the newest names it.
	got, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, uncollectedHead)
	if !ok || !got.Equal(uncollectedLastReport) {
		t.Fatalf("no artifact: arrival = %v, %t; want %v, true", got, ok, uncollectedLastReport)
	}
	// The head is matched as the artifact matches it: an abbreviated or
	// upper-case SHA is the same head.
	if _, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, "66B2412"); !ok {
		t.Fatal("an abbreviated upper-case head did not match the reports for it")
	}

	// An artifact that holds other PRs but nothing for this head.
	other := Artifact{Items: []Aggregate{{Repo: uncollectedRepo, Number: 418, HeadSHA: "bec4efb686ada42c4a2b98cadcdeb6dfd2ae88a6",
		Verdict: VerdictIncomplete, RecordedAt: uncollectedLastReport.Add(time.Hour)}}}
	if err := WriteArtifact(path, other); err != nil {
		t.Fatal(err)
	}
	if _, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, uncollectedHead); !ok {
		t.Fatal("another PR's aggregate hid this head's uncollected reports")
	}

	// hotshot#418's shape: an incomplete aggregate collected at 06:56 from
	// two in-pod perspectives, then the rest recorded hours later.
	partial := Artifact{Items: []Aggregate{{Repo: uncollectedRepo, Number: uncollectedPR, HeadSHA: uncollectedHead,
		Verdict: VerdictIncomplete, RecordedAt: time.Date(2026, 12, 22, 12, 34, 30, 0, time.UTC)}}}
	if err := WriteArtifact(path, partial); err != nil {
		t.Fatal(err)
	}
	got, ok = UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, uncollectedHead)
	if !ok || !got.Equal(uncollectedLastReport) {
		t.Fatalf("reports after an incomplete aggregate: arrival = %v, %t; want %v, true", got, ok, uncollectedLastReport)
	}
}

func TestUncollectedReportArrivalIsFalseOnceCollected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), ReviewVerdictsFile)
	writeHotshotReports(t, dir)

	// A collect stamps RecordedAt after every report it read. One recorded
	// at exactly the newest arrival has that report too.
	for _, recorded := range []time.Time{uncollectedLastReport, uncollectedLastReport.Add(16 * time.Minute)} {
		settled := Artifact{Items: []Aggregate{{Repo: uncollectedRepo, Number: uncollectedPR, HeadSHA: uncollectedHead,
			Verdict: VerdictApprove, MergeEligible: true, RecordedAt: recorded}}}
		if err := WriteArtifact(path, settled); err != nil {
			t.Fatal(err)
		}
		if at, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, uncollectedHead); ok {
			t.Fatalf("aggregate recorded at %v: reports it already holds read as uncollected (%v)", recorded, at)
		}
	}
}

func TestUncollectedReportArrivalIgnoresOtherHeadsPRsAndRepos(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), ReviewVerdictsFile)
	at := uncollectedLastReport
	// A previous head of the same PR, another PR, and a repository whose
	// name slugs to the same file prefix.
	writeUncollectedReport(t, dir, uncollectedRepo, uncollectedPR, "1111111111111111111111111111111111111111", PerspectiveSecurity, at)
	writeUncollectedReport(t, dir, uncollectedRepo, 4210, uncollectedHead, PerspectiveSecurity, at)
	writeUncollectedReport(t, dir, "hivecommons-hotshot", uncollectedPR, uncollectedHead, PerspectiveStyle, at)
	// A file under this PR's name whose report is for another PR.
	misfiled := baseReport(PerspectiveDocsCurrency, VerdictApprove)
	misfiled.Repo, misfiled.Number, misfiled.HeadSHA, misfiled.ReceivedAt = uncollectedRepo, 999, uncollectedHead, at
	raw, err := json.Marshal(misfiled)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ReportFilePrefix(uncollectedRepo, uncollectedPR)+"misfiled"+ReviewReportFileSuffix), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Not a report file, a directory, and a report that does not parse.
	if err := os.WriteFile(filepath.Join(dir, ReportFilePrefix(uncollectedRepo, uncollectedPR)+"notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ReportFilePrefix(uncollectedRepo, uncollectedPR)+"dir"+ReviewReportFileSuffix), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ReportFilePrefix(uncollectedRepo, uncollectedPR)+"broken"+ReviewReportFileSuffix), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, uncollectedHead); ok {
		t.Fatalf("arrival = %v, true; want nothing on file for this head", got)
	}
	// The one report that is for this head is then the only one counted.
	writeUncollectedReport(t, dir, uncollectedRepo, uncollectedPR, uncollectedHead, PerspectiveCorrectness, at.Add(-time.Minute))
	if got, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, uncollectedHead); !ok || !got.Equal(at.Add(-time.Minute)) {
		t.Fatalf("arrival = %v, %t; want %v, true", got, ok, at.Add(-time.Minute))
	}
}

func TestUncollectedReportArrivalNeedsARepoAHeadAndAReportDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), ReviewVerdictsFile)
	writeHotshotReports(t, dir)
	if _, ok := UncollectedReportArrival(dir, path, " ", uncollectedPR, uncollectedHead); ok {
		t.Fatal("a blank repo matched")
	}
	if _, ok := UncollectedReportArrival(dir, path, uncollectedRepo, uncollectedPR, " "); ok {
		t.Fatal("a blank head matched")
	}
	if _, ok := UncollectedReportArrival(filepath.Join(dir, "missing"), path, uncollectedRepo, uncollectedPR, uncollectedHead); ok {
		t.Fatal("a missing report dir matched")
	}
}
