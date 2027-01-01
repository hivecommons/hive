package dashboard

// Stage-tracker label classification: the functions that turn a row's
// labels (and the stage store's record for it) into its modifier pills
// and stage, including the owner-configured hard-suppress label buckets
// (config.HardSuppressLabelsConfig, hivecommons/hive#29241). Moved out of
// stage_tracker.go and stage_tracker_caption.go so neither grows past its
// file-size ratchet baseline.

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func labelMatchesAny(lower string, candidates []string) bool {
	for _, c := range candidates {
		if t := strings.ToLower(strings.TrimSpace(c)); t != "" && t == lower {
			return true
		}
	}
	return false
}

// stageTrackerClassifyModifiers derives the row's markers from its labels,
// store record and draft flag, each with its class; reason is the lane's
// stage reason, read for the unauthorized step. Order is the pill priority.
func stageTrackerClassifyModifiers(labels []string, hiveID string, rec stagelabels.Record, hasRec bool, overrides map[string]time.Duration, now time.Time, draft bool, reason string) []stageTrackerModifier {
	return stageTrackerClassifyModifiersWith(labels, hiveID, rec, hasRec, overrides, now, draft, reason, config.HardSuppressLabelsConfig{})
}

func stageTrackerClassifyModifiersWith(labels []string, hiveID string, rec stagelabels.Record, hasRec bool, overrides map[string]time.Duration, now time.Time, draft bool, reason string, hs config.HardSuppressLabelsConfig) []stageTrackerModifier {
	needsHumanLabels := hs.EffectiveNeedsHuman()
	needsDecisionLabels := hs.EffectiveNeedsDecision()
	needsDirectionLabels := hs.EffectiveNeedsDirection()
	set := map[string]bool{}
	for _, l := range labels {
		switch lower := strings.ToLower(strings.TrimSpace(l)); {
		case lower == stagelabels.StalledLabel:
			set[modStalled] = true
		case lower == stagelabels.RegressedLabel:
			set[modRegressed] = true
		case labelMatchesAny(lower, needsHumanLabels):
			set[modNeedsHuman] = true
		case lower == needsDecisionLabel || lower == prNeedsDecisionLabel || lower == config.LegacyNeedsDecisionLabel ||
			labelMatchesAny(lower, needsDecisionLabels) || labelMatchesAny(lower, needsDirectionLabels):
			// The stage label is the park signal (hivecommons/hive#12683;
			// 045 on an issue, 085 on a PR); the retired spelling is read
			// until migrated, and owner-configured bucket overrides apply.
			set[modNeedsDecision] = true
		case lower == "needs-triage":
			// Still waiting on triage (reporter trust / maintainer look):
			// the Open row's action chip reads "triage needed".
			set[modNeedsTriage] = true
		case lower == stagelabels.PossiblyExisting.Label():
			set[modPossibleDupe] = true
		case lower == "needs-rebase":
			set[modNeedsRebase] = true
		case lower == "blocked":
			set[modBlocked] = true
		case lower == stagelabels.UnauthorizedLabel:
			set[modUnauthorized] = true
		case lower == prowWIPLabel:
			// Prow's WIP label is the draft marker, present whether or not
			// the snapshot's draft bit made it this far.
			draft = true
		}
	}
	if len(slices.DeleteFunc(holdLabels(labels, hiveID), func(l string) bool {
		return strings.EqualFold(strings.TrimSpace(l), prowWIPLabel)
	})) > 0 {
		set[modHold] = true
	}
	if hasRec {
		if stagelabels.Stalled(rec, overrides, now) {
			set[modStalled] = true
		}
		if rec.Regressed() {
			set[modRegressed] = true
		}
	}
	if draft {
		set[modDraft] = true
	}
	out := make([]stageTrackerModifier, 0, len(set))
	for _, m := range stageTrackerModifierOrder {
		if !set[m] {
			continue
		}
		actionable := true
		switch m {
		case modNeedsHuman, modNeedsDecision:
			actionable = false
		case modUnauthorized:
			actionable = stageTrackerUnauthorizedActionableNow(reason)
		}
		out = append(out, stageTrackerModifier{Name: m, ActionableNow: actionable})
	}
	return out
}

// stageTrackerModifiers splits a row's markers into the pills it draws
// (shown) and the merge-gate pills it holds back (deferred) until the PR
// reaches the gate band. Everything actionable now is always shown; a
// merge-gate marker is shown once stageTrackerPillsDeferred says the row
// is at or past the gate, or the row is an issue on its own stage.
func stageTrackerModifiers(labels []string, hiveID string, rec stagelabels.Record, hasRec bool, overrides map[string]time.Duration, now time.Time, draft bool, reason string, kind string, stage stagelabels.Stage, mirrored bool) (shown, deferred []string) {
	return stageTrackerModifiersWith(labels, hiveID, rec, hasRec, overrides, now, draft, reason, kind, stage, mirrored, config.HardSuppressLabelsConfig{})
}

func stageTrackerModifiersWith(labels []string, hiveID string, rec stagelabels.Record, hasRec bool, overrides map[string]time.Duration, now time.Time, draft bool, reason string, kind string, stage stagelabels.Stage, mirrored bool, hs config.HardSuppressLabelsConfig) (shown, deferred []string) {
	held := stageTrackerPillsDeferred(kind, stage.Number(), mirrored)
	for _, m := range stageTrackerClassifyModifiersWith(labels, hiveID, rec, hasRec, overrides, now, draft, reason, hs) {
		if m.ActionableNow || !held {
			shown = append(shown, m.Name)
		} else {
			deferred = append(deferred, m.Name)
		}
	}
	if shown == nil {
		shown = []string{}
	}
	return shown, deferred
}

// stageTrackerStaleDecisionRecord reports whether rec parks the item at
// 045/085 while its current labels carry no park signal at all — no stage
// label for the bay, no `needs-human`, no retired needs-decision spelling.
// The labels are the newer fact: the park lifted and the record is waiting
// on the engine's next reconcile. Not so when the write-back gate kept the
// labels off the item (a contributor PR without the opt-in label): the
// labels never carried the park, the record is the only stage there is,
// and dropping it read the row as an unclassified "PR in progress" for
// hours while the engine held it at 085.
func stageTrackerStaleDecisionRecord(rec stagelabels.Record, labels []string) bool {
	return stageTrackerStaleDecisionRecordWith(rec, labels, config.HardSuppressLabelsConfig{})
}

func stageTrackerStaleDecisionRecordWith(rec stagelabels.Record, labels []string, hs config.HardSuppressLabelsConfig) bool {
	if rec.Stage != stagelabels.NeedsDecision && rec.Stage != stagelabels.IssueNeedsDecision {
		return false
	}
	if rec.LabelsSuppressed {
		return false
	}
	needsHumanLabels := hs.EffectiveNeedsHuman()
	needsDecisionLabels := hs.EffectiveNeedsDecision()
	needsDirectionLabels := hs.EffectiveNeedsDirection()
	for _, l := range labels {
		switch lower := strings.ToLower(strings.TrimSpace(l)); {
		case lower == needsDecisionLabel || lower == prNeedsDecisionLabel ||
			lower == config.LegacyNeedsDecisionLabel || lower == config.DefaultNeedsHumanLabel || lower == config.DefaultNeedsDirectionLabel ||
			labelMatchesAny(lower, needsHumanLabels) || labelMatchesAny(lower, needsDecisionLabels) || labelMatchesAny(lower, needsDirectionLabels):
			return false
		}
	}
	return true
}

// stageByNumber resolves a table number to its stage (None when absent).
func stageByNumber(number int) stagelabels.Stage {
	for _, d := range stagelabels.Table {
		if d.Number == number {
			return d.Stage
		}
	}
	return stagelabels.None
}

// labelStage returns the stage carried by a `stage/NNN-slug` label, or None.
func labelStage(labels []string) stagelabels.Stage {
	for _, l := range labels {
		if n := stageNumber(l); n > 0 {
			if s := stageByNumber(n); s != stagelabels.None {
				return s
			}
		}
	}
	return stagelabels.None
}
