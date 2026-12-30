package stagelabels

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// The move log keeps every stage change of every item
// (hivecommons/hive#28364). The store itself cannot: a record holds the last
// HistoryLimit moves, is dropped when its item leaves the pipeline, and is
// written out whole on every save, so it has to stay small. The log is only
// ever added to, one short line per move, in one file per month beside the
// store, and a month is deleted as a whole once it is older than the retention.
// Nothing decides anything from it: it answers how long work stood where, and
// how often it came back.

const (
	// DefaultMoveRetention is how long a move is kept unless
	// dashboard.work_flow.stage_history_days says otherwise.
	DefaultMoveRetention = 90 * 24 * time.Hour
	// movesDir is the log's directory, beside the store's file.
	movesDir       = "stage-moves"
	movesExt       = ".jsonl"
	movesMonth     = "2006-01"
	movesPruneWait = 24 * time.Hour
	// movesPendingMax bounds what is held while the log cannot be written.
	movesPendingMax = 20000
	movesLineMax    = 1 << 16
)

// Move is one stage change. From None is an item's first stage, To None its
// leaving the pipeline: merged, closed, or no longer staged.
type Move struct {
	Key  string    `json:"k"`
	From Stage     `json:"f,omitempty"`
	To   Stage     `json:"t,omitempty"`
	At   time.Time `json:"at"`
	// Reason is the class of the reason (ReasonClass).
	Reason    string `json:"w,omitempty"`
	Regressed bool   `json:"r,omitempty"`
	// Undone takes back the item's last move: it never reached the label.
	Undone bool `json:"u,omitempty"`
	// Began marks the line written when the log was started: moves from its
	// time on are complete, the ones before are what the records still held.
	Began bool `json:"began,omitempty"`
}

var moveRetention atomic.Int64

// SetMoveRetention sets how long moves are kept, for every store of this
// process. Zero or less is DefaultMoveRetention.
func SetMoveRetention(d time.Duration) { moveRetention.Store(int64(max(d, 0))) }

func currentMoveRetention() time.Duration {
	if d := time.Duration(moveRetention.Load()); d > 0 {
		return d
	}
	return DefaultMoveRetention
}

func (s *Store) movesPath() string { return filepath.Join(filepath.Dir(s.path), movesDir) }

// noteMoveLocked queues a move for the next save. Callers hold s.mu.
func (s *Store) noteMoveLocked(m Move) {
	if s.path == "" || strings.HasPrefix(m.Key, trustPromotionKeyPrefix) {
		return
	}
	m.Reason = ReasonClass(m.Reason)
	if len(s.moves) >= movesPendingMax {
		s.moves = s.moves[1:]
	}
	s.moves = append(s.moves, m)
}

// flushMovesLocked writes the queued moves. A failure keeps them for the next
// save and is never the save's: the store matters more. Callers hold s.mu and
// the cross-process lock.
func (s *Store) flushMovesLocked() {
	dir := s.movesPath()
	moves := s.moves
	if len(moveMonths(dir)) == 0 { // also when an earlier start failed halfway
		moves = s.firstMovesLocked()
	}
	if len(moves) > 0 {
		if err := appendMoves(dir, moves); err != nil {
			slog.Warn("stage move log not written", "dir", dir, "error", err)
			return
		}
		s.moves = nil
	}
	if now := s.now(); now.Sub(s.movesPruned) >= movesPruneWait {
		s.movesPruned = now
		pruneMoves(dir, now.Add(-currentMoveRetention()))
	}
}

// firstMovesLocked starts a log with what the records still hold.
func (s *Store) firstMovesLocked() []Move {
	out := []Move{{At: s.now().UTC(), Began: true}}
	seen := map[Move]bool{}
	for key, r := range s.items {
		for _, h := range r.History {
			m := Move{Key: key, From: h.From, To: h.Stage, At: h.At, Reason: ReasonClass(h.Reason), Regressed: h.Regressed}
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, m := range s.moves {
		if !seen[m] {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func appendMoves(dir string, moves []Move) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	months := map[string]*bytes.Buffer{}
	for _, m := range moves {
		line, err := json.Marshal(m)
		if err != nil {
			return err
		}
		month := m.At.UTC().Format(movesMonth)
		if months[month] == nil {
			months[month] = &bytes.Buffer{}
		}
		months[month].Write(append(line, '\n'))
	}
	for month, lines := range months {
		f, err := os.OpenFile(filepath.Join(dir, month+movesExt), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = f.Write(lines.Bytes())
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

// moveMonths lists the log's months, oldest first.
func moveMonths(dir string) []time.Time {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []time.Time
	for _, e := range entries {
		if at, err := time.Parse(movesMonth, strings.TrimSuffix(e.Name(), movesExt)); err == nil && strings.HasSuffix(e.Name(), movesExt) {
			out = append(out, at)
		}
	}
	return out
}

// pruneMoves deletes the months that ended before cutoff.
func pruneMoves(dir string, cutoff time.Time) {
	for _, month := range moveMonths(dir) {
		if !month.AddDate(0, 1, 0).After(cutoff) {
			if err := os.Remove(filepath.Join(dir, month.Format(movesMonth)+movesExt)); err != nil {
				slog.Warn("old stage moves not deleted", "month", month.Format(movesMonth), "error", err)
			}
		}
	}
}

// Moves reads the log from the month of since on, in the order of time, with
// undone moves taken out. began is from when on it is complete, zero when
// there is no log yet. A line that cannot be read is skipped.
func (s *Store) Moves(since time.Time) (moves []Move, began time.Time) {
	if s == nil || s.path == "" {
		return nil, time.Time{}
	}
	dir := s.movesPath()
	for _, month := range moveMonths(dir) {
		// The start line is in the month the log began, which can be older.
		old := !month.AddDate(0, 1, 0).After(since)
		readMoves(filepath.Join(dir, month.Format(movesMonth)+movesExt), func(m Move) {
			switch {
			case m.Began:
				if began.IsZero() || m.At.Before(began) {
					began = m.At
				}
			case !old:
				moves = append(moves, m)
			}
		})
	}
	if began.IsZero() && len(moves) > 0 {
		began = moves[0].At // the month with the start line has been deleted
	}
	sort.SliceStable(moves, func(i, j int) bool { return moves[i].At.Before(moves[j].At) })
	return settleMoves(moves), began
}

func readMoves(path string, each func(Move)) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	lines.Buffer(make([]byte, 0, movesLineMax), movesLineMax)
	for lines.Scan() {
		var m Move
		if json.Unmarshal(lines.Bytes(), &m) == nil && !m.At.IsZero() {
			each(m)
		}
	}
}

// settleMoves drops undone moves and the second copy of a move that two pods
// saw during a rollout.
func settleMoves(moves []Move) []Move {
	last := map[string]int{} // the index in moves of an item's last move
	before := map[string][]int{}
	drop := map[int]bool{}
	for i, m := range moves {
		at, known := last[m.Key]
		if m.Undone {
			drop[i] = true
			if known {
				drop[at] = true
				if b := before[m.Key]; len(b) > 0 {
					last[m.Key], before[m.Key] = b[len(b)-1], b[:len(b)-1]
				} else {
					delete(last, m.Key)
				}
			}
			continue
		}
		if known && moves[at].To == m.To {
			drop[i] = true
			continue
		}
		if known {
			before[m.Key] = append(before[m.Key], at)
		}
		last[m.Key] = i
	}
	out := make([]Move, 0, len(moves)-len(drop))
	for i, m := range moves {
		if !drop[i] {
			out = append(out, m)
		}
	}
	return out
}
