package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
)

// The Flow card narrowed (hivecommons/hive#28911). The counting is tested in
// pkg/autobalance.

func flowFilterServer(t *testing.T) (*Server, func(method, query, user, body string) (int, flowFiltered)) {
	t.Helper()
	path := flowTestPath(t)
	s, _, _ := flowPanelServer(t)
	s.flow.filters.path = flowFilterPath(path)
	row := func(kind, repo string, number int, author string, endUser bool) StageTrackerItem {
		return StageTrackerItem{Kind: kind, Repo: repo, Number: number, Author: "x", AuthorKind: author, EndUserIssue: endUser, HealthGroup: askpolicy.GroupMoving, Simple: &StageTrackerSimple{Stage: simpleStageCI}}
	}
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "console", Full: "acme/console"}, {Name: "docs", Full: "acme/docs"}}
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: []byte("{}"), etag: "test", generatedAt: time.Now().Add(time.Hour), items: []StageTrackerItem{
		row("pr", "acme/console", 1, authorKindHive, false), row("pr", "acme/console", 2, authorKindHuman, false), row("issue", "acme/docs", 3, authorKindHuman, true),
	}}
	s.stageTrackerCacheMu.Unlock()
	return s, func(method, query, user, body string) (int, flowFiltered) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/stage-tracker/flow"+query, strings.NewReader(body))
		r.Header.Set("X-Hive-User", user)
		w := httptest.NewRecorder()
		flowFilterHandler(s)(w, r)
		var out flowFiltered
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, out
	}
}

func TestFlowFilterNarrowsTheCard(t *testing.T) {
	_, ask := flowFilterServer(t)
	code, all := ask(http.MethodGet, "", "rita", "")
	if code != http.StatusOK || all.View != nil || all.Saved || !all.Options.EndUsers || len(all.Options.Workflows) != 1 {
		t.Fatalf("nothing chosen: %d %+v, want the options and no numbers", code, all)
	}
	for query, open := range map[string]int{"?repo=acme/console": 2, "?repo=CONSOLE": 2, "?for=end-user": 1, "?for=internal": 2, "?author=hive": 1, "?repo=acme/console&author=contributor": 1, "?repo=acme/docs&author=hive": 0} {
		code, got := ask(http.MethodGet, query, "rita", "")
		if code != http.StatusOK || got.View == nil || got.View.Open != open || got.View.Working != open || got.View.Say.Source == "" {
			t.Errorf("%s: %d %+v, want %d open", query, code, got.View, open)
		}
	}
	for query, want := range map[string]int{"?repo=acme/other": http.StatusNotFound, "?for=everyone": http.StatusBadRequest, "?author=x": http.StatusBadRequest, "?workflow=none@1": http.StatusBadRequest} {
		if code, _ := ask(http.MethodGet, query, "rita", ""); code != want {
			t.Errorf("%s: %d, want %d and never the numbers without a filter", query, code, want)
		}
	}
}

// What the record does not reach is null, and a repository's merges are not.
func TestFlowFilterWithoutHistory(t *testing.T) {
	_, ask := flowFilterServer(t)
	if _, got := ask(http.MethodGet, "?author=hive", "rita", ""); got.View.Merged != nil || got.View.Produced != nil || !got.View.Began.IsZero() {
		t.Errorf("author without a record: %+v", got.View)
	}
	if _, got := ask(http.MethodGet, "?repo=acme/console", "rita", ""); got.View.Merged == nil || got.View.Produced == nil {
		t.Errorf("a repository: %+v", got.View)
	}
}

// The stages come with a filter and without one, and follow it.
func TestFlowStagesFollowTheCard(t *testing.T) {
	s, ask := flowFilterServer(t)
	for query, ci := range map[string]int{"": 3, "?repo=acme/console": 2, "?author=hive": 1} {
		_, got := ask(http.MethodGet, query, "rita", "")
		if len(got.Stages.Stages) != 5 || got.Stages.Stages[2].Label != flowStopCI || got.Stages.Stages[2].Count != ci || got.Stages.UsualFrom.IsZero() {
			t.Errorf("%q: %+v, want %d in CI and when usual is known", query, got.Stages, ci)
		}
	}
	if _, got := ask(http.MethodGet, "", "rita", ""); got.Usual.At.IsZero() || got.Usual.Open.Value != nil || got.Usual.Merged.Value != nil {
		t.Errorf("usual without a history: %+v, want not known", got.Usual)
	}
	s.buzzsaw.mu.Lock()
	s.buzzsaw.panel = json.RawMessage(`{"repo":"Acme/Console","since":"2026-12-24T00:00:00Z","until":"2026-12-31T00:00:00Z","change_ci":{"wall_minutes_p50":34,"n":212},"queue_seconds":{"p50":720,"n":840}}`)
	s.buzzsaw.fetchedAt = time.Now()
	s.buzzsaw.mu.Unlock()
	if given := flowGivenTimes(s, autobalance.FlowFilter{Repo: "acme/console"}); given[flowStopCI].Samples != 212 || given[flowStopCI].WindowHours != 168 || !strings.Contains(given[flowStopCI].Record, "acme/console") {
		t.Errorf("Buzzsaw's repository: %+v", given)
	}
	for _, f := range []autobalance.FlowFilter{{}, {Repo: "acme/docs"}, {Repo: "acme/console", Author: autobalance.FlowAuthorHive}} {
		if given := flowGivenTimes(s, f); given != nil {
			t.Errorf("%+v: %+v, want nothing Buzzsaw did not measure", f, given)
		}
	}
}

func TestFlowWorkflowColumns(t *testing.T) {
	design, done := StageTrackerWorkflowColumn{Label: "Design", Numbers: []int{120, 130}}, StageTrackerWorkflowColumn{Label: "Done", Numbers: []int{900}, Terminal: true}
	own := StageTrackerWorkflow{Name: "x", Version: "1", Hash: "own", Columns: []StageTrackerWorkflowColumn{design, {Label: "Empty"}, done}}
	if stops := flowWorkflowStops(own); len(stops) != 1 || stops[0].Column != "Design" {
		t.Errorf("stops %+v, want the columns with work in them", stops)
	}
	created := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	items := flowRecordItems(&StageTrackerResponse{
		Items: []StageTrackerItem{
			{Kind: "issue", Repo: "acme/docs", Number: 1, Stage: 130, CreatedAt: &created, HealthGroup: askpolicy.GroupMoving, Simple: &StageTrackerSimple{Stage: simpleStageReview}},
			{Kind: "issue", Repo: "acme/console", Number: 2, Stage: 130, HealthGroup: askpolicy.GroupMoving, Simple: &StageTrackerSimple{Stage: simpleStageReview}},
		},
		Workflows: &StageTrackerWorkflows{Default: StageTrackerWorkflow{Hash: "default"}, Repos: map[string]StageTrackerWorkflow{"acme/docs": own, "acme/console": {Hash: "default", Columns: own.Columns}}},
	})
	if len(items) != 2 || items[0].Column != "Design" || !items[0].Opened.Equal(created) || items[1].Column != "" {
		t.Errorf("%+v, want the workflow's column only where it has its own", items)
	}
}

// Callers asking for the same choice while its slow reading runs share that
// one reading instead of queueing behind it.
func TestFlowUsualReadingIsShared(t *testing.T) {
	var c flowUsualCache
	started, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	shared := flowUsualTimes{from: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	go c.get("a", time.Now(), func() flowUsualTimes {
		reads.Add(1)
		close(started)
		<-release
		return shared
	})
	<-started
	results := make(chan flowUsualTimes, 1)
	go func() {
		results <- c.get("a", time.Now(), func() flowUsualTimes {
			reads.Add(1)
			return flowUsualTimes{}
		})
	}()
	close(release)
	if got := <-results; !got.from.Equal(shared.from) {
		t.Errorf("the second caller got %+v, want the reading both share", got)
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("%d readings, want the one shared by both callers", n)
	}
}

// The wait for a runner is said for the repository it was measured in, while the
// measurement is fresh.
func TestFlowRunnerWait(t *testing.T) {
	s, ask := flowFilterServer(t)
	set := func(readAt time.Time) {
		s.buzzsaw.mu.Lock()
		defer s.buzzsaw.mu.Unlock()
		s.buzzsaw.panel, s.buzzsaw.fetchedAt = json.RawMessage(`{"repo":"acme/console","queue_seconds":{"p50":720,"n":840}}`), readAt
	}
	set(time.Now())
	for query, want := range map[string]bool{"": true, "?repo=acme/console": true, "?repo=acme/docs": false} {
		_, got := ask(http.MethodGet, query, "rita", "")
		if w := got.Stages.Stages[2].RunnerWait; (w != nil) != want || w != nil && (w.Minutes != 12 || w.Jobs != 840) {
			t.Errorf("%q: %+v", query, w)
		}
	}
	set(time.Now().Add(-48 * time.Hour))
	if w := flowRunnerWait(s, time.Now()); w != nil {
		t.Errorf("two days old: %+v", w)
	}
}

// The split of a change's time in checks is said for the repository it was
// measured in, while the measurement is fresh, and only where Buzzsaw reports
// it: a Buzzsaw older than the field leaves the stop to a job's wait, and the
// card says nothing about the split (hivecommons/hive#28911).
func TestFlowCISplit(t *testing.T) {
	s, ask := flowFilterServer(t)
	set := func(panel string, readAt time.Time) {
		s.buzzsaw.mu.Lock()
		defer s.buzzsaw.mu.Unlock()
		s.buzzsaw.panel, s.buzzsaw.fetchedAt = json.RawMessage(panel), readAt
	}
	split := `{"repo":"acme/console","since":"2026-12-24T00:00:00Z","until":"2026-12-31T00:00:00Z","change_ci":{"wall_minutes_p50":34,"blocked_waiting_minutes_p50":25,"running_minutes_p50":9,"n":212},"queue_seconds":{"p50":720,"n":840}}`
	set(split, time.Now())
	for query, want := range map[string]bool{"": true, "?repo=acme/console": true, "?repo=acme/docs": false} {
		_, got := ask(http.MethodGet, query, "rita", "")
		ci := got.Stages.Stages[2]
		if (ci.CISplit != nil) != want || want && (ci.CISplit.WallMinutes != 34 || ci.CISplit.WaitingMinutes != 25 || ci.CISplit.RunningMinutes != 9 || ci.CISplit.Changes != 212 || ci.CISplit.WindowHours != 168) {
			t.Errorf("%q: %+v", query, ci.CISplit)
		}
		// Where the split is said, it takes the per-job wait's place; for
		// another repository, neither measurement applies.
		if ci.RunnerWait != nil {
			t.Errorf("%q: wait %+v", query, ci.RunnerWait)
		}
	}
	// A Buzzsaw older than the split serves change_ci without the field, so a
	// zero must not read as a measured "no waiting".
	set(`{"repo":"acme/console","change_ci":{"wall_minutes_p50":34,"n":212},"queue_seconds":{"p50":720,"n":840}}`, time.Now())
	_, got := ask(http.MethodGet, "", "rita", "")
	if ci := got.Stages.Stages[2]; ci.CISplit != nil || ci.RunnerWait == nil {
		t.Errorf("no split in the answer: split %+v, wait %+v", ci.CISplit, ci.RunnerWait)
	}
	set(split, time.Now().Add(-48*time.Hour))
	if c := flowCISplit(s, time.Now()); c != nil {
		t.Errorf("two days old: %+v", c)
	}
}

func TestFlowAgeFollowsTheChoice(t *testing.T) {
	s, _ := flowFilterServer(t)
	s.flowHistory()
	s.flow.record = autobalance.OpenFlowRecorder(t.TempDir())
	now := time.Date(2026, 12, 31, 15, 20, 0, 0, time.UTC)
	var items []autobalance.FlowItem
	for day := 7; day >= 0; day-- {
		at := now.AddDate(0, 0, -day)
		items = []autobalance.FlowItem{
			{Key: "a", Stage: simpleStageCI, Working: true, Opened: at.Add(-time.Hour), Tags: autobalance.FlowTags{Repo: "acme/console"}},
			{Key: "b", Stage: simpleStageCI, Working: true, Opened: at.Add(-3 * time.Hour), Tags: autobalance.FlowTags{Repo: "acme/docs"}},
			{Key: "held", Stage: simpleStageCI, Opened: at.Add(-100 * time.Hour), Tags: autobalance.FlowTags{Repo: "acme/console"}},
		}
		s.flow.record.Observe(items, at)
	}
	for repo, want := range map[string]float64{"": 120, "acme/console": 60, "acme/docs": 180} {
		v, usual := flowStageView(s, autobalance.FlowFilter{Repo: repo}, items, now)
		for _, age := range []*autobalance.FlowAge{v.Age, v.Stages[2].Age} {
			if age == nil || age.Usual == nil || age.Usual.Value == nil || *age.Usual.Value != want || age.Usual.Series != nil {
				t.Errorf("%s: age %+v, want %v minutes", repo, age, want)
			}
		}
		if !usual.At.Equal(now) || v.Stages[2].UsualStanding != nil {
			t.Errorf("%s: only openings are known: %+v", repo, v.Stages[2])
		}
	}
}

// The sentence's times are the ones of the stage it names.
func TestFlowLimitTimes(t *testing.T) {
	s, _ := flowFilterServer(t)
	dir := t.TempDir()
	s.flow.record = autobalance.OpenFlowRecorder(dir)
	now := time.Now().UTC()
	at := func(minutes int, stage string) {
		var items []autobalance.FlowItem
		for i := range 3 {
			items = append(items, autobalance.FlowItem{Key: "acme/console/pr#" + string(rune('1'+i)), Stage: stage, Working: true})
		}
		s.flow.record.Observe(items, now.Add(time.Duration(minutes)*time.Minute))
	}
	at(-60, simpleStageActionable)
	at(-55, simpleStageCI)
	at(-35, simpleStageReview)
	at(-5, simpleStageMerge)
	at(-1, simpleStageOpen)
	times, _ := flowLimitTimes(s, &StageTrackerResponse{}, now)
	for limit, minutes := range map[string]float64{autobalance.FlowLimitCI: 20, autobalance.FlowLimitReview: 30, autobalance.FlowLimitMerge: 4} {
		if got := times[limit]; got.Minutes != minutes || got.Samples != 3 {
			t.Errorf("%s: %+v, want %v minutes", limit, got, minutes)
		}
	}
}

func TestFlowMarkReported(t *testing.T) {
	rows := []StageTrackerItem{
		{Kind: "pr", Repo: "acme/console", Number: 1, ConflictsWithBase: true, Simple: &StageTrackerSimple{Stage: simpleStageReview}},
		{Kind: "pr", Repo: "acme/console", Number: 2, Simple: &StageTrackerSimple{Stage: simpleStageReview}},
	}
	if items := flowMarkReported(flowRecordItems(&StageTrackerResponse{Items: rows}), rows, time.Now()); !items[0].Reported || items[1].Reported {
		t.Errorf("%+v, want the one with a conflict", items)
	}
}

// Reading 30 days is slow, so one reading stands for an hour.
func TestFlowUsualIsReadOnceAnHour(t *testing.T) {
	var c flowUsualCache
	reads, start := 0, time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	get := func(key string, now time.Time) {
		c.get(key, now, func() flowUsualTimes { reads++; return flowUsualTimes{} })
	}
	get("a", start)
	get("a", start.Add(flowUsualEvery-time.Second))
	get("b", start)
	if reads != 2 {
		t.Errorf("%d reads, want one for each choice", reads)
	}
	if get("a", start.Add(flowUsualEvery)); reads != 3 {
		t.Errorf("%d reads, want a new one after the hour", reads)
	}
	for i := range flowUsualKept + 5 {
		get(strings.Repeat("x", i+1), start)
	}
	if len(c.times) > flowUsualKept {
		t.Errorf("%d kept", len(c.times))
	}
}

// The columns a choice opens do not depend on the order the repositories are
// walked in: the one the choice names comes first, the rest follow name order.
func TestFlowStopsFromIsSettled(t *testing.T) {
	design := StageTrackerWorkflow{Name: "x", Version: "1", Hash: "design", Columns: []StageTrackerWorkflowColumn{{Label: "Design", Numbers: []int{1}}}}
	draft := StageTrackerWorkflow{Name: "x", Version: "1", Hash: "draft", Columns: []StageTrackerWorkflowColumn{{Label: "Draft", Numbers: []int{2}}}}
	flows := &StageTrackerWorkflows{Default: StageTrackerWorkflow{Hash: "default"}, Repos: map[string]StageTrackerWorkflow{
		"acme/docs": design, "acme/console": draft, "acme/tools": {Hash: "default", Columns: design.Columns},
	}}
	for _, tc := range []struct {
		name          string
		f             autobalance.FlowFilter
		label, column string
	}{
		{"the repository the choice names wins", autobalance.FlowFilter{Repo: "ACME/Docs"}, "Design", "Design"},
		{"without a repository, name order decides", autobalance.FlowFilter{Workflow: "x@1"}, "Draft", "Draft"},
		{"a repository on the default workflow", autobalance.FlowFilter{Repo: "acme/tools"}, "Ready for a worker", ""},
		{"nothing chosen", autobalance.FlowFilter{}, "Ready for a worker", ""},
	} {
		stops := flowStopsFrom(flows, tc.f)
		if len(stops) == 0 || stops[0].Label != tc.label || stops[0].Column != tc.column {
			t.Errorf("%s: %+v, want %q/%q first", tc.name, stops, tc.label, tc.column)
		}
	}
}

func TestFlowFilterIsKeptForEachAccount(t *testing.T) {
	s, ask := flowFilterServer(t)
	if code, got := ask(http.MethodPut, "", "Rita", `{"repo":"console","author":"hive"}`); code != http.StatusOK || !got.Saved || got.Filter != (autobalance.FlowFilter{Repo: "acme/console", Author: "hive"}) || got.View == nil {
		t.Fatalf("save: %d %+v", code, got)
	}
	s.flow.filters = flowFilterStore{path: s.flow.filters.path} // a restart: the store is read anew
	if _, got := ask(http.MethodGet, "", "rita", ""); !got.Saved || got.Filter.Repo != "acme/console" || got.View == nil {
		t.Errorf("after a restart: %+v", got)
	}
	if _, got := ask(http.MethodGet, "", "ben", ""); got.Saved || got.View != nil {
		t.Errorf("another account: %+v", got)
	}
	if code, _ := ask(http.MethodPut, "", "rita", `{"repo":"acme/console","sort":"age"}`); code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", code)
	}
	// The repository is not watched any more: said, and not used.
	s.statusMu.Lock()
	s.status.Repos = s.status.Repos[1:]
	s.statusMu.Unlock()
	if _, got := ask(http.MethodGet, "", "rita", ""); got.Filter.Repo != "" || len(got.Gone) != 1 || got.Gone[0] != "acme/console" || got.View == nil {
		t.Errorf("a repository that is gone: %+v", got)
	}
}

func TestFlowFilterStoreInMemory(t *testing.T) {
	if flowFilterPath("") != "" || filepath.Base(flowFilterPath("/data/flow-history.json")) != flowFilterFile {
		t.Error("the file stands beside the history, or nowhere")
	}
	st := &flowFilterStore{}
	if err := st.set("rita", autobalance.FlowFilter{For: autobalance.FlowForInternal}); err != nil {
		t.Fatal(err)
	}
	if f, saved := st.get("RITA"); !saved || f.For != autobalance.FlowForInternal {
		t.Errorf("%+v %v", f, saved)
	}
}
