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
		a.Title = "Issue " + jsonNumber(a.Number)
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
		workFlowOutcomeRedCI: 1, workFlowOutcomeReview: 1, workFlowOutcomeInFlight: 4, workFlowOutcomeUnread: 0,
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
	in.Repos = []string{"o/other"}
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
	for _, want := range []string{"One repository has no issue record", "still reading the board", "since 15 Dec 2026 only"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes %q miss %q", notes, want)
		}
	}
	if got.Complete {
		t.Error("complete with a repository missing")
	}

	// A record that cannot be read costs a note, never the chart.
	in.PRs, in.Stage = nil, nil
	if got = buildWorkFlow(in); got.Total != 17 || !strings.Contains(strings.Join(got.Notes, " "), "cannot be read right now") {
		t.Errorf("without the pull request history: total %d notes %v", got.Total, got.Notes)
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

// workFlowTwoRepos is the one-repository fixture filed again, in part, in a
// second repository.
func workFlowTwoRepos() workFlowInputs {
	const second = "o/s"
	in := workFlowTestInputs()
	in.Hours = 7 * workFlowTestDay
	for _, n := range []int{1, 4, 7, 12} {
		a := in.Rollup.Issues[ghpkg.IssueActivityKey(workFlowTestRepo, n)]
		a.Repo = second
		in.Rollup.Issues[ghpkg.IssueActivityKey(second, n)] = a
	}
	in.Rollup.Repos = append(in.Rollup.Repos, second)
	in.Rollup.Covered[second] = in.Rollup.Covered[workFlowTestRepo]
	return in
}

// A chart of some repositories is the sum of the charts of each.
func TestWorkFlowRepositoriesAddUp(t *testing.T) {
	count := func(dto WorkFlow) map[string]int {
		n := map[string]int{"total": dto.Total}
		for _, b := range dto.Sources {
			n["source "+b.Key] = b.Count
		}
		for _, b := range dto.Outcomes {
			n["outcome "+b.Key] = b.Count
		}
		for _, s := range dto.Stages {
			n["entered "+s.Label], n["waiting "+s.Label], n["closed "+s.Label] = s.Entered, s.Waiting, s.Closed
		}
		return n
	}
	in := workFlowTwoRepos()
	all := buildWorkFlow(in)
	if len(all.Watched) != 2 || all.Total != 21 {
		t.Fatalf("watched %v total %d", all.Watched, all.Total)
	}
	parts := map[string]int{}
	for _, repo := range all.Watched {
		in.Repos = []string{strings.ToUpper(repo)}
		for key, n := range count(buildWorkFlow(in)) {
			parts[key] += n
		}
	}
	in.Repos = all.Watched
	both := count(buildWorkFlow(in))
	for key, n := range count(all) {
		if parts[key] != n || both[key] != n {
			t.Errorf("%s: all %d, both picked %d, one by one %d", key, n, both[key], parts[key])
		}
	}
}

// Following one source: its row of flows and its stage view are its own count.
func TestWorkFlowFlowsOfASource(t *testing.T) {
	got := buildWorkFlow(workFlowTwoRepos())
	outcomes := map[string]int{}
	for _, src := range got.Sources {
		n := 0
		for outcome, c := range got.Flows[src.Key] {
			n += c
			outcomes[outcome] += c
		}
		stages := got.SourceStages[src.Key]
		left := stages[len(stages)-1].Entered
		for _, s := range stages {
			left += s.Waiting + s.Closed
		}
		if n != src.Count || left != src.Count || stages[0].Entered != src.Count {
			t.Errorf("%s: %d issues, flows %d, stages %d", src.Key, src.Count, n, left)
		}
		if items, ok := workFlowItemsOf(got, "source:"+src.Key, ""); !ok || len(items) != src.Count {
			t.Errorf("%s lists %d items", src.Key, len(items))
		}
	}
	for _, b := range got.Outcomes {
		if outcomes[b.Key] != b.Count {
			t.Errorf("%s = %d, flows add up to %d", b.Key, b.Count, outcomes[b.Key])
		}
		if items, ok := workFlowItemsOf(got, "outcome:"+b.Key, ""); !ok || len(items) != b.Count {
			t.Errorf("%s lists %d items, want %d", b.Key, len(items), b.Count)
		}
	}
	for i, s := range got.Stages {
		n := jsonNumber(i)
		waiting, _ := workFlowItemsOf(got, "stage:"+n+":waiting", "")
		closed, _ := workFlowItemsOf(got, "stage:"+n+":closed", "")
		if len(waiting) != s.Waiting || len(closed) != s.Closed {
			t.Errorf("%s lists %d waiting and %d closed, want %+v", s.Label, len(waiting), len(closed), s)
		}
	}
	if one, _ := workFlowItemsOf(got, "outcome:merged", "role:guide"); len(one) != got.Flows["role:guide"][workFlowOutcomeMerged] {
		t.Errorf("merged from guide lists %d", len(one))
	}
	if _, ok := workFlowItemsOf(got, "nonsense", ""); ok {
		t.Error("an unknown band must be refused")
	}
}

// A picked range takes issues opened at its first instant and leaves those
// opened at its last one to the next range, so neighbours never share one.
func TestWorkFlowRangeEdges(t *testing.T) {
	in := workFlowTestInputs()
	edge := in.Now.Add(-2 * workFlowTestDay * time.Hour)
	issue := func(n int, at time.Time) {
		in.Rollup.Issues[ghpkg.IssueActivityKey(workFlowTestRepo, n)] = ghpkg.IssueActivity{Repo: workFlowTestRepo, Number: n, Title: "t", Author: "a", Human: true, CreatedAt: at}
	}
	clear(in.Rollup.Issues)
	issue(1, edge.Add(-time.Second))
	issue(2, edge)
	issue(3, in.Now.Add(-time.Second))
	in.Hours, in.From, in.To = 0, edge.Add(-time.Hour), edge
	if got := buildWorkFlow(in); got.Total != 1 || got.Sources[0].Examples[0].Number != 1 || !got.Custom {
		t.Errorf("range that ends at the edge = %+v", got)
	}
	in.From, in.To = edge, in.Now.Add(time.Hour)
	got := buildWorkFlow(in)
	if got.Total != 2 || !got.Complete || !got.To.Equal(in.Now) {
		t.Errorf("range that starts at the edge: total %d complete %v to %v", got.Total, got.Complete, got.To)
	}

	in.From = in.Now.Add(-issueActivityLookback - time.Hour)
	if got = buildWorkFlow(in); got.Complete || !got.From.Equal(in.Now.Add(-issueActivityLookback)) {
		t.Errorf("range older than the record: complete %v from %v", got.Complete, got.From)
	}
}

// The earlier period is read at the same age, so an issue that closed after
// the comparison point was still open then.
func TestWorkFlowComparesAtTheSameAge(t *testing.T) {
	in := workFlowTestInputs()
	in.Compare = true
	day := workFlowTestDay * time.Hour
	person := func(n int, opened, closed time.Duration) {
		a := ghpkg.IssueActivity{Repo: workFlowTestRepo, Number: n, Title: "t", Author: "a", Human: true, Trusted: true, Merged: true, CreatedAt: in.Now.Add(-opened)}
		if closed > 0 {
			a.ClosedAt, a.StateReason = in.Now.Add(-closed), "completed"
		}
		in.Rollup.Issues[ghpkg.IssueActivityKey(workFlowTestRepo, n)] = a
	}
	person(50, day+2*time.Hour, day+time.Hour) // merged within its own day
	person(51, day+2*time.Hour, time.Hour)     // merged only today
	person(52, day+2*time.Hour, 0)
	got := buildWorkFlow(in)
	p := got.Previous
	if p == nil || !p.Known || !p.Outcomes || p.Total != 3 || p.Open != 2 {
		t.Fatalf("previous = %+v", p)
	}
	closed := 0
	for _, b := range got.Outcomes {
		if workFlowIsClosed(b.Key) != (b.Previous != nil) {
			t.Errorf("%s previous = %v: only closed bands are on record", b.Key, b.Previous)
		}
		if b.Previous != nil {
			closed += *b.Previous
		}
	}
	if closed+p.Open != p.Total {
		t.Errorf("earlier period does not add up: %d closed, %+v", closed, p)
	}
	for _, b := range got.Sources {
		want := 0
		if b.Key == workFlowSourceMaintainer {
			want = 3
		}
		if b.Previous == nil || *b.Previous != want {
			t.Errorf("source %s previous = %v, want %d", b.Key, b.Previous, want)
		}
	}
	if got.Total != 16 || workFlowSum(got.Sources) != 16 {
		t.Errorf("comparing changed the chart itself: %d", got.Total)
	}

	in.Rollup.Covered[workFlowTestRepo] = IssueActivityCoverage{Since: in.Now.Add(-day), At: in.Now}
	if got = buildWorkFlow(in); got.Previous.Known || got.Sources[0].Previous != nil {
		t.Error("a period the record does not cover must not be compared")
	}
	in.Rollup.Covered[workFlowTestRepo] = IssueActivityCoverage{Since: in.Now.Add(-issueActivityLookback), At: in.Now}
	in.Hours = 14 * workFlowTestDay
	if got = buildWorkFlow(in); !got.Previous.Known || got.Previous.Outcomes || got.Outcomes[0].Previous != nil {
		t.Error("merges older than the links must not be compared")
	}
	in.Rollup.JourneySince = in.Now.Add(-issueActivityLookback)
	if got = buildWorkFlow(in); !got.Previous.Outcomes {
		t.Error("stamped links must make the older merges comparable")
	}
}

func TestWorkFlowMedians(t *testing.T) {
	got := buildWorkFlow(workFlowTestInputs())
	near := func(v *float64, want float64) bool { return v != nil && *v > want-0.01 && *v < want+0.01 }
	for _, b := range got.Outcomes {
		if b.Count == 0 {
			continue
		}
		want := 1.0 // opened an hour ago
		if workFlowIsClosed(b.Key) {
			want = 59.0 / 60 // closed a minute ago
		}
		if !near(b.MedianHours, want) {
			t.Errorf("%s median = %v, want %v", b.Key, b.MedianHours, want)
		}
	}
	if m := workFlowMedian([]float64{9, 1, 2, 4}); !near(m, 3) {
		t.Errorf("even median = %v", m)
	}
	if workFlowMedian(nil) != nil {
		t.Error("an empty band has no median")
	}
}

// The collector's stamps outlive the records they come from, and a re-read
// from GitHub keeps them.
func TestStampIssueJourneys(t *testing.T) {
	now := workFlowTestNow
	key := ghpkg.IssueActivityKey(workFlowTestRepo, 1)
	r := mergeIssueActivity(IssueActivityRollup{}, []ghpkg.IssueActivity{{Repo: workFlowTestRepo, Number: 1, CreatedAt: now}}, []string{workFlowTestRepo}, now)
	mc := &MetricsCollector{}
	mc.stampIssueJourneys(&r, now) // no provider: nothing happens
	if !r.JourneySince.IsZero() {
		t.Fatal("stamped without a provider")
	}
	stamp := issueStamp{merged: true, stage: simpleStageReview, workers: []string{"role:guide"}, mergedBy: []string{workFlowPeopleHive}}
	mc.SetIssueJourneyProvider(func() issueJourney { return func(ghpkg.IssueActivity) issueStamp { return stamp } })
	mc.stampIssueJourneys(&r, now)
	first := r.JourneySince
	stamp = issueStamp{stage: simpleStageOpen, workers: []string{"Role:Guide", "person:alice"}}
	later := now.Add(30 * 24 * time.Hour)
	r = mergeIssueActivity(r, []ghpkg.IssueActivity{{Repo: workFlowTestRepo, Number: 1, CreatedAt: now, Title: "new"}}, []string{workFlowTestRepo}, later)
	mc.stampIssueJourneys(&r, later)
	if a := r.Issues[key]; !a.Merged || a.Stage != simpleStageReview || a.Title != "new" || !r.JourneySince.Equal(first) || !first.Equal(now.Add(-ghpkg.IssuePRHistoryRetention())) {
		t.Errorf("stamp = %+v since %v", a, r.JourneySince)
	}
	if a := r.Issues[key]; strings.Join(a.Workers, " ") != "role:guide person:alice" || strings.Join(a.MergedBy, " ") != workFlowPeopleHive || !r.PeopleSince.Equal(first) {
		t.Errorf("people = %v, merged by %v since %v", a.Workers, a.MergedBy, r.PeopleSince)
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
	if code, dto = get("?repo=o/r&repo=o/none"); code != http.StatusOK || dto.Total != 1 || dto.Complete || len(dto.Repos) != 2 {
		t.Errorf("one repository without a record: code %d dto %+v", code, dto)
	}
	day := now.Format("2006-01-02")
	// A date-only end takes that whole day.
	if code, dto = get("?from=" + now.Add(-48*time.Hour).Format("2006-01-02") + "&to=" + day); code != http.StatusOK || dto.Total != 1 || !dto.Custom || dto.Hours != 0 {
		t.Errorf("picked range: code %d dto %+v", code, dto)
	}
	w := httptest.NewRecorder()
	s.handleWorkFlowItems(w, httptest.NewRequest(http.MethodGet, "/api/work-flow/items?band=all", nil))
	var list WorkFlowItems
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK || list.Total != 1 || len(list.Items) != 1 || list.Items[0].Number != 1 {
		t.Errorf("items = %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.handleWorkFlowItems(w, httptest.NewRequest(http.MethodGet, "/api/work-flow/items?band=x", nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("unknown band = %d", w.Code)
	}
	for _, bad := range []string{"?hours=5", "?hours=x", "?repo=nope", "?to=2026-01-01", "?from=2026-02-01&to=2026-01-01", "?from=2020-01-01&to=2026-01-01", "?from=soon"} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", bad, code)
		}
	}
}
