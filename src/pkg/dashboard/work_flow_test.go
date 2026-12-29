package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	workFlowTestRepo = "o/r"
	workFlowTestDay  = 24
)

var workFlowTestNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// workFlowTestInputs has one issue for every outcome, from every kind of
// source, all opened an hour ago unless said otherwise.
func workFlowTestInputs() workFlowInputs {
	now := workFlowTestNow
	issues := map[string]ghpkg.IssueActivity{}
	add := func(a ghpkg.IssueActivity) {
		a.Repo = workFlowTestRepo
		if a.CreatedAt.IsZero() {
			a.CreatedAt = now.Add(-time.Hour)
		}
		issues[ghpkg.IssueActivityKey(a.Repo, a.Number)] = a
	}
	closed := now.Add(-time.Minute)
	const app = "hive-app[bot]"
	role := func(n int, lane string) ghpkg.IssueActivity {
		return ghpkg.IssueActivity{Number: n, Author: app, Kind: "agent", Trusted: true, Labels: []string{"agent/" + lane}}
	}
	person := func(n int, trusted bool) ghpkg.IssueActivity {
		return ghpkg.IssueActivity{Number: n, Author: "someone", Kind: "human", Human: true, Trusted: trusted}
	}
	shut := func(a ghpkg.IssueActivity, reason string, labels ...string) ghpkg.IssueActivity {
		a.ClosedAt, a.StateReason, a.Labels = closed, reason, append(a.Labels, labels...)
		return a
	}
	add(shut(role(1, "guide"), "completed"))   // merged: pull request history
	add(shut(role(2, "quality"), "completed")) // merged: merged ledger
	add(shut(role(3, "quality"), "duplicate"))
	add(shut(role(4, "strategist"), "not_planned"))
	add(shut(person(5, true), "not_planned", ghpkg.SupersededLabel))
	add(shut(person(6, true), "completed")) // closed by hand
	add(person(7, false))                   // security ask
	add(person(8, false))                   // untrusted author ask
	add(person(9, true))                    // triage ask
	add(role(10, "guide"))                  // red CI
	add(role(11, "guide"))                  // in review
	add(role(12, "guide"))                  // merge queue
	add(ghpkg.IssueActivity{Number: 13, Author: app, Kind: "agent", Trusted: true, Labels: []string{"origin/selfreport"}})
	add(ghpkg.IssueActivity{Number: 14, Author: "renovate[bot]", Kind: "bot"})
	// A merge does not turn a refused issue into a success.
	add(shut(role(15, "guide"), "duplicate"))
	// A lane label on a person's issue is routing: the person opened it.
	routed := person(16, false)
	routed.Labels = []string{"agent/quality"}
	add(routed)
	// Outside the cohort: opened before the window, though closed inside it.
	old := shut(role(17, "guide"), "completed")
	old.CreatedAt = now.Add(-3 * workFlowTestDay * time.Hour)
	add(old)

	row := func(n int, stage string, set func(*StageTrackerSimple)) StageTrackerItem {
		a := issues[ghpkg.IssueActivityKey(workFlowTestRepo, n)]
		it := StageTrackerItem{Repo: workFlowTestRepo, Number: n, Kind: "issue", Title: "Private title", Author: a.Author,
			Origin: stageTrackerIssueOrigin(a.Labels), Simple: &StageTrackerSimple{Stage: stage}}
		it.AuthorKind, _ = stageTrackerIssueAuthorKind(a.Author, a.Human, nil)
		if set != nil {
			set(it.Simple)
		}
		return it
	}
	ask := func(kind askpolicy.AskKind) func(*StageTrackerSimple) {
		return func(s *StageTrackerSimple) {
			s.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateAsks), Ask: string(kind)}
		}
	}
	return workFlowInputs{Now: now, Hours: workFlowTestDay, Windows: []int{workFlowTestDay},
		Rollup: IssueActivityRollup{Issues: issues, Repos: []string{workFlowTestRepo},
			Covered: map[string]IssueActivityCoverage{workFlowTestRepo: {Since: now.Add(-issueActivityLookback), At: now}}},
		BoardRead: true,
		Board: []StageTrackerItem{
			row(7, simpleStageReview, ask(askpolicy.AskPRSecurity)),
			row(8, simpleStageMerge, ask(askpolicy.AskPRUntrustedAuthor)),
			row(9, simpleStageActionable, ask(askpolicy.AskIssueTriage)),
			row(10, simpleStageCI, func(s *StageTrackerSimple) { s.PR = 110 }),
			{Repo: workFlowTestRepo, Number: 110, Kind: "pr", ciRed: true},
			row(11, simpleStageReview, nil),
			row(12, simpleStageMerge, nil),
			row(16, simpleStageClaimed, nil),
		},
		Merged: []MergedLedgerEntry{{Repo: workFlowTestRepo, Number: 102, Issue: 2, MergedAt: closed}},
		PRs: func(_ string, n int) (ghpkg.IssueChurn, bool) {
			switch n {
			case 1, 15:
				return ghpkg.IssueChurn{Merged: []ghpkg.IssuePRRecord{{PRNumber: 100 + n}}}, true
			case 4:
				return ghpkg.IssueChurn{ClosedUnmerged: []ghpkg.IssuePRRecord{{PRNumber: 104}}}, true
			}
			return ghpkg.IssueChurn{}, false
		},
		Stage: func(_ string, n int) (stagelabels.Record, bool) {
			if n == 104 { // the closed pull request of 4 had reached review
				return stagelabels.Record{Stage: stagelabels.ReviewPending, History: []stagelabels.Hop{{Stage: stagelabels.Fixing}}}, true
			}
			return stagelabels.Record{}, false
		},
		Qualify: func(r string) string { return r },
	}
}

func workFlowSum(bands []WorkFlowBand) int {
	n := 0
	for _, b := range bands {
		n += b.Count
	}
	return n
}

// The three columns are the same number, every issue has one place, and the
// stage view adds up to the same total.
func TestWorkFlowReconciles(t *testing.T) {
	in := workFlowTestInputs()
	got := buildWorkFlow(in)
	const want = 16 // 17 issues, one opened before the window
	if got.Total != want || workFlowSum(got.Sources) != want || workFlowSum(got.Outcomes) != want {
		t.Fatalf("total %d, sources %d, outcomes %d, want %d each", got.Total, workFlowSum(got.Sources), workFlowSum(got.Outcomes), want)
	}
	if !got.Ready || !got.Complete || len(got.Notes) != 0 {
		t.Errorf("ready %v complete %v notes %v", got.Ready, got.Complete, got.Notes)
	}
	outcomes := map[string]int{}
	placed := map[int]string{}
	for _, b := range got.Outcomes {
		outcomes[b.Key] = b.Count
		if b.Label == "" || b.Definition == "" || b.Group == "" {
			t.Errorf("band %q has no words", b.Key)
		}
		for _, e := range b.Examples {
			if placed[e.Number] != "" {
				t.Errorf("#%d is in %s and %s", e.Number, placed[e.Number], b.Key)
			}
			placed[e.Number] = b.Key
			if !strings.HasSuffix(e.URL, "/o/r/issues/"+jsonNumber(e.Number)) {
				t.Errorf("#%d links to %q", e.Number, e.URL)
			}
		}
	}
	for key, n := range map[string]int{
		workFlowOutcomeMerged: 2, workFlowOutcomeDuplicate: 2, workFlowOutcomeNotPlanned: 1, workFlowOutcomeSuperseded: 1,
		workFlowOutcomeDoneNoPR: 1, workFlowOutcomeSecurity: 1, workFlowOutcomeUntrusted: 1, workFlowOutcomePerson: 1,
		workFlowOutcomeRedCI: 1, workFlowOutcomeReview: 1, workFlowOutcomeInFlight: 4,
	} {
		if outcomes[key] != n {
			t.Errorf("%s = %d, want %d", key, outcomes[key], n)
		}
	}
	sources := map[string]int{}
	for _, b := range got.Sources {
		sources[b.Label] = b.Count
	}
	for label, n := range map[string]int{"Guide": 5, "Quality": 2, "Strategist": 1, "Hive self-reports": 1, "Maintainers": 3, "Outside contributors": 3, "Other bots": 1} {
		if sources[label] != n {
			t.Errorf("source %s = %d, want %d (all %v)", label, sources[label], n, sources)
		}
	}

	entered := got.Total
	for _, s := range got.Stages {
		if s.Entered != entered {
			t.Errorf("%s entered %d, want %d", s.Label, s.Entered, entered)
		}
		entered -= s.Waiting + s.Closed
	}
	last := got.Stages[len(got.Stages)-1]
	if entered != last.Entered || last.Label != workFlowStageMerged || last.Entered != outcomes[workFlowOutcomeMerged] {
		t.Errorf("merged stage = %+v, %d left over", last, entered)
	}
	// 4 closed with its pull request in review; 12 and 8 stand in the queue.
	for _, s := range got.Stages {
		switch s.Label {
		case simpleStageReview:
			if s.Closed != 1 || s.Waiting != 2 {
				t.Errorf("Review = %+v", s)
			}
		case simpleStageMerge:
			if s.Waiting != 2 {
				t.Errorf("Merge queue = %+v", s)
			}
		}
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// The cohort is the issues opened in the window. An issue closed in the window
// but opened before it is never mixed in, and a longer window takes it.
func TestWorkFlowCohortIsOpenedInWindow(t *testing.T) {
	in := workFlowTestInputs()
	day := buildWorkFlow(in)
	in.Hours = 7 * workFlowTestDay
	week := buildWorkFlow(in)
	if week.Total != day.Total+1 {
		t.Fatalf("week %d, day %d, want the older issue in the week only", week.Total, day.Total)
	}
	in.Repo = "o/other"
	if other := buildWorkFlow(in); other.Total != 0 || other.Ready {
		t.Errorf("another repository = %+v", other)
	}
}

// When the record does not reach the start of the window the chart says so and
// states what it does cover.
func TestWorkFlowSaysWhatItDoesNotCover(t *testing.T) {
	in := workFlowTestInputs()
	in.Hours = 30 * workFlowTestDay
	since := in.Now.Add(-2 * workFlowTestDay * time.Hour)
	in.Rollup.Covered[workFlowTestRepo] = IssueActivityCoverage{Since: since, At: in.Now}
	got := buildWorkFlow(in)
	if got.Complete || got.From == nil || !got.From.Equal(since) || got.Total != 16 {
		t.Fatalf("complete %v from %v total %d", got.Complete, got.From, got.Total)
	}

	in.Rollup.Covered[workFlowTestRepo] = IssueActivityCoverage{Since: in.Now.Add(-issueActivityLookback), At: in.Now}
	in.Rollup.Repos = append(in.Rollup.Repos, "o/new")
	in.BoardRead = false
	got = buildWorkFlow(in)
	notes := strings.Join(got.Notes, " ")
	for _, want := range []string{"One repository has no issue record", "still reading the board", "kept for 14 days"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes %q miss %q", notes, want)
		}
	}
	if got.Complete {
		t.Error("complete with a repository missing")
	}

	in.Rollup.Covered = nil
	if got = buildWorkFlow(in); got.Ready || got.Total != 0 {
		t.Errorf("no record = %+v, want not ready", got)
	}
}

// Coverage grows while listings overlap and starts again after a gap.
func TestCoverIssueActivity(t *testing.T) {
	now := workFlowTestNow
	configured := []string{"O/R", "o/quiet"}
	step := func(prev map[string]IssueActivityCoverage, since, at time.Time) map[string]IssueActivityCoverage {
		return coverIssueActivity(prev, []ghpkg.IssueActivityListing{{Repo: "O/R", CompleteSince: since}}, configured, at)
	}
	first := now.Add(-48 * time.Hour)
	c := step(map[string]IssueActivityCoverage{"o/gone": {At: now}, "o/quiet": {Since: first, At: now}}, first, now)
	if len(c) != 2 || !c["o/r"].Since.Equal(first) || !c["o/quiet"].At.Equal(now) {
		t.Fatalf("first = %+v", c)
	}
	c = step(c, now.Add(-time.Hour), now.Add(time.Hour))
	if !c["o/r"].Since.Equal(first) || !c["o/r"].At.Equal(now.Add(time.Hour)) {
		t.Fatalf("a listing that reaches the last one must continue it: %+v", c)
	}
	gap := now.Add(3 * time.Hour)
	if c = step(c, gap, now.Add(4*time.Hour)); !c["o/r"].Since.Equal(gap) {
		t.Fatalf("a gap must restart the coverage: %+v", c)
	}
}

func TestHandleWorkFlow(t *testing.T) {
	previous := issueActivityPath
	issueActivityPath = filepath.Join(t.TempDir(), "issue-activity.json")
	t.Cleanup(func() { issueActivityPath = previous })
	now := time.Now().UTC()
	rollup := IssueActivityRollup{Repos: []string{workFlowTestRepo},
		Covered: map[string]IssueActivityCoverage{workFlowTestRepo: {Since: now.Add(-issueActivityLookback), At: now}},
		Issues:  map[string]ghpkg.IssueActivity{"o/r#1": {Repo: workFlowTestRepo, Number: 1, Author: "a", Human: true, CreatedAt: now.Add(-time.Hour)}}}
	if err := saveIssueActivityRollup(issueActivityPath, rollup); err != nil {
		t.Fatal(err)
	}
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	get := func(query string) (int, WorkFlow) {
		w := httptest.NewRecorder()
		s.handleWorkFlow(w, httptest.NewRequest(http.MethodGet, "/api/work-flow"+query, nil))
		var dto WorkFlow
		_ = json.Unmarshal(w.Body.Bytes(), &dto)
		return w.Code, dto
	}
	code, dto := get("?hours=168&repo=o/r")
	if code != http.StatusOK || dto.Total != 1 || dto.Hours != 168 || len(dto.Windows) != 3 {
		t.Fatalf("code %d dto %+v", code, dto)
	}
	for _, bad := range []string{"?hours=5", "?hours=x", "?repo=nope"} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", bad, code)
		}
	}
}
