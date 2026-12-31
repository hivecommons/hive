package collect

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// AgentScaleHistoryPath is where the history persists. When its directory does not exist
// the history is kept in memory only.
const AgentScaleHistoryPath = "/data/agent-scale-history.json"

const (
	// AgentScaleSpan is how far back a series reaches.
	AgentScaleSpan = 24 * time.Hour
	// AgentScaleStep is the width of one bucket.
	AgentScaleStep = 5 * time.Minute
	// AgentScaleBuckets is the length of every series; the last one is the current,
	// still open bucket.
	AgentScaleBuckets = int64(AgentScaleSpan / AgentScaleStep)
	// AgentScaleSampleInterval is the least time between two samples: how exactly the
	// time of a scale change is known.
	AgentScaleSampleInterval = time.Minute
	// AgentScaleWarmUp is how long after its start a hive records nothing. Workers
	// reconnect over the first minutes after a restart (a heartbeat comes at
	// least every 90 seconds), and counting them meanwhile would draw a dip to
	// zero at every upgrade. Those minutes stay unrecorded instead.
	AgentScaleWarmUp = 3 * time.Minute
	// AgentScaleMaxSeries bounds the memory: an agent beyond it is not recorded. Two
	// 288-value series each make about 1 MiB at the bound.
	AgentScaleMaxSeries = 200

	// AgentScaleNoReading marks a bucket in which nothing was recorded.
	AgentScaleNoReading = -1

	agentScaleFileVersion = 1
	agentScaleFileMode    = 0o600
	agentScaleStepSeconds = int64(AgentScaleStep / time.Second)
)

// AgentScaleRow is one live worker: who runs it as which agent, and whether it is doing
// something. Role is empty for a worker that declared none.
type AgentScaleRow struct {
	Role  string
	Login string
	Busy  bool
}

// AgentScaleChange is the newest change of an agent's worker count.
type AgentScaleChange struct {
	At   int64 `json:"at"` // Unix seconds
	From int   `json:"from"`
	To   int   `json:"to"`
}

// AgentScaleSeries is one agent's history, oldest bucket first.
type AgentScaleSeries struct {
	Role  string `json:"role"`
	Login string `json:"login"`
	// N is the worker count per bucket and Busy how many of them were busy;
	// AgentScaleNoReading where nothing was recorded.
	N      []int             `json:"n"`
	Busy   []int             `json:"busy"`
	Change *AgentScaleChange `json:"change,omitempty"`
}

// AgentScaleHistory is what the endpoint answers and the file holds.
type AgentScaleHistory struct {
	Version int `json:"v"`
	// Start is the start of the first bucket, in Unix seconds.
	Start int64 `json:"start"`
	// StepSeconds is the width of a bucket.
	StepSeconds int64              `json:"step_s"`
	Agents      []AgentScaleSeries `json:"agents"`
}

// AgentScaleRecorder keeps how many workers each agent of the left menu had,
// and how many of them were busy, over the last 24 hours. The dashboard draws
// it as the small step chart on the agent's row.
//
// Nothing else in the hive holds this: the contributor metrics count the whole
// fleet once an hour, and the roster knows only the present moment. The
// recorder samples the roster rows whenever the dashboard builds them (the
// agent-status tick does so with nobody watching), at most once per
// AgentScaleSampleInterval, into fixed five-minute buckets. A bucket holds its
// last sample. The history is one small file under /data, so a restart or an
// upgrade keeps it.
//
// The zero value is ready to use and keeps its file at AgentScaleHistoryPath.
type AgentScaleRecorder struct {
	// Path overrides AgentScaleHistoryPath; set it before the first use.
	Path string

	mu       sync.Mutex
	path     string // "" keeps the history in memory only
	started  time.Time
	warm     bool
	sampled  time.Time
	bucket   int64 // the current bucket: Unix seconds / agentScaleStepSeconds
	series   map[string]*AgentScaleSeries
	unsaved  bool
	fileLock sync.Mutex     // held while the file is written, never with mu waiting on it
	saves    sync.WaitGroup // the background writes Observe started, waited on by SaveAndWait
}

func agentScaleKey(role, login string) string {
	return role + "\x00" + strings.ToLower(login)
}

func agentScaleBucketOf(now time.Time) int64 { return now.Unix() / agentScaleStepSeconds }

// openLocked loads the saved history on first use.
func (r *AgentScaleRecorder) openLocked(now time.Time) {
	if r.series != nil {
		return
	}
	r.started = now
	r.bucket = agentScaleBucketOf(now)
	r.path = r.Path
	if r.path == "" {
		r.path = AgentScaleHistoryPath
	}
	if _, err := os.Stat(filepath.Dir(r.path)); err != nil {
		r.path = ""
	}
	r.loadLocked(now)
}

// loadLocked replaces the history with the saved one. A file that cannot be
// read starts an empty history; it never fails the dashboard.
func (r *AgentScaleRecorder) loadLocked(now time.Time) {
	r.series = map[string]*AgentScaleSeries{}
	if r.path == "" {
		return
	}
	data, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var saved AgentScaleHistory
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		slog.Warn("agent scale history unreadable; starting empty", "error", err)
		return
	}
	if saved.Version != agentScaleFileVersion || saved.StepSeconds != agentScaleStepSeconds {
		return
	}
	last := saved.Start/agentScaleStepSeconds + AgentScaleBuckets - 1
	if last > agentScaleBucketOf(now) {
		return // written by a clock ahead of this one
	}
	for i := range saved.Agents {
		s := saved.Agents[i]
		if int64(len(s.N)) != AgentScaleBuckets || int64(len(s.Busy)) != AgentScaleBuckets || len(r.series) >= AgentScaleMaxSeries {
			continue
		}
		r.series[agentScaleKey(s.Role, s.Login)] = &s
	}
	r.bucket = last
	r.advanceLocked(now)
}

// advanceLocked moves every series on to the bucket of now, leaving the
// buckets in between without a reading, and forgets agents that had no worker
// for the whole span.
func (r *AgentScaleRecorder) advanceLocked(now time.Time) {
	by := agentScaleBucketOf(now) - r.bucket
	if by <= 0 {
		return
	}
	r.bucket += by
	by = min(by, AgentScaleBuckets)
	oldest := now.Add(-AgentScaleSpan).Unix()
	for k, s := range r.series {
		s.N, s.Busy = agentScaleShift(s.N, by), agentScaleShift(s.Busy, by)
		if s.Change != nil && s.Change.At < oldest {
			s.Change = nil
		}
		if !agentScaleHadWorker(s.N) {
			delete(r.series, k)
		}
	}
}

func agentScaleShift(values []int, by int64) []int {
	out := make([]int, 0, AgentScaleBuckets)
	out = append(out, values[by:]...)
	for int64(len(out)) < AgentScaleBuckets {
		out = append(out, AgentScaleNoReading)
	}
	return out
}

func agentScaleHadWorker(values []int) bool {
	for _, v := range values {
		if v > 0 {
			return true
		}
	}
	return false
}

// lastReading is the newest recorded count, NoReading when there is none.
func agentScaleLastReading(values []int) int {
	for i := len(values) - 1; i >= 0; i-- {
		if values[i] != AgentScaleNoReading {
			return values[i]
		}
	}
	return AgentScaleNoReading
}

// Observe takes one sample of the live rows, unless the last one is younger
// than AgentScaleSampleInterval or the hive has only just started. The file is written
// in the background, so a slow volume never holds the caller.
func (r *AgentScaleRecorder) Observe(now time.Time, rows []AgentScaleRow) {
	if r.sample(now, rows) {
		r.saves.Add(1)
		go func() {
			defer r.saves.Done()
			r.Save()
		}()
	}
}

// sample records the rows and reports whether the file should be written: when
// a bucket begins, when a count changed, and after a write that failed.
func (r *AgentScaleRecorder) sample(now time.Time, rows []AgentScaleRow) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.openLocked(now)
	if now.Sub(r.started) < AgentScaleWarmUp || now.Sub(r.sampled) < AgentScaleSampleInterval {
		return false
	}
	if !r.warm {
		// The hive this one replaces may have recorded until it stopped.
		r.warm = true
		r.loadLocked(now)
		r.unsaved = true
	}
	r.sampled = now
	if agentScaleBucketOf(now) > r.bucket {
		r.advanceLocked(now)
		r.unsaved = true
	}
	total, busy := map[string]int{}, map[string]int{}
	for _, row := range rows {
		k := agentScaleKey(row.Role, row.Login)
		if r.series[k] == nil {
			if len(r.series) >= AgentScaleMaxSeries {
				continue
			}
			s := &AgentScaleSeries{Role: row.Role, Login: row.Login, N: make([]int, AgentScaleBuckets), Busy: make([]int, AgentScaleBuckets)}
			for i := range s.N {
				s.N[i], s.Busy[i] = AgentScaleNoReading, AgentScaleNoReading
			}
			r.series[k] = s
		}
		total[k]++
		if row.Busy {
			busy[k]++
		}
	}
	// An agent with a history and no worker now has none: that is a zero, not
	// a missing reading.
	for k, s := range r.series {
		n := total[k]
		if before := agentScaleLastReading(s.N); before != n {
			r.unsaved = true
			if before != AgentScaleNoReading {
				s.Change = &AgentScaleChange{At: now.Unix(), From: before, To: n}
			}
		}
		s.N[AgentScaleBuckets-1], s.Busy[AgentScaleBuckets-1] = n, busy[k]
	}
	return r.unsaved
}

// historyLocked copies the history, ordered by agent and login.
func (r *AgentScaleRecorder) historyLocked() AgentScaleHistory {
	h := AgentScaleHistory{Version: agentScaleFileVersion, Start: (r.bucket - AgentScaleBuckets + 1) * agentScaleStepSeconds, StepSeconds: agentScaleStepSeconds, Agents: make([]AgentScaleSeries, 0, len(r.series))}
	for _, s := range r.series {
		c := *s
		c.N, c.Busy = append([]int(nil), s.N...), append([]int(nil), s.Busy...)
		h.Agents = append(h.Agents, c)
	}
	sort.Slice(h.Agents, func(i, j int) bool {
		a, b := h.Agents[i], h.Agents[j]
		return agentScaleKey(a.Role, a.Login) < agentScaleKey(b.Role, b.Login)
	})
	return h
}

// Snapshot is the history as of now.
func (r *AgentScaleRecorder) Snapshot(now time.Time) AgentScaleHistory {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.openLocked(now)
	r.advanceLocked(now)
	return r.historyLocked()
}

// Save writes the history to its file. While another write is running it does
// nothing: what changed since stays unsaved for the next sample.
func (r *AgentScaleRecorder) Save() {
	if !r.fileLock.TryLock() {
		return
	}
	defer r.fileLock.Unlock()
	r.mu.Lock()
	path, h := r.path, r.historyLocked()
	r.unsaved = false
	r.mu.Unlock()
	if path == "" {
		return
	}
	data, err := json.Marshal(h)
	if err == nil {
		err = atomicfile.WriteFile(path, data, agentScaleFileMode)
	}
	if err != nil {
		slog.Error("agent scale history write failed", "error", err)
		r.mu.Lock()
		r.unsaved = true
		r.mu.Unlock()
	}
}

// SaveAndWait waits for the background writes Observe started and then writes
// the history itself. A caller that is about to remove the file's directory
// (a test taking down its temp folder) calls it so no write is still in
// flight, or lands in, a directory that is being removed.
func (r *AgentScaleRecorder) SaveAndWait() {
	r.saves.Wait()
	r.Save()
}

// ServeHTTP answers GET /api/clankers/scale-history.
func (r *AgentScaleRecorder) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	data, err := json.Marshal(r.Snapshot(time.Now()))
	if err != nil {
		http.Error(w, "agent scale history unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
