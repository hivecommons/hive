package dashboard

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The board survives a restart (hivecommons/hive#28006).
//
// The rows of the activity monitor are derived from the last listing and from
// about twenty records that live only in the process: webhook deliveries, merge
// attempts, sweep results, connected workers. A new process has the listing
// back within seconds, and the rest only once its first cycle has run, minutes
// later. So the board itself is saved, each row with the facts it relies on and
// when each was read, and the next process shows those rows until it has read
// them itself.
//
// A saved row is judged by the same limits as any other
// (stage_tracker_freshness.go), by the true age of its facts. A row past a
// limit reads "checking" and is read again first
// (stage_tracker_restart_refresh.go).
//
// Saved rows are for showing. They are put on the served payload only
// (encodeStageTracker): what the hive itself acts on is buildStageTracker,
// which never contains one.

const (
	// stageTrackerSavedBoardSchema changes when a saved row can no longer be
	// read as what it meant; a file with another number is ignored.
	stageTrackerSavedBoardSchema = 1
	// stageTrackerSavedBoardMaxBytes bounds the file, written and read. Rows
	// are written in the order of stageTrackerReadFirst until it is full.
	stageTrackerSavedBoardMaxBytes = 8 << 20
	// stageTrackerSavedBoardSkew is how far ahead of this process's clock a
	// saved time may be: the previous process may have run on another node.
	stageTrackerSavedBoardSkew = time.Minute
	stageTrackerSavedBoardMode = 0o600
)

// stageTrackerSavedFact is one fact a saved row relies on (reliedOnFacts).
type stageTrackerSavedFact struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	// WithItem is true for a fact that was read with the item itself, which
	// is judged by no less than the listing's bound.
	WithItem bool `json:"with_item,omitempty"`
}

// stageTrackerSavedRow is one row as it was last shown.
type stageTrackerSavedRow struct {
	Item  StageTrackerItem        `json:"item"`
	Facts []stageTrackerSavedFact `json:"facts"`
	// OwnerWait is the kind of a plain "Waiting for you", which the health
	// line counts by and the payload does not carry per row.
	OwnerWait askpolicy.OwnerWaitKind `json:"owner_wait,omitempty"`
}

// stageTrackerSavedBoard is the file.
type stageTrackerSavedBoard struct {
	Schema  int               `json:"schema"`
	HiveID  string            `json:"hive_id"`
	SavedAt time.Time         `json:"saved_at"`
	Rows    []json.RawMessage `json:"rows"`
}

// stageTrackerBoardStore holds the saved board of the previous process while
// it is being shown, and writes this process's own.
type stageTrackerBoardStore struct {
	mu sync.Mutex
	// path is the file; empty until EnableStageTrackerSavedBoard.
	path string
	// loaded is set once the file was read, or is no longer wanted.
	loaded  bool
	savedAt time.Time
	rows    map[string]stageTrackerSavedRow
	// unread is what this process still has to read, first things first, and
	// window whether it is still showing the previous process's listing
	// (stage_tracker_restart_refresh.go).
	unread []trackerRefreshKey
	window bool
	// next is the newest board not written yet; armed is true while a write
	// is due and building while a build for one is.
	next            *stageTrackerBoardWrite
	armed, building bool
	wroteAt         time.Time
	// writeMu keeps writes in order.
	writeMu sync.Mutex
	// buildMu is held while a build for the file runs: whoever clears path and
	// then takes it knows that none is running and none will start.
	buildMu sync.Mutex
}

type stageTrackerBoardWrite struct {
	hiveID string
	at     time.Time
	rows   []stageTrackerSavedRow
}

// EnableStageTrackerSavedBoard saves the board to path and shows the one found
// there until this process has read the rows itself.
func (s *Server) EnableStageTrackerSavedBoard(path string) {
	if s == nil {
		return
	}
	s.savedBoard.mu.Lock()
	s.savedBoard.path = path
	s.savedBoard.mu.Unlock()
}

// stageTrackerBoardSaveInterval is
// dashboard.stage_tracker.board_save_interval_s; 0 means off.
func (s *Server) stageTrackerBoardSaveInterval() time.Duration {
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	return cfg.StageTrackerBoardSaveInterval()
}

func stageTrackerSavedKey(it StageTrackerItem) string {
	return it.Kind + "|" + stageTrackerItemKey(it.Repo, it.Number)
}

// read returns the previous process's rows, loading them on first use, so that
// a process that overlaps with its predecessor gets the newest board.
func (b *stageTrackerBoardStore) read(hiveID string, warn func(msg string, args ...any)) (map[string]stageTrackerSavedRow, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loaded || b.path == "" {
		return b.rows, b.savedAt
	}
	b.loaded = true
	rows, savedAt, err := loadStageTrackerBoard(b.path, hiveID)
	if err != nil {
		if !os.IsNotExist(err) {
			warn("the saved activity monitor board could not be read; rows wait for the first listing", "error", err)
		}
		return nil, time.Time{}
	}
	b.rows, b.savedAt = rows, savedAt
	return rows, savedAt
}

type stageTrackerBoardError string

func (e stageTrackerBoardError) Error() string { return string(e) }

const (
	errSavedBoardTooLarge = stageTrackerBoardError("the file is larger than the hive writes")
	errSavedBoardForeign  = stageTrackerBoardError("the file is from another hive or another format")
)

func loadStageTrackerBoard(path, hiveID string) (map[string]stageTrackerSavedRow, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, stageTrackerSavedBoardMaxBytes+1))
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(data) > stageTrackerSavedBoardMaxBytes {
		return nil, time.Time{}, errSavedBoardTooLarge
	}
	var board stageTrackerSavedBoard
	if err := json.Unmarshal(data, &board); err != nil {
		return nil, time.Time{}, err
	}
	if board.Schema != stageTrackerSavedBoardSchema || board.HiveID != hiveID || board.SavedAt.IsZero() {
		return nil, time.Time{}, errSavedBoardForeign
	}
	rows := make(map[string]stageTrackerSavedRow, len(board.Rows))
	for _, raw := range board.Rows {
		var row stageTrackerSavedRow
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, time.Time{}, err
		}
		if row.Item.Simple == nil {
			continue
		}
		if o := row.Item.Simple.Outcome; o != nil {
			o.ownerWait = row.OwnerWait
		}
		rows[stageTrackerSavedKey(row.Item)] = row
	}
	return rows, board.SavedAt, nil
}

// encodeStageTrackerBoard is the file for w, at most maxBytes long, and how
// many rows did not fit.
func encodeStageTrackerBoard(w stageTrackerBoardWrite, maxBytes int) ([]byte, int, error) {
	rows := slices.Clone(w.rows)
	slices.SortStableFunc(rows, func(a, b stageTrackerSavedRow) int {
		return cmp.Compare(stageTrackerReadFirst(a.Item), stageTrackerReadFirst(b.Item))
	})
	board := stageTrackerSavedBoard{Schema: stageTrackerSavedBoardSchema, HiveID: w.hiveID, SavedAt: w.at, Rows: []json.RawMessage{}}
	empty, err := json.Marshal(board)
	if err != nil {
		return nil, 0, err
	}
	size, dropped := len(empty), 0
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			return nil, 0, err
		}
		// One more byte for the comma.
		if size+len(raw)+1 > maxBytes {
			dropped++
			continue
		}
		size += len(raw) + 1
		board.Rows = append(board.Rows, raw)
	}
	data, err := json.Marshal(board)
	return data, dropped, err
}

// saveStageTrackerBoard notes the board just shown and writes it, at most once per interval.
func (s *Server) saveStageTrackerBoard(resp *StageTrackerResponse, now time.Time) {
	b := &s.savedBoard
	every := s.stageTrackerBoardSaveInterval()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.path == "" || every <= 0 {
		return
	}
	b.next = &stageTrackerBoardWrite{hiveID: resp.HiveID, at: now, rows: stageTrackerRowsToSave(resp, b.rows)}
	if b.armed {
		return
	}
	b.armed = true
	time.AfterFunc(max(0, every-time.Since(b.wroteAt)), s.flushStageTrackerBoard)
}

// flushStageTrackerBoard writes the newest board.
func (s *Server) flushStageTrackerBoard() {
	b := &s.savedBoard
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	path, next := b.path, b.next
	b.next, b.armed, b.wroteAt = nil, false, time.Now()
	b.mu.Unlock()
	if path == "" || next == nil {
		return
	}
	data, dropped, err := encodeStageTrackerBoard(*next, stageTrackerSavedBoardMaxBytes)
	if err == nil {
		err = atomicfile.WriteFile(path, data, stageTrackerSavedBoardMode)
	}
	if err != nil {
		s.stageTrackerBoardWarn("the activity monitor board could not be saved; after a restart its rows wait for the first listing", "error", err)
		return
	}
	if dropped > 0 {
		s.stageTrackerBoardWarn("the saved activity monitor board is full; some rows were left out", "left_out", dropped)
	}
}

func (s *Server) stageTrackerBoardWarn(msg string, args ...any) {
	if s != nil && s.deps != nil && s.deps.Logger != nil {
		s.deps.Logger.Warn(msg, args...)
	}
}

// buildStageTrackerBoardSoon builds the board for the file after a status
// publish, for a hive whose monitor nobody has open. A board built meanwhile
// for a reader serves as well.
func (s *Server) buildStageTrackerBoardSoon() {
	every := s.stageTrackerBoardSaveInterval()
	b := &s.savedBoard
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.path == "" || every <= 0 || b.building {
		return
	}
	b.building = true
	time.AfterFunc(every, func() { b.build(s) })
}

// build is the build buildStageTrackerBoardSoon armed, run for s. The file
// may have been turned off since; then nobody wants the board. It is a method
// of the store, which owns its locks, so that Server does not grow a method
// for it (shape_admission_test.go, hivecommons/hive#28368).
func (b *stageTrackerBoardStore) build(s *Server) {
	b.buildMu.Lock()
	defer b.buildMu.Unlock()
	b.mu.Lock()
	b.building = false
	wanted := b.path != ""
	b.mu.Unlock()
	if !wanted {
		return
	}
	if status := s.currentTrackerStatus(); status != nil {
		s.stageTrackerPayloadFrom(context.Background(), status, time.Now().UTC(), false, false)
	}
}

func (s *Server) currentTrackerStatus() *StatusPayload {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.status
}

// stageTrackerWorkerConnected reports whether w, or its review, names a worker
// by what this process hears from it now.
func stageTrackerWorkerConnected(w *StageTrackerWork) bool {
	return w != nil && (w.heartbeat || w.listed || stageTrackerWorkerConnected(w.Review))
}

// stageTrackerRowsNamingWorkers keys the rows of items that name a connected
// worker: on the row itself, on a pull request nested under it, or on the item
// it is blocked on.
func stageTrackerRowsNamingWorkers(items []StageTrackerItem) map[string]bool {
	own := map[string]bool{}
	for _, it := range items {
		if it.LiveHolder != nil || stageTrackerWorkerConnected(it.Work) {
			own[stageTrackerItemKey(it.Repo, it.Number)] = true
		}
	}
	out := maps.Clone(own)
	for _, it := range items {
		nested := slices.ContainsFunc(it.LinkedPRs, func(lp StageTrackerLinkedPR) bool {
			return stageTrackerWorkerConnected(lp.Work) || own[stageTrackerItemKey(it.Repo, lp.Number)]
		})
		blocker := it.Simple != nil && it.Simple.blockerWork != "" && slices.ContainsFunc(stageTrackerBlockedRefs(it), func(ref github.BlockedRef) bool {
			ref = ref.In(it.Repo)
			return own[stageTrackerItemKey(ref.Repo, ref.Number)]
		})
		if nested || blocker {
			out[stageTrackerItemKey(it.Repo, it.Number)] = true
		}
	}
	return out
}

// stageTrackerRowsToSave is the rows of resp that show a status, each with the
// age of what it relies on. A row that came from the previous process keeps
// the times it came with. A row whose facts carry no time is not saved, and
// neither is one that names a connected worker: a restarted hive has heard from
// nobody, so such a row reads "checking" until it is read again.
func stageTrackerRowsToSave(resp *StageTrackerResponse, previous map[string]stageTrackerSavedRow) []stageTrackerSavedRow {
	f := resp.freshness
	if f.now.IsZero() {
		f.now = resp.GeneratedAt
	}
	out := make([]stageTrackerSavedRow, 0, len(resp.Items))
	worked := stageTrackerRowsNamingWorkers(resp.Items)
	for _, it := range resp.Items {
		if it.Simple == nil || it.Simple.Checking || it.Simple.Unread || worked[stageTrackerItemKey(it.Repo, it.Number)] {
			continue
		}
		row := stageTrackerSavedRow{Item: it}
		if o := it.Simple.Outcome; o != nil {
			row.OwnerWait = o.ownerWait
		}
		if it.fromSavedBoard {
			row.Facts = previous[stageTrackerSavedKey(it)].Facts
		} else {
			for _, kind := range freshnessKinds {
				if reliedOnFacts(it)[kind] {
					at, withItem := f.observedAtOfKind(it, kind)
					row.Facts = append(row.Facts, stageTrackerSavedFact{Kind: kind, At: at, WithItem: withItem})
				}
			}
		}
		if len(row.Facts) == 0 || slices.ContainsFunc(row.Facts, func(fact stageTrackerSavedFact) bool { return fact.At.IsZero() }) {
			continue
		}
		out = append(out, row)
	}
	return out
}

// savedRowCurrent reports whether a saved row may be shown for live, the same
// row as this process builds it: every fact is within its limit, and nothing
// this process knows is newer than the row.
func (f trackerFreshness) savedRowCurrent(row stageTrackerSavedRow, savedAt time.Time, live StageTrackerItem) bool {
	// A limit an operator turned off says a running hive never doubts that
	// fact. It says nothing about a hive that was down.
	defaults := trackerFreshness{limits: stageTrackerFreshnessLimitsFor(nil)}
	var openAt time.Time
	// This process read the item again, and it is what the row says it is.
	readAt := f.observedAt(live.Repo, live.Number, live.Kind == "pr")
	unchanged := !f.restoredAt.IsZero() && readAt.After(f.restoredAt) && savedRowUnchanged(row.Item, live)
	for _, fact := range row.Facts {
		if fact.Kind == freshnessKindOpen && unchanged && readAt.After(fact.At) {
			fact.At = readAt
		}
		limit := cmp.Or(f.limitOfKind(fact.Kind), defaults.limitOfKind(fact.Kind))
		if fact.WithItem {
			limit = max(limit, f.listingFloor)
		}
		if fact.At.IsZero() || fact.At.After(f.now.Add(stageTrackerSavedBoardSkew)) || f.now.Sub(fact.At) > limit {
			return false
		}
		if fact.Kind == freshnessKindOpen {
			openAt = fact.At
		}
	}
	if openAt.IsZero() {
		return false
	}
	it := row.Item
	switch {
	case !strings.EqualFold(it.Head, live.Head) && !openAt.After(f.observedAt(live.Repo, live.Number, live.Kind == "pr")):
		// Another head, and not a newer one.
		return false
	case live.LastOperatorAction != nil && live.LastOperatorAction.At.After(savedAt):
		return false
	case live.StageSince != nil && live.StageSince.After(savedAt):
		return false
	case stageTrackerWaitDeadlinePast(it, f.now) && !it.Simple.WaitOverdue:
		// The row names a time that has passed since.
		return false
	}
	return true
}

// savedRowUnchanged reports whether live is the item the saved row was made of:
// the same head, title and labels, and as much a draft.
func savedRowUnchanged(saved, live StageTrackerItem) bool {
	draft := func(it StageTrackerItem) bool { return slices.Contains(it.Modifiers, "draft") }
	labels := func(it StageTrackerItem) []string { return slices.Sorted(slices.Values(it.Labels)) }
	return strings.EqualFold(saved.Head, live.Head) && saved.Title == live.Title && draft(saved) == draft(live) &&
		slices.Equal(labels(saved), labels(live))
}

// savedRowKnowsMore reports whether the saved row of a pull request stays
// although this process has read the item: nothing on it changed, and its
// checks, which a listing does not carry, are not read yet. The row would
// otherwise lose its status until they are (hivecommons/hive#28250).
func savedRowKnowsMore(saved, live StageTrackerItem) bool {
	known := func(a *StageTrackerActivity) bool { return a != nil && a.State != "" && a.State != "unknown" }
	return live.Kind == "pr" && live.LiveHolder == nil && !known(live.CIActivity) && known(saved.CIActivity) && savedRowUnchanged(saved, live)
}

// savedRowReadPrefix starts the sentence that says how old a restored row is.
const savedRowReadPrefix = "Last read before the hive restarted, at "

// restored is the item of a saved row, marked with its age: that of the oldest
// fact it relies on. A row that asks keeps its question as it is.
func (row stageTrackerSavedRow) restored() StageTrackerItem {
	it := row.Item
	it.fromSavedBoard = true
	if it.Simple == nil || len(row.Facts) == 0 {
		return it
	}
	at := row.Facts[0].At
	for _, fact := range row.Facts {
		if fact.At.Before(at) {
			at = fact.At
		}
	}
	simple := *it.Simple
	simple.RestoredFrom = &at
	// After two restarts in a row the sentence is there already.
	simple.Why, _, _ = strings.Cut(simple.Why, savedRowReadPrefix)
	simple.Why = strings.TrimSpace(simple.Why)
	if !simple.NeedsDecision && !simple.Blocked && simple.Marker == "" {
		simple.Why = strings.TrimSpace(simple.Why + " " + savedRowReadPrefix + at.UTC().Format("15:04 UTC") + ".")
	}
	it.Simple = &simple
	return it
}

// stageTrackerShowSavedBoard fills the rows this process has not read yet from
// the board the previous one showed, and brings every count that is taken from
// the rows in line. It works on a copy of the items: the built ones stay as
// they are for the readers that act on them.
func (s *Server) stageTrackerShowSavedBoard(resp *StageTrackerResponse) {
	b := &s.savedBoard
	f := resp.freshness
	if f.restoredAt.IsZero() {
		b.done()
		return
	}
	if len(resp.Items) == 0 {
		return
	}
	var saved map[string]stageTrackerSavedRow
	var savedAt time.Time
	if s.stageTrackerBoardSaveInterval() > 0 {
		saved, savedAt = b.read(resp.HiveID, s.stageTrackerBoardWarn)
	}
	items := slices.Clone(resp.Items)
	shown := 0
	// Pull requests first: an issue drawn on its pull request's row says what
	// that one says.
	prs := map[string]*StageTrackerItem{}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || it.Simple == nil {
			continue
		}
		row, ok := saved[stageTrackerSavedKey(*it)]
		ok = ok && (it.Simple.Unread || savedRowKnowsMore(row.Item, *it)) && f.savedRowCurrent(row, savedAt, *it)
		if it.Simple.Unread && !ok {
			continue
		}
		if ok {
			*it = row.restored()
			shown++
		}
		prs[stageTrackerItemKey(it.Repo, it.Number)] = it
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Simple == nil {
			continue
		}
		next := *it
		if !it.Simple.Unread {
			// Read, and drawn from a pull request whose saved row stays.
			if pr := prs[stageTrackerItemKey(it.Repo, it.Simple.PR)]; pr != nil && pr.fromSavedBoard && !it.Simple.Checking && stageTrackerFollowPR(&next, prs) {
				*it = next
			}
			continue
		}
		if kind, _ := f.checkingKind(next); kind != "" {
			row, ok := saved[stageTrackerSavedKey(next)]
			if !ok || !f.savedRowCurrent(row, savedAt, next) {
				continue
			}
			next = row.restored()
		}
		if !stageTrackerFollowPR(&next, prs) {
			continue
		}
		*it = next
		shown++
	}
	var unread []StageTrackerItem
	for i := range items {
		it := &items[i]
		if it.Simple == nil || !it.Simple.Unread {
			continue
		}
		if row, ok := saved[stageTrackerSavedKey(*it)]; ok {
			unread = append(unread, row.Item)
		} else {
			unread = append(unread, *it)
		}
		if shown > 0 {
			// The rest of the board is current, so this row says for itself
			// that it is not, as on a hive that did not restart.
			row := *it.Simple
			row.Unread, row.Checking, row.Fact, row.Why = false, true, simpleFactChecking, simpleWhyChecking
			it.Simple = &row
		}
	}
	b.stillUnread(unread)
	if shown > 0 || len(unread) == 0 {
		resp.Restart = nil
	}
	if shown == 0 {
		return
	}
	resp.Items = items
	stageTrackerRecount(resp)
}

// stageTrackerFollowPR gives an issue drawn on its pull request's row that
// row's state, and reports whether the issue has a current state at all.
func stageTrackerFollowPR(it *StageTrackerItem, prs map[string]*StageTrackerItem) bool {
	number := it.Simple.PR
	if number == 0 || it.Simple.Own {
		// Its own state: only a saved one, since this process has none yet.
		return it.fromSavedBoard
	}
	pr := prs[stageTrackerItemKey(it.Repo, number)]
	if pr == nil {
		return false
	}
	if it.fromSavedBoard && pr.fromSavedBoard {
		return true
	}
	if slices.ContainsFunc(it.LinkedPRs, func(lp StageTrackerLinkedPR) bool {
		return lp.Number == number && lp.DrawnUnder != 0 && lp.DrawnUnder != it.Number
	}) {
		return false
	}
	state := *pr.Simple
	state.PR = number
	it.Simple, it.Work = &state, pr.Work
	return true
}

// stageTrackerRecount takes every total of the payload from its rows again.
func stageTrackerRecount(resp *StageTrackerResponse) {
	resp.NeedsHuman, resp.OnHold, resp.WaitingOnPR = 0, 0, 0
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.NeedsHuman {
			resp.NeedsHuman++
		}
		if it.OnHold {
			resp.OnHold++
		}
		if it.WaitingOnPR {
			resp.WaitingOnPR++
		}
	}
	if resp.Health != nil {
		var rows []askpolicy.Outcome
		checking := 0
		for _, i := range stageTrackerRowIndices(resp.Items) {
			row := resp.Items[i].Simple
			switch {
			case row == nil:
			case row.Checking:
				checking++
			case row.Outcome != nil:
				rows = append(rows, row.Outcome.counted())
			}
		}
		health := askpolicy.Summarise(rows)
		health.NoteChecking(checking)
		resp.Health = &health
	}
	stageTrackerAlignWaiting(resp)
	stageTrackerCountBeyondDecisions(resp)
	sort.SliceStable(resp.Items, stageTrackerLess(resp.Items))
	resp.Rows = len(stageTrackerRowIndices(resp.Items))
}

// counted is the outcome as the health line counts it.
func (o *StageTrackerOutcome) counted() askpolicy.Outcome {
	out := askpolicy.Outcome{State: askpolicy.State(o.State)}
	if o.Ask != "" {
		out.Ask = &askpolicy.Ask{Kind: askpolicy.AskKind(o.Ask)}
	}
	if o.ownerWait != "" {
		out.Wait = &askpolicy.OwnerWait{Kind: o.ownerWait}
	}
	return out
}
