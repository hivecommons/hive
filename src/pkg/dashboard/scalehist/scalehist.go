// Package scalehist is the per-group 24-hour Clanker scale series behind
// the "All agents" sparklines (hivecommons/hive#28700). The left menu's
// Clanker rows show how many instances each agent — one person's runners of
// one role — holds right now (the ×N count), but nothing recorded how that
// number got there: the contribute metrics sample the size of the whole
// fleet once an hour, and the live roster knows only the present moment.
// An operator could not see that an agent was scaled up overnight, or how
// much of a big agent was busy.
//
// The store samples the roster's per-group counts every SampleInterval and
// keeps, per group, a STEP-COMPRESSED series of (time, instances, busy
// instances): a point is appended only when a group's count or busy count
// moves, so a stable farm costs one point per group and a scale-up is
// recorded by the first sample that sees it. The series is mirrored to the
// spoke PVC, so the history survives a restart or a rolling upgrade instead
// of resetting to an empty sparkline.
//
// This is a subpackage of pkg/dashboard on purpose: the dashboard's shape
// guard (shape_admission_test.go, hivecommons/hive#28368) keeps new
// dashboard state out of the Server monolith, so the dashboard reaches the
// series through the Groups extractor interface and a Dependencies-held
// Store, and the daemon's boot starts the sampler loop (Run).
package scalehist

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Window is how far back the served history reaches: the 24 hours the
// sparkline draws.
const Window = 24 * time.Hour

// defaultFile is where the per-group series are mirrored on the spoke PVC
// (same /data volume as the contribute metrics). Overridable via
// HIVE_CLANKER_SCALE_FILE so tests can point it at a temp dir, matching
// HIVE_METRICS_FILE.
const defaultFile = "/data/clanker-scale-history.json"

// serveMaxPoints caps the steps one group serves. A busy group's series can
// hold a point per sample (the busy count moves whenever an instance starts
// or finishes work); the sparkline draws at 56 CSS pixels, so anything past
// ~96 steps is invisible — serving the last step of each 15-minute slot
// keeps the shape (and the exact last change, reported separately) while the
// payload stays small.
const serveMaxPoints = 96

// SampleInterval is how often the sampler reads the roster. A var (not
// const) so tests can inject a short interval. 30s bounds both how late a
// scale change can be recorded and how long a flapping busy count can make
// the series; the roster read itself answers in milliseconds, so the loop
// stays cheap.
var SampleInterval = 30 * time.Second

// File resolves the PVC path for the persisted series, overridable for
// tests via HIVE_CLANKER_SCALE_FILE (mirrors the metrics file lookup).
func File() string {
	if v := os.Getenv("HIVE_CLANKER_SCALE_FILE"); v != "" {
		return v
	}
	return defaultFile
}

// Point is one step of a group's series: from T until the next point (or
// now) the group held N instances, B of them busy. It doubles as the live
// sample a Groups extractor reads: N and B at this moment.
type Point struct {
	T time.Time `json:"t"`
	N int       `json:"n"`
	B int       `json:"b"`
}

// Key is the series key: the roster's own group identity, a role and a
// lowercased login (a task-driven session declares no role, so its key is
// the empty role plus the login). The client's rows carry the same pair as
// data attributes and rebuild the key the same way.
func Key(role, login string) string {
	return role + "\x00" + strings.ToLower(strings.TrimSpace(login))
}

// Groups is the roster extractor the series are keyed on: one entry per
// person+role group, carrying the live instance count and how many of them
// were busy. The dashboard implements it over its roster reads
// (clankerScaleRoster in clanker_roster.go); the store never learns how the
// rows were produced.
type Groups interface {
	ScaleGroups(now time.Time) map[string]Point
}

// persistShape is the on-disk JSON: one series per group key. Field names
// are the load/persist contract; a file written before a group existed
// simply has no key for it, which loads as "no history yet".
type persistShape struct {
	Points    map[string][]Point `json:"points"`
	UpdatedAt string             `json:"updated_at,omitempty"`
}

// Store is the concurrency-safe per-group series. Points are appended only
// on change (step compression), pruned to the window, and mirrored to the
// PVC on every change. A nil Store is valid and serves an empty history, so
// a server built without the dependency answers an honest empty window
// instead of failing.
type Store struct {
	mu     sync.Mutex
	points map[string][]Point
	path   string
	logger *slog.Logger
}

// New builds an empty store. Call Load to restore prior history from the
// PVC.
func New(path string, logger *slog.Logger) *Store {
	return &Store{
		points: make(map[string][]Point),
		path:   path,
		logger: logger,
	}
}

// Load restores the series from the PVC file. A missing file is a clean
// no-op (first boot); a corrupt or unreadable file is logged and ignored —
// the store starts empty rather than crashing, matching the contribute
// metrics loader's resilience contract.
func (st *Store) Load() {
	if st == nil || st.path == "" {
		return
	}
	data, err := os.ReadFile(st.path)
	if err != nil {
		if !os.IsNotExist(err) && st.logger != nil {
			st.logger.Warn("clanker scale history unreadable — starting with empty history",
				"path", st.path, "error", err)
		}
		return
	}
	var stored persistShape
	if err := json.Unmarshal(data, &stored); err != nil {
		if st.logger != nil {
			st.logger.Warn("clanker scale history corrupt — starting with empty history",
				"path", st.path, "error", err)
		}
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.points = make(map[string][]Point, len(stored.Points))
	for key, series := range stored.Points {
		if len(series) == 0 {
			continue
		}
		st.points[key] = append([]Point(nil), series...)
	}
	if st.logger != nil {
		st.logger.Info("restored clanker scale history from PVC",
			"groups", len(st.points), "path", st.path)
	}
}

// persistLocked mirrors the series to the PVC atomically (temp file +
// rename, matching the metrics store writer). Callers hold st.mu. 0600 keeps
// every PVC-persisted dashboard file in one trust domain; the contents are
// counts and public usernames, never secrets.
func (st *Store) persistLocked() {
	if st == nil || st.path == "" {
		return
	}
	shape := persistShape{Points: st.points}
	if len(st.points) > 0 {
		last := time.Time{}
		for _, series := range st.points {
			if len(series) == 0 {
				continue
			}
			if t := series[len(series)-1].T; t.After(last) {
				last = t
			}
		}
		if !last.IsZero() {
			shape.UpdatedAt = last.UTC().Format(time.RFC3339)
		}
	}
	data, err := json.Marshal(shape)
	if err != nil {
		return
	}
	ensureDir(filepath.Dir(st.path))
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		if st.logger != nil {
			st.logger.Warn("failed to write clanker scale history", "path", st.path, "error", err)
		}
		return
	}
	if err := os.Rename(tmp, st.path); err != nil && st.logger != nil {
		st.logger.Warn("failed to replace clanker scale history", "path", st.path, "error", err)
	}
}

// ensureDir creates the store's parent directory when it is missing
// (mirrors the metrics store writer's first-boot behaviour).
func ensureDir(dir string) {
	if dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
}

// Record folds one roster sample into the series: a group whose count or
// busy count moved gets a new point; a group the roster no longer lists
// scaled to zero and gets a zero point so the line shows the drop when it
// returns; nothing else changes. groups is keyed by Key.
func (st *Store) Record(now time.Time, groups map[string]Point) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	dirty := false
	for key, cur := range groups {
		if cur.N < 0 {
			cur.N = 0
		}
		if cur.B < 0 {
			cur.B = 0
		}
		if cur.B > cur.N {
			cur.B = cur.N
		}
		series := st.points[key]
		if len(series) > 0 && series[len(series)-1].N == cur.N && series[len(series)-1].B == cur.B {
			continue
		}
		st.points[key] = append(series, Point{T: now, N: cur.N, B: cur.B})
		dirty = true
	}
	for key, series := range st.points {
		if _, live := groups[key]; live {
			continue
		}
		if len(series) == 0 || series[len(series)-1].N == 0 {
			continue
		}
		// The roster no longer lists the group: its row left the menu, but
		// the series must show the scale-down for when the agent returns.
		st.points[key] = append(series, Point{T: now, N: 0, B: 0})
		dirty = true
	}
	if dirty || st.pruneLocked(now) {
		st.persistLocked()
	}
}

// pruneLocked drops points older than the window, keeping the newest one at
// or before the cutoff so the served series still opens on the value the
// window starts at, and drops groups with nothing left to say (no point
// inside the window, or nothing but zeros). It runs on every record, changed
// or not, so a quiet hive still sheds points as the window slides. Reports
// whether anything changed. Callers hold st.mu.
func (st *Store) pruneLocked(now time.Time) bool {
	cutoff := now.Add(-Window)
	changed := false
	for key, series := range st.points {
		// drop indexes one past the last point strictly older than the cutoff.
		drop := 0
		for drop < len(series) && series[drop].T.Before(cutoff) {
			drop++
		}
		if drop > 0 {
			// drop-1 is the last point at or before the cutoff: the value
			// the window opens on, so it is kept.
			series = series[drop-1:]
			changed = true
		}
		zeroed := true
		for _, p := range series {
			if p.N != 0 {
				zeroed = false
				break
			}
		}
		if zeroed {
			// Nothing but zeros left (a group that left and never came
			// back): its row is not on screen and an empty space reads the
			// same as a flat zero, so the series is dropped.
			delete(st.points, key)
			changed = true
			continue
		}
		st.points[key] = series
	}
	return changed
}

// clipWindow returns the part of a series that falls inside the window,
// keeping the newest point at or before the cutoff as the opening step (the
// same rule pruneLocked applies, without mutating anything).
func clipWindow(series []Point, now time.Time) []Point {
	cutoff := now.Add(-Window)
	drop := 0
	for drop < len(series) && series[drop].T.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		series = series[drop-1:]
	}
	return series
}

// Change is a group's last scale change: when it happened and the count on
// each side of it.
type Change struct {
	At   string `json:"at"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

// GroupHistory is one group's served window: the steps to draw (downscaled
// to serveMaxPoints), the current count, the 24-hour minimum and maximum,
// and the last change. Points is empty only when the group has no history
// yet (a hive younger than the feature, or a group never seen by the
// sampler).
type GroupHistory struct {
	Points     []Point `json:"points"`
	Current    int     `json:"current"`
	Min        int     `json:"min"`
	Max        int     `json:"max"`
	LastChange *Change `json:"last_change,omitempty"`
}

// History serves every group's window at now. live is the roster sample the
// caller just read (keyed by Key): a live group's Current is its live count
// — the ×N the row shows — while a group that is gone serves the last
// recorded count (zero). Reads never mutate the store.
func (st *Store) History(now time.Time, live map[string]int) map[string]GroupHistory {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]GroupHistory, len(st.points))
	for key, series := range st.points {
		clipped := clipWindow(series, now)
		if len(clipped) == 0 {
			continue
		}
		cur := clipped[len(clipped)-1].N
		if n, ok := live[key]; ok {
			cur = n
		}
		hist := GroupHistory{
			Points:  downscale(clipped, now),
			Current: cur,
			Min:     cur,
			Max:     cur,
		}
		for _, p := range clipped {
			if p.N < hist.Min {
				hist.Min = p.N
			}
			if p.N > hist.Max {
				hist.Max = p.N
			}
		}
		for i := len(clipped) - 1; i > 0; i-- {
			if clipped[i].N != clipped[i-1].N {
				hist.LastChange = &Change{
					At:   clipped[i].T.UTC().Format(time.RFC3339),
					From: clipped[i-1].N,
					To:   clipped[i].N,
				}
				break
			}
		}
		out[key] = hist
	}
	return out
}

// downscale keeps a series small enough to draw: at most one step per
// 1/maxSlots of the window, keeping the LAST point of each slot (the value
// the slot ends at) and always the final point, so the line's right end is
// exact. A series already within the cap is served as recorded.
func downscale(series []Point, now time.Time) []Point {
	if len(series) <= serveMaxPoints {
		return append([]Point(nil), series...)
	}
	start := now.Add(-Window)
	slot := Window / time.Duration(serveMaxPoints)
	slotOf := func(p Point) int64 { return int64(p.T.Sub(start) / slot) }
	out := make([]Point, 0, serveMaxPoints+1)
	for i, p := range series {
		if i == len(series)-1 || slotOf(series[i+1]) != slotOf(p) {
			out = append(out, p)
		}
	}
	return out
}

// Response is GET /api/clankers/scale-history.
type Response struct {
	OK          bool                    `json:"ok"`
	GeneratedAt string                  `json:"generated_at"`
	WindowHours int                     `json:"window_hours"`
	Groups      map[string]GroupHistory `json:"groups"`
}

// Response builds the endpoint answer at now: the served window per group,
// with each live group's current count read from the roster sample at this
// moment. groups is the sample the caller just read (keyed by Key).
func (st *Store) Response(now time.Time, groups map[string]Point) Response {
	live := make(map[string]int, len(groups))
	for key, p := range groups {
		live[key] = p.N
	}
	return Response{
		OK:          true,
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		WindowHours: int(Window / time.Hour),
		Groups:      st.History(now, live),
	}
}

// Run samples the roster's per-group counts every SampleInterval until ctx
// is cancelled, so the sparkline series grows while the hive is up. The
// first sample is taken at once, so a fresh hive starts its history
// immediately; a hive that restored history from the PVC records a change
// only if the value actually moved across the restart. Run blocks; the
// caller spawns it under its named panic guard, the way the daemon does for
// its other collectors.
func Run(ctx context.Context, store *Store, groups Groups) {
	sample := func() {
		now := time.Now()
		store.Record(now, groups.ScaleGroups(now))
	}
	sample()
	ticker := time.NewTicker(SampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample()
		}
	}
}
