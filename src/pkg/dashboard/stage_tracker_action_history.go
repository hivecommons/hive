package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Row action history: the short list behind the history icon in the tracker
// row's time column. It is read from the operator action ledger
// (operator_actions.go), the per-item record the dashboard already keeps on
// disk, so it survives restarts and upgrades and costs one in-memory lookup
// per row. Nothing here reads audit.jsonl.

const (
	// stageTrackerActionHistoryMax is how many of an item's newest actions a
	// row carries; the rest are counted in action_history_earlier.
	stageTrackerActionHistoryMax = 10
	// stageTrackerActionHistoryNoteMax caps, in characters, the text a person
	// typed (a direction, a reason) on one history line.
	stageTrackerActionHistoryNoteMax = 80
	// operatorActionReleaseClaim is a claim released through
	// DELETE /api/claims/{owner}/{repo}/{number}.
	operatorActionReleaseClaim = "release-claim"
	// operatorActionReleasedDetail is the status word a recorded claim
	// release carries.
	operatorActionReleasedDetail = "claim released"
	// operatorActionAutoNotePrefix opens the note of a decision the hive
	// started by itself (review_question_autodecide.go).
	operatorActionAutoNotePrefix = "auto: "
)

// StageTrackerActionHistoryEntry is one line of a row's action history.
type StageTrackerActionHistoryEntry struct {
	At time.Time `json:"at"`
	// By is the login of the person who acted, without a leading "@".
	By string `json:"by,omitempty"`
	// Action says what they did in plain words ("Approved", "Put on hold").
	Action string `json:"action"`
	// Note is what it led to or what they typed, cut to
	// stageTrackerActionHistoryNoteMax.
	Note string `json:"note,omitempty"`
	// On is the pull request the action was taken on when that is not the
	// row's own item (an issue row carries its pull requests' actions).
	On int `json:"on,omitempty"`
}

// actionHistoryWords is one action in two forms: done for an action that
// took effect, asked for one that did not (failed, changed nothing).
type actionHistoryWords struct{ done, asked string }

var actionHistoryLabels = map[string]actionHistoryWords{
	operatorActionApprove:             {"Approved", "Approve"},
	operatorActionGiveDirection:       {"Gave direction", "Give direction"},
	operatorActionCloseSuperseded:     {"Closed as superseded", "Close as superseded"},
	operatorActionWontFix:             {"Closed as won't fix", "Close as won't fix"},
	operatorActionCloseRead:           {"Closed", "Close"},
	operatorActionCloseIssue:          {"Closed the issue", "Close the issue"},
	operatorActionReleaseFiledForHelp: {"Let the filer work on it", "Let the filer work on it"},
	operatorActionGiveBackToAgents:    {"Gave it back to agents", "Give it back to agents"},
	operatorActionOwnerWillDo:         {"Said: I will do it", "Say: I will do it"},
	operatorActionLetHiveDecide:       {"Let hive decide", "Let hive decide"},
	operatorActionHold:                {"Put on hold", "Put on hold"},
	operatorActionRelease:             {"Released hold", "Release hold"},
	operatorActionAcceptTriage:        {"Accepted triage", "Accept triage"},
	operatorActionMarkNeedsHuman:      {"Marked as needing a person", "Mark as needing a person"},
	operatorActionConfirmSentinel:     {"Confirmed safe", "Confirm safe"},
	operatorActionMergeNow:            {"Merged", "Merge now"},
	operatorActionAllowCI:             {"CI allowed to run", "Allow CI to run"},
	operatorActionQueueMerge:          {"Approved and queued for merge", "Approve and queue for merge"},
	operatorActionReauthor:            {"Asked for a re-author", "Ask for a re-author"},
	operatorActionAdopt:               {"Adopted", "Adopt"},
	operatorActionAdoptNow:            {"Adopted", "Adopt"},
	operatorActionReroute:             {"Rerouted", "Reroute"},
	operatorActionReleaseQueue:        {"Released to the fix queue", "Release to the fix queue"},
	operatorActionReleaseClaim:        {"Released claim", "Release claim"},
}

// actionHistoryTypedNote lists the actions whose stored note is text a
// person typed for the item; other notes name the button they pressed.
var actionHistoryTypedNote = []string{operatorActionGiveDirection, operatorActionMarkNeedsHuman, operatorActionReleaseClaim, operatorActionHold}

// actionHistoryKeptVerdicts are the verdicts that change nothing and leave the
// step to a person.
var actionHistoryKeptVerdicts = []string{string(delegatedecision.VerdictRecommendOnly), string(delegatedecision.VerdictOwnerOnly), string(delegatedecision.VerdictRefused)}

// actionHistoryByPerson reports whether a ledger record is something a
// person did. Following or unfollowing a pull request is a private bookmark,
// like a star, and a decision the hive started by itself is not a person's.
func actionHistoryByPerson(a OperatorAction, hiveID string) bool {
	if a.Action == operatorActionWatch || a.Action == operatorActionUnwatch {
		return false
	}
	if hiveOwnStep(a) != "" {
		return true // not a person's, and shown: it is what became of the item
	}
	if a.ActorKind == actorKindHuman {
		return true
	}
	// A record written before actor_kind existed, or by the hive itself.
	return !strings.EqualFold(strings.TrimSpace(a.Actor), hiveID) && !strings.HasPrefix(a.Note, operatorActionAutoNotePrefix)
}

// hiveOwnStep is what the hive did by itself with an item it would otherwise
// have asked about (lone_ask.go, simple_takeover.go), "" for any other record.
func hiveOwnStep(a OperatorAction) string {
	if kind, ok := autoActionKindOf(a); !ok || kind != autoActionKindTakeover && kind != autoActionKindDecided {
		return ""
	}
	_, what, _ := strings.Cut(strings.TrimPrefix(a.Note, autoActionNotePrefix), ": ")
	return what
}

// actionHistoryClip cuts s to limit characters, ending in "…" when cut.
func actionHistoryClip(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return strings.TrimRightFunc(string(r[:limit-1]), unicode.IsSpace) + "…"
}

// actionHistoryRef writes a recorded target as "#N" when it is a number.
func actionHistoryRef(target string) string {
	t := strings.TrimPrefix(strings.TrimSpace(target), "#")
	if n, err := strconv.Atoi(t); err == nil && n > 0 {
		return "#" + strconv.Itoa(n)
	}
	return strings.TrimSpace(target)
}

// actionHistoryEntry writes one ledger record as a history line.
// kind is the item's: a decision on an issue sends it to workers, it approves
// nothing for merge. before is when the same button was last pressed on it.
func actionHistoryEntry(a OperatorAction, kind delegatedecision.Kind, before time.Time) StageTrackerActionHistoryEntry {
	e := StageTrackerActionHistoryEntry{At: a.At, By: strings.TrimPrefix(strings.TrimSpace(a.Actor), "@")}
	words, known := actionHistoryLabels[a.Action]
	if !known {
		plain := delegatedecision.CapitalizeFirst(strings.ReplaceAll(a.Action, "-", " "))
		words = actionHistoryWords{plain, plain}
	}
	if what := hiveOwnStep(a); what != "" {
		words = actionHistoryWords{"The hive decided", "The hive decided"}
		if a.Outcome == operatorActionOutcomeApplied {
			e.Action, e.Note = words.done, actionHistoryClip(what, stageTrackerActionHistoryNoteMax)
			return e
		}
	}
	switch a.Outcome {
	case operatorActionOutcomeFailed:
		e.Action, e.Note = words.asked, "did not go through"
		return e
	case operatorActionOutcomeNoOp, operatorActionOutcomeNoEffect:
		e.Action, e.Note = words.asked, "nothing changed"
		return e
	case operatorActionOutcomeBlocked:
		e.Action, e.Note = words.asked, "blocked"
		return e
	}
	e.Action = words.done
	target := strings.TrimPrefix(strings.TrimSpace(a.Target), "@")
	switch a.Action {
	case operatorActionCloseSuperseded:
		if ref := actionHistoryRef(a.Target); ref != "" {
			e.Action += " by " + ref
		}
	case operatorActionReroute:
		if target != "" {
			e.Action += " to " + target
		}
	case operatorActionReleaseClaim:
		if target != "" && !strings.EqualFold(target, e.By) {
			e.Action += " held by " + target
		}
	case operatorActionLetHiveDecide:
		switch {
		case a.Outcome == operatorActionOutcomePending:
			e.Note = "still deciding"
		case a.Rule == delegatedecision.CannotDecideRule(noProgressKind):
			e.Action, e.Note = words.asked, "no change: it would be the same decision again"
			if !before.IsZero() {
				e.Note = "no change: same decision as " + before.UTC().Format(noProgressDay)
			}
		case delegatedecision.IsCannotDecide(a.Rule):
			// Nothing was decided or recommended: say why.
			e.Action = words.asked
			e.Note = "not decided: " + strings.TrimPrefix(a.Detail, delegatedecision.CannotDecidePrefix)
		case slices.Contains(actionHistoryKeptVerdicts, a.Verdict):
			// "A person confirms" is followed by the thing to confirm, or it
			// is not written (hivecommons/hive#27736).
			e.Note = "left to a person"
			if a.Ask != "" {
				e.Note += ": " + a.Ask
			}
		case kind == delegatedecision.KindIssue && a.Verdict == string(delegatedecision.VerdictApprove):
			e.Note = "sent back to workers"
		case a.Verdict != "":
			e.Note = delegatedecision.VerdictPlainOn(delegatedecision.Verdict(a.Verdict), kind)
		default:
			e.Note = strings.TrimPrefix(strings.TrimPrefix(a.Detail, "hive decided: "), "decided: ")
		}
	case operatorActionMergeNow, operatorActionQueueMerge:
		if a.Outcome == operatorActionOutcomePending {
			e.Action = words.asked
			e.Note = "in progress"
		}
	}
	if slices.Contains(actionHistoryTypedNote, a.Action) {
		e.Note = a.Note
	}
	e.Note = actionHistoryClip(e.Note, stageTrackerActionHistoryNoteMax)
	return e
}

// stageTrackerActionHistory turns ledger records into a row's history: what
// people did, oldest first, cut to the newest stageTrackerActionHistoryMax.
// earlier counts the older lines left out. own is the row's own number;
// records carries each item's records under its number; kind is the row's.
func stageTrackerActionHistory(own int, kind delegatedecision.Kind, records map[int][]OperatorAction, hiveID string) (entries []StageTrackerActionHistoryEntry, earlier int) {
	for number, list := range records {
		on := delegatedecision.KindPR // an issue's row carries its pull requests' actions
		if number == own {
			on = kind
		}
		var decided time.Time
		for _, a := range list {
			before := decided
			if a.Action == operatorActionLetHiveDecide {
				decided = a.At
			}
			if !actionHistoryByPerson(a, hiveID) {
				continue
			}
			e := actionHistoryEntry(a, on, before)
			if number != own {
				e.On = number
			}
			entries = append(entries, e)
		}
	}
	// Stable, so two actions in the same instant keep the order they were
	// recorded in.
	slices.SortStableFunc(entries, func(a, b StageTrackerActionHistoryEntry) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return a.On - b.On
	})
	if len(entries) > stageTrackerActionHistoryMax {
		earlier = len(entries) - stageTrackerActionHistoryMax
		entries = slices.Clone(entries[earlier:])
	}
	return entries, earlier
}

// applyActionHistory stamps action_history onto every tracker item somebody
// acted on. An issue row also carries the actions taken on its linked pull
// requests, because one row stands for both.
func (s *Server) applyActionHistory(items []StageTrackerItem) {
	st := s.operatorActions()
	if st == nil {
		return
	}
	have := map[string]bool{}
	for _, k := range st.Keys() {
		have[k] = true
	}
	if len(have) == 0 {
		return
	}
	hiveID := s.delegateHiveID()
	for i := range items {
		it := &items[i]
		numbers := []int{it.Number}
		for _, lp := range it.LinkedPRs {
			if lp.Number > 0 && !slices.Contains(numbers, lp.Number) {
				numbers = append(numbers, lp.Number)
			}
		}
		var records map[int][]OperatorAction
		for _, n := range numbers {
			if !have[operatorActionKey(it.Repo, n)] {
				continue
			}
			if records == nil {
				records = map[int][]OperatorAction{}
			}
			records[n] = st.List(it.Repo, n)
		}
		if records == nil {
			continue
		}
		it.ActionHistory, it.ActionHistoryEarlier = stageTrackerActionHistory(it.Number, delegatedecision.Kind(it.Kind), records, hiveID)
	}
}

// recordClaimRelease remembers a claim released through the claims route, so
// the row's history lists it beside the decisions. reason is what the person
// typed, "" when they typed nothing.
func (s *Server) recordClaimRelease(c claims.Claim, repo string, number int, by, reason string) {
	a := OperatorAction{
		Action: operatorActionReleaseClaim, Actor: by, ActorKind: actorKindHuman, At: time.Now().UTC(),
		Note: truncateOperatorNote(reason), Target: c.Holder, Outcome: operatorActionOutcomeApplied, Detail: operatorActionReleasedDetail,
	}
	if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repo, number)); ok {
		a.Stage = rec.Stage.Number()
	}
	if err := s.operatorActions().Record(repo, number, a); err != nil && s.logger != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	s.invalidateStageTrackerCache()
}

// RecordHeldByCommand remembers a `/hive hold` comment, so the row says who held
// the item and why, as it does for a hold set on the dashboard.
func (s *Server) RecordHeldByCommand(repo string, number int, actor, note string) {
	if s == nil {
		return
	}
	a := OperatorAction{Action: operatorActionHold, Actor: actor, ActorKind: actorKindHuman, At: time.Now().UTC(), Note: truncateOperatorNote(note), Outcome: operatorActionOutcomeApplied, Detail: "/hive hold"}
	if err := s.operatorActions().Record(repo, number, a); err != nil && s.logger != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	s.invalidateStageTrackerCache()
}
