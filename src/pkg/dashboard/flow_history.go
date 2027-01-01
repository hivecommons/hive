package dashboard

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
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
	"github.com/hivecommons/hive/pkg/repoweight"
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
	// many rows stood at each stage: nil when the board was not complete, an
	// empty map a complete board with nothing staged. The empty map is kept,
	// not omitted: a restart must not turn an hour that was recorded into one
	// that reads "not recorded".
	In     *int           `json:"in,omitempty"`
	Out    *int           `json:"out,omitempty"`
	Stages map[string]int `json:"stages"`
}

type flowRepoWeightReading struct {
	At    time.Time            `json:"at"`
	Repos []flowRepoWeightRepo `json:"repos"`
}

type flowRepoWeightRepo struct {
	Repo          string  `json:"repo"`
	HeldBack      bool    `json:"held_back"`
	MergesPerHour float64 `json:"merges_per_hour"`
}

type flowHistoryFile struct {
	Version     int                     `json:"version"`
	Issues      []flowOpenedIssue       `json:"issues"`
	Moving      []flowMovingSample      `json:"moving"`
	Queue       *flowOpenSet            `json:"queue,omitempty"`
	RepoWeights []flowRepoWeightReading `json:"repo_weights,omitempty"`
	// Hours are the hourly summaries, oldest first (hivecommons/hive#28750).
	Hours []autobalance.FlowHour `json:"hours,omitempty"`
	// Changes are the cadence and flow-target changes, oldest first
	// (hivecommons/hive#28750).
	Changes []autobalance.FlowChange `json:"changes,omitempty"`
}

// flowHourSeen is what the builds inside one hour saw that its entry names
// and no single reading at the end of the hour still shows. It is held in
// memory: a restart is named in the entry instead.
type flowHourSeen struct {
	start     time.Time
	baseRed   bool
	budgetOut bool
}

// flowHistory is the persistent record; use newFlowHistory.
type flowHistory struct {
	mu     sync.Mutex
	path   string
	issues []flowOpenedIssue // oldest first
	// opened is told every issue once, for the long record.
	opened  func(flowOpenedIssue)
	seen    map[string]bool
	moving  []flowMovingSample       // oldest first
	weights []flowRepoWeightReading  // oldest first, one per clock hour
	queue   *flowOpenSet             // nil until a complete board was read
	hours   []autobalance.FlowHour   // oldest first, one per hour
	changes []autobalance.FlowChange // oldest first
	seenIn  flowHourSeen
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
	h.weights = f.RepoWeights
	h.hours, h.changes = f.Hours, f.Changes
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
	sort.SliceStable(h.weights, func(i, j int) bool { return h.weights[i].At.Before(h.weights[j].At) })
	sort.SliceStable(h.hours, func(i, j int) bool { return h.hours[i].Start.Before(h.hours[j].Start) })
	sort.SliceStable(h.changes, func(i, j int) bool { return h.changes[i].At.Before(h.changes[j].At) })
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
			if h.opened != nil {
				h.opened(e)
			}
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

// OpenedByRepo counts the issues opened since, per repository in lower case.
func (h *flowHistory) OpenedByRepo(since, now time.Time) map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out, latest := map[string]int{}, now.Add(eventClockSkew)
	for _, e := range h.issues {
		if !e.OpenedAt.Before(since) && !e.OpenedAt.After(latest) {
			out[strings.ToLower(e.Repo)]++
		}
	}
	return out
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

const producerWeightComparisonHours = 24

// RecordRepoWeights saves one weighting reading per clock hour. The readings
// stay beside the Flow history so a restart does not restart the experiment.
func (h *flowHistory) RecordRepoWeights(answer repoweight.Answer, now time.Time) bool {
	if answer.State != repoweight.StateOn {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	at := now.UTC().Truncate(time.Hour)
	if n := len(h.weights); n > 0 && h.weights[n-1].At.Equal(at) {
		return false
	}
	reading := flowRepoWeightReading{At: at}
	for _, repo := range answer.Repos {
		row := flowRepoWeightRepo{Repo: repo.Repo, HeldBack: repo.HeldBack}
		for _, input := range repo.Inputs {
			if input.Key == "merges_per_hour" && input.Value != nil {
				row.MergesPerHour = *input.Value
				break
			}
		}
		reading.Repos = append(reading.Repos, row)
	}
	h.weights = append(h.weights, reading)
	h.settleLocked(now)
	return true
}

// RepoWeightComparison compares the merge rates of held-back repositories
// and the rest over the latest contiguous hourly readings. A full day is the
// stopping condition; missing hours never count as zero.
func (h *flowHistory) RepoWeightComparison(now time.Time) *repoweight.Comparison {
	h.mu.Lock()
	defer h.mu.Unlock()
	byHour := make(map[time.Time]flowRepoWeightReading, len(h.weights))
	for _, reading := range h.weights {
		byHour[reading.At.UTC().Truncate(time.Hour)] = reading
	}
	at := now.UTC().Truncate(time.Hour)
	var held, other float64
	hours := 0
	var first time.Time
	for ; hours < producerWeightComparisonHours; hours++ {
		reading, ok := byHour[at]
		if !ok {
			break
		}
		first = reading.At
		for _, repo := range reading.Repos {
			if repo.HeldBack {
				held += repo.MergesPerHour
			} else {
				other += repo.MergesPerHour
			}
		}
		at = at.Add(-time.Hour)
	}
	if hours == 0 {
		return nil
	}
	return &repoweight.Comparison{
		From: first.UTC().Format(time.RFC3339), Until: byHour[now.UTC().Truncate(time.Hour)].At.UTC().Format(time.RFC3339),
		Hours: hours, Complete: hours == producerWeightComparisonHours,
		HeldBackMergesPerHour: held / float64(hours), OtherMergesPerHour: other / float64(hours),
	}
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
	drop = 0
	for drop < len(h.weights) && h.weights[drop].At.Before(cutoff) {
		drop++
	}
	h.weights = append([]flowRepoWeightReading(nil), h.weights[drop:]...)
	drop = 0
	for drop < len(h.hours) && h.hours[drop].Start.Before(cutoff) {
		drop++
	}
	h.hours = append([]autobalance.FlowHour(nil), h.hours[drop:]...)
	drop = 0
	for drop < len(h.changes) && h.changes[drop].At.Before(cutoff) {
		drop++
	}
	h.changes = append([]autobalance.FlowChange(nil), h.changes[drop:]...)
	if h.path == "" {
		return
	}
	data, err := json.Marshal(flowHistoryFile{Version: flowHistoryVersion, Issues: h.issues, Moving: h.moving, Queue: h.queue, RepoWeights: h.weights, Hours: h.hours, Changes: h.changes})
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

// OpenedSince lists the issues opened at or after since, oldest first.
func (h *flowHistory) OpenedSince(since time.Time) []flowOpenedIssue {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := sort.Search(len(h.issues), func(i int) bool { return !h.issues[i].OpenedAt.Before(since) })
	return append([]flowOpenedIssue(nil), h.issues[i:]...)
}

// MovingSince lists the samples taken at or after since, oldest first.
func (h *flowHistory) MovingSince(since time.Time) []flowMovingSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := sort.Search(len(h.moving), func(i int) bool { return !h.moving[i].At.Before(since) })
	return append([]flowMovingSample(nil), h.moving[i:]...)
}

// SeeHour notes what a build at now saw, for the entry of the hour it falls in.
func (h *flowHistory) SeeHour(now time.Time, baseRed, budgetOut bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	start := now.UTC().Truncate(time.Hour)
	if !h.seenIn.start.Equal(start) {
		h.seenIn = flowHourSeen{start: start}
	}
	h.seenIn.baseRed = h.seenIn.baseRed || baseRed
	h.seenIn.budgetOut = h.seenIn.budgetOut || budgetOut
}

// CloseHour writes the entry of the hour that ended last before now, once:
// build fills in the numbers, and CloseHour the line and what the builds in
// that hour saw. It reports false when that hour has its entry already, from
// this process or, through the file, from the one before a restart, so an
// hour is never summarised, nor sent, twice.
func (h *flowHistory) CloseHour(now time.Time, build func(start time.Time) autobalance.FlowHour) (autobalance.FlowHour, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	start := now.UTC().Truncate(time.Hour).Add(-time.Hour)
	if n := len(h.hours); n > 0 && !h.hours[n-1].Start.Before(start) {
		return autobalance.FlowHour{}, false
	}
	entry := build(start)
	entry.Start = start
	if h.seenIn.start.Equal(start) {
		entry.BaseRed = entry.BaseRed || h.seenIn.baseRed
		entry.BudgetOut = entry.BudgetOut || h.seenIn.budgetOut
	}
	entry.Line = autobalance.SummarizeFlowHour(entry)
	h.hours = append(h.hours, entry)
	h.settleLocked(now)
	return entry, true
}

// Hours lists the entries of the last day, newest first.
func (h *flowHistory) Hours(now time.Time) []autobalance.FlowHour {
	h.mu.Lock()
	defer h.mu.Unlock()
	since := now.Add(-flowSeriesSpan)
	var out []autobalance.FlowHour
	for i := len(h.hours) - 1; i >= 0 && !h.hours[i].Start.Before(since); i-- {
		out = append(out, h.hours[i])
	}
	return out
}

// NoteChange records one change to a producer's cadence or to a flow target
// (hivecommons/hive#28750), written where the setting is saved: a change by a
// person, by the hive and by drain mode all reach it. The changes are kept for
// as long as the rest of the history and in the same file.
func (h *flowHistory) NoteChange(c autobalance.FlowChange, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.At = now.UTC()
	if c.Line == "" {
		c.Line = autobalance.SummarizeFlowChange(c)
	}
	h.changes = append(h.changes, c)
	h.settleLocked(now)
}

// NoteCadenceChanges records what one cadence save really moved, one change
// per cadence the write moved, by the owner who saved it
// (hivecommons/hive#28750). It runs where the setting is saved, after the
// save succeeded.
func (h *flowHistory) NoteCadenceChanges(name string, prevModes map[string]config.ModeConfig, cadences map[string]config.Cadence) {
	now := time.Now().UTC()
	for _, mode := range slices.Sorted(maps.Keys(cadences)) {
		if from, to := string(prevModes[mode].Cadences[name]), string(cadences[mode]); from != to {
			h.NoteChange(autobalance.FlowChange{What: name, From: from, To: to, By: autobalance.FlowChangeByOwner}, now)
		}
	}
}

// ChangesBetween lists the changes saved inside [from, to), oldest first: what
// an hour's entry says.
func (h *flowHistory) ChangesBetween(from, to time.Time) []autobalance.FlowChange {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := sort.Search(len(h.changes), func(i int) bool { return !h.changes[i].At.Before(from) })
	var out []autobalance.FlowChange
	for ; i < len(h.changes) && h.changes[i].At.Before(to); i++ {
		out = append(out, h.changes[i])
	}
	return out
}

// flowHistoryOnce is the server's sampled history and the guard that loads the
// flow history once.
type flowHistoryOnce struct {
	once    sync.Once
	history *flowHistory
	// record is the long record the Flow card is narrowed with
	// (hivecommons/hive#28911).
	record *autobalance.FlowRecorder
	// changes is the Flow panel's change log: what its Apply moved, who
	// asked and why, kept for undo (hivecommons/hive#28692, plan step 2).
	changes *autobalance.FlowChangeLog
	// filters is what each account narrowed the Flow card to (flow_filter.go).
	filters flowFilterStore
	usual   flowUsualCache
	// limits is what the card's sentence says about the stage it names.
	limits struct {
		mu    sync.Mutex
		at    time.Time
		times map[string]autobalance.FlowTime
	}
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
		// The change log sits beside the history file, not in the record's own
		// directory: it is the panel's undo memory, not a series the card is
		// narrowed with.
		changeDir := ""
		if path != "" {
			changeDir = filepath.Dir(path)
		}
		s.flow.changes = autobalance.OpenFlowChangeLog(changeDir)
		record := s.flow.record
		s.flow.history.opened = func(e flowOpenedIssue) {
			record.NoteOpened(autobalance.FlowEvent{Key: flowRecordKey("issue", e.Repo, e.Number), Repo: e.Repo, At: e.OpenedAt}, time.Now())
		}
		s.flow.filters.path = flowFilterPath(path)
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
		person := stageTrackerYourTurnCount(resp)
		sample := flowMovingSample{Moving: resp.Health.Moving, Open: flowBoardOpen(resp), Person: &person}
		if sample.Open != nil {
			h.NoteOpen(flowOpenKeys(resp.Items), now)
			sample.Stages = flowStageCounts(resp.Items)
		}
		h.Sample(sample, now)
	}
	if resp.Health != nil && resp.freshness.restoredAt.IsZero() && resp.OpenCountsStaleReason == "" {
		// A complete, current board only: an item missing from it has left.
		s.flow.record.Observe(flowRecordItems(resp), now)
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

// flowDefaultWorkflow names the workflow of a repository bound to none.
var flowDefaultWorkflow = sync.OnceValue(func() string {
	p := hivedefault.Profile()
	return p.Name + "@" + p.Version
})

// flowRecordKey names an item in the long record.
func flowRecordKey(kind, repo string, number int) string {
	return strings.ToLower(repo) + "/" + kind + "#" + strconv.Itoa(number)
}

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
	key := flowRecordKey
	// The column of a workflow of its own. The monitor's are in Simple.Stage.
	column := func(it StageTrackerItem) string {
		if resp.Workflows == nil {
			return ""
		}
		w := resp.Workflows.Repos[it.Repo]
		if w.Error != "" || w.Hash == resp.Workflows.Default.Hash {
			return ""
		}
		for _, c := range w.Columns {
			if slices.Contains(c.Numbers, it.Stage) {
				return c.Label
			}
		}
		return ""
	}
	created := map[string]time.Time{}
	for _, it := range resp.Items {
		if it.Kind == "issue" && it.CreatedAt != nil {
			created[key("issue", it.Repo, it.Number)] = *it.CreatedAt
		}
	}
	// A change counts from when the issue it belongs to was opened.
	opened := func(it StageTrackerItem) time.Time {
		if at, ok := created[key("issue", it.Repo, it.NestedUnder)]; ok && it.Kind == "pr" {
			return at
		}
		if it.CreatedAt == nil {
			return time.Time{}
		}
		return *it.CreatedAt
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
		item.Opened = opened(it)
		if rows[i] {
			item.Working = it.HealthGroup == askpolicy.GroupMoving
			if it.Simple != nil {
				item.Stage = it.Simple.Stage
			}
			item.Column = column(it)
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
