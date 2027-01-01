package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/repoweight"
)

// The Flow card narrowed to a repository, a workflow, for whom the work is and
// who wrote it (hivecommons/hive#28911). The numbers are made in
// pkg/autobalance (ViewFlow); this reads the board, the record and the ledger
// for it, and keeps each account's choice.

const (
	// flowFilterFile keeps the choices, beside the flow history.
	flowFilterFile = "flow-filters.json"
	// flowFilterAccountsMax bounds that file.
	flowFilterAccountsMax = 1000
	flowFilterBodyMax     = 1 << 10
	// flowFilterSpan is how much of the records one answer reads: the day the
	// charts show, and what came before it for the tags.
	flowFilterSpan = 7 * 24 * time.Hour
)

// flowFilterStore is each account's choice; the zero value keeps nothing.
type flowFilterStore struct {
	mu     sync.Mutex
	path   string
	loaded bool
	byUser map[string]autobalance.FlowFilter
}

func (st *flowFilterStore) loadLocked() {
	if st.loaded {
		return
	}
	st.loaded, st.byUser = true, map[string]autobalance.FlowFilter{}
	if st.path == "" {
		return
	}
	data, err := os.ReadFile(st.path)
	if err == nil {
		err = json.Unmarshal(data, &st.byUser)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) || st.byUser == nil {
		st.byUser = map[string]autobalance.FlowFilter{}
	}
}

func (st *flowFilterStore) get(user string) (f autobalance.FlowFilter, saved bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.loadLocked()
	f, saved = st.byUser[strings.ToLower(user)]
	return f, saved
}

func (st *flowFilterStore) set(user string, f autobalance.FlowFilter) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.loadLocked()
	user = strings.ToLower(user)
	if _, known := st.byUser[user]; !known && len(st.byUser) >= flowFilterAccountsMax {
		return fmt.Errorf("the hive keeps the filters of %d accounts at most", flowFilterAccountsMax)
	}
	st.byUser[user] = f
	if st.path == "" {
		return nil
	}
	data, err := json.Marshal(st.byUser)
	if err != nil {
		return err
	}
	return writeFileAtomicUnique(st.path, data)
}

// flowFilterOptions are the choices worth showing: a workflow filter with one
// workflow, or an end-user filter in a hive that has none, chooses nothing.
type flowFilterOptions struct {
	Workflows []string `json:"workflows"`
	EndUsers  bool     `json:"end_users"`
}

// flowFilterSeries are the small charts, by clock hour, newest last. A null is
// an hour that is not known.
type flowFilterSeries struct {
	Produced []*int `json:"produced"`
	Open     []*int `json:"open"`
	Working  []*int `json:"working"`
	Merged   []*int `json:"merged"`
}

// flowFiltered is the answer of /api/stage-tracker/flow. The numbers are absent
// without a filter: the card then reads /api/stage-tracker.
type flowFiltered struct {
	Filter autobalance.FlowFilter `json:"filter"`
	// Saved is true once the account has chosen, "All" included.
	Saved bool `json:"saved"`
	// Gone names a saved repository or workflow the hive has no longer. It is
	// left out of Filter.
	Gone        []string          `json:"gone,omitempty"`
	Options     flowFilterOptions `json:"options"`
	GeneratedAt time.Time         `json:"generated_at"`
	View        *flowFilteredView `json:"view,omitempty"`
	// Stages are the stages Working opens into, with a choice or without.
	Stages autobalance.FlowStagesView `json:"stages"`
	// Usual is what the four figures are compared with.
	Usual flowUsualView `json:"usual"`
}

type flowUsualView struct {
	Produced autobalance.FlowUsualNow `json:"produced"`
	Open     autobalance.FlowUsualNow `json:"open"`
	Working  autobalance.FlowUsualNow `json:"working"`
	Merged   autobalance.FlowUsualNow `json:"merged"`
	// At is when it was worked out, once an hour.
	At time.Time `json:"at"`
}

type flowFilteredView struct {
	Say      autobalance.FlowSentence `json:"say"`
	Open     int                      `json:"open"`
	Working  int                      `json:"working"`
	Produced *int                     `json:"produced"` // null when not known
	Merged   *int                     `json:"merged"`
	Untold   int                      `json:"untold,omitempty"`
	Series   flowFilterSeries         `json:"series"`
	Queue    FlowQueue                `json:"queue"`
	// Began is when the record the past is split with was started.
	Began time.Time `json:"began,omitzero"`
}

// flowFilterHandler answers GET, narrowed by the query or, without one, by what
// the account saved, and PUT, which saves the account's choice first.
func flowFilterHandler(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		store, user := flowFilters(s), requestUser(r)
		chosen, saved := store.get(user)
		explicit := false
		if r.Method == http.MethodPut {
			chosen, explicit = autobalance.FlowFilter{}, true
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, flowFilterBodyMax))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&chosen); err != nil {
				jsonError(w, "invalid body: want repo, workflow, for and author", http.StatusBadRequest)
				return
			}
		} else if q := r.URL.Query(); q.Has("repo") || q.Has("workflow") || q.Has("for") || q.Has("author") {
			chosen, explicit = autobalance.FlowFilter{Repo: q.Get("repo"), Workflow: q.Get("workflow"), For: q.Get("for"), Author: q.Get("author")}, true
		}
		if !chosen.Valid() {
			jsonError(w, "for is end-user or internal, and author is hive or contributor", http.StatusBadRequest)
			return
		}
		now := time.Now().UTC()
		items, ok := flowFilterItems(s, now)
		if !ok {
			jsonError(w, "the hive has not read the repositories yet", http.StatusServiceUnavailable)
			return
		}
		out := flowFiltered{Saved: saved, GeneratedAt: now, Options: flowFilterChoices(items)}
		repo, repoOK := flowFilterRepo(s, chosen.Repo)
		workflowOK := chosen.Workflow == "" || slices.Contains(out.Options.Workflows, chosen.Workflow)
		if explicit && !repoOK {
			jsonError(w, "this hive does not watch "+chosen.Repo, http.StatusNotFound)
			return
		}
		if explicit && !workflowOK {
			jsonError(w, "no repository of this hive uses the workflow "+chosen.Workflow, http.StatusBadRequest)
			return
		}
		if !repoOK {
			out.Gone = append(out.Gone, chosen.Repo)
		}
		if !workflowOK {
			out.Gone, chosen.Workflow = append(out.Gone, chosen.Workflow), ""
		}
		chosen.Repo = repo
		if r.Method == http.MethodPut {
			if err := store.set(user, chosen); err != nil {
				jsonError(w, "not saved: "+err.Error(), http.StatusInternalServerError)
				return
			}
			out.Saved = true
		}
		out.Filter = chosen
		if chosen != (autobalance.FlowFilter{}) {
			out.View = flowFilterView(s, chosen, items, now)
		}
		out.Stages, out.Usual = flowStageView(s, chosen, items, now)
		jsonResponse(w, out)
	}
}

// flowFilters opens the store where the flow history is.
func flowFilters(s *Server) *flowFilterStore {
	s.flowHistory() // sets the path
	return &s.flow.filters
}

// flowFilterItems are the items of the board the page shows, as the record
// keeps them.
func flowFilterItems(s *Server, now time.Time) ([]autobalance.FlowItem, bool) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return nil, false
	}
	if body, _, _, _ := s.stageTrackerPayload(status, now); body == nil {
		return nil, false
	}
	s.stageTrackerCacheMu.Lock()
	rows := s.stageTrackerCache.items
	s.stageTrackerCacheMu.Unlock()
	items := flowRecordItems(&StageTrackerResponse{Items: rows, Workflows: stageTrackerWorkflows(s.deps.Config, s.workflowProfileLookup(), s.mergedRepoQualifier())})
	return flowMarkReported(items, rows, now), true
}

func flowFilterChoices(items []autobalance.FlowItem) flowFilterOptions {
	out := flowFilterOptions{Workflows: []string{}}
	for _, it := range items {
		if !slices.Contains(out.Workflows, it.Tags.Workflow) {
			out.Workflows = append(out.Workflows, it.Tags.Workflow)
		}
		out.EndUsers = out.EndUsers || it.Tags.EndUser
	}
	slices.Sort(out.Workflows)
	return out
}

// flowFilterRepo finds a watched repository by its name, with or without the
// organization. "" is all of them.
func flowFilterRepo(s *Server, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", true
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	qualify := s.mergedRepoQualifier()
	want := qualify(name)
	if status != nil {
		for _, repo := range status.Repos {
			full := qualify(overviewRepoName(repo))
			if strings.EqualFold(full, want) || strings.EqualFold(full[strings.LastIndex(full, "/")+1:], name) {
				return full, true
			}
		}
	}
	return "", false
}

func flowMergedEvents(s *Server, from, now time.Time) []autobalance.FlowEvent {
	var out []autobalance.FlowEvent
	for _, e := range s.mergedLedger().Since(from, now) {
		out = append(out, autobalance.FlowEvent{Key: flowRecordKey("pr", e.Repo, e.Number), Repo: e.Repo, At: e.MergedAt})
	}
	return out
}

func flowFilterView(s *Server, f autobalance.FlowFilter, items []autobalance.FlowItem, now time.Time) *flowFilteredView {
	h := s.flowHistory()
	from := now.Add(-hourlySeriesBuckets * time.Hour)
	var opened []autobalance.FlowEvent
	for _, e := range h.OpenedSince(from) {
		opened = append(opened, autobalance.FlowEvent{Key: flowRecordKey("issue", e.Repo, e.Number), Repo: e.Repo, At: e.OpenedAt})
	}
	merged := flowMergedEvents(s, from, now)
	v := autobalance.ViewFlow(f, items, s.flow.record.Lines(now.Add(-flowFilterSpan)), opened, merged, flowStageNames, now)
	out := &flowFilteredView{
		Say: autobalance.SayFlowView(v, flowStageNames), Open: v.Open, Working: v.Working, Produced: v.Produced, Merged: v.Merged, Untold: v.Untold, Began: v.Began,
		Series: flowFilterSeries{Produced: v.ProducedSeries, Open: v.OpenSeries, Working: v.WorkingSeries, Merged: v.MergedSeries},
		Queue:  FlowQueue{Change: v.Change, Arriving: v.Arriving, Leaving: v.Leaving, Stages: flowStageNames},
	}
	for _, hour := range v.Hours {
		out.Queue.Hours = append(out.Queue.Hours, FlowQueueHour{At: hour.At, Counts: hour.Counts})
	}
	return out
}

// flowFilterPath is where the choices are, "" to keep them in memory only.
func flowFilterPath(history string) string {
	if history == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(history), flowFilterFile)
}

// flowMonitorStops are the stages where no workflow of its own is chosen: the
// activity monitor's columns that hold work the hive can move.
var flowMonitorStops = []autobalance.FlowStop{
	{Label: "Ready for a worker", Stages: []string{simpleStageActionable}},
	{Label: "Being worked on", Stages: []string{simpleStageClaimed, simpleStagePR}},
	{Label: flowStopCI, Stages: []string{simpleStageCI}},
	{Label: flowStopReview, Stages: []string{simpleStageReview}},
	{Label: flowStopMerging, Stages: []string{simpleStageMerge}},
}

const (
	flowStopCI      = "CI"
	flowStopReview  = "Review"
	flowStopMerging = "Merging"

	// flowUsualEvery is how long the usual times stand: 30 days of record move
	// slowly, and reading them takes a while.
	flowUsualEvery = time.Hour
	// flowUsualKept bounds how many choices have theirs in memory.
	flowUsualKept = 64
)

// flowUsualCache is the usual times of the choices asked for lately. The slow
// read runs outside the lock, and callers asking for the same choice while it
// runs share that one reading, as the evidence bundles do.
type flowUsualCache struct {
	mu       sync.Mutex
	times    map[string]flowUsualTimes
	inflight map[string]*flowUsualCall
}

type flowUsualTimes struct {
	at, from time.Time
	usual    []*autobalance.FlowTime
	figures  autobalance.FlowUsuals
}

// flowUsualCall is one reading in flight; done is closed once t stands.
type flowUsualCall struct {
	done chan struct{}
	t    flowUsualTimes
}

func (c *flowUsualCache) get(key string, now time.Time, read func() flowUsualTimes) flowUsualTimes {
	c.mu.Lock()
	if t, ok := c.times[key]; ok && now.Sub(t.at) < flowUsualEvery {
		c.mu.Unlock()
		return t
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.t
	}
	if c.inflight == nil {
		c.inflight = map[string]*flowUsualCall{}
	}
	call := &flowUsualCall{done: make(chan struct{})}
	c.inflight[key] = call
	if c.times == nil || len(c.times) >= flowUsualKept {
		c.times = map[string]flowUsualTimes{}
	}
	c.mu.Unlock()

	t := read()
	t.at = now

	c.mu.Lock()
	c.times[key] = t
	delete(c.inflight, key)
	c.mu.Unlock()
	call.t = t
	close(call.done)
	return t
}

// flowStopsFor are the stages of a choice. A workflow of its own has its own
// columns, chosen itself or by a repository bound to it.
func flowStopsFor(s *Server, f autobalance.FlowFilter) []autobalance.FlowStop {
	flows := stageTrackerWorkflows(s.deps.Config, s.workflowProfileLookup(), s.mergedRepoQualifier())
	if flows == nil {
		return flowMonitorStops
	}
	return flowStopsFrom(flows, f)
}

// flowStopsFrom picks the columns a choice opens. The repository the choice
// names comes first, then the rest that carry the chosen workflow in name
// order, so the same choice always opens the same columns however the
// repositories happen to be walked.
func flowStopsFrom(flows *StageTrackerWorkflows, f autobalance.FlowFilter) []autobalance.FlowStop {
	repos := make([]string, 0, len(flows.Repos))
	for repo := range flows.Repos {
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	var named, shared []string
	for _, repo := range repos {
		w := flows.Repos[repo]
		if w.Error != "" || w.Hash == flows.Default.Hash {
			continue
		}
		switch {
		case strings.EqualFold(repo, f.Repo):
			named = append(named, repo)
		case f.Workflow != "" && f.Workflow == w.Name+"@"+w.Version:
			shared = append(shared, repo)
		}
	}
	for _, repo := range append(named, shared...) {
		if stops := flowWorkflowStops(flows.Repos[repo]); len(stops) > 0 {
			return stops
		}
	}
	return flowMonitorStops
}

// flowWorkflowStops are a workflow's columns with work in them: not the last
// one, where nothing is left to do.
func flowWorkflowStops(w StageTrackerWorkflow) []autobalance.FlowStop {
	var out []autobalance.FlowStop
	for _, c := range w.Columns {
		if !c.Terminal && len(c.Numbers) > 0 {
			out = append(out, autobalance.FlowStop{Label: c.Label, Column: c.Label})
		}
	}
	return out
}

func flowStageView(s *Server, f autobalance.FlowFilter, items []autobalance.FlowItem, now time.Time) (autobalance.FlowStagesView, flowUsualView) {
	s.flowHistory() // opens the record
	stops, set := flowStopsFor(s, f), s.deps.Config.Governor.FlowStages()
	rules := autobalance.FlowStageRules{SlowMinItems: set.SlowMinItems, OldTimes: set.OldTimesUsual, OldMin: time.Duration(set.OldMinMinutes) * time.Minute, UsualMinDays: set.UsualMinDays}
	key := fmt.Sprintf("%+v %+v %d", f, stops, rules.UsualMinDays)
	long := s.flow.usual.get(key, now, func() flowUsualTimes {
		since := now.Add(-autobalance.FlowRecordRetention)
		lines := s.flow.record.Lines(since)
		usual, from := autobalance.UsualFlowTimes(f, stops, lines, rules, now)
		return flowUsualTimes{usual: usual, from: from, figures: autobalance.UsualFlow(f, stops, lines, flowMergedEvents(s, since, now), rules.UsualMinDays, now)}
	})
	v := autobalance.ViewFlowStages(f, stops, items, s.flow.record.Standing(), s.flow.record.Lines(now.Add(-flowStageSpan)), long.usual, flowGivenTimes(s, f), rules, now)
	v.UsualFrom = long.from
	if s.flow.record.Silent(now) {
		for i := range v.Stages {
			v.Stages[i].In, v.Stages[i].Out = nil, nil
		}
	}
	if v.Age != nil {
		age := long.figures.Age.Current(now)
		v.Age.Usual = &age
	}
	for i := range v.Stages {
		st := &v.Stages[i]
		if u := long.figures.Stops[i].Current(now); u.Value != nil {
			st.UsualCount = &u
		}
		if st.Age != nil {
			age := long.figures.StopAges[i].Current(now)
			st.Age.Usual = &age
		}
		if st.StandingCount > 0 {
			standing := long.figures.Standing[i].Current(now)
			st.UsualStanding = &standing
		}
	}
	// The split of a change's time in checks takes the per-job wait's place
	// where Buzzsaw reports it; without it the stop keeps to a job's wait.
	if c := flowCISplit(s, now); c != nil && (f.Repo == "" || strings.EqualFold(f.Repo, c.Repo)) {
		for i := range v.Stages {
			if v.Stages[i].Label == flowStopCI {
				v.Stages[i].CISplit = c
			}
		}
	} else if w := flowRunnerWait(s, now); w != nil && (f.Repo == "" || strings.EqualFold(f.Repo, w.Repo)) {
		for i := range v.Stages {
			if v.Stages[i].Label == flowStopCI {
				v.Stages[i].RunnerWait = w
			}
		}
	}
	u := long.figures
	return v, flowUsualView{Produced: u.Produced.At(now), Open: u.Open.At(now), Working: u.Working.At(now), Merged: u.Merged.At(now), At: long.at}
}

// flowStageSpan is how much of the record the last day's times need: a stay may
// be made of parts that ended before it.
const flowStageSpan = 3 * 24 * time.Hour

// flowGivenTimes are Buzzsaw's, from the runs themselves, for the one
// repository it measures. They cannot be split by author or end user.
func flowGivenTimes(s *Server, f autobalance.FlowFilter) map[string]autobalance.FlowTime {
	if f.Repo == "" || f != (autobalance.FlowFilter{Repo: f.Repo}) {
		return nil
	}
	panel, readAt := s.buzzsaw.last()
	measured := readBuzzsawStages(panel, readAt)
	if flowBuzzsawStale(readAt, time.Now()) || !strings.EqualFold(measured.repo, f.Repo) {
		return nil
	}
	out := map[string]autobalance.FlowTime{}
	for label, st := range map[string]*repoweight.Stage{flowStopCI: measured.checks, flowStopReview: measured.review} {
		if st != nil {
			out[label] = autobalance.FlowTime{Minutes: st.Minutes, Samples: st.Samples, WindowHours: flowHours(st), Record: st.Record + "'s records of " + f.Repo}
		}
	}
	return out
}
