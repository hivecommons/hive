package stagelabels

// Enforce is the ONE place a hive-owned label set is written (hivecommons/hive
// #12525; #12512 is the item that showed why). Before it, each writer — the issue reconciler, the PR
// lanes, the claim-ledger hooks — planned from whatever label snapshot it
// happened to hold and wrote the difference, and the claim hooks wrote only
// an add. An issue the reconciler had just staged 010 took a contributor
// claim seconds later; the hook added stage/020 and the issue carried two
// stages until the claim lapsed. Every writer now goes through Enforce,
// which re-reads the item when a write is due so a label another writer
// added since the snapshot is seen, and leaves exactly one `stage/NNN-*`.

import (
	"context"
	"errors"
	"strings"
)

// Item is the kind of item a stage is written to.
type Item int

const (
	// IssueItem and PRItem are forge kinds with stage labels. CandidateItem
	// is one record per image digest or tag and has no forge stage label.
	IssueItem Item = iota
	PRItem
	CandidateItem
)

// Labeler is the label I/O Enforce needs on one forge item.
type Labeler interface {
	// Labels returns the item's current labels (a fresh read, not a cache).
	Labels(ctx context.Context, owner, repo string, number int) ([]string, error)
	AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error
	// RemoveLabel treats an absent label (404) as success.
	RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error
}

// Outcome reports what Enforce wrote.
type Outcome struct {
	Added   []string
	Removed []string
	// Healed is set when the fresh read carried more than one stage label:
	// a duplicate another writer left behind that this pass removed.
	Healed bool
	// Reread is set when the item was re-read before writing.
	Reread bool
	// Clamped is set when the stage asked for does not apply to the item's
	// kind (a PR stage on an issue, an issue stage on a PR) and was replaced
	// by Stage.For before planning (hivecommons/hive#12451). Wanted is the
	// stage the caller asked for; Stage is what was enforced.
	Clamped bool
	Wanted  Stage
	Stage   Stage
	// Suppressed is set when the write-back gate kept the planned labels
	// off the item (a contributor PR nobody opted in, below the level
	// stage labels need): the stage is tracked internally only.
	// SuppressedReason is the gate's reason, for the record and the
	// dashboard.
	Suppressed       bool
	SuppressedReason string
	// Debounced is set when the stage engine held a PR's stage-label move
	// because the desired stage has not been stable for
	// governor.labels.stage.debounce (hivecommons/hive#22942). The stage
	// label was not changed; the stage record already carries the new
	// stage. Non-stage labels (role, author kind, stalled, DCO, merge
	// method, model labels) were still written.
	Debounced bool
	// ParkKept is set when the fresh read of an issue carried
	// stage/045-needs-decision, the caller's hint did not, and the caller
	// wanted another stage in its place: the issue was parked on a person
	// after the caller read it, so nothing was written and the label stays
	// (hivecommons/hive#26577). Stage is then IssueNeedsDecision, the
	// stage the issue was left wearing; Wanted is the stage asked for.
	ParkKept bool
}

// Changed reports whether any label was written.
func (o Outcome) Changed() bool { return len(o.Added)+len(o.Removed) > 0 }

// Enforce makes the item of kind k carry exactly want. hint is the label
// set the caller's cycle already has (the list payload); when it implies no
// change nothing is read or written, so an unchanged item stays free. When
// it implies a write — including when it already carries two stage labels —
// the item is re-read and the plan recomputed from truth. Removes happen
// before adds so a transient state never shows two stages. A failed remove
// does not stop the others; the first error is returned after the adds.
// want.Stage is clamped to the stages the Table allows on k (Stage.For), so
// a PR-only stage never lands on an issue and vice versa; Outcome.Clamped
// reports when that happened.
//
// One write is refused: when k is IssueItem, the fresh read carries
// stage/045-needs-decision, hint does not, and want.Stage is another stage
// (not None), the issue was parked on a person after the caller read it.
// Nothing is written and Outcome.ParkKept is set (hivecommons/hive#26577).
func Enforce(ctx context.Context, l Labeler, k Item, owner, repo string, number int, hint []string, want Desired) (Outcome, error) {
	var out Outcome
	if l == nil {
		return out, errors.New("stagelabels: nil labeler")
	}
	want.Stage, out = clampFor(k, want.Stage, out)
	add, remove := Plan(hint, want)
	if len(add)+len(remove) == 0 {
		return out, nil
	}
	fresh, err := l.Labels(ctx, owner, repo, number)
	if err != nil {
		return out, err
	}
	out.Reread = true
	if keepsFreshDecisionPark(k, hint, fresh, want.Stage) {
		// The caller derived want from labels that predate the park, and
		// on an issue the label is the only record of the park. Write
		// nothing: the next pass reads the label and derives from it
		// (hivecommons/hive#26577).
		out.ParkKept = true
		out.Stage = IssueNeedsDecision
		return out, nil
	}
	if answeredSinceHint(k, hint, fresh, want.Stage) {
		// A maintainer answered the issue after the caller read its labels. A
		// stage/045 written now would park it again, and nothing takes that
		// label off later. Write nothing: the next pass derives from the
		// fresh labels (hivecommons/hive#27086).
		out.Stage = Current(fresh)
		return out, nil
	}
	out.Healed = len(StageLabels(fresh)) > 1
	add, remove = Plan(fresh, want)
	return applyPlan(ctx, l, owner, repo, number, add, remove, out)
}

// EnforceStage sets the pipeline stage on an item of kind k whose other
// hive-owned labels (role, author kind, health) the caller has no opinion
// about: the claim-ledger hooks, which know a claim began but not what the
// lanes think. It always re-reads, keeps the role, author-kind and health
// labels it finds, and leaves exactly stage among `stage/NNN-*` (None clears
// them all). Retired labels (`claimed`, `hive/in-progress`, `🐝 covered by
// PR`, the `author/<tier>` role spellings — re-written as `role/<tier>`)
// come off too.
func EnforceStage(ctx context.Context, l Labeler, k Item, owner, repo string, number int, stage Stage) (Outcome, error) {
	return EnforceStageAdding(ctx, l, k, owner, repo, number, stage)
}

// EnforceStageAdding is EnforceStage that also puts extra (non-stage labels
// the caller owns, such as a claim's `hive/claimed-by-<agent>`) on the item
// in the same add call when they are missing, so a claim is one read and at
// most one add. Stage labels in extra are ignored; stage decides those.
func EnforceStageAdding(ctx context.Context, l Labeler, k Item, owner, repo string, number int, stage Stage, extra ...string) (Outcome, error) {
	var out Outcome
	if l == nil {
		return out, errors.New("stagelabels: nil labeler")
	}
	stage, out = clampFor(k, stage, out)
	fresh, err := l.Labels(ctx, owner, repo, number)
	if err != nil {
		return out, err
	}
	out.Reread = true
	out.Healed = len(StageLabels(fresh)) > 1
	want := Desired{Stage: stage, Role: RoleOf(fresh)}
	for _, lab := range fresh {
		if lab == StalledLabel {
			want.Stalled = true
		}
		// A model-owned spelling of the same stage (#19611) is the bound
		// model's label, not a stale one: a hook that only knows the stage
		// keeps it rather than swapping in the built-in slug the model's
		// writer would swap straight back.
		if s, ok := StageOfLabel(lab); ok && s == stage && stage != None && want.StageLabel == "" {
			want.StageLabel = strings.TrimSpace(lab)
		}
	}
	add, remove := Plan(fresh, want)
	for _, lab := range extra {
		lab = strings.TrimSpace(lab)
		if lab == "" || IsStageLabel(lab) || Owned(lab) || contains(fresh, lab) || contains(add, lab) {
			continue
		}
		add = append(add, lab)
	}
	return applyPlan(ctx, l, owner, repo, number, add, remove, out)
}

// clampFor records the asked-for stage in out and returns the stage that
// may be written to an item of kind k.
func clampFor(k Item, want Stage, out Outcome) (Stage, Outcome) {
	out.Wanted = want
	out.Stage = want.For(k)
	out.Clamped = out.Stage != want
	return out.Stage, out
}

// keepsFreshDecisionPark reports whether Enforce must drop its write because
// an issue was parked on a person after the caller read it: fresh carries
// stage/045-needs-decision (any spelling StageOfLabel reads as
// IssueNeedsDecision), hint does not, and the caller wants another stage in
// its place. A caller that wants no stage at all (None: the issue is closed
// or leaving the pipeline) still clears the label, and a caller whose hint
// already carried the park has seen it and decided (hivecommons/hive#26577).
func keepsFreshDecisionPark(k Item, hint, fresh []string, want Stage) bool {
	if k != IssueItem || want == None || want == IssueNeedsDecision {
		return false
	}
	return carriesStage(fresh, IssueNeedsDecision) && !carriesStage(hint, IssueNeedsDecision)
}

// A recorded decision swaps these two labels on an issue: the question comes
// off and the answer goes on.
const (
	parkQuestionLabel = "needs-human"
	parkAnswerLabel   = "approved-direction"
)

// answeredSinceHint reports whether Enforce must drop a stage/045 write
// because a maintainer answered the issue after the caller read it: hint
// carries needs-human and no approved-direction, fresh carries the reverse.
// A needs-human that is gone with no new answer beside it does not count
// (hivecommons/hive#27086).
func answeredSinceHint(k Item, hint, fresh []string, want Stage) bool {
	return k == IssueItem && want == IssueNeedsDecision && !carriesStage(fresh, IssueNeedsDecision) &&
		contains(hint, parkQuestionLabel) && !contains(hint, parkAnswerLabel) &&
		!contains(fresh, parkQuestionLabel) && contains(fresh, parkAnswerLabel)
}

// carriesStage reports whether labels holds a stage label that reads as s.
func carriesStage(labels []string, s Stage) bool {
	for _, l := range labels {
		if got, ok := StageOfLabel(l); ok && got == s {
			return true
		}
	}
	return false
}

func contains(labels []string, label string) bool {
	for _, l := range labels {
		if strings.TrimSpace(l) == label {
			return true
		}
	}
	return false
}

func applyPlan(ctx context.Context, l Labeler, owner, repo string, number int, add, remove []string, out Outcome) (Outcome, error) {
	var firstErr error
	stageRemoveFailed := false
	for _, lab := range remove {
		if err := l.RemoveLabel(ctx, owner, repo, number, lab); err != nil {
			// A stage label we could not remove must not be joined by the
			// derived one: that would leave the item wearing two stages.
			// The next pass retries the removal before the add. The label
			// is lowercased first because Plan emits a removal in the
			// spelling it found, and IsStageLabel's prefix cut is
			// case-sensitive; a mis-cased stray must count the same way.
			if IsStageLabel(strings.ToLower(strings.TrimSpace(lab))) {
				stageRemoveFailed = true
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out.Removed = append(out.Removed, lab)
	}
	if stageRemoveFailed {
		// Land every non-stage label (role, author kind, health, DCO,
		// model labels) but hold the stage label back until the stray one
		// is gone.
		kept := add[:0]
		for _, lab := range add {
			if !IsStageLabel(lab) {
				kept = append(kept, lab)
			}
		}
		add = kept
	}
	if len(add) > 0 {
		if err := l.AddLabels(ctx, owner, repo, number, add); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			out.Added = append(out.Added, add...)
		}
	}
	return out, firstErr
}

// IsStageLabel reports whether label is an ordered pipeline stage label
// (`stage/NNN-slug`, known or stale) as opposed to a health marker under the
// same prefix. The prefix is case-sensitive, as the stage engine's labels
// are; callers that match a label a person may have re-cased (Plan on
// current labels, applyPlan on a removal that failed) lowercase it first,
// so a mis-cased duplicate is counted and repaired the same way.
func IsStageLabel(label string) bool {
	rest, ok := strings.CutPrefix(label, Prefix)
	if !ok || len(rest) <= NumberWidth || rest[NumberWidth] != '-' {
		return false
	}
	for _, r := range rest[:NumberWidth] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// StageLabels returns every ordered stage label in labels, in input order.
// More than one is an invariant violation Enforce repairs.
func StageLabels(labels []string) []string {
	var out []string
	for _, l := range labels {
		if IsStageLabel(strings.TrimSpace(l)) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// RoleOf returns the admission tier a label set carries, or RoleNone. The
// current `role/<tier>` spelling wins; the retired `author/<tier>` spelling
// is honoured when no current one is present, so a hook that re-writes an
// item mid-migration carries the tier over instead of dropping it.
func RoleOf(labels []string) Role {
	legacy := RoleNone
	for _, l := range labels {
		l = strings.TrimSpace(l)
		for r, d := range roleDefs {
			if l == d.Name {
				return r
			}
			if legacy == RoleNone && l == r.LegacyLabel() {
				legacy = r
			}
		}
	}
	return legacy
}
