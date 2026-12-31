package dashboard

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// The flow history is what the Activity monitor's title bar needs beside the
// merged ledger to show Produced, Moving and Merged (hivecommons/hive#28085):
// when each issue was opened, and how many rows were moving over the last
// day. Merges are never counted here: they stay the merged ledger's.
//
// Issues come from what the hive already reads, one entry per issue, dated by
// GitHub's created_at: the published snapshot's open issues, a webhook's
// re-read, and the closed sweep's list (an issue opened and closed between two
// snapshots). Moving is the health line's own count (askpolicy.Health.Moving),
// sampled when the tracker is built; the background sweeps build it with
// nobody watching. The file sits beside the merged ledger, so the lines
// survive a restart.

// flowHistoryPath is where the history persists; tests point it elsewhere.
var flowHistoryPath = "/data/flow-history.json"

// flowRecordDir is the long record's directory, beside the history.
const flowRecordDir = "flow-record"

const (
	flowHistoryVersion = 1
	// flowHistoryRetention is how long an opened issue and a sample stay in
	// the file: longer than the day the lines draw and the widest window.
	flowHistoryRetention = 48 * time.Hour
	// flowSeriesSpan is how far back the lines reach: the merge series' span.
	flowSeriesSpan = hourlySeriesBuckets * time.Hour
	// flowMovingSampleInterval is the least time between two Moving samples.
	flowMovingSampleInterval = 15 * time.Minute
	// flowProducedAheadRatio and flowProducedAheadMin are how far opened
	// issues must be ahead of merges over the sustained hours: at least this
	// many times as many, and at least this many more.
	flowProducedAheadRatio = 2
	flowProducedAheadMin   = 10
	// flowMovingHigh is how many moving rows ought to end in merges, and
	// flowMergedNearZero the most merges in the window that count as none.
	flowMovingHigh     = 10
	flowMergedNearZero = 1

	// FlowAttentionProducedAhead: every sustained hour opened more issues
	// than it merged, and the total is well ahead.
	FlowAttentionProducedAhead = "produced-ahead"
	// FlowAttentionMergesStalled: many rows moved for the whole window and
	// almost nothing merged.
	FlowAttentionMergesStalled = "merges-stalled"
)

// StageTrackerFlow is the `flow` block of /api/stage-tracker. The Moving
// number is not repeated: it is health.moving. Nor is the merge line: it is
// merged.velocity_series.
type StageTrackerFlow struct {
	// WindowMinutes is the window Produced and Merged are counted over
	// (dashboard.stage_tracker.flow_window_m).
	WindowMinutes int `json:"window_minutes"`
	// Produced counts issues opened in the window, whatever became of them.
	Produced int `json:"produced"`
	// Merged counts the merged ledger's entries in the window.
	Merged int `json:"merged"`
	// ProducedSeries is issues opened per hour, newest last.
	ProducedSeries []float64 `json:"produced_series"`
	// MovingSeries is the Moving samples of the last day, oldest first.
	MovingSeries []float64 `json:"moving_series,omitempty"`
	// Attention names what is off, "" when nothing is.
	Attention string `json:"attention,omitempty"`
	// SustainedHours is how long Produced must run ahead
	// (dashboard.stage_tracker.flow_sustained_h).
	SustainedHours int `json:"sustained_hours"`
	// Control is what the Flow panel shows: the readings, the targets and the
	// advice (flow_balance.go).
	Control *StageTrackerFlowControl `json:"control,omitempty"`
}

// Who opened an issue, as far as the hive knows. A producer working under a
// person's account is known by the turn that named the issue.
const (
	flowByProducer = "producer"
	flowByPerson   = "person"
)

type flowOpenedIssue struct {
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	OpenedAt time.Time `json:"opened_at"`
	By       string    `json:"by,omitempty"` // flowByProducer, flowByPerson, or "" while not known
}

// flowMovingSample is one reading of the board. Open and Person are nil in a
// sample written before they were kept.
type flowMovingSample struct {
	At     time.Time `json:"at"`
	Moving int       `json:"moving"`
	Open   *int      `json:"open,omitempty"`
	Person *int      `json:"person,omitempty"`
	// In and Out are how many items came into and left the open set since the
	// sample before (flow_queue.go); nil when that is not known. Stages is how
	// many rows stood at each stage.
	In     *int           `json:"in,omitempty"`
	Out    *int           `json:"out,omitempty"`
	Stages map[string]int `json:"stages,omitempty"`
}

type flowHistoryFile struct {
	Version int                `json:"version"`
	Issues  []flowOpenedIssue  `json:"issues"`
	Moving  []flowMovingSample `json:"moving"`
	Queue   *flowOpenSet       `json:"queue,omitempty"`
}

// flowHistory is the persistent record; use newFlowHistory.
type flowHistory struct {
	mu     sync.Mutex
	path   string
	issues []flowOpenedIssue // oldest first
	seen   map[string]bool
	moving []flowMovingSample // oldest first
	queue  *flowOpenSet       // nil until a complete board was read
}

// newFlowHistory loads the history at path ("" keeps it in memory only).
func newFlowHistory(path string) *flowHistory {
	h := &flowHistory{path: path, seen: map[string]bool{}}
	if path == "" {
		return h
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("flow history unreadable; starting empty", "error", err)
		}
		return h
	}
	var f flowHistoryFile
	if err := json.Unmarshal(data, &f); err != nil {
		slog.Warn("flow history unreadable; starting empty", "error", err)
		return h
	}
	for _, e := range f.Issues {
		h.addLocked(e)
	}
	h.moving, h.queue = f.Moving, f.Queue
	h.sortLocked()
	return h
}

func (h *flowHistory) addLocked(e flowOpenedIssue) bool {
	key := mergedLedgerKey(e.Repo, e.Number)
	if e.Repo == "" || e.Number <= 0 || e.OpenedAt.IsZero() || h.seen[key] {
		return false
	}
	h.seen[key] = true
	h.issues = append(h.issues, e)
	return true
}

func (h *flowHistory) sortLocked() {
	sort.SliceStable(h.issues, func(i, j int) bool { return h.issues[i].OpenedAt.Before(h.issues[j].OpenedAt) })
	sort.SliceStable(h.moving, func(i, j int) bool { return h.moving[i].At.Before(h.moving[j].At) })
}

// RecordOpened adds the issues not yet known that were opened within the
// retention, and reports how many were new.
func (h *flowHistory) RecordOpened(issues []flowOpenedIssue, now time.Time) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	cutoff := now.Add(-flowHistoryRetention)
	added, learned := 0, false
	for _, e := range issues {
		if e.OpenedAt.Before(cutoff) {
			continue
		}
		e.OpenedAt = e.OpenedAt.UTC()
		if h.addLocked(e) {
			added++
		} else if e.By != "" {
			learned = h.noteByLocked(mergedLedgerKey(e.Repo, e.Number), e.By) || learned
		}
	}
	if added > 0 || learned {
		h.settleLocked(now)
	}
	return added
}

// noteByLocked records who opened a known issue. What a producer's turn named
// stays the producer's, whoever's account it used.
func (h *flowHistory) noteByLocked(key, by string) bool {
	for i := len(h.issues) - 1; i >= 0; i-- {
		if e := &h.issues[i]; mergedLedgerKey(e.Repo, e.Number) == key {
			if e.By == by || e.By == flowByProducer {
				return false
			}
			e.By = by
			return true
		}
	}
	return false
}

// NoteProducerTurns marks the issues the producers' own turns named.
func (h *flowHistory) NoteProducerTurns(turns []roleTurnRecord, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	learned := false
	for _, turn := range turns {
		for _, ref := range turn.Issues {
			if repo, number, ok := splitRoleTurnRef(ref); ok && h.seen[mergedLedgerKey(repo, number)] {
				learned = h.noteByLocked(mergedLedgerKey(repo, number), flowByProducer) || learned
			}
		}
	}
	if learned {
		h.settleLocked(now)
	}
}

// OpenedBy counts the issues opened since, by who opened them.
func (h *flowHistory) OpenedBy(since, now time.Time) (producers, people, unknown int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	latest := now.Add(eventClockSkew)
	for _, e := range h.issues {
		if e.OpenedAt.Before(since) || e.OpenedAt.After(latest) {
			continue
		}
		switch e.By {
		case flowByProducer:
			producers++
		case flowByPerson:
			people++
		default:
			unknown++
		}
	}
	return producers, people, unknown
}

// Sample keeps one reading of the board per flowMovingSampleInterval.
func (h *flowHistory) Sample(sample flowMovingSample, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.moving); n > 0 && now.Sub(h.moving[n-1].At) < flowMovingSampleInterval {
		return false
	}
	sample.At = now.UTC()
	if sample.Stages != nil {
		// Only a complete board says what came and went.
		sample.In, sample.Out = h.queue.take()
	}
	h.moving = append(h.moving, sample)
	h.settleLocked(now)
	return true
}

// settleLocked sorts, drops what is past the retention and writes the file.
func (h *flowHistory) settleLocked(now time.Time) {
	h.sortLocked()
	cutoff := now.Add(-flowHistoryRetention)
	drop := 0
	for drop < len(h.issues) && h.issues[drop].OpenedAt.Before(cutoff) {
		delete(h.seen, mergedLedgerKey(h.issues[drop].Repo, h.issues[drop].Number))
		drop++
	}
	h.issues = append([]flowOpenedIssue(nil), h.issues[drop:]...)
	drop = 0
	for drop < len(h.moving) && h.moving[drop].At.Before(cutoff) {
		drop++
	}
	h.moving = append([]flowMovingSample(nil), h.moving[drop:]...)
	if h.path == "" {
		return
	}
	data, err := json.Marshal(flowHistoryFile{Version: flowHistoryVersion, Issues: h.issues, Moving: h.moving, Queue: h.queue})
	if err == nil {
		err = writeFileAtomicUnique(h.path, data)
	}
	if err != nil {
		slog.Error("flow history write failed", "error", err)
	}
}

// Produced counts the issues opened in the window ending at now, with the
// edges the merge velocity uses, and the hourly series behind the line.
func (h *flowHistory) Produced(now time.Time, window time.Duration) (int, []float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	since, latest := now.Add(-window), now.Add(eventClockSkew)
	count := 0
	for _, e := range h.issues {
		if !e.OpenedAt.Before(since) && !e.OpenedAt.After(latest) {
			count++
		}
	}
	series, _ := hourlyEventSeries(len(h.issues), func(i int) time.Time { return h.issues[i].OpenedAt }, now)
	return count, series
}

// MovingSince lists the samples taken at or after since, oldest first.
func (h *flowHistory) MovingSince(since time.Time) []flowMovingSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := sort.Search(len(h.moving), func(i int) bool { return !h.moving[i].At.Before(since) })
	return append([]flowMovingSample(nil), h.moving[i:]...)
}

// flowHistoryOnce is the server's sampled history and the guard that loads the
// flow history once.
type flowHistoryOnce struct {
	once    sync.Once
	history *flowHistory
	// record is the long record the Flow card is narrowed with
	// (hivecommons/hive#28911).
	record *autobalance.FlowRecorder
	// agentScale is the left menu's history of how many workers each agent
	// had. It is a day of samples kept beside the merged ledger too.
	agentScale collect.AgentScaleRecorder

	// The last cadence change found, and when the audit files were last read
	// for one (flowLastCadenceChange).
	cadenceMu      sync.Mutex
	cadenceReadAt  time.Time
	cadenceChanged time.Time
}

// flowHistory returns the server's flow history, loading it on first use:
// the file under /data when that volume exists, memory only otherwise.
func (s *Server) flowHistory() *flowHistory {
	s.flow.once.Do(func() {
		path := flowHistoryPath
		if _, err := os.Stat(filepath.Dir(path)); err != nil {
			path = ""
		}
		s.flow.history = newFlowHistory(path)
		dir := ""
		if path != "" {
			dir = filepath.Join(filepath.Dir(path), flowRecordDir)
		}
		s.flow.record = autobalance.OpenFlowRecorder(dir)
	})
	return s.flow.history
}

// recordOpenedSnapshots records the issues among webhook / sweep snapshots,
// open or closed: an issue closed within the hour was still produced.
func (s *Server) recordOpenedSnapshots(snaps []github.WebhookItemSnapshot) {
	if s == nil {
		return
	}
	var opened []flowOpenedIssue
	qualify := s.mergedRepoQualifier()
	for _, snap := range snaps {
		if !snap.IsPR && !snap.CreatedAt.IsZero() {
			opened = append(opened, flowOpenedIssue{Repo: qualify(snap.Repo), Number: snap.Number, OpenedAt: snap.CreatedAt})
		}
	}
	if len(opened) > 0 {
		s.flowHistory().RecordOpened(opened, mergedLedgerNow())
	}
}

// recordOpenedStatus records the open issues of a published snapshot.
func (s *Server) recordOpenedStatus(status *StatusPayload, now time.Time) {
	org := ""
	if s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	var opened []flowOpenedIssue
	for _, repo := range status.Repos {
		name := overviewRepoName(repo)
		if !strings.Contains(name, "/") && org != "" {
			// The name mergedRepoQualifier gives the same issue's snapshot.
			name = org + "/" + name
		}
		for _, it := range repoOpenItems(repo) {
			if it.Kind != "issue" {
				continue
			}
			at, human := it.Issue.CreatedAt, it.Issue.AuthorIsHuman
			if it.Sidelined {
				at, human = it.WorkIssue.CreatedAt, it.WorkIssue.AuthorIsHuman
			}
			by := flowByProducer
			if human {
				by = flowByPerson
			}
			opened = append(opened, flowOpenedIssue{Repo: name, Number: it.Number, OpenedAt: at, By: by})
		}
	}
	s.flowHistory().RecordOpened(opened, now)
}

// stageTrackerFlow records what this build saw and answers the flow block.
// Moving is not sampled while the board still shows the snapshot of before a
// restart, nor when the one rule is off and there is no health count.
func (s *Server) stageTrackerFlow(resp *StageTrackerResponse, status *StatusPayload, now time.Time) *StageTrackerFlow {
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	window, sustained := cfg.StageTrackerFlowWindow(), cfg.StageTrackerFlowSustainedHours()
	h := s.flowHistory()
	s.recordOpenedStatus(status, now)
	h.NoteProducerTurns(s.roleTurns().list(), now)
	if resp.Health != nil && resp.freshness.restoredAt.IsZero() {
		open, person := resp.OpenIssues+resp.OpenPRs, stageTrackerYourTurnCount(resp)
		sample := flowMovingSample{Moving: resp.Health.Moving, Open: &open, Person: &person}
		if resp.OpenCountsStaleReason == "" {
			h.NoteOpen(flowOpenKeys(resp.Items), now)
			sample.Stages = flowStageCounts(resp.Items)
			s.flow.record.Observe(flowRecordItems(resp), now)
		}
		h.Sample(sample, now)
	}
	out := &StageTrackerFlow{WindowMinutes: int(window / time.Minute), SustainedHours: sustained,
		Merged: len(s.mergedLedger().Since(now.Add(-window), now))}
	out.Produced, out.ProducedSeries = h.Produced(now, window)
	samples := h.MovingSince(now.Add(-flowSeriesSpan))
	for _, sample := range samples {
		out.MovingSeries = append(out.MovingSeries, float64(sample.Moving))
	}
	switch {
	case resp.Health != nil && out.Merged <= flowMergedNearZero && flowMovingStayedHigh(samples, resp.Health.Moving, now, window):
		out.Attention = FlowAttentionMergesStalled
	case flowProducedAhead(out.ProducedSeries, resp.Merged.VelocitySeries, sustained):
		out.Attention = FlowAttentionProducedAhead
	}
	if cfg != nil {
		out.Control = s.flowControl(resp, status, samples, now)
	}
	return out
}

// flowProducedAhead reports whether each of the last hours opened more than
// it merged, and together well more.
func flowProducedAhead(produced, merged []float64, hours int) bool {
	if hours <= 0 || len(produced) < hours || len(merged) < hours {
		return false
	}
	var p, m float64
	for i := 1; i <= hours; i++ {
		opened, landed := produced[len(produced)-i], merged[len(merged)-i]
		if opened <= landed {
			return false
		}
		p, m = p+opened, m+landed
	}
	return p >= flowProducedAheadRatio*m && p-m >= flowProducedAheadMin
}

// flowMovingStayedHigh reports whether many rows moved through the whole
// window: the count now and every sample in it, with one near its start.
func flowMovingStayedHigh(samples []flowMovingSample, moving int, now time.Time, window time.Duration) bool {
	start := now.Add(-window)
	i := sort.Search(len(samples), func(i int) bool { return !samples[i].At.Before(start) })
	if moving < flowMovingHigh || i == len(samples) || samples[i].At.After(start.Add(flowMovingSampleInterval)) {
		return false
	}
	for _, sample := range samples[i:] {
		if sample.Moving < flowMovingHigh {
			return false
		}
	}
	return true
}

// hourlySeriesBuckets is the number of one-hour buckets a history line of the
// Activity monitor draws, and eventClockSkew how far ahead of this clock an
// event may be dated and still count.
const (
	hourlySeriesBuckets = 24
	eventClockSkew      = time.Minute
)

// hourlyEventSeries counts n dated events per hour over the last
// hourlySeriesBuckets hours, newest last; found is false when none fall in it.
func hourlyEventSeries(n int, at func(int) time.Time, now time.Time) (buckets []float64, found bool) {
	buckets = make([]float64, hourlySeriesBuckets)
	since, latest := now.Add(-hourlySeriesBuckets*time.Hour), now.Add(eventClockSkew)
	for i := range n {
		t := at(i)
		if t.Before(since) || t.After(latest) {
			continue
		}
		found = true
		if hour := int(now.Sub(t).Hours()); hour < hourlySeriesBuckets {
			buckets[hourlySeriesBuckets-1-hour]++
		}
	}
	return buckets, found
}

// Whether the open work grows or shrinks, for the Flow panel
// (hivecommons/hive#28887): what comes in and what leaves per hour, and how
// many rows stand at each stage.
//
// Both sides are read from one thing, the set of open items on the board: an
// item that was not in it before came in (opened or reopened), one that is gone
// left (merged or closed). So they always add up to the change in the open
// count, on any forge. An item that comes and goes between two readings is not
// seen. The set is kept in the flow history's file, so a restart loses nothing.
// Nothing is filled in for the time before the first reading, or for a gap.

// flowQueueGapMax is the longest silence after which what came and went can
// still be dated. After a longer one the hour is not known.
const flowQueueGapMax = 3 * flowMovingSampleInterval

// flowQueueHourSlack is how much older than an hour the reading compared with
// may be for "in the last hour" to be true.
const flowQueueHourSlack = 2 * flowMovingSampleInterval

// flowStageNames are the stages of the bands, in the order the activity monitor
// has its columns.
var flowStageNames = []string{simpleStageOpen, simpleStageActionable, simpleStageClaimed, simpleStagePR, simpleStageCI, simpleStageReview, simpleStageMerge}

// flowOpenSet is the open items at the last reading, and what came and went
// since the last sample.
type flowOpenSet struct {
	At   time.Time `json:"at"`
	Open []string  `json:"open"` // sorted
	In   int       `json:"in"`
	Out  int       `json:"out"`
	// Unknown is set when In and Out do not cover the time since the last
	// sample: the first reading ever, or a gap.
	Unknown bool `json:"unknown,omitempty"`
}

// take returns what came and went since the last call; nil when not known.
func (q *flowOpenSet) take() (in, out *int) {
	if q == nil {
		return nil, nil
	}
	if !q.Unknown {
		cameIn, left := q.In, q.Out
		in, out = &cameIn, &left
	}
	q.In, q.Out, q.Unknown = 0, 0, false
	return in, out
}

// NoteOpen compares the open items with the last reading. Give it a complete
// board only: a repository that could not be read would look closed.
func (h *flowHistory) NoteOpen(keys []string, now time.Time) {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	h.mu.Lock()
	defer h.mu.Unlock()
	last := h.queue
	if last == nil || now.Sub(last.At) > flowQueueGapMax || now.Before(last.At) {
		h.queue = &flowOpenSet{At: now.UTC(), Open: keys, Unknown: true}
		return
	}
	next := &flowOpenSet{At: now.UTC(), Open: keys, In: last.In, Out: last.Out, Unknown: last.Unknown}
	for _, k := range keys {
		if _, found := slices.BinarySearch(last.Open, k); !found {
			next.In++
		}
	}
	for _, k := range last.Open {
		if _, found := slices.BinarySearch(keys, k); !found {
			next.Out++
		}
	}
	h.queue = next
}

// flowOpenKeys names every item the open counts count.
func flowOpenKeys(items []StageTrackerItem) []string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, strings.ToLower(it.Repo)+"/"+it.Kind+"#"+strconv.Itoa(it.Number))
	}
	return keys
}

// flowStageCounts counts the activity monitor's rows by its own column.
func flowStageCounts(items []StageTrackerItem) map[string]int {
	counts := map[string]int{}
	for _, i := range stageTrackerRowIndices(items) {
		if row := items[i].Simple; row != nil && slices.Contains(flowStageNames, row.Stage) {
			counts[row.Stage]++
		}
	}
	return counts
}

// FlowQueue is flow.control.queue on /api/stage-tracker. A null is an hour the
// hive did not record, never a 0.
type FlowQueue struct {
	// Change is how many more items are open than an hour ago; absent when no
	// reading is that old.
	Change *int `json:"change,omitempty"`
	// Arriving and Leaving are items per hour over the last day, newest last.
	Arriving []*int `json:"arriving"`
	Leaving  []*int `json:"leaving"`
	// Stages names the bands, Hours has their counts.
	Stages []string        `json:"stages"`
	Hours  []FlowQueueHour `json:"hours"`
}

// FlowQueueHour is the last reading in one clock hour.
type FlowQueueHour struct {
	At     time.Time `json:"at"`
	Counts []int     `json:"counts"` // null when nothing was recorded
}

// flowQueue draws the samples, oldest first, up to now.
func flowQueue(samples []flowMovingSample, open int, now time.Time) FlowQueue {
	q := FlowQueue{Arriving: make([]*int, hourlySeriesBuckets), Leaving: make([]*int, hourlySeriesBuckets), Stages: flowStageNames}
	// Clock hours, so an hour keeps its name while the page is open.
	first := now.UTC().Truncate(time.Hour).Add(-(hourlySeriesBuckets - 1) * time.Hour)
	for i := range hourlySeriesBuckets {
		q.Hours = append(q.Hours, FlowQueueHour{At: first.Add(time.Duration(i) * time.Hour)})
	}
	add := func(to []*int, hour int, n int) {
		if to[hour] == nil {
			to[hour] = new(int)
		}
		*to[hour] += n
	}
	for _, sample := range samples {
		age := now.Sub(sample.At)
		if hour := hourlySeriesBuckets - 1 - int(age/time.Hour); age >= 0 && hour >= 0 && sample.In != nil && sample.Out != nil {
			add(q.Arriving, hour, *sample.In)
			add(q.Leaving, hour, *sample.Out)
		}
		if hour := int(sample.At.Sub(first) / time.Hour); !sample.At.Before(first) && hour < hourlySeriesBuckets && sample.Stages != nil {
			counts := make([]int, len(flowStageNames))
			for i, name := range flowStageNames {
				counts[i] = sample.Stages[name]
			}
			q.Hours[hour].Counts = counts
		}
		// The newest reading at least an hour old.
		if sample.Open != nil && age >= time.Hour {
			q.Change = nil
			if age <= time.Hour+flowQueueHourSlack {
				change := open - *sample.Open
				q.Change = &change
			}
		}
	}
	return q
}

// flowDefaultWorkflow names the workflow of a repository bound to none.
var flowDefaultWorkflow = sync.OnceValue(func() string {
	p := hivedefault.Profile()
	return p.Name + "@" + p.Version
})

// flowRecordItems are the board's open items as the long record keeps them: an
// item drawn on another item's row has no stage of its own. A change that
// closes an end user's issue is for that end user too.
func flowRecordItems(resp *StageTrackerResponse) []autobalance.FlowItem {
	workflow := func(repo string) string {
		if resp.Workflows != nil {
			if w, ok := resp.Workflows.Repos[repo]; ok && w.Error == "" {
				return w.Name + "@" + w.Version
			}
		}
		return flowDefaultWorkflow()
	}
	key := func(kind, repo string, number int) string {
		return strings.ToLower(repo) + "/" + kind + "#" + strconv.Itoa(number)
	}
	endUser := map[string]bool{}
	for _, it := range resp.Items {
		if it.Kind == "issue" && it.EndUserIssue {
			endUser[key("issue", it.Repo, it.Number)] = true
		}
	}
	rows := map[int]bool{}
	for _, i := range stageTrackerRowIndices(resp.Items) {
		rows[i] = true
	}
	out := make([]autobalance.FlowItem, 0, len(resp.Items))
	for i, it := range resp.Items {
		item := autobalance.FlowItem{Key: key(it.Kind, it.Repo, it.Number), Tags: autobalance.FlowTags{Repo: it.Repo, Workflow: workflow(it.Repo), EndUser: endUser[key("issue", it.Repo, it.Number)] && it.Kind == "issue"}}
		if it.Kind == "pr" {
			item.Tags.EndUser = it.NestedUnder > 0 && endUser[key("issue", it.Repo, it.NestedUnder)]
			for _, issue := range it.LinkedIssues {
				item.Tags.EndUser = item.Tags.EndUser || endUser[key("issue", it.Repo, issue.Number)]
			}
		}
		item.Tags.Author = flowRecordAuthor(it)
		if rows[i] {
			item.Working = it.HealthGroup == askpolicy.GroupMoving
			if it.Simple != nil {
				item.Stage = it.Simple.Stage
			}
		}
		out = append(out, item)
	}
	return out
}

// flowRecordAuthor tells the hive's own items from a contributor's. A producer
// may open an issue under a person's account, so an issue goes by the origin
// its labels name; one filed for a person through the dashboard or the intake
// is that person's. An issue of a bot without an origin is not known to be the
// hive's.
func flowRecordAuthor(it StageTrackerItem) string {
	bot := strings.HasSuffix(strings.ToLower(it.Author), botLoginSuffix)
	switch {
	case it.Kind == "issue" && (it.Origin == config.OriginSourceDashboard || it.Origin == config.OriginSourceIntake):
		return autobalance.FlowAuthorContributor
	case it.Kind == "issue" && it.Origin != "", it.Kind == "pr" && it.AuthorKind == authorKindHive:
		return autobalance.FlowAuthorHive
	case !bot && (it.AuthorKind == authorKindHuman || it.AuthorKind == authorKindClanker):
		return autobalance.FlowAuthorContributor
	}
	return ""
}
