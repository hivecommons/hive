// Package agentscale keeps how many workers each agent of the left menu had,
// and how many of them were busy, over the last 24 hours. The dashboard draws
// it as the small step chart on the agent's row.
//
// Nothing else in the hive holds this: the contributor metrics count the whole
// fleet once an hour, and the roster knows only the present moment. The
// recorder samples the roster rows whenever the dashboard builds them (the
// agent-status tick does so with nobody watching), at most once per
// SampleInterval, into fixed five-minute buckets. A bucket holds its last
// sample. The history is one small file under /data, so a restart or an
// upgrade keeps it.
//
// This package imports nothing of pkg/dashboard; the caller hands it Rows.
package agentscale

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

// HistoryPath is where the history persists. When its directory does not exist
// the history is kept in memory only.
const HistoryPath = "/data/agent-scale-history.json"

const (
	// Span is how far back a series reaches.
	Span = 24 * time.Hour
	// Step is the width of one bucket.
	Step = 5 * time.Minute
	// Buckets is the length of every series; the last one is the current,
	// still open bucket.
	Buckets = int64(Span / Step)
	// SampleInterval is the least time between two samples: how exactly the
	// time of a scale change is known.
	SampleInterval = time.Minute
	// WarmUp is how long after its start a hive records nothing. Workers
	// reconnect over the first minutes after a restart (a heartbeat comes at
	// least every 90 seconds), and counting them meanwhile would draw a dip to
	// zero at every upgrade. Those minutes stay unrecorded instead.
	WarmUp = 3 * time.Minute
	// MaxSeries bounds the memory: an agent beyond it is not recorded. Two
	// 288-value series each make about 1 MiB at the bound.
	MaxSeries = 200

	// NoReading marks a bucket in which nothing was recorded.
	NoReading = -1

	fileVersion = 1
	fileMode    = 0o600
	stepSeconds = int64(Step / time.Second)
)

// Row is one live worker: who runs it as which agent, and whether it is doing
// something. Role is empty for a worker that declared none.
type Row struct {
	Role  string
	Login string
	Busy  bool
}

// Change is the newest change of an agent's worker count.
type Change struct {
	At   int64 `json:"at"` // Unix seconds
	From int   `json:"from"`
	To   int   `json:"to"`
}

// Series is one agent's history, oldest bucket first.
type Series struct {
	Role  string `json:"role"`
	Login string `json:"login"`
	// N is the worker count per bucket and Busy how many of them were busy;
	// NoReading where nothing was recorded.
	N      []int   `json:"n"`
	Busy   []int   `json:"busy"`
	Change *Change `json:"change,omitempty"`
}

// History is what the endpoint answers and the file holds.
type History struct {
	Version int `json:"v"`
	// Start is the start of the first bucket, in Unix seconds.
	Start int64 `json:"start"`
	// StepSeconds is the width of a bucket.
	StepSeconds int64    `json:"step_s"`
	Agents      []Series `json:"agents"`
}

// Recorder records and serves the history. The zero value is ready to use and
// keeps its file at HistoryPath.
type Recorder struct {
	// Path overrides HistoryPath; set it before the first use.
	Path string

	mu       sync.Mutex
	path     string // "" keeps the history in memory only
	started  time.Time
	warm     bool
	sampled  time.Time
	bucket   int64 // the current bucket: Unix seconds / stepSeconds
	series   map[string]*Series
	unsaved  bool
	fileLock sync.Mutex // held while the file is written, never with mu waiting on it
}

func key(role, login string) string {
	return role + "\x00" + strings.ToLower(login)
}

func bucketOf(now time.Time) int64 { return now.Unix() / stepSeconds }

// openLocked loads the saved history on first use.
func (r *Recorder) openLocked(now time.Time) {
	if r.series != nil {
		return
	}
	r.started = now
	r.bucket = bucketOf(now)
	r.path = r.Path
	if r.path == "" {
		r.path = HistoryPath
	}
	if _, err := os.Stat(filepath.Dir(r.path)); err != nil {
		r.path = ""
	}
	r.loadLocked(now)
}

// loadLocked replaces the history with the saved one. A file that cannot be
// read starts an empty history; it never fails the dashboard.
func (r *Recorder) loadLocked(now time.Time) {
	r.series = map[string]*Series{}
	if r.path == "" {
		return
	}
	data, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var saved History
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		slog.Warn("agent scale history unreadable; starting empty", "error", err)
		return
	}
	if saved.Version != fileVersion || saved.StepSeconds != stepSeconds {
		return
	}
	last := saved.Start/stepSeconds + Buckets - 1
	if last > bucketOf(now) {
		return // written by a clock ahead of this one
	}
	for i := range saved.Agents {
		s := saved.Agents[i]
		if int64(len(s.N)) != Buckets || int64(len(s.Busy)) != Buckets || len(r.series) >= MaxSeries {
			continue
		}
		r.series[key(s.Role, s.Login)] = &s
	}
	r.bucket = last
	r.advanceLocked(now)
}

// advanceLocked moves every series on to the bucket of now, leaving the
// buckets in between without a reading, and forgets agents that had no worker
// for the whole span.
func (r *Recorder) advanceLocked(now time.Time) {
	by := bucketOf(now) - r.bucket
	if by <= 0 {
		return
	}
	r.bucket += by
	by = min(by, Buckets)
	oldest := now.Add(-Span).Unix()
	for k, s := range r.series {
		s.N, s.Busy = shift(s.N, by), shift(s.Busy, by)
		if s.Change != nil && s.Change.At < oldest {
			s.Change = nil
		}
		if !hadWorker(s.N) {
			delete(r.series, k)
		}
	}
}

func shift(values []int, by int64) []int {
	out := make([]int, 0, Buckets)
	out = append(out, values[by:]...)
	for int64(len(out)) < Buckets {
		out = append(out, NoReading)
	}
	return out
}

func hadWorker(values []int) bool {
	for _, v := range values {
		if v > 0 {
			return true
		}
	}
	return false
}

// lastReading is the newest recorded count, NoReading when there is none.
func lastReading(values []int) int {
	for i := len(values) - 1; i >= 0; i-- {
		if values[i] != NoReading {
			return values[i]
		}
	}
	return NoReading
}

// Observe takes one sample of the live rows, unless the last one is younger
// than SampleInterval or the hive has only just started. The file is written
// in the background, so a slow volume never holds the caller.
func (r *Recorder) Observe(now time.Time, rows []Row) {
	if r.sample(now, rows) {
		go r.Save()
	}
}

// sample records the rows and reports whether the file should be written: when
// a bucket begins, when a count changed, and after a write that failed.
func (r *Recorder) sample(now time.Time, rows []Row) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.openLocked(now)
	if now.Sub(r.started) < WarmUp || now.Sub(r.sampled) < SampleInterval {
		return false
	}
	if !r.warm {
		// The hive this one replaces may have recorded until it stopped.
		r.warm = true
		r.loadLocked(now)
		r.unsaved = true
	}
	r.sampled = now
	if bucketOf(now) > r.bucket {
		r.advanceLocked(now)
		r.unsaved = true
	}
	total, busy := map[string]int{}, map[string]int{}
	for _, row := range rows {
		k := key(row.Role, row.Login)
		if r.series[k] == nil {
			if len(r.series) >= MaxSeries {
				continue
			}
			s := &Series{Role: row.Role, Login: row.Login, N: make([]int, Buckets), Busy: make([]int, Buckets)}
			for i := range s.N {
				s.N[i], s.Busy[i] = NoReading, NoReading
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
		if before := lastReading(s.N); before != n {
			r.unsaved = true
			if before != NoReading {
				s.Change = &Change{At: now.Unix(), From: before, To: n}
			}
		}
		s.N[Buckets-1], s.Busy[Buckets-1] = n, busy[k]
	}
	return r.unsaved
}

// historyLocked copies the history, ordered by agent and login.
func (r *Recorder) historyLocked() History {
	h := History{Version: fileVersion, Start: (r.bucket - Buckets + 1) * stepSeconds, StepSeconds: stepSeconds, Agents: make([]Series, 0, len(r.series))}
	for _, s := range r.series {
		c := *s
		c.N, c.Busy = append([]int(nil), s.N...), append([]int(nil), s.Busy...)
		h.Agents = append(h.Agents, c)
	}
	sort.Slice(h.Agents, func(i, j int) bool {
		a, b := h.Agents[i], h.Agents[j]
		return key(a.Role, a.Login) < key(b.Role, b.Login)
	})
	return h
}

// Snapshot is the history as of now.
func (r *Recorder) Snapshot(now time.Time) History {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.openLocked(now)
	r.advanceLocked(now)
	return r.historyLocked()
}

// Save writes the history to its file. While another write is running it does
// nothing: what changed since stays unsaved for the next sample.
func (r *Recorder) Save() {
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
		err = atomicfile.WriteFile(path, data, fileMode)
	}
	if err != nil {
		slog.Error("agent scale history write failed", "error", err)
		r.mu.Lock()
		r.unsaved = true
		r.mu.Unlock()
	}
}

// ServeHTTP answers GET /api/clankers/scale-history.
func (r *Recorder) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	data, err := json.Marshal(r.Snapshot(time.Now()))
	if err != nil {
		http.Error(w, "agent scale history unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
