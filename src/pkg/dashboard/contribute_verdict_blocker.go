package dashboard

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
	"github.com/hivecommons/hive/pkg/writeback"
)

// A blocked verdict's `blocked` label is a gate only a human lifts unless the
// hive can read what it waits on (hivecommons/hive#15023). When the reason
// names its blocker, the hub records it — a native "blocked by" link for an
// open issue, a blocked-on marker for an open PR — so the existing reconciles
// lift `blocked` once the blocker closes. A reason with no resolvable
// reference, a closed blocker, the issue's own parent or child, or a failed
// read leaves the verdict without a recorded blocker.

// verdictBlockerRecordTimeout bounds the detached GitHub work: one blocker
// read, one blocker-list or comment read, at most one write.
const verdictBlockerRecordTimeout = 30 * time.Second

// verdictBlockerRecordWait bounds how long a re-delivered verdict waits for a
// first recording that is still in its forge round trip: that round trip's own
// bound, plus slack for the close of its channel.
const verdictBlockerRecordWait = verdictBlockerRecordTimeout + 5*time.Second

// verdictBlockerRecording is one dedupe entry. The detached round trip that
// records a named blocker owns its entry: it sets recorded and closes done
// when the round trip ends, on every path. A re-delivered verdict that
// arrives while the round trip is still in flight waits on done (bounded by
// verdictBlockerRecordWait) instead of skipping the wait flag, then judges
// the entry as any later re-delivery would.
type verdictBlockerRecording struct {
	done     chan struct{}
	recorded bool
	refused  bool
}

// relayBlockedOnRE matches a reason that opens with the item it waits for,
// such as "waiting on owner/repo#8 to merge". An item named later in the
// sentence is context for a person's question, and the owner is asked.
var relayBlockedOnRE = regexp.MustCompile(`(?i)^(?:(?:this |the )?(?:issue |work )?(?:is |still |only )*(?:blocked|waiting|waits|depends)(?: on| for| by)? )?(?:the |an? )?(?:open |unmerged )*(?:issue |pull request |pr )?(?:https://github\.com/[a-z0-9-]+/[a-z0-9_.-]+/(?:issues|pull)/[1-9][0-9]*|(?:[a-z0-9-]+/[a-z0-9_.-]+)?#[1-9][0-9]*)(?:[\s:;,.)(]|$)`)

// recordVerdictBlocker records the blocker a blocked verdict's reason names
// on the task issue. Runs detached from the read loop; callers `go` it. A
// re-delivered verdict naming the same blocker is written at most once per
// hub; GitHub-side checks cover restarts.
func (h *ContributeWSHub) recordVerdictBlocker(task *WSTaskAssign, reason string) {
	if h == nil || task == nil || task.Kind != "issue" || task.Repo == "" || task.Number <= 0 || task.ExternalID != "" {
		return
	}
	blocker, ok := ghpkg.ParseVerdictBlocker(reason, task.Repo, task.Number)
	if !ok {
		return
	}
	key := task.identityKey() + "->" + blocker.String()
	recordedAt := h.blockedVerdictRecordedAt(task.identityKey())
	rec := &verdictBlockerRecording{done: make(chan struct{})}
	if prior, seen := h.verdictBlockersRecorded.LoadOrStore(key, rec); seen {
		// Another report on the same blocker: it is on the issue already —
		// or, when the first recording is still inside its forge round trip,
		// it is settled within that round trip's bound, and this report
		// waits for the answer instead of skipping the wait flag once.
		if h.verdictBlockerDedupeHit != nil {
			// Test seam: the re-delivery has found the entry here, before it
			// waits for the first recording to settle, so a test can keep
			// that recording in flight until this call is on the spot.
			h.verdictBlockerDedupeHit()
		}
		h.noteRecordedBlocker(prior, task, reason, blocker)
		return
	}
	defer func() {
		if rec.refused {
			// Refusal is a point-in-time answer. A later report must read
			// again: the item may have appeared, reopened, or stopped being
			// related to the reporting issue.
			h.verdictBlockersRecorded.Delete(key)
		}
		close(rec.done)
	}()
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil &&
		h.server.deps.Config.IsManagedRepo(blocker.Repo) {
		blockerKey := worksource.Ref{Repo: h.server.canonicalLaneRepo(blocker.Repo), Number: blocker.Number}.Key()
		if h.blockerChainReaches(blockerKey, task.identityKey()) {
			rec.refused = true
			if !isPersonBlockedReason(reason) {
				h.clearRefusedBlockedVerdict(task.identityKey(), recordedAt)
			}
			h.logger.Info("[contribute-ws] blocked verdict: named blocker already waits on this issue; refused",
				"repo", task.Repo, "number", task.Number, "blocker", blockerKey)
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), verdictBlockerRecordTimeout)
	defer cancel()
	outcome, err := h.recordVerdictBlockerOnForge(ctx, task.Repo, task.Number, blocker)
	if errors.Is(err, writeback.ErrSuppressed) {
		// The writeback gate refused the write (label or level not met). That
		// is an expected outcome, not a defect: keep the dedupe key so the
		// same verdict is not retried, and do not log at warn (which would be
		// self-reported as an unclassified error).
		h.logger.Info("[contribute-ws] blocked verdict: blocker not recorded, writeback suppressed",
			"repo", task.Repo, "number", task.Number, "blocker", blocker.String(), "reason", err.Error())
		return
	}
	if err != nil {
		// Forget the key so a later re-delivery may try again.
		h.verdictBlockersRecorded.Delete(key)
		h.logger.Warn("[contribute-ws] blocked verdict: could not record the named blocker",
			"repo", task.Repo, "number", task.Number, "blocker", blocker.String(), "error", err)
		return
	}
	switch outcome {
	case ghpkg.VerdictBlockerClosed, ghpkg.VerdictBlockerMissing, ghpkg.VerdictBlockerRelatedIssue, ghpkg.VerdictBlockerOwnFix:
		rec.refused = true
		if !isPersonBlockedReason(reason) {
			h.clearRefusedBlockedVerdict(task.identityKey(), recordedAt)
		}
	default:
		rec.recorded = true
		h.noteWaitsOnBlocker(task, reason, blocker, recordedAt)
	}
	h.logger.Info("[contribute-ws] blocked verdict: checked the named blocker",
		"repo", task.Repo, "number", task.Number, "blocker", blocker.String(), "outcome", string(outcome))
}

// clearRefusedBlockedVerdict drops a standing Blocked no-work verdict and
// shortens its cooldown when the named blocker turns out to be closed,
// missing, related, the issue's own fix PR, or a cycle, leaving the item
// workable (hivecommons/hive#29179).
func (h *ContributeWSHub) clearRefusedBlockedVerdict(key string, recordedAt time.Time) {
	if h == nil || key == "" || recordedAt.IsZero() {
		return
	}
	h.completedMu.Lock()
	dirty := false
	if rec, ok := h.noWorkVerdicts[key]; ok && rec.Blocked && rec.RecordedAt.Equal(recordedAt) {
		delete(h.noWorkVerdicts, key)
		dirty = true
		if h.completedTaskCooldown != nil {
			short := completedNoPRCooldownHours * time.Hour
			if cur, ok := h.completedTaskCooldown[key]; ok && cur > short {
				h.completedTaskCooldown[key] = short
			}
		}
	}
	h.completedMu.Unlock()
	if dirty {
		h.saveNoWorkVerdicts()
	}
}

// refuseUncheckableBlockedVerdict downgrades a worker's blocked verdict that
// names nothing the hive can check to an idle booking, so the item stays
// workable (hivecommons/hive#29179). It returns the verdict to book and
// whether it refused the report; the caller marks the refusal on the run.
func (h *ContributeWSHub) refuseUncheckableBlockedVerdict(verdict, reason string, task *WSTaskAssign, username, taskID string) (string, bool) {
	if verdict != completionVerdictBlocked || task == nil || isCheckableBlockedReport(reason, task.Repo, task.Number) {
		return verdict, false
	}
	h.logger.Warn("[contribute-ws] blocked verdict refused: names nothing the hive can check",
		"username", username,
		"task", taskID,
		"verdict_reason", reason)
	return completionVerdictIdle, true
}

// noteRecordedBlocker is the re-delivered verdict's path. The cache outlives
// the blocker it recorded, so the blocker is read once more before the report
// waits on it again — a blocker that closed since must not hold the row back
// from the owner. A first recording still in its round trip is waited for,
// bounded by verdictBlockerRecordWait, so a re-delivery that arrives inside
// that round trip notes the wait flag with its own reason once the recording
// is settled, instead of skipping it once. The forge writes stay deduped;
// this adds one read.
func (h *ContributeWSHub) noteRecordedBlocker(prior any, task *WSTaskAssign, reason string, blocker ghpkg.VerdictBlocker) {
	rec, ok := prior.(*verdictBlockerRecording)
	if !ok {
		return
	}
	timer := time.NewTimer(verdictBlockerRecordWait)
	defer timer.Stop()
	select {
	case <-rec.done:
	case <-timer.C:
		// The first recording outlived its own bound; a later re-delivery
		// finds the entry settled and notes the flag then.
		return
	}
	if rec.refused && !isPersonBlockedReason(reason) {
		// The cache entry is removed before done closes. Re-check the blocker
		// for this re-delivery instead of applying a stale refusal to the
		// newer verdict that caused the re-delivery.
		h.recordVerdictBlocker(task, reason)
		return
	}
	if rec.recorded && h.verdictBlockerStillOpen(blocker) {
		h.noteWaitsOnBlocker(task, reason, blocker, h.blockedVerdictRecordedAt(task.identityKey()))
	}
}

func (h *ContributeWSHub) recordVerdictBlockerOnForge(ctx context.Context, repo string, number int, blocker ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error) {
	if h.verdictBlockerRecorder != nil {
		return h.verdictBlockerRecorder(ctx, repo, number, blocker)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return "", ghpkg.ErrNoGitHubClient
	}
	return h.server.deps.GHClient.RecordVerdictBlocker(ctx, repo, number, blocker)
}

// verdictBlockerStillOpen reports that blocker names an open item, read the
// same way a lane worker's report reads its own (parkLaneIssueOnBlocker):
// unreadable, missing or closed is not open, and the owner is asked. An item
// in a repository this hive does not manage is never waited on, so it is not
// read either. Used on the dedupe-cache hit, whose "recorded" can outlive the
// blocker it recorded.
func (h *ContributeWSHub) verdictBlockerStillOpen(blocker ghpkg.VerdictBlocker) bool {
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil ||
		h.server.deps.Config == nil || !h.server.deps.Config.IsManagedRepo(blocker.Repo) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), verdictBlockerRecordTimeout)
	defer cancel()
	summary, found, err := h.server.deps.GHClient.IssueSummary(ctx, blocker.Repo, blocker.Number)
	if err != nil || !found || summary.State != "open" {
		h.logger.Info("[contribute-ws] blocked verdict: named blocker unreadable, missing or closed; the owner is asked instead",
			"blocker", blocker.String(), "found", found, "state", summary.State, "error", err)
		return false
	}
	return true
}

// noteWaitsOnBlocker marks the report on record as waiting for blocker, so the
// owner is not asked while it is open. It follows the rules for a lane worker's
// report (parkLaneIssueOnBlocker): the reason opens with the item, the item is
// in a repository this hive manages, and it does not itself wait for this issue.
func (h *ContributeWSHub) noteWaitsOnBlocker(task *WSTaskAssign, reason string, blocker ghpkg.VerdictBlocker, recordedAt time.Time) {
	if h.server == nil || h.server.deps == nil || h.server.deps.Config == nil ||
		!h.server.deps.Config.IsManagedRepo(blocker.Repo) {
		return
	}
	// The relay spells the blocker as its reason did. The lane path keys the
	// same item through the status snapshot (parkLaneIssueOnBlocker), and the
	// cycle walk and the later reads of the recorded Blocker match keys
	// exactly, so a case-divergent spelling here could hide a genuine
	// mutual-block cycle. Canonicalize the key the same way before the walk,
	// and record that key.
	blockerKey := worksource.Ref{Repo: h.server.canonicalLaneRepo(blocker.Repo), Number: blocker.Number}.Key()
	if h.blockerChainReaches(blockerKey, task.identityKey()) {
		if !isPersonBlockedReason(reason) {
			h.clearRefusedBlockedVerdict(task.identityKey(), recordedAt)
		}
		return
	}
	// The item the reason OPENS with is the one waited on; an item named
	// later is context for a person's question. ParseVerdictBlocker skips a
	// reference to the task issue itself, so an opening that names it
	// ("#7: the owner must pick a name, see owner/repo#8") yields no lead and
	// the owner is asked.
	lead, ok := ghpkg.ParseVerdictBlocker(relayBlockedOnRE.FindString(strings.TrimSpace(reason)), task.Repo, task.Number)
	if !ok || lead != blocker {
		return
	}
	h.editNoWorkVerdict(task.identityKey(), func(r *noWorkVerdictRecord) {
		if r.Blocked && r.RecordedAt.Equal(recordedAt) {
			r.WaitsOnBlocker, r.Blocker = true, blockerKey
		}
	})
}

func (h *ContributeWSHub) blockedVerdictRecordedAt(key string) time.Time {
	if h == nil || key == "" {
		return time.Time{}
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	rec, ok := h.noWorkVerdicts[key]
	if !ok || !rec.Blocked {
		return time.Time{}
	}
	return rec.RecordedAt
}
