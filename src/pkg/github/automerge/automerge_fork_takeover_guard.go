package automerge

import (
	"slices"
	"strings"
)

// The one rule for what keeps the hive from taking a fork pull request over
// (hivecommons/hive#29176). The engine refuses the takeover by it, the note it
// leaves names the guard by it, and the dashboard row reads the same answer,
// so a row cannot promise a takeover the engine refuses.

// ForkTakeoverGuard names what holds the takeover; "" when nothing does.
type ForkTakeoverGuard string

const (
	ForkTakeoverWorkflowFiles   ForkTakeoverGuard = "workflow-files"
	ForkTakeoverSentinel        ForkTakeoverGuard = "sentinel"
	ForkTakeoverHeld            ForkTakeoverGuard = "held"
	ForkTakeoverLabel           ForkTakeoverGuard = "label"
	ForkTakeoverReviewer        ForkTakeoverGuard = "reviewer"
	ForkTakeoverForkChecks      ForkTakeoverGuard = "fork-guarded-checks"
	ForkTakeoverUnauthorized    ForkTakeoverGuard = "unauthorized"
	ForkTakeoverMaintainerEdits ForkTakeoverGuard = "maintainer-edits"
)

// ForkTakeoverFacts is what the rule reads. A caller leaves a fact it cannot
// see false.
type ForkTakeoverFacts struct {
	// WorkflowFiles: the head's own diff changes a file the hive never
	// publishes from a fork.
	WorkflowFiles bool
	// Sentinel: the security flag stands. It is also in the hive's hold
	// labels, so Held must not be set for it.
	Sentinel bool
	Held     bool
	// Label: a label that stops an adoption (adoptionBlocked).
	Label bool
	// Reviewer: a reviewer handed the head to a person.
	Reviewer bool
	// ForkChecks: only checks that refuse a fork are red.
	ForkChecks bool
	// Unauthorized: the head waits for a step GitHub refused the App.
	Unauthorized bool
	// NoMaintainerEdits: the fork does not allow edits by maintainers.
	NoMaintainerEdits bool
}

// Refusal is the first guard that holds the takeover.
func (f ForkTakeoverFacts) Refusal() ForkTakeoverGuard {
	switch {
	case f.WorkflowFiles:
		return ForkTakeoverWorkflowFiles
	case f.Sentinel:
		return ForkTakeoverSentinel
	case f.Held:
		return ForkTakeoverHeld
	case f.Label:
		return ForkTakeoverLabel
	case f.Reviewer:
		return ForkTakeoverReviewer
	case f.ForkChecks:
		return ForkTakeoverForkChecks
	case f.Unauthorized:
		return ForkTakeoverUnauthorized
	case f.NoMaintainerEdits:
		return ForkTakeoverMaintainerEdits
	}
	return ""
}

// Words says what the guard is, to follow "because" or "is that".
func (g ForkTakeoverGuard) Words() string {
	switch g {
	case ForkTakeoverWorkflowFiles:
		return "this head's own diff changes " + contributorLaneFencedFileList + ", which the hive never publishes from a fork"
	case ForkTakeoverSentinel:
		return "a security flag (sentinel alert) is open on this PR"
	case ForkTakeoverHeld:
		return "a hold or `hive-pause/<id>` pause is on this PR"
	case ForkTakeoverLabel:
		return "a label on this PR blocks adoption"
	case ForkTakeoverReviewer:
		return "a reviewer handed this head to a person"
	case ForkTakeoverForkChecks:
		return "checks that only the fork guard (or an optional check) holds red are failing"
	case ForkTakeoverUnauthorized:
		return "this head needs a step the hive's App may not take"
	case ForkTakeoverMaintainerEdits:
		return "the fork does not allow edits by maintainers"
	}
	return ""
}

// forkTakeoverFacts reads the rule's facts from what the pass observed. The
// fork's edit setting needs a read of its own (forkAllowsMaintainerEdits).
func (c *Engine) forkTakeoverFacts(obs stageObservation, workflowFiles bool) ForkTakeoverFacts {
	flagged := c.sentinelLabelPresent(obs.Labels)
	labels := obs.Labels
	if flagged {
		labels = slices.DeleteFunc(slices.Clone(labels), func(l string) bool { return c.sentinelLabelPresent([]string{strings.TrimSpace(l)}) })
	}
	return ForkTakeoverFacts{
		WorkflowFiles: workflowFiles,
		Sentinel:      flagged || obs.Detail.SentinelAlert,
		Held:          c.isHeld(labels),
		Label:         adoptionBlocked(labels) != "",
		Reviewer:      verdictNeedsHuman(obs.Detail),
		ForkChecks:    adoptionForkGuardOnly(obs),
	}
}
