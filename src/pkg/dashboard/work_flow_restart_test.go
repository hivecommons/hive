package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The chart after a restart (hivecommons/hive#28271): it draws from the issue
// record on disk, whichever version wrote it, with no GitHub client at all.

// writeOldIssueRecord writes the record as versions before the chart did: no
// coverage, no titles, no close reasons, last read half an hour ago.
func writeOldIssueRecord(t *testing.T, now time.Time) {
	t.Helper()
	previous := issueActivityPath
	issueActivityPath = filepath.Join(t.TempDir(), "issue-activity.json")
	t.Cleanup(func() { issueActivityPath = previous })
	read := now.Add(-30 * time.Minute)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	const day = 24 * time.Hour
	issue := func(repo string, n int, author, kind, opened, closed string) string {
		row := fmt.Sprintf(`"%s#%d":{"repo":"%s","number":%d,"author":"%s","kind":"%s","created_at":"%s"`, repo, n, repo, n, author, kind, opened)
		if closed != "" {
			row += fmt.Sprintf(`,"closed_at":"%s"`, closed)
		}
		return row + "}"
	}
	rows := []string{
		issue("o/r", 1, "ann", "human", at(2*time.Hour), ""),
		issue("o/r", 2, "hive-app[bot]", "agent", at(3*day), at(2*day)),
		issue("o/r", 3, "ann", "human", at(20*day), at(19*day)),
		issue("o/s", 4, "bob", "human", at(5*day), at(4*day)),
		issue("o/s", 5, "bob", "human", at(90*day), at(80*day)),
	}
	body := fmt.Sprintf(`{"since":"%s","fetched_at":"%s","repos":["o/r","o/s"],"issues":{%s}}`,
		at(115*day), read.Format(time.RFC3339), strings.Join(rows, ","))
	if err := os.WriteFile(issueActivityPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func askWorkFlow(t *testing.T, s *Server, query string) WorkFlow {
	t.Helper()
	w := httptest.NewRecorder()
	s.handleWorkFlow(w, httptest.NewRequest(http.MethodGet, "/api/work-flow"+query, nil))
	var dto WorkFlow
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &dto) != nil {
		t.Fatalf("%s: code %d body %s", query, w.Code, w.Body.String())
	}
	return dto
}

func TestWorkFlowDrawsFromAnOlderRecordRightAfterARestart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	writeOldIssueRecord(t, now)
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	day := func(d int) string { return now.AddDate(0, 0, -d).Format(time.DateOnly) }
	for query, want := range map[string]int{
		"?hours=24": 1, "?hours=168": 3, "?hours=720": 4, "?hours=720&repo=o/r": 3, "?hours=720&repo=o/s": 1,
		"?from=" + day(21) + "&to=" + day(18): 1,
	} {
		got := askWorkFlow(t, s, query)
		if !got.Ready || !got.Complete || got.Total != want || workFlowSum(got.Sources) != want || workFlowSum(got.Outcomes) != want {
			t.Errorf("%s: ready %v complete %v total %d, want a whole chart of %d", query, got.Ready, got.Complete, got.Total, want)
		}
	}

	// What the old record lacks is named, not guessed.
	month := askWorkFlow(t, s, "?hours=720")
	count := map[string]int{}
	for _, b := range append(month.Sources, month.Outcomes...) {
		count[b.Key] = b.Count
	}
	if count[workFlowSourceUnread] != 4 || count[workFlowOutcomeUnread] != 3 || count[workFlowOutcomeDoneNoPR] != 0 {
		t.Errorf("bands = %v", count)
	}
	if notes := strings.Join(month.Notes, " "); !strings.Contains(notes, "4 of these issues come from older records") || !strings.Contains(notes, "in the background") {
		t.Errorf("notes = %q", notes)
	}

	// Further back than every repository was surely read: it says so.
	if far := askWorkFlow(t, s, "?from="+day(100)+"&to="+day(1)); far.Complete || far.Total < 3 {
		t.Errorf("a range before the record: complete %v total %d", far.Complete, far.Total)
	}
}

func TestWorkFlowOnAHiveThatNeverReadItsIssues(t *testing.T) {
	previous := issueActivityPath
	issueActivityPath = filepath.Join(t.TempDir(), "none.json")
	t.Cleanup(func() { issueActivityPath = previous })
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	if got := askWorkFlow(t, s, ""); got.Ready || got.Total != 0 || len(got.Windows) == 0 {
		t.Errorf("empty hive = %+v", got)
	}
}

// The version that first noted coverage began it at its own first read, days
// ago on a busy repository. The older reads it continued still count.
func TestIssueActivityCoverageReachesOverOlderReads(t *testing.T) {
	now := workFlowTestNow
	noted := now.Add(-time.Hour)
	busy, gap := noted.Add(-6*24*time.Hour), now.Add(-30*time.Minute)
	record := func(firstRead time.Time) IssueActivityRollup {
		r := IssueActivityRollup{Since: firstRead.Add(-issueActivityLookback), FetchedAt: now, JourneySince: noted.Add(-ghpkg.IssuePRHistoryRetention()),
			Covered: map[string]IssueActivityCoverage{"o/busy": {Since: busy, At: now}, "o/gap": {Since: gap, At: now}}}
		r.coverOlderReads()
		return r
	}
	r := record(now.Add(-100 * 24 * time.Hour))
	if want := noted.Add(-issueActivityLookback); !r.Covered["o/busy"].Since.Equal(want) {
		t.Errorf("busy repository from %v, want %v", r.Covered["o/busy"].Since, want)
	}
	if !r.Covered["o/gap"].Since.Equal(gap) {
		t.Errorf("a gap after the upgrade must stay one: %v", r.Covered["o/gap"].Since)
	}
	if r = record(noted); !r.Covered["o/busy"].Since.Equal(busy) {
		t.Errorf("a hive with no older reads must not claim any: %v", r.Covered["o/busy"].Since)
	}
}

func TestIssueActivityFillGoesOnAfterARestart(t *testing.T) {
	now := workFlowTestNow
	path := filepath.Join(t.TempDir(), "issue-activity.json")
	since := now.Add(-issueActivityLookback)
	busy := IssueActivityCoverage{Since: now.Add(-6 * 24 * time.Hour), At: now}
	r := IssueActivityRollup{Since: since, FetchedAt: now, Repos: []string{"O/Busy", "o/quiet"},
		Covered: map[string]IssueActivityCoverage{"o/busy": busy, "o/quiet": {Since: since, At: now}},
		Issues:  map[string]ghpkg.IssueActivity{"o/busy#1": {Repo: "O/Busy", Number: 1, CreatedAt: now.Add(-20 * 24 * time.Hour), Merged: true}},
		Fill: planIssueActivityFill(nil, nil, []ghpkg.IssueActivityListing{
			{Repo: "O/Busy", CompleteSince: busy.Since, NextPage: 21}, {Repo: "o/quiet", CompleteSince: since}}, []string{"O/Busy", "o/quiet"})}
	if err := saveIssueActivityRollup(path, r); err != nil {
		t.Fatal(err)
	}
	if issueActivityDue(path, now.Add(time.Minute)) {
		t.Error("a record this version wrote waits for its hour")
	}
	var asked []int
	step := func(next int, fail error) IssueActivityRollup {
		// A new collector each time: the page to go on with is on disk.
		mc := &MetricsCollector{logger: slog.New(slog.DiscardHandler), issueActivityCachePath: path}
		mc.fillIssueActivity(context.Background(), func(_ context.Context, repo string, _ time.Time, page int) (ghpkg.IssueActivityListing, error) {
			asked = append(asked, page)
			return ghpkg.IssueActivityListing{Repo: repo, NextPage: next, Issues: []ghpkg.IssueActivity{
				{Repo: repo, Number: 1, Title: "One", StateReason: "completed", CreatedAt: now.Add(-20 * 24 * time.Hour), ClosedAt: now}}}, fail
		}, []string{"O/Busy", "o/quiet"}, now)
		return loadIssueActivityRollup(path)
	}
	if r = step(0, errors.New("limit")); r.Fill["o/busy"] != 21 || r.Issues["o/busy#1"].Detailed() {
		t.Fatalf("after a failed read = %+v", r)
	}
	if r = step(31, nil); r.Fill["o/busy"] != 31 || !r.Covered["o/busy"].Since.Equal(busy.Since) || !r.FetchedAt.Equal(now) {
		t.Fatalf("halfway = %+v", r)
	}
	if a := r.Issues["o/busy#1"]; !a.Detailed() || !a.Merged || a.StateReason != "completed" {
		t.Errorf("filled record = %+v, want GitHub's facts and the hive's own stamp", a)
	}
	if r = step(0, nil); r.Fill["o/busy"] != issueActivityFilled || !r.Covered["o/busy"].Since.Equal(since) {
		t.Fatalf("at the end = %+v", r)
	}
	step(0, nil)
	if fmt.Sprint(asked) != "[21 21 31]" {
		t.Errorf("pages asked = %v", asked)
	}

	// The hourly read is cut short every time; that alone starts no new fill,
	// a gap does.
	repos := []string{"O/Busy", "o/quiet"}
	cut := []ghpkg.IssueActivityListing{{Repo: "O/Busy", CompleteSince: now.Add(-24 * time.Hour), NextPage: 21}}
	if f := planIssueActivityFill(r.Fill, r.Covered, cut, repos); f["o/busy"] != issueActivityFilled {
		t.Errorf("fill = %v", f)
	}
	cut[0].CompleteSince = now.Add(time.Hour)
	if f := planIssueActivityFill(r.Fill, r.Covered, cut, repos); f["o/busy"] != 21 {
		t.Errorf("fill after a gap = %v", f)
	}
}
