package dashboard

import (
	"sync"
	"time"
)

// The merge train tested as a stack on the Activity Monitor
// (hivecommons/hive#26342, on #26315). The lanes log every stack event with
// the base's running totals; this block is those totals and the refs being
// tested, read from the same durable ledgers, so an operator can follow a
// stack without the log. It rides GET /api/stage-tracker beside
// base_preparation and the Merge queue popover draws it.

// StageTrackerMergeTrainStackSlot is one ref being tested, front first.
type StageTrackerMergeTrainStackSlot struct {
	// Number is the member pull request the ref was built from.
	Number int `json:"number"`
	// Position is the ref's 1-based place in the stack.
	Position int `json:"position"`
	// Ref is the throwaway branch CI runs on.
	Ref string `json:"ref"`
	// Proven is true when the ref passed every required check.
	Proven bool `json:"proven,omitempty"`
	// Waiting names a required check that has not reported on the ref yet.
	Waiting string `json:"waiting,omitempty"`
	// BuiltAt is when the ref was built.
	BuiltAt time.Time `json:"built_at"`
}

// StageTrackerMergeTrainStack is one base's stack on the Activity Monitor:
// the refs being tested with their members and checks, and the base's
// running totals.
type StageTrackerMergeTrainStack struct {
	// Repo is owner/repo; BaseRef the base the stack stands on.
	Repo    string `json:"repo"`
	BaseRef string `json:"base_ref"`
	// Enabled is false when the repository is no longer opted in: the totals
	// stand, but nothing is being tested and the next pass deletes the refs.
	Enabled bool `json:"enabled"`
	// RequiredChecks are the checks that prove a ref (the repository's
	// setting), Depth the effective members tested at once.
	RequiredChecks []string `json:"required_checks,omitempty"`
	Depth          int      `json:"depth"`
	// Slots are the refs being tested, front first.
	Slots []StageTrackerMergeTrainStackSlot `json:"slots,omitempty"`
	// PausedWhy says why no stack is built on the base for now.
	PausedWhy string `json:"paused_why,omitempty"`

	// Totals since the repository opted in, from the durable ledger.
	// Rounds counts the passes that built at least one ref: CI cycles.
	Rounds     int `json:"rounds"`
	Merged     int `json:"merged"`
	RefsBuilt  int `json:"refs_built"`
	RefsWasted int `json:"refs_wasted"`
	Ejected    int `json:"ejected"`
	// HeadsPushed counts branch updates the hive made to a pull request in
	// the stack. It must stay 0: a stacked member's head never moves.
	HeadsPushed int `json:"heads_pushed"`
	// MergesPerCycle is Merged / Rounds: the members merged per CI cycle,
	// the number the one-at-a-time refresh caps at 1.
	MergesPerCycle float64 `json:"merges_per_cycle"`
	// HeadsPerMerged is HeadsPushed / Merged: heads per merged pull request,
	// 0 when nothing was pushed; the one-at-a-time refresh pays at least one
	// refresh head per behind pull request.
	HeadsPerMerged float64 `json:"heads_per_merged"`
}

// stackLedgerReadMemo remembers the last ledger read error between tracker
// builds, so a state volume that stays unreadable says so once an hour
// instead of once per poll (the same discipline the hourly "merge train
// stalled" line keeps, stage_tracker_merge_train_eta.go).
type stackLedgerReadMemo struct {
	mu      sync.Mutex
	lastAt  time.Time
	lastErr string
}

// due reports whether this error deserves a log line now: the first time it
// appears, a different error, or the same one back after an hour.
func (m *stackLedgerReadMemo) due(err error, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err.Error() == m.lastErr && now.Sub(m.lastAt) < time.Hour {
		return false
	}
	m.lastAt, m.lastErr = now, err.Error()
	return true
}

// stackLedgerRead is the process-wide memo. It lives at package level, not
// on Server, on purpose: a field there shifts every route registration in
// server.go below it and drags the 36 api-reference citations with it
// (#26342), while v6 moves the same citations for its own server.go edits.
var stackLedgerRead stackLedgerReadMemo

// stageTrackerMergeTrainStacks reads the durable stack ledgers and projects
// them with the live settings. A reader that is absent or unreadable yields
// no stacks: the readout is evidence, never a guess, and a hive without a
// state volume has none. An unreadable one still gets one line an hour
// naming the error, so an operator sees why the blocks vanished.
func (s *Server) stageTrackerMergeTrainStacks(now time.Time) []StageTrackerMergeTrainStack {
	if s == nil || s.deps == nil || s.deps.MergeTrainStacks == nil || s.deps.Config == nil {
		return nil
	}
	ledgers, err := s.deps.MergeTrainStacks()
	if err != nil {
		if stackLedgerRead.due(err, now) && s.logger != nil {
			s.logger.Warn("merge train stack readout unavailable: reading the ledgers failed", "error", err)
		}
		return nil
	}
	if len(ledgers) == 0 {
		return nil
	}
	cfg := s.deps.Config.AutoMerge.MergeTrain.Stack
	out := make([]StageTrackerMergeTrainStack, 0, len(ledgers))
	for _, l := range ledgers {
		row := StageTrackerMergeTrainStack{
			Repo: l.Repo, BaseRef: l.BaseRef,
			Rounds: l.Stack.Metrics.Rounds, Merged: l.Stack.Metrics.Merged,
			RefsBuilt: l.Stack.Metrics.RefsBuilt, RefsWasted: l.Stack.Metrics.RefsWasted,
			Ejected: l.Stack.Metrics.Ejected, HeadsPushed: l.Stack.Metrics.HeadsPushed,
		}
		if entry, ok := cfg.Find(l.Repo); ok {
			row.Enabled = true
			row.RequiredChecks = append([]string(nil), entry.RequiredChecks...)
			row.Depth = cfg.EffectiveDepth(entry)
		}
		// A pause that has lapsed no longer says anything: the next pass
		// builds again.
		if now.Before(l.Stack.PausedUntil) {
			row.PausedWhy = l.Stack.PausedWhy
		}
		for i, slot := range l.Stack.Slots {
			row.Slots = append(row.Slots, StageTrackerMergeTrainStackSlot{
				Number: slot.Number, Position: i + 1, Ref: slot.Ref,
				Proven: slot.Proven, Waiting: slot.Waiting, BuiltAt: slot.BuiltAt,
			})
		}
		if row.Rounds > 0 {
			row.MergesPerCycle = float64(row.Merged) / float64(row.Rounds)
		}
		if row.Merged > 0 {
			row.HeadsPerMerged = float64(row.HeadsPushed) / float64(row.Merged)
		}
		out = append(out, row)
	}
	return out
}
