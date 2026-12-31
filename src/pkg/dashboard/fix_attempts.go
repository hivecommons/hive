package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Every worker's turn on a pull request that needed a push is kept on its stage
// record (hivecommons/hive#28269): who took it, when, and how it ended. The row
// lists them in its history, and the item's provenance card lists them under
// their own "Attempts to fix it" heading, in the same card as "Who has been on
// this"; the next worker is told what the last ones reported, and a pull
// request that keeps failing is counted in the health line. Nobody is asked
// about it.

const (
	// fixAttemptAction is what a history line calls such a turn.
	fixAttemptAction = "Worked on a fix"
	// fixAttemptNotesMax is how many earlier reports the next worker is given.
	fixAttemptNotesMax = 3
	// fixAttemptSettle is how long an ended claim may still be followed by its
	// report before the turn counts as one that left nothing.
	fixAttemptSettle = 2 * time.Minute
)

// openFixAttempt notes that login took repo#number at head. A renewed claim is
// the same turn.
func (s *Server) openFixAttempt(repo string, number int, head, login, model string, now time.Time) {
	if head == "" || login == "" {
		return
	}
	s.stageStoreOrShared().EditFixAttempts(stagelabels.Key(s.canonicalLaneRepo(repo), number), func(l []stagelabels.FixAttempt) []stagelabels.FixAttempt {
		if n := len(l); n > 0 && l[n-1].Outcome == "" && l[n-1].Head == head && l[n-1].SameWorker(login) {
			return l
		}
		return append(l, stagelabels.FixAttempt{At: now, By: login, Model: strings.TrimSpace(model), Head: head})
	})
}

// closeFixAttempt records what login reported on head: on the turn it opened —
// including one the board already settled as pushed when the head moved, so a
// late report replaces that verdict instead of adding the same turn twice — or
// as a turn of its own when the hive did not see it start.
func (s *Server) closeFixAttempt(repo string, number int, head, login, outcome, note string, now time.Time) {
	note = workerFindingText(note)
	s.stageStoreOrShared().EditFixAttempts(stagelabels.Key(s.canonicalLaneRepo(repo), number), func(l []stagelabels.FixAttempt) []stagelabels.FixAttempt {
		for i := len(l) - 1; i >= 0; i-- {
			if l[i].Open() && l[i].Head == head && l[i].SameWorker(login) {
				l[i].EndedAt, l[i].Outcome, l[i].Note = now, outcome, note
				return l
			}
		}
		return append(l, stagelabels.FixAttempt{At: now, EndedAt: now, By: login, Head: head, Outcome: outcome, Note: note})
	})
}

// settleFixAttempts ends the turns no worker reported on, from what the board
// sees: the head moved, CI judged the new one, or the worker is gone.
func (s *Server) settleFixAttempts(items []StageTrackerItem, store *stagelabels.Store, now time.Time) {
	for _, it := range items {
		if it.Kind != "pr" || it.Head == "" {
			continue
		}
		key := stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number)
		rec, _ := store.Get(key)
		if !slices.ContainsFunc(rec.FixAttempts, stagelabels.FixAttempt.Open) {
			continue
		}
		ci := StageTrackerActivity{}
		if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
			ci = *it.CIActivity
		}
		unheld, settle := s.simpleReworkUnheld(it, now), fixAttemptSettle
		if rec.Rerouted(it.Head) != "" {
			settle = max(settle, s.reroutePickupTimeout()) // it may wait in that worker's queue
		}
		store.EditFixAttempts(key, func(l []stagelabels.FixAttempt) []stagelabels.FixAttempt {
			for i := range l {
				a := &l[i]
				if a.Outcome == "" && a.Head != it.Head {
					a.Outcome, a.Pushed, a.EndedAt = stagelabels.FixAttemptPushed, it.Head, now
				}
				switch {
				case a.Outcome == "" && unheld && now.Sub(a.At) >= settle:
					a.Outcome, a.EndedAt = stagelabels.FixAttemptNoCommit, now
				case a.Outcome != stagelabels.FixAttemptPushed:
				case a.Pushed != it.Head:
					a.Outcome = stagelabels.FixAttemptReplaced
				case stageTrackerActivityRed(ci):
					// The note reaches the next worker's title, and a check is named by
					// whoever wrote its workflow.
					a.Outcome, a.EndedAt, a.Note = stagelabels.FixAttemptRed, now, workerFindingText(strings.Join(stageTrackerRedChecks(ci), ", "))
				case stageTrackerCIKnownGreen(&ci):
					a.Outcome = stagelabels.FixAttemptFixed
				}
			}
			return l
		})
	}
}

// fixAttemptWords says how a turn ended.
func fixAttemptWords(a stagelabels.FixAttempt) string {
	with := func(text string) string {
		if a.Note != "" {
			return text + ": " + a.Note
		}
		return text
	}
	switch a.Outcome {
	case "":
		return "not finished"
	case stagelabels.FixAttemptNoCommit:
		return "ended without a commit"
	case stagelabels.FixAttemptPushed, stagelabels.FixAttemptReplaced:
		return "pushed a commit"
	case stagelabels.FixAttemptRed:
		if a.Note != "" {
			return "pushed, still red on " + a.Note
		}
		return "pushed, still red"
	case stagelabels.FixAttemptFixed:
		return "pushed, and its checks passed"
	case stagelabels.FixAttemptNotTaken:
		return "was handed it and did not pick it up"
	case clankerLaneOutcomeNoWorkNeeded:
		return with("nothing to change")
	case clankerLaneOutcomeNotWritable:
		return with("cannot push to the branch")
	case clankerLaneOutcomeSuperseded:
		return with("says it is already done elsewhere")
	case clankerLaneOutcomeBlocked:
		return with("blocked")
	}
	return with(strings.ReplaceAll(a.Outcome, "_", " "))
}

// failingAttempts is the pull request's unbroken run of failed turns since a
// person last decided on it.
func (s *Server) failingAttempts(repo string, number int) []stagelabels.FixAttempt {
	repo = s.canonicalLaneRepo(repo)
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	return rec.FailingAttempts(s.personDecidedAt(repo, number))
}

// failingSummary is one sentence about that run, "" when there is none.
func failingSummary(run []stagelabels.FixAttempt, now time.Time) string {
	if len(run) == 0 {
		return ""
	}
	last := run[len(run)-1]
	who := last.By
	if who == "" {
		who = "a worker"
	}
	return fmt.Sprintf("%s failed over %s; the last one, %s: %s", plural(len(run), "attempt"), formatSinceWords(now.Sub(run[0].At)), who, fixAttemptWords(last))
}

// fixAttemptHistory puts the turns on a row's history, beside what people did.
func fixAttemptHistory(attempts []stagelabels.FixAttempt) []StageTrackerActionHistoryEntry {
	var out []StageTrackerActionHistoryEntry
	for _, a := range attempts {
		if a.Outcome == "" {
			continue // the row says who has it now
		}
		e := StageTrackerActionHistoryEntry{At: a.At, By: a.By, Action: fixAttemptAction, Note: actionHistoryClip(fixAttemptWords(a), stageTrackerActionHistoryNoteMax)}
		if a.Model != "" {
			e.Action += " with " + a.Model
		}
		if !a.EndedAt.IsZero() {
			e.At = a.EndedAt
		}
		out = append(out, e)
	}
	return out
}

// applyFixAttemptHistory adds the turns to every pull request row, and to the
// issue row that stands for it.
func (s *Server) applyFixAttemptHistory(items []StageTrackerItem) {
	store := s.stageStoreOrShared()
	for i := range items {
		it := &items[i]
		numbers := []int{it.Number}
		for _, lp := range it.LinkedPRs {
			if lp.Number > 0 && !slices.Contains(numbers, lp.Number) {
				numbers = append(numbers, lp.Number)
			}
		}
		var add []StageTrackerActionHistoryEntry
		for _, n := range numbers {
			rec, _ := store.Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), n))
			for _, e := range fixAttemptHistory(rec.FixAttempts) {
				if n != it.Number {
					e.On = n
				}
				add = append(add, e)
			}
		}
		if len(add) == 0 {
			continue
		}
		all := append(slices.Clone(it.ActionHistory), add...)
		slices.SortStableFunc(all, func(a, b StageTrackerActionHistoryEntry) int { return a.At.Compare(b.At) })
		if cut := len(all) - stageTrackerActionHistoryMax; cut > 0 {
			it.ActionHistoryEarlier += cut
			all = all[cut:]
		}
		it.ActionHistory = all
	}
}

// itemAttempt is one such turn in an item's provenance.
type itemAttempt struct {
	Login   string `json:"login,omitempty"`
	Model   string `json:"model,omitempty"`
	At      string `json:"at"`
	Outcome string `json:"outcome"`
}

// itemAttemptsFor lists the turns on repo#number, newest first.
func (s *Server) itemAttemptsFor(repo string, number int) []itemAttempt {
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(repo), number))
	var out []itemAttempt
	for _, a := range slices.Backward(rec.FixAttempts) {
		out = append(out, itemAttempt{Login: a.By, Model: a.Model, At: a.At.UTC().Format(time.RFC3339), Outcome: fixAttemptWords(a)})
	}
	return out
}

// takeoverTitle puts what the last workers reported before the title every
// worker is shown, so the next one does not repeat the same dead end.
func (s *Server) takeoverTitle(it StageTrackerItem, title string) string {
	if _, on := s.prTakeoverLimit(); on && s.freshRunOwed(it) {
		title = "CI only needs to run again and the hive may not start it: merge the base branch in and push, or push an empty commit. " + title
	}
	var notes []string
	for _, a := range slices.Backward(s.failingAttempts(it.Repo, it.Number)) {
		if a.Note != "" && len(notes) < fixAttemptNotesMax && !slices.Contains(notes, fixAttemptWords(a)) {
			notes = append(notes, fixAttemptWords(a))
		}
	}
	if len(notes) == 0 {
		return title
	}
	return "Earlier workers did not get this through (" + strings.Join(notes, "; ") + "). Do not repeat that; find another way. " + title
}

// takeoverForOthers is why login is not offered a head it already gave back:
// for hub.pr_wait_offer_limit after the head went on offer again, other logins
// go first.
func (s *Server) takeoverForOthers(repo string, number int, head, login string, now time.Time) string {
	if !s.simpleWorkflow() || strings.TrimSpace(login) == "" {
		return ""
	}
	repo = s.canonicalLaneRepo(repo)
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	t := rec.WorkerTakeover
	if t.Count == 0 || head != "" && t.Head != head || !now.Before(t.At.Add(s.deps.Config.HubView().EffectivePRWaitOfferLimit())) {
		return ""
	}
	if !slices.ContainsFunc(rec.FailingAttempts(time.Time{}), func(a stagelabels.FixAttempt) bool { return a.Head == t.Head && a.SameWorker(login) }) {
		return ""
	}
	return "not offered to you yet: you had this commit already and it did not move, so another worker goes first"
}

// retryOfferedAt is when the hive last put the row's current head back on offer
// (simpleTakeOver), zero when it never did. The head has not moved for hours by
// then, so an offer limit counted from its last move would hand every retry out
// ahead of work nobody has tried yet (stageTrackerOfferPastLimit).
func (s *Server) retryOfferedAt(it StageTrackerItem) time.Time {
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
	if it.Head == "" || rec.WorkerTakeover.Head != it.Head || rec.WorkerTakeover.Count == 0 {
		return time.Time{}
	}
	return rec.WorkerTakeover.At
}

// laterOf is the later of two times.
func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// redPushRetryAt is when a pull request is offered again whose workers keep
// pushing commits that stay red. A full round of them
// (config.SimpleWorkflowMaxUnmovedTurns) waits like a round without a commit,
// so a check nobody can fix does not burn CI. Zero when nothing waits.
func (s *Server) redPushRetryAt(it StageTrackerItem) time.Time {
	limit, on := s.prTakeoverLimit()
	if !on {
		return time.Time{}
	}
	repo := s.canonicalLaneRepo(it.Repo)
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	red, last := 0, time.Time{}
	// The list keeps only the newest stagelabels.FixAttemptsMax turns; the red
	// pushes cut from it still count while the run reaches back to its start
	// and none of them ran before the person's last decision.
	decided := s.personDecidedAt(repo, it.Number)
	if len(rec.FixAttempts) > 0 && !rec.FixAttempts[0].At.Before(decided) &&
		!slices.ContainsFunc(rec.FixAttempts, func(a stagelabels.FixAttempt) bool { return a.Outcome == stagelabels.FixAttemptFixed }) {
		red = rec.RedDroppedSince(decided)
	}
	for _, a := range s.failingAttempts(it.Repo, it.Number) {
		if a.Outcome == stagelabels.FixAttemptRed {
			red, last = red+1, a.EndedAt
		}
	}
	if red < config.SimpleWorkflowMaxUnmovedTurns || red%config.SimpleWorkflowMaxUnmovedTurns != 0 {
		return time.Time{} // a round is under way
	}
	if rounds := red / config.SimpleWorkflowMaxUnmovedTurns; rounds > limit {
		return last.Add(s.prRetryPause(rounds - limit))
	}
	return time.Time{}
}

// countFailing is how many open pull requests have been failing for longer than
// the longest pause between two rounds.
func (s *Server) countFailing(items []StageTrackerItem, now time.Time) (n int, over time.Duration) {
	if !s.simpleWorkflow() {
		return 0, 0
	}
	over = s.deps.Config.HubView().EffectivePRRetryPauseMax()
	for _, it := range items {
		if it.Kind != "pr" || it.Stage >= stageTrackerHumanGateTerminal {
			continue
		}
		if run := s.failingAttempts(it.Repo, it.Number); len(run) > 0 && now.Sub(run[0].At) >= over {
			n++
		}
	}
	return n, over
}
