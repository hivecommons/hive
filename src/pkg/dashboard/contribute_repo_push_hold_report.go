package dashboard

// The report half of the contributor push hold
// (contribute_repo_push_hold.go): what one terminal report's reason did to
// the reporting contributor's push hold, and what the hub then says and
// records — the relay's notice, the decision record and the log lines. A
// report whose stated cause is the fork being archived carries the handling
// beyond the hold (contribute_push_target.go, hivecommons/hive#28935):
// the push-target cache entry, the tailored notice and the one comment on
// the issue, detached so the read loop does not wait out the forge
// round-trip.

import (
	"strconv"
	"time"
)

// repoPushHoldReport is what one terminal report's reason did to the
// reporting contributor's push hold for the task's push target (the fix
// repository when the task carries one, else the issue's repository). The
// zero value is a report that did nothing.
type repoPushHoldReport struct {
	hold    contributorRepoPushHold
	outcome repoPushFailureOutcome
	// archived is true when the reason's stated cause was the fork being
	// archived (hivecommons/hive#28935): the report carries the
	// archived-fork handling beyond the hold — the push-target cache entry,
	// the tailored notice and the one comment on the issue — whatever the
	// hold's own outcome.
	archived bool
}

// booked reports whether the report booked a hold, at once or on the second
// report.
func (r repoPushHoldReport) booked() bool {
	return r.outcome == repoPushHoldBooked || r.outcome == repoPushHoldBookedOnSecond
}

// releasesIssue reports whether the caller releases the issue instead of
// failing or completing it: the report booked a hold, or arrived while the
// account's hold on the repository already stood. Either way this account
// cannot push to its fork of the repository, which says nothing about the
// issue, and the hold keeps the account off the repository.
func (r repoPushHoldReport) releasesIssue() bool {
	return r.booked() || r.outcome == repoPushInsideHold
}

// recordRepoPushHoldReport is the first half of the push hold for both
// terminal reports: a task_failed, and a task_complete booked idle with no
// pull request. It classifies reason and applies it for c and the task's
// push target — the repository the contributor could not push to, so the
// repository the selection scan skips and the dispatch check reads (the fix
// repository when the task carries one, hivecommons/hive#28829, else the
// issue's own): a failed push with workflow-scope or archived-fork evidence
// books the hold at once; a refused push with no such evidence is a strike
// the first time and books the hold the second time within
// contributorRepoPushStrikeWindow. The classifier reads the same repository,
// so a reason that names the fork of a fix repository matches the named-fork
// guard instead of reading as a fork of some other repository. It
// changes only the push hold ledger, so the caller can book the issue knowing
// the outcome: when a hold was booked, or already stood (releasesIssue()),
// the issue is released (the ten-minute release cooldown,
// bookReleaseCooldownKey) instead of failed or completed, because the account
// hold keeps this contributor off the whole repository. The caller then calls
// announceRepoPushHold.
func (h *ContributeWSHub) recordRepoPushHoldReport(c *ContributorConnection, task *WSTaskAssign, reason string) repoPushHoldReport {
	if h == nil || c == nil || c.profile == nil || task == nil {
		return repoPushHoldReport{}
	}
	// The hold is booked on the push target (taskPushTargetRepo), where the
	// selection scan's skip (contribute_select.go reads the fix repository
	// for a fix-repository task) and the archived-fork cache entry already
	// look, so all three withhold the same repository and the notice names
	// the repository the contributor could not push to.
	repo := taskPushTargetRepo(task)
	if repo == "" {
		return repoPushHoldReport{}
	}
	evidence := classifyContributorForkPushFailure(reason, repo)
	if evidence == forkPushNoEvidence {
		return repoPushHoldReport{}
	}
	hold, outcome := h.recordContributorRepoPushFailure(c, repo, reason, forkPushDirectEvidence(evidence), time.Now())
	return repoPushHoldReport{hold: hold, outcome: outcome, archived: evidence == forkPushArchivedBacked}
}

// announceRepoPushHold is the second half: it logs a strike; for a report
// inside a standing hold it logs that the issue was released, and sends
// nothing; for a hold the report booked it logs it, records the decision and
// tells the relay in a `notice` frame, a type every relay already prints.
// Both callers have released the issue by then, so the log lines and the
// decision say so.
func (h *ContributeWSHub) announceRepoPushHold(c *ContributorConnection, task *WSTaskAssign, reason string, report repoPushHoldReport) {
	if h == nil || c == nil || task == nil {
		return
	}
	// hivecommons/hive#28935: a report whose stated cause is the fork being
	// archived carries the archived-fork handling beyond the hold, whatever
	// the hold's own outcome — a second report inside the standing hold
	// repeats none of it: the cache entry is idempotent and the comment is
	// deduped per issue. Detached, like releaseToolingBlockedIssue: the
	// comment post is a forge round-trip the read loop must not wait out.
	if report.archived {
		taskCopy := *task
		h.forkArchived.posts.Add(1)
		go func() {
			defer h.forkArchived.posts.Done()
			h.noteForkArchivedRefusal(c, &taskCopy, reason)
		}()
	}
	hold := report.hold
	fix := task.Kind == taskKindFixPR
	switch report.outcome {
	case repoPushNothing:
		return
	case repoPushInsideHold:
		h.logger.Info("[contribute-ws] "+contributorRepoPushHoldReason+": contributor could not push to their fork while their hold on the repository stands; "+pushHoldLetGo(fix)+", hold unchanged",
			"username", hold.Username, "identity", hold.Identity,
			"repo", hold.Repo, "task", task.TaskID, "kind", task.Kind,
			"hold_count", hold.Count, "held_until", hold.Until.UTC().Format(time.RFC3339),
			"issue_released", !fix,
			"reason", normalizePushHoldReason(reason))
		return
	case repoPushStrike:
		h.logger.Info("[contribute-ws] "+contributorRepoPushHoldReason+": first report of a refused push to the fork, with no workflow-scope evidence; no hold booked yet, a second report within "+contributorRepoPushStrikeWindow.String()+" books one",
			"username", hold.Username, "identity", hold.Identity,
			"repo", hold.Repo, "task", task.TaskID,
			"reason", normalizePushHoldReason(reason))
		return
	}
	until := hold.Until.UTC().Format(time.RFC3339)
	// Info, not Warn: this is the hold working as designed, and it repeats
	// across contributors and repositories.
	h.logger.Info("[contribute-ws] "+contributorRepoPushHoldReason+": contributor could not push to their fork; repository withheld from this contributor",
		"username", hold.Username, "identity", hold.Identity,
		"repo", hold.Repo, "task", task.TaskID, "kind", task.Kind,
		"hold_count", hold.Count, "held_until", until,
		"second_report", report.outcome == repoPushHoldBookedOnSecond,
		"issue_released", !fix,
		"reason", hold.Reason)
	h.recordDecision(decisionUsername(c), decisionRefused, task.TaskID, task.Repo, task.Number,
		contributorRepoPushHoldReason+": the relay reported it could not push to its fork; hold "+
			strconv.Itoa(hold.Count)+" on "+hold.Repo+" until "+until+"; "+pushHoldLetGo(fix))
	if c.ws != nil {
		notice := contributorRepoPushHoldNotice(hold, report.outcome == repoPushHoldBookedOnSecond)
		if fix {
			notice = contributorRepoPushHoldFixNotice(hold, report.outcome == repoPushHoldBookedOnSecond)
		}
		if report.archived {
			// hivecommons/hive#28935: the fix for an archived fork is not the
			// workflow-scope repair, so the notice says what actually failed.
			notice = contributorForkArchivedHoldNotice(hold)
		}
		if err := c.send(WSMessage{Type: "notice", Seq: h.nextSeq(), Message: notice}); err != nil {
			h.logger.Warn("[contribute-ws] failed to send the push hold notice", "username", hold.Username, "error", err)
		}
	}
}

// pushHoldLetGo says what a report that booked or met a hold let go of: the
// issue, or for a fix-pr task the contributor's fixes in the repository.
func pushHoldLetGo(fix bool) string {
	if fix {
		return "the contributor's fix-pr work in the repository was withdrawn and its PRs left to adoption or a maintainer"
	}
	return "the issue was released for other contributors"
}
