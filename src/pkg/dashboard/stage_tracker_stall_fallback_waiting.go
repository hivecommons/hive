package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stallFallbackAlreadyAsksPerson reports a tracker row the needs-human stall
// fallback must leave alone because it already asks a person: it carries
// needs-human, or the tracker has it waiting on the operator or a maintainer
// (WaitingOnYou, set by stageTrackerWaitingOnHuman in buildStageTracker). A
// row returned to its contributor waits on the author, so the escalation
// still tells someone new there. The fallback exists so an unmapped reason
// never loops silently; a row in Waiting on you is not silent, and labelling
// it only adds a label a person must remove (hivecommons/hive#25793,
// 32 PRs on knuckle within an hour of #25748).
func stallFallbackAlreadyAsksPerson(it StageTrackerItem) bool {
	if escalation.HasNeedsHumanLabel(it.Labels) {
		return true
	}
	if !it.WaitingOnYou {
		return false
	}
	switch it.WaitKind {
	case waitKindReturned, waitKindReturnedOffline:
		return false
	}
	return true
}

// stallFallbackWaitsOnActiveCI reports a check-pending row whose current head
// has CI in motion: a check is running, none is red or stuck, and the newest
// check on the head started inside the stuck window. That row is waiting on
// CI, not looping, so the needs-human fallback waits (hivecommons/hive#25724;
// #25830 covered only the ci-in-flight reason). The stuck window bounds the
// wait: once nothing on the head has moved for trackerCheckStuckAfter, the
// fallback escalates as before, so a check that never reports still reaches a
// person.
//
// A repository with required checks names the one it waits for
// (`required-check-pending:<name>`). That wait is the same, and it also counts
// while the check waits for a runner (hivecommons/hive#27601).
func stallFallbackWaitsOnActiveCI(it StageTrackerItem, reason string, now time.Time) bool {
	named := strings.HasPrefix(reason, humanNeedReasonCheckPendingPrefix)
	if (reason != humanNeedReasonCheckPending && !named) || it.Head == "" {
		return false
	}
	a := it.CIActivity
	if a == nil || !strings.EqualFold(a.Head, it.Head) {
		return false
	}
	// A named required check exists on the head, so one that waits for a
	// runner is in motion too.
	moving := a.State == "running" || (named && a.State == "queued")
	if !moving || !a.Active || a.ChecksFailed > 0 || len(a.ChecksStuck) > 0 || a.Since == nil {
		return false
	}
	return now.Sub(*a.Since) <= trackerCheckStuckAfter()
}

// stallFallbackAnsweredByApproval reports whether a person approved the row's
// current head after it had already stalled on class: asking again for the
// same reason on the same head would undo their answer
// (hivecommons/hive#26560). A reason first seen after the approval is a new
// question and still escalates, as does any reason on a new head.
func (s *Server) stallFallbackAnsweredByApproval(it StageTrackerItem, rec stagelabels.Record, class string) bool {
	org := ""
	if s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	approval, ok := decisionAnswerLookup(org)(it.Repo, it.Number, it.Head)
	if !ok || !approval.IsApproval() {
		return false
	}
	return slices.ContainsFunc(rec.History, func(hop stagelabels.Hop) bool {
		return stagelabels.ReasonClass(hop.Reason) == class && (hop.Head == "" || hop.Head == it.Head) && !hop.At.After(approval.RecordedAt)
	})
}
