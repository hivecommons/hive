package dashboard

// Per-agent scale history behind the "All agents" sparklines
// (hivecommons/hive#28700). The left menu's Clanker rows show how many
// instances each agent — one person's runners of one role — holds right now
// (the ×N count), but nothing recorded how that number got there: the
// contribute metrics sample the size of the whole fleet once an hour, and the
// live roster knows only the present moment. An operator could not see that
// an agent was scaled up overnight, or how much of a big agent was busy.
//
// This store samples the roster's per-group counts every
// clankerScaleSampleInterval and keeps, per group, a STEP-COMPRESSED series
// of (time, instances, busy instances): a point is appended only when a
// group's count or busy count moves, so a stable farm costs one point per
// group and a scale-up is recorded by the first sample that sees it. The
// series is mirrored to the spoke PVC, so the history survives a restart or
// a rolling upgrade instead of resetting to an empty sparkline.
//
// GET /api/clankers/scale-history serves each group's window: the steps to
// draw, the current count, the 24-hour minimum and maximum, and the time and
// size of the last change. The roster's own endpoint stays untouched: the
// rows keep their fast 5-second poll, and the sparkline data arrives on its
// own slow poll, so a refresh repaints only the sparklines.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// clankerScaleWindow is how far back the served history reaches: the 24
	// hours the sparkline draws.
	clankerScaleWindow = 24 * time.Hour

	// defaultClankerScaleFile is where the per-group series are mirrored on
	// the spoke PVC (same /data volume as the contribute metrics). Overridable
	// via HIVE_CLANKER_SCALE_FILE so tests can point it at a temp dir,
	// matching HIVE_METRICS_FILE.
	defaultClankerScaleFile = "/data/clanker-scale-history.json"

	// clankerScaleServeMaxPoints caps the steps one group serves. A busy
	// group's series can hold a point per sample (the busy count moves
	// whenever an instance starts or finishes work); the sparkline draws at
	// 56 CSS pixels, so anything past ~96 steps is invisible — serving the
	// last step of each 15-minute slot keeps the shape (and the exact last
	// change, reported separately) while the payload stays small.
	clankerScaleServeMaxPoints = 96
)

// clankerScaleSampleInterval is how often the sampler reads the roster. A
// var (not const) so tests can inject a short interval. 30s bounds both how
// late a scale change can be recorded and how long a flapping busy count can
// make the series; the roster read itself answers in milliseconds
// (clanker_roster.go), so the loop stays cheap.
var clankerScaleSampleInterval = 30 * time.Second

// getClankerScaleFile resolves the PVC path for the persisted series,
// overridable for tests via HIVE_CLANKER_SCALE_FILE (mirrors
// getMetricsFile).
func getClankerScaleFile() string {
	if v := os.Getenv("HIVE_CLANKER_SCALE_FILE"); v != "" {
		return v
	}
	return defaultClankerScaleFile
}

// clankerScalePoint is one step of a group's series: from T until the next
// point (or now) the group held N instances, B of them busy.
type clankerScalePoint struct {
	T time.Time `json:"t"`
	N int       `json:"n"`
	B int       `json:"b"`
}

// clankerScaleKey is the series key: the roster's own group identity, a role
// and a lowercased login (a task-driven session declares no role, so its key
// is the empty role plus the login). The client's rows carry the same pair
// as data attributes and rebuild the key the same way.
func clankerScaleKey(role, login string) string {
	return role + "\x00" + strings.ToLower(strings.TrimSpace(login))
}

// clankerScaleRowBusy reports whether a roster row state counts as work. The
// six busy words (clanker_roster.go, clanker_activity.go) are the shaded part
// of the sparkline; idle and connecting are not work.
func clankerScaleRowBusy(state string) bool {
	switch state {
	case clankerStateWorking, clankerStateReviewing, clankerStateClaiming,
		clankerStateDelivering, clankerStateProducing, codeStateRemediating:
		return true
	}
	return false
}

// clankerScalePersistShape is the on-disk JSON: one series per group key.
// Field names are the load/persist contract; a file written before a group
// existed simply has no key for it, which loads as "no history yet".
type clankerScalePersistShape struct {
	Points    map[string][]clankerScalePoint `json:"points"`
	UpdatedAt string                         `json:"updated_at,omitempty"`
}

// clankerScaleStore is the concurrency-safe per-group series. Points are
// appended only on change (step compression), pruned to the window, and
// mirrored to the PVC on every change.
type clankerScaleStore struct {
	mu     sync.Mutex
	points map[string][]clankerScalePoint
	path   string
	logger *slog.Logger
}

// newClankerScaleStore builds an empty store. Call load() to restore prior
// history from the PVC.
func newClankerScaleStore(path string, logger *slog.Logger) *clankerScaleStore {
	return &clankerScaleStore{
		points: make(map[string][]clankerScalePoint),
		path:   path,
		logger: logger,
	}
}

// load restores the series from the PVC file. A missing file is a clean
// no-op (first boot); a corrupt or unreadable file is logged and ignored —
// the store starts empty rather than crashing, matching the contribute
// metrics loader's resilience contract.
func (st *clankerScaleStore) load() {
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
	var stored clankerScalePersistShape
	if err := json.Unmarshal(data, &stored); err != nil {
		if st.logger != nil {
			st.logger.Warn("clanker scale history corrupt — starting with empty history",
				"path", st.path, "error", err)
		}
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.points = make(map[string][]clankerScalePoint, len(stored.Points))
	for key, series := range stored.Points {
		if len(series) == 0 {
			continue
		}
		st.points[key] = append([]clankerScalePoint(nil), series...)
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
func (st *clankerScaleStore) persistLocked() {
	if st == nil || st.path == "" {
		return
	}
	shape := clankerScalePersistShape{Points: st.points}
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

// record folds one roster sample into the series: a group whose count or
// busy count moved gets a new point; a group the roster no longer lists
// scaled to zero and gets a zero point so the line shows the drop when it
// returns; nothing else changes. groups is keyed by clankerScaleKey.
func (st *clankerScaleStore) record(now time.Time, groups map[string]clankerScalePoint) {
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
		st.points[key] = append(series, clankerScalePoint{T: now, N: cur.N, B: cur.B})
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
		st.points[key] = append(series, clankerScalePoint{T: now, N: 0, B: 0})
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
func (st *clankerScaleStore) pruneLocked(now time.Time) bool {
	cutoff := now.Add(-clankerScaleWindow)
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
func clankerScaleClipWindow(series []clankerScalePoint, now time.Time) []clankerScalePoint {
	cutoff := now.Add(-clankerScaleWindow)
	drop := 0
	for drop < len(series) && series[drop].T.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		series = series[drop-1:]
	}
	return series
}

// clankerScaleChange is a group's last scale change: when it happened and
// the count on each side of it.
type clankerScaleChange struct {
	At   string `json:"at"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

// clankerScaleGroupHistory is one group's served window: the steps to draw
// (downscaled to clankerScaleServeMaxPoints), the current count, the 24-hour
// minimum and maximum, and the last change. Points is empty only when the
// group has no history yet (a hive younger than the feature, or a group
// never seen by the sampler).
type clankerScaleGroupHistory struct {
	Points     []clankerScalePoint `json:"points"`
	Current    int                 `json:"current"`
	Min        int                 `json:"min"`
	Max        int                 `json:"max"`
	LastChange *clankerScaleChange `json:"last_change,omitempty"`
}

// history serves every group's window at now. live is the roster sample the
// caller just read (keyed by clankerScaleKey): a live group's Current is its
// live count — the ×N the row shows — while a group that is gone serves the
// last recorded count (zero). Reads never mutate the store.
func (st *clankerScaleStore) history(now time.Time, live map[string]int) map[string]clankerScaleGroupHistory {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]clankerScaleGroupHistory, len(st.points))
	for key, series := range st.points {
		clipped := clankerScaleClipWindow(series, now)
		if len(clipped) == 0 {
			continue
		}
		cur := clipped[len(clipped)-1].N
		if n, ok := live[key]; ok {
			cur = n
		}
		hist := clankerScaleGroupHistory{
			Points:  clankerScaleDownscale(clipped, now),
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
				hist.LastChange = &clankerScaleChange{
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

// clankerScaleDownscale keeps a series small enough to draw: at most one
// step per 1/maxSlots of the window, keeping the LAST point of each slot
// (the value the slot ends at) and always the final point, so the line's
// right end is exact. A series already within the cap is served as recorded.
func clankerScaleDownscale(series []clankerScalePoint, now time.Time) []clankerScalePoint {
	if len(series) <= clankerScaleServeMaxPoints {
		return append([]clankerScalePoint(nil), series...)
	}
	start := now.Add(-clankerScaleWindow)
	slot := clankerScaleWindow / time.Duration(clankerScaleServeMaxPoints)
	slotOf := func(p clankerScalePoint) int64 { return int64(p.T.Sub(start) / slot) }
	out := make([]clankerScalePoint, 0, clankerScaleServeMaxPoints+1)
	for i, p := range series {
		if i == len(series)-1 || slotOf(series[i+1]) != slotOf(p) {
			out = append(out, p)
		}
	}
	return out
}

// clankerScaleHistoryResponse is GET /api/clankers/scale-history.
type clankerScaleHistoryResponse struct {
	OK          bool                                `json:"ok"`
	GeneratedAt string                              `json:"generated_at"`
	WindowHours int                                 `json:"window_hours"`
	Groups      map[string]clankerScaleGroupHistory `json:"groups"`
}

// clankerScaleGroups reads the roster the sparklines are about: one entry
// per person+role group (a task-driven session declares no role, so its key
// is the empty role), carrying the live instance count and how many of them
// were busy.
func (s *Server) clankerScaleGroups(now time.Time) map[string]clankerScalePoint {
	if s == nil {
		return nil
	}
	agents, taskAgents := s.clankerRosterBoth(now)
	count := func(rows []FrontendClankerAgent, out map[string]clankerScalePoint) {
		for _, a := range rows {
			key := clankerScaleKey(a.Role, a.Login)
			p := out[key]
			p.N++
			if clankerScaleRowBusy(a.State) {
				p.B++
			}
			out[key] = p
		}
	}
	out := make(map[string]clankerScalePoint)
	count(agents, out)
	count(taskAgents, out)
	return out
}

// clankerScaleHistoryStore lazily builds the per-Server scale history store,
// loading any prior series from the PVC on first use. Guarded by a sync.Once
// so the zero-value Server needs no constructor change (matching
// contributeMetricsStore's lazy pattern).
func (s *Server) clankerScaleHistoryStore() *clankerScaleStore {
	s.clankerScaleOnce.Do(func() {
		s.clankerScale = newClankerScaleStore(getClankerScaleFile(), s.logger)
		s.clankerScale.load()
	})
	return s.clankerScale
}

// clankerScaleHistoryPayload builds the endpoint answer at now: the served
// window per group, with each live group's current count read from the
// roster at this moment.
func (s *Server) clankerScaleHistoryPayload(now time.Time) clankerScaleHistoryResponse {
	groups := s.clankerScaleGroups(now)
	live := make(map[string]int, len(groups))
	for key, p := range groups {
		live[key] = p.N
	}
	return clankerScaleHistoryResponse{
		OK:          true,
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		WindowHours: int(clankerScaleWindow / time.Hour),
		Groups:      s.clankerScaleHistoryStore().history(now, live),
	}
}

// handleClankerScaleHistory serves GET /api/clankers/scale-history: the
// per-group 24-hour scale history behind the left menu's sparklines. A
// dashboard read behind the same authentication as the roster, never cached,
// read-only (the series is written only by the sampler loop).
func (s *Server) handleClankerScaleHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSONStatus(w, http.StatusOK, s.clankerScaleHistoryPayload(time.Now()))
}

// StartClankerScaleHistory samples the roster's per-group counts every
// clankerScaleSampleInterval until ctx is cancelled, so the sparkline series
// grows while the hive is up. The first sample is taken at once, so a fresh
// hive starts its history immediately; a hive that restored history from the
// PVC records a change only if the value actually moved across the restart.
// The loop runs under the named panic guard (#28086).
func (s *Server) StartClankerScaleHistory(ctx context.Context) {
	store := s.clankerScaleHistoryStore()
	spawnBackgroundLoop(s.logger, "clanker-scale-history", func() {
		sample := func() {
			now := time.Now()
			store.record(now, s.clankerScaleGroups(now))
		}
		sample()
		ticker := time.NewTicker(clankerScaleSampleInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sample()
			}
		}
	})
}
