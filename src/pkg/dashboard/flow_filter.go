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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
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
	// Stops are the stages Working opens into, narrowed the same way
	// (hivecommons/hive#28911): a workflow's own columns when one workflow
	// is chosen, the monitor's otherwise.
	Stops []FlowStop `json:"stops,omitempty"`
	// SlowStep is the stop the narrowed card names as the slow one.
	SlowStep *FlowSlowStep `json:"slow_step,omitempty"`
	// Track is what the dots on the track's three steps do.
	Track []FlowTrackStep `json:"track,omitempty"`
	// CameIntoWork is how many items began work in the last hour here.
	CameIntoWork *int `json:"came_into_work,omitempty"`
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
	return flowRecordItems(&StageTrackerResponse{Items: rows, Workflows: stageTrackerWorkflows(s.deps.Config, s.workflowProfileLookup(), s.mergedRepoQualifier())}), true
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

func flowFilterView(s *Server, f autobalance.FlowFilter, items []autobalance.FlowItem, now time.Time) *flowFilteredView {
	h := s.flowHistory()
	from := now.Add(-hourlySeriesBuckets * time.Hour)
	key := func(kind, repo string, number int) string {
		return strings.ToLower(repo) + "/" + kind + "#" + strconv.Itoa(number)
	}
	var opened, merged []autobalance.FlowEvent
	for _, e := range h.OpenedSince(from) {
		opened = append(opened, autobalance.FlowEvent{Key: key("issue", e.Repo, e.Number), Repo: e.Repo, At: e.OpenedAt})
	}
	for _, e := range s.mergedLedger().Since(from, now) {
		merged = append(merged, autobalance.FlowEvent{Key: key("pr", e.Repo, e.Number), Repo: e.Repo, At: e.MergedAt})
	}
	v := autobalance.ViewFlow(f, items, s.flow.record.Lines(now.Add(-flowFilterSpan)), opened, merged, flowStageNames, now)
	out := &flowFilteredView{
		Say: autobalance.SayFlowView(v, flowStageNames), Open: v.Open, Working: v.Working, Produced: v.Produced, Merged: v.Merged, Untold: v.Untold, Began: v.Began,
		Series: flowFilterSeries{Produced: v.ProducedSeries, Open: v.OpenSeries, Working: v.WorkingSeries, Merged: v.MergedSeries},
		Queue:  FlowQueue{Change: v.Change, Arriving: v.Arriving, Leaving: v.Leaving, Stages: flowStageNames},
	}
	for _, hour := range v.Hours {
		out.Queue.Hours = append(out.Queue.Hours, FlowQueueHour{At: hour.At, Counts: hour.Counts})
	}
	out.Stops, out.SlowStep, out.Track, out.CameIntoWork, out.Say = s.flowStopsFiltered(f, items, out.Queue, out.Say, v, now)
	return out
}

// flowStopsFiltered builds the narrowed card's stops, slow step, track and
// the middle step's rate (hivecommons/hive#28911): a workflow's own columns
// when one workflow is chosen, the monitor's otherwise. The sentence gains
// the measured time of the stage it names. say is the sentence SayFlowView
// built; stage is the board column it named.
func (s *Server) flowStopsFiltered(f autobalance.FlowFilter, items []autobalance.FlowItem, queue FlowQueue, say autobalance.FlowSentence, v autobalance.FlowView, now time.Time) ([]FlowStop, *FlowSlowStep, []FlowTrackStep, *int, autobalance.FlowSentence) {
	sets := flowMonitorStops
	if f.Workflow != "" {
		if name, version, ok := strings.Cut(f.Workflow, "@"); ok {
			if p, err := s.workflowProfileLookup()(name, version); err == nil && p != nil {
				sets = workflowStopSets(p)
			}
		}
	}
	var rows []flowStopRow
	for _, it := range items {
		if !it.Working || !f.Match(it.Tags) || it.Stage == "" && it.Number == 0 {
			continue
		}
		rows = append(rows, flowStopRow{key: it.Key, stage: it.Stage, number: it.Number, since: it.StageSince, opened: it.CreatedAt, ref: it.Key})
	}
	var lines []autobalance.FlowLine
	for _, line := range s.flowStayRecord(now) {
		if f.Match(line.FlowTags) {
			lines = append(lines, line)
		}
	}
	read := flowReadStays(lines)
	cfg := flowStopSettings{SlowMin: 3, OldFactor: 6, OldMin: time.Hour}
	if s.deps != nil && s.deps.Config != nil {
		cfg = flowStopSettings{SlowMin: s.deps.Config.StageTrackerFlowSlowMinItems(), OldFactor: s.deps.Config.StageTrackerFlowOldFactor(), OldMin: s.deps.Config.StageTrackerFlowOldMin()}
	}
	stops := flowStops(sets, rows, read, nil, cfg, now)
	// The sentence names the stage that holds the most; give it that stop's
	// measured time, when there is one.
	if most := flowMostMovingStage(v); most != "" {
		for i, set := range sets {
			if slices.Contains(set.stages, most) && i < len(stops) && stops[i].MedianMinutes != nil {
				say.Line = strings.TrimSuffix(say.Line, ".") + ", " + flowMinutesWords(*stops[i].MedianMinutes) + " each."
				break
			}
		}
	}
	slow := flowSlowStep(stops, cfg, nil)
	track := flowTrackSteps(stops, sets, read, rows, queue, now)
	hour := now.Add(-time.Hour)
	n := 0
	for _, at := range read.intoWork {
		if at.After(hour) {
			n++
		}
	}
	working := flowWorkingStagesSlice()
	for _, r := range rows {
		if !r.since.IsZero() && r.since.After(hour) && !read.workedBefore[r.key] && slices.Contains(working, r.stage) {
			n++
		}
	}
	return stops, slow, track, &n, say
}

// flowMostMovingStage is the board column the narrowed card's sentence named:
// the one holding the most of what the hive can move, "" with none in work.
func flowMostMovingStage(v autobalance.FlowView) string {
	most := -1
	for i, n := range v.Moving {
		if n > 0 && (most < 0 || n > v.Moving[most]) {
			most = i
		}
	}
	if most < 0 {
		return ""
	}
	return flowStageNames[most]
}

// flowFilterPath is where the choices are, "" to keep them in memory only.
func flowFilterPath(history string) string {
	if history == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(history), flowFilterFile)
}
