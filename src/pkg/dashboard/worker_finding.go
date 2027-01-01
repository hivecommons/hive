package dashboard

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// A worker's conclusion changes the item's state (hivecommons/hive#26624).
//
// A worker that looks at an item and can do nothing says so on release. In the
// simple workflow that report used to be ignored: the item stayed on offer, the
// next worker reached the same conclusion, and the row read as if somebody were
// working on it. Now one report takes the item off the lanes and asks the owner,
// with the worker's own sentence. A pull request's report is kept per head
// (clankerLaneNoWork), an issue's in the verdict ledger (noWorkVerdictRecord).
// Either ends when the state changes: a new head, new review or CI information,
// or a person's decision, which is also what taking needs-human off means.

const (
	// clankerLaneOutcomeNotWritable is the release outcome "this worker may not
	// push to the pull request's branch".
	clankerLaneOutcomeNotWritable = "not_writable"
	// clankerLaneOutcomeUnmoved is written by the hive, never reported: the
	// head had its full number of worker turns and none moved it.
	clankerLaneOutcomeUnmoved = "unmoved"

	// workerFindingMaxLen bounds a worker's sentence on a row and in a comment.
	workerFindingMaxLen = 240

	// workerFindingLabelLag is how long after the hive asked the owner a missing
	// needs-human label may still be the listing lagging behind. Past it, the
	// label is off because somebody took it off.
	workerFindingLabelLag = 30 * time.Minute

	// unmovedFindingRetention is how long the detailed workflow, which has no
	// rule against it, would keep a spent issue's finding.
	unmovedFindingRetention = 7 * 24 * time.Hour
)

// workerFindingLinkRE is a markdown link or image: a worker's sentence keeps
// the words and loses the address, so it puts no link in the hive's comment.
var workerFindingLinkRE = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)

// workerFindingURLRE is a bare address, which GitHub would link by itself.
var workerFindingURLRE = regexp.MustCompile(`(?i)<?\b(?:https?://|www\.)[^\s>]+>?`)

// workerFindingText makes a worker's sentence safe to show: one line, bounded,
// no mention that would notify anybody, no closing punctuation. A sentence over
// the bound is cut between words and ends in "...".
func workerFindingText(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	text = workerFindingURLRE.ReplaceAllString(workerFindingLinkRE.ReplaceAllString(text, "$1"), "(link removed)")
	text = strings.NewReplacer("@", "", "\u2014", "-", "<!--", "", "-->", "").Replace(text)
	if r := []rune(text); len(r) > workerFindingMaxLen {
		cut := string(r[:workerFindingMaxLen])
		if at := strings.LastIndex(cut, " "); at > 0 && r[workerFindingMaxLen] != ' ' {
			cut = cut[:at] // never in the middle of a word
		}
		return strings.TrimRight(cut, " ,;:") + "..."
	}
	return strings.TrimRight(strings.TrimSpace(text), ".;:, ")
}

// finding is the plain sentence the owner reads for a pull request head no
// worker can move. conflict and base word what the head still needs.
func (rec clankerLaneNoWork) finding(conflict bool, base string) string {
	note := workerFindingText(rec.Reason)
	switch rec.Outcome {
	case clankerLaneOutcomeUnmoved:
		return simpleUnmovedFinding("new commit")
	case clankerLaneOutcomeNotWritable:
		did, ask := "update", "push the fix"
		if conflict {
			did, ask = "rebase", "rebase"
		}
		text := "A worker could not " + did + " this: it cannot push to the author's branch. Ask the author to " + ask + ", or adopt it."
		if note != "" {
			text += " The worker said: " + note + "."
		}
		return text
	case clankerLaneOutcomeSuperseded:
		by := workerFindingText(rec.SupersededBy)
		if _, n := parseSupersededBy(rec.SupersededBy); n > 0 {
			by = fmt.Sprintf("#%d", n)
		}
		if by == "" {
			by = "another pull request"
		}
		if base = strings.TrimSpace(base); base == "" {
			base = "the base branch"
		}
		if rec.Verified {
			return "A worker says " + by + " already carries this change, and the hive found all of it on " + base + ". Close it?"
		}
		return "A worker says " + by + " already carries this change. The hive could not confirm that all of it is on " + base + ". Check it, then close it or send it back."
	}
	if note == "" {
		return "A worker found nothing it could change here. Send it back, adopt it, or close it?"
	}
	return "A worker found nothing it could change here: " + note + ". Send it back, adopt it, or close it?"
}

// itemDecidedAt is when a person last decided this item: the direction on an
// issue's stage record, a recorded decision or review on a pull request, or a
// Let hive decide that moved an early-stage issue (it writes no direction).
// What workers reported before it no longer counts.
func (s *Server) itemDecidedAt(repo string, number int) time.Time {
	repo = s.canonicalLaneRepo(repo)
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	at := rec.DirectionAt
	if req, ok := review.DefaultHumanChangeRequests().Newest(repo, number); ok && req.RecordedAt.After(at) {
		at = req.RecordedAt
	}
	for _, a := range s.operatorActions().List(repo, number) {
		if _, moved := nextStepMoves[a.Rule]; moved && a.Outcome == operatorActionOutcomeApplied && a.At.After(at) {
			at = a.At
		}
	}
	return at
}

// simpleDecidedAtKey is when the state workers report on last changed, for a
// stage-record or work-item key: a person's decision, the merge of a pull
// request that did part of the issue, or an agent's finished change whose pull
// request has to wait for an open one (hivecommons/forager#441). What workers
// reported before it no longer counts, so each partial merge puts the rest on
// offer once.
func (h *ContributeWSHub) simpleDecidedAtKey(key string) time.Time {
	ref, ok := worksource.ParseKey(key)
	if !ok || !ref.IsGitHubIssue() {
		return time.Time{}
	}
	at := h.server.itemDecidedAt(ref.Repo, ref.Number)
	if merged := h.partialMergedAt(ref); merged.After(at) {
		at = merged
	}
	if finished := h.claimsLedger().LastPRBlocked(ref.Repo, ref.Number); finished.After(at) {
		at = finished
	}
	return at
}

// simpleCountSinceDecision is rq without the turns a person's decision ended.
func (h *ContributeWSHub) simpleCountSinceDecision(key string, rq stagelabels.ReworkRequeue) stagelabels.ReworkRequeue {
	if rq.Count > 0 && rq.At.Before(h.simpleDecidedAtKey(key)) {
		return stagelabels.ReworkRequeue{}
	}
	return rq
}

// simpleDropDecidedTurns forgets an issue's streak and verdict when a person
// decided after them, so only later turns count (hivecommons/quorum#205 was
// sent back and parked again on a verdict the owner had just answered).
func (h *ContributeWSHub) simpleDropDecidedTurns(itemKey string) {
	if !h.simpleWorkflow() {
		return
	}
	decided := h.simpleDecidedAtKey(itemKey)
	if decided.IsZero() {
		return
	}
	h.completedMu.Lock()
	streak, hasStreak := h.noPRStreaks[itemKey]
	if hasStreak = hasStreak && streak.LastAt.Before(decided); hasStreak {
		delete(h.noPRStreaks, itemKey)
	}
	verdict, hasVerdict := h.noWorkVerdicts[itemKey]
	if hasVerdict = hasVerdict && verdict.RecordedAt.Before(decided); hasVerdict {
		delete(h.noWorkVerdicts, itemKey)
	}
	h.completedMu.Unlock()
	if hasStreak {
		h.saveNoPRStreaks()
	}
	if hasVerdict {
		h.saveNoWorkVerdicts()
	}
}

// simpleBookVanishedTurn counts a turn whose worker went away with the claim
// and left nothing. Only the turn that still held the claim counts, so one
// vanished worker is one turn. Without it hivecommons/forager#335 was taken
// and dropped for hours and nothing said so. A disconnect or lease-expiry
// release no longer reaches here (hivecommons/hive#28632): a worker that went
// away never reported it could not finish, so its claim release puts the
// issue back on offer without spending a turn, and only this path — an agent
// that held its claim past the no-evidence window with no sign of work —
// still books one.
func (h *ContributeWSHub) simpleBookVanishedTurn(itemKey string, now time.Time) time.Time {
	if h.simpleWorkflow() {
		return h.simpleBookIssueTurn(itemKey, now)
	}
	return time.Time{}
}

// simpleIssueFinding is the last worker's conclusion on an issue, while it
// still stands: nothing left to do, blocked, or a person has to decide.
func (h *ContributeWSHub) simpleIssueFinding(itemKey string, now time.Time) (noWorkVerdictRecord, bool) {
	if !h.simpleWorkflow() {
		return noWorkVerdictRecord{}, false
	}
	rec, ok := h.noWorkVerdictRecordKey(itemKey)
	if !ok || rec.WrongBase || rec.AwaitsNextRun || h.simpleBlockerClosed(itemKey, rec) {
		return noWorkVerdictRecord{}, false
	}
	return rec, !rec.RecordedAt.Before(h.simpleDecidedAtKey(itemKey))
}

// simpleBlockerClosed reports a "blocked" report that is answered: what the
// issue waited on closed, or the hive dealt with it, after the report. Without
// it hivecommons/forager#391 was unblocked by the hive and then parked for its
// owner with the report about the very blocker that had closed.
func (h *ContributeWSHub) simpleBlockerClosed(itemKey string, rec noWorkVerdictRecord) bool {
	ref, ok := worksource.ParseKey(itemKey)
	if !rec.Blocked || !ok || !ref.IsGitHubIssue() {
		return false
	}
	stage, _ := h.stageStoreOrShared().Get(stagelabels.Key(ref.Repo, ref.Number))
	return stage.BlockerClosedAt.After(rec.RecordedAt)
}

// simpleDropAnsweredBlock forgets such a report, so it cannot come back when
// the issue's stage record is dropped.
func (h *ContributeWSHub) simpleDropAnsweredBlock(itemKey string) {
	rec, ok := h.noWorkVerdictRecordKey(itemKey)
	if !ok || !h.simpleBlockerClosed(itemKey, rec) {
		return
	}
	h.completedMu.Lock()
	if h.noWorkVerdicts[itemKey].RecordedAt.Equal(rec.RecordedAt) {
		delete(h.noWorkVerdicts, itemKey)
	}
	h.completedMu.Unlock()
	h.saveNoWorkVerdicts()
}

// verdictLapsed reports that a verdict's own window is over. In simple mode a
// conclusion the owner is asked about has no window: it stands until a decision,
// so an issue nobody decided on does not go back to workers after a week.
func (h *ContributeWSHub) verdictLapsed(rec noWorkVerdictRecord, now time.Time) bool {
	if h.simpleWorkflow() && !rec.WrongBase && !rec.AwaitsNextRun {
		return false
	}
	return now.Sub(rec.RecordedAt) >= rec.suppressWindow()
}

// issueFinding is the plain sentence the owner reads for rec.
func (rec noWorkVerdictRecord) issueFinding() string {
	if rec.Unmoved {
		return rec.Reason
	}
	note := workerFindingText(rec.Reason)
	switch {
	case rec.Blocked:
		// A worker's own failure is no reason to close the issue.
		ask := ". Say what to do next, or close it?"
		if isWorkerFailureReport(rec.Reason) {
			ask = ". Say what to do next."
		}
		if note == "" {
			return "A worker says this issue is blocked" + ask
		}
		return "A worker says this issue is blocked: " + note + ask
	case rec.NeedsDecision:
		if note == "" {
			return "A worker says a person has to decide the next step."
		}
		return "A worker says a person has to decide: " + note + "."
	case note == "":
		return "A worker found nothing left to do here. Close it, or say what is left?"
	}
	return "A worker found nothing left to do here: " + note + ". Close it, or say what is left?"
}

// editNoWorkVerdict changes an issue's standing verdict and saves it.
func (h *ContributeWSHub) editNoWorkVerdict(itemKey string, edit func(*noWorkVerdictRecord)) {
	h.completedMu.Lock()
	rec, ok := h.noWorkVerdicts[itemKey]
	if ok {
		edit(&rec)
		h.noWorkVerdicts[itemKey] = rec
	}
	h.completedMu.Unlock()
	if ok {
		h.saveNoWorkVerdicts()
	}
}

// ownerAnswered reports that the question the hive asked with needs-human is
// answered: the label was seen on the item and is gone, or it never showed up
// long after it was written.
func ownerAnswered(asked bool, parkedAt time.Time, labelled bool, now time.Time) bool {
	return !labelled && (asked || (!parkedAt.IsZero() && now.Sub(parkedAt) > workerFindingLabelLag))
}

// recordLaneIssueOutcome books a lane worker's "nothing left" or "blocked" on
// an ISSUE exactly as a relay's completion verdict is booked, so both reach the
// same ledger, the same already-done check and the same close. A "nothing left"
// that reports the worker's own failure is booked as an idle turn instead. nil
// when the release is not one of the two or the item is no actionable issue.
func (s *Server) recordLaneIssueOutcome(repo string, req clankerRoleClaimRequest, holder string) map[string]any {
	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	if (outcome != completionVerdictNoWorkNeeded && outcome != completionVerdictBlocked) || s.contributeHub == nil || !s.laneItemIsActionableIssue(repo, req.Number) {
		return nil
	}
	login, _, _ := strings.Cut(holder, "#")
	reason := strings.TrimSpace(req.Reason)
	if outcome == completionVerdictNoWorkNeeded && isWorkerFailureReport(reason) {
		// The worker's own failure, not a finding about the issue: a turn that
		// left no pull request, and the hive opens one for a branch it pushed
		// (hivecommons/hive#27695).
		s.contributeHub.markIdleNoPRCompletionFor(login, login, worksource.Ref{Repo: repo, Number: req.Number}.Key(), login, reason, "")
		go s.contributeHub.openPushedBranchPR(repo, req.Number, login, time.Time{})
		s.laneSnapshots().invalidate()
		return map[string]any{"outcome": completionVerdictIdle}
	}
	if outcome == completionVerdictBlocked && (isBlockedVerdictNothingCheckable(reason) || isBlockedVerdictReasonless(reason)) {
		// hivecommons/hive#29179, rule 3: a blocked report that names nothing
		// the hive can check is refused. Booked as blocked it would withhold
		// the issue behind a question (or an owner-action marker) naming
		// nothing to wait on; booked idle, the issue stays workable and is
		// re-offered, and the worker is told why its report changed nothing.
		if s.logger != nil {
			s.logger.Info("lane blocked report refused: it named nothing the hive can check; the issue stays workable",
				"repo", repo, "number", req.Number, "reporter", login, "reason", reason)
		}
		s.contributeHub.markIdleNoPRCompletionFor(login, login, worksource.Ref{Repo: repo, Number: req.Number}.Key(), login, reason, "")
		s.laneSnapshots().invalidate()
		return map[string]any{
			"outcome": completionVerdictIdle,
			"note":    "blocked report refused: it named nothing the hive can check (no issue or pull request, person's action, outside event or date); the issue stays workable",
		}
	}
	s.contributeHub.markTaskCompletedVerdict(repo, req.Number, "", outcome, login, reason)
	if outcome == completionVerdictNoWorkNeeded {
		// reporterProven=true: the release endpoint resolved this login with
		// resolveVerifiedContributorIdentity (a session the auth middleware
		// validated, or a GitHub token checked against the API), so it is a
		// server-verified identity, not the self-asserted WS registration
		// login the close otherwise demands GitHubVerifiedAt for
		// (verifiedCloseReporterTrusted). Off the request: it reads the forge
		// several times.
		go s.contributeHub.settleThenCloseVerified(repo, req.Number, reason, "", nil, time.Now(), login, true)
	}
	if outcome == completionVerdictBlocked {
		if blocker := s.parkLaneIssueOnBlocker(repo, req.Number, reason); blocker != "" {
			s.contributeHub.editNoWorkVerdict(worksource.Ref{Repo: repo, Number: req.Number}.Key(), func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, blocker })
		}
	}
	s.laneSnapshots().invalidate()
	return map[string]any{"outcome": outcome, "withheld": true}
}

// cannotPushLogins are the logins that reported "may not push" on this head.
func (rec clankerLaneNoWork) cannotPushLogins() []string {
	logins := slices.Clone(rec.EarlierCannotPush)
	if login := laneClaimHolderLogin(rec.Holder); rec.Outcome == clankerLaneOutcomeNotWritable && login != "" {
		logins = append(logins, login)
	}
	return logins
}

// reportedCannotPush reports that login itself reported "may not push" on this
// head.
func (rec clankerLaneNoWork) reportedCannotPush(login string) bool {
	login = strings.TrimSpace(login)
	return login != "" && slices.ContainsFunc(rec.cannotPushLogins(), func(l string) bool { return strings.EqualFold(l, login) })
}

// notWritableByAnother reports a "may not push" report made by workers of other
// logins than login. It speaks for its reporters only: another login may be
// able to push the same branch (hivecommons/hive#27988). Once the head's turns
// are spent it binds every login (hivecommons/hive#28233).
func notWritableByAnother(rec clankerLaneNoWork, login string) bool {
	return rec.Outcome == clankerLaneOutcomeNotWritable && !rec.TurnsSpent &&
		laneClaimHolderLogin(rec.Holder) != "" && !rec.reportedCannotPush(login)
}

// ownCannotPushRefusal is why login is refused repo#number at head: it reported
// itself that it cannot push it. "" when it did not, or the report was lifted.
// An empty head asks whatever head the report was made on.
func (s *Server) ownCannotPushRefusal(repo string, number int, head, login string) string {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return ""
	}
	if why := s.takeoverForOthers(repo, number, head, login, claims.now()); why != "" {
		return why
	}
	if rec, ok := s.standingNoWork(claims, repo, number, head); !ok || !rec.reportedCannotPush(login) {
		return ""
	}
	return cannotPushReportedDetail
}

const (
	cannotPushReportedDetail = "not offered to you: you reported that you cannot push this pull request's branch; it stays so until its head moves or a person decides"
	cannotPushReportedShort  = "you reported you cannot push it"
)

// withoutOwnCannotPushRework moves the rows login reported it cannot push from
// a lane page to its withheld list, so the listing does not offer what the
// claim refuses (hivecommons/hive#28233).
func (s *Server) withoutOwnCannotPushRework(login string, items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	if strings.TrimSpace(login) == "" {
		return items, withheld
	}
	kept := items[:0:0]
	for _, it := range items {
		// Issue rows carry no head.
		if it.HeadSHA == "" || s.ownCannotPushRefusal(it.Repo, it.Number, it.HeadSHA, login) == "" {
			kept = append(kept, it)
			continue
		}
		row := clankerWithheldRow(AdmissionWithheldItem{
			Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
			Reason: withheldReasonInFlight, Detail: cannotPushReportedDetail,
		})
		row.Filtered, row.Short = filterReworkCannotPush, cannotPushReportedShort
		withheld = append(withheld, row)
	}
	return kept, withheld
}

// simplePRFinding is why no worker may be handed this head again, "" when one
// may: a worker's own report, or the full number of turns that moved nothing.
func (s *Server) simplePRFinding(it StageTrackerItem, claims *clankerLaneClaimStore) string {
	finding := s.simplePRFindingText(it, claims)
	if finding != "" && stageTrackerRedOnHead(it) {
		// Asked only once the workers' turns on this head are spent or one of
		// them reported it: the question, on the row and in the comment, says
		// CI is red and which checks before anything else
		// (hivecommons/hive#27321).
		finding = simpleRedWhy(*it.CIActivity, finding)
	}
	return finding
}

// simplePRFindingText is simplePRFinding before the head's red checks are named.
func (s *Server) simplePRFindingText(it StageTrackerItem, claims *clankerLaneClaimStore) string {
	if finding := s.simpleWorkflowsFinding(it); finding != "" {
		return finding
	}
	if rec, ok := s.standingNoWork(claims, it.Repo, it.Number, it.Head); ok {
		// The report says nothing about any other login, so while the
		// author's relay is connected the head stays on offer to every worker
		// but the reporters, and nobody is asked (hivecommons/hive#27988).
		// The limit on turns below still holds (hivecommons/hive#28233).
		// So does a report the hive answered with a takeover
		// (hivecommons/hive#28269).
		if (!rec.TakenOver || rec.TurnsSpent) && (!notWritableByAnother(rec, it.Author) || !s.contributeHub.fixHolderLiveAt(time.Now(), it.Author)) {
			return rec.finding(stageTrackerReworkDefects(it).Conflicting, it.BaseRef)
		}
	}
	if !s.simpleHeadTurnsSpent(it) {
		return ""
	}
	return simpleUnmovedFinding("new commit")
}

// simpleHeadTurnsSpent reports that the row's head had its full number of
// worker turns since anybody last decided on the pull request.
func (s *Server) simpleHeadTurnsSpent(it StageTrackerItem) bool {
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
	return !rec.ReworkRequeue.At.Before(s.itemDecidedAt(it.Repo, it.Number)) && simpleTurnsSpent(rec, it.Head)
}

// simpleSettlePRFinding keeps a head's finding in step with needs-human: it
// notes that the label was seen, and lifts the finding once a person took the
// label off again. A spent-turns record whose head started to conflict after
// the turns were spent is lifted here rather than in standingNoWork, because
// only the row can say whether the conflict job is offered for it at all
// (simpleParkedFix): a row that is never handed the rebase keeps its record,
// so the CI lane's hold on it stands.
func (s *Server) simpleSettlePRFinding(it StageTrackerItem, labelled bool, now time.Time) (rec clankerLaneNoWork, standing bool) {
	claims, repo := s.clankerLaneClaims(), s.canonicalLaneRepo(it.Repo)
	rec, standing = s.standingNoWork(claims, repo, it.Number, it.Head)
	if standing && rec.Outcome == clankerLaneOutcomeUnmoved &&
		(!simpleParked(it) || s.simpleParkedFix(it) == parkedFixRebase) &&
		s.conflictSinceTurnsSpent(repo, it.Number, rec) {
		// The turns were spent before there was a conflict to resolve.
		if claims.liftNoWork(repo, it.Number, rec) {
			slog.Info("lane: spent-turns record lifted", "repo", repo, "pr", it.Number, "head", rec.HeadSHA, "why", "the pull request now conflicts with its base")
		}
		return clankerLaneNoWork{}, false
	}
	switch {
	case !standing:
	case labelled && !rec.Asked:
		claims.changeNoWork(repo, it.Number, rec, func(key string, cur clankerLaneNoWork) {
			cur.Asked = true
			claims.noWork[key] = cur
		})
		rec.Asked = true
	case ownerAnswered(rec.Asked, rec.ParkedAt, labelled, now):
		claims.liftNoWork(repo, it.Number, rec)
		// The answer sends the pull request back, so a worker may be lent a
		// key for this head again (hivecommons/hive#28151).
		s.stageStoreOrShared().SetLentPushWorkflows(stagelabels.Key(repo, it.Number), stagelabels.LentPushWorkflows{})
		return clankerLaneNoWork{}, false
	}
	return rec, standing
}

// simpleIssueUnmovedFinding says how many workers could not finish an issue,
// with the last one's own words when the hive has them. Since a claim
// released on disconnect no longer counts (hivecommons/hive#28632), every
// turn the sentence counts is a worker that had the issue and did not finish
// it, so the question names that reason.
func (h *ContributeWSHub) simpleIssueUnmovedFinding(itemKey string) string {
	h.completedMu.Lock()
	last := workerFindingText(h.idleCompletions[itemKey].Reason)
	h.completedMu.Unlock()
	text := fmt.Sprintf("%d workers in a row could not finish this.", config.SimpleWorkflowMaxIssueTurns)
	if last != "" {
		text += " The last one said: " + last + "."
	}
	return text + " Say what to do next."
}

// simpleKeepUnmoved keeps that sentence for the row while the owner is asked.
func (h *ContributeWSHub) simpleKeepUnmoved(itemKey, finding string, now time.Time) {
	h.completedMu.Lock()
	if h.noWorkVerdicts != nil {
		h.noWorkVerdicts[itemKey] = noWorkVerdictRecord{RecordedAt: now, SuppressHours: unmovedFindingRetention.Hours(), Reason: finding, NeedsDecision: true, Unmoved: true, ParkedAt: now}
	}
	h.completedMu.Unlock()
	h.saveNoWorkVerdicts()
	h.simpleForgetCounts(itemKey)
}

// simpleReturnedTurns is how many workers in a row left the issue without a pull
// request since a person last decided on it.
func (h *ContributeWSHub) simpleReturnedTurns(itemKey string, now time.Time) int {
	decided := h.simpleDecidedAtKey(itemKey)
	h.completedMu.Lock()
	streak := h.noPRStreaks[itemKey]
	h.completedMu.Unlock()
	if streak.LastAt.Before(decided) || now.Sub(streak.LastAt) >= noPRStreakResetAfter {
		return 0
	}
	return streak.Count
}

// issueVerifiedDone reports an issue whose row already asks to close it on
// evidence the hive checked itself.
func issueVerifiedDone(it StageTrackerItem) bool {
	return stageTrackerHasLabel(it.Labels, ownershipLabelAlreadyDone) || stageTrackerHasLabel(it.Labels, ghpkg.LikelyDoneLabel) || stageTrackerHasLabel(it.Labels, ghpkg.VerifyCloseLabel)
}

// stageTrackerApplyWorkerFindings puts the worker's finding on every row no
// worker will be offered again, so the row asks the owner instead of reading as
// work in progress. It runs after the live-holder pass: a row somebody works on
// asks nothing.
func (s *Server) stageTrackerApplyWorkerFindings(items []StageTrackerItem, now time.Time) {
	if !s.simpleWorkflow() {
		return
	}
	claims := s.clankerLaneClaims()
	deferQuestion := s.simpleParkedFixEnabled()
	for i := range items {
		it := &items[i]
		if stageTrackerOnHold(*it) || it.Mirrored {
			continue
		}
		var v authorOwnedLaneVerdict
		if it.Kind == "pr" {
			v = s.simpleReworkLaneVerdict(*it, claims)
			_, retries := s.prTakeoverLimit()
			it.rerunRefused = s.rerunRefusedOnHead(*it) && (!retries || v.skip || v.withheldReason == withheldReasonRerunRefused)
			// On offer for its mechanical job, or a worker has it: the row is
			// work in progress and its question waits behind the job.
			// A person-only park is offered its conflict as before and keeps
			// asking.
			if deferQuestion && v.parkedFix != "" && v.withheldReason != completionVerdictNeedsDecision && !parkedPersonOnly(*it) {
				it.ParkedFix = v.parkedFix
			}
		}
		if it.LiveHolder != nil {
			continue
		}
		it.baseMergeNote = v.baseMerge
		if it.Kind == "pr" && v.withheldReason == fixingWithheldBaseRed && !simpleParked(*it) {
			// Red only because its base is: the row says what it waits for. A
			// pull request parked on a person keeps its own question, and one
			// a live holder works on reads as claimed until the holder is
			// done (the base going red under a holder is the #27293
			// scenario), so the wait is recorded only for a head nobody
			// holds: a row both remediating and blocked would ask two things
			// at once.
			it.baseRedWait = v.detail
		}
		finding, done := "", false
		switch it.Kind {
		case "pr":
			if v.withheldReason == completionVerdictNeedsDecision && v.parkedFix == "" && v.takeover == takeoverNone && s.simpleReworkUnheld(*it, now) && !s.simpleAwaitsCIRerun(*it, now) {
				finding = v.detail
			}
		case "issue":
			waits := it.Stage == stagelabels.Actionable.Number() || it.Stage == stagelabels.Excluded.Number() || it.Stage == stagelabels.None.Number()
			// Asking the owner moves the issue to 045; on a partly done one the
			// question stays "is anything left?".
			asked := it.Stage == stagelabels.IssueNeedsDecision.Number() && issuePartlyDone(it.Labels)
			if s.contributeHub != nil {
				it.returnedTurns = s.contributeHub.simpleReturnedTurns(worksource.Ref{Repo: s.canonicalLaneRepo(it.Repo), Number: it.Number}.Key(), now)
			}
			if s.contributeHub == nil || issueVerifiedDone(*it) {
				continue
			}
			key := worksource.Ref{Repo: s.canonicalLaneRepo(it.Repo), Number: it.Number}.Key()
			rec, standing := s.contributeHub.simpleIssueFinding(key, now)
			// The loop guard's own park (simpleKeepUnmoved): workers left the
			// issue without a pull request, the turns were spent and the hive
			// asked the owner. The row carries the park whatever stage it
			// stands in — asking moves an issue to 045, where a row that is
			// not partly done no longer shows a sentence — so it is read
			// before the waits gate: the flow panel counts these rows as not
			// moving, parked after workers disconnected
			// (hivecommons/hive#28745).
			if standing && rec.Unmoved && s.simpleReworkUnheld(*it, now) {
				it.workerUnmoved = true
			}
			if !waits && !asked || !s.simpleReworkUnheld(*it, now) {
				continue
			}
			// A "blocked" report on an issue the board already shows waiting for
			// an open issue or pull request asks nobody: the hive offers the
			// issue again when that is done (hivecommons/hive#27312). The same
			// goes for an outside event, which nobody in the project can bring
			// about (hivecommons/hive#27483).
			if standing && (waits || rec.saysDone()) && !rec.waitsOnItsBlocker(it.Labels, now) &&
				!(rec.Blocked && stageTrackerBlockedOnOpenItem(*it) && !stageTrackerBlockedWaitOverdue(*it, now)) &&
				!(rec.Blocked && it.BlockedOutsideReason != "" && !stageTrackerOutsideWaitOverdue(*it, now)) {
				finding, done = rec.workerQuestion(it.Labels, now), rec.saysDone()
				it.remainderDone = done && issuePartlyDone(it.Labels)
				if rec.Blocked {
					it.workerBlocked = workerFindingText(rec.Reason)
				}
			}
		}
		if finding == "" {
			continue
		}
		it.workerFinding = finding
		it.Caption, it.Actor = finding, "maintainer"
		it.DecisionNeeded = decisionForWorkerFinding(*it, finding, done)
		s.greyUncarriedDirection(it)
	}
}

// greyUncarriedDirection turns off Send back on a pull request the decision
// endpoint refuses a direction for (delegatedecision.DirectionCarrier). The
// row's own author kind does not decide it: a registered contributor's pull
// request reads clanker without the label the endpoint asks for, and only a
// registry profile that has proved its login carries a direction. Like the
// endpoint, it counts every account of the hive's own as the hive.
func (s *Server) greyUncarriedDirection(it *StageTrackerItem) {
	if it.Kind != "pr" || it.DecisionNeeded == nil {
		return
	}
	names := s.deps.Config.Governor.Labels.Author.Names()
	own := it.hiveAuthored || s.deps.GHClient.IsOwnAccountLogin(it.Author)
	if delegatedecision.DirectionCarrier(delegatedecision.Input{
		Labels: it.Labels, HiveAuthored: own,
		VerifiedRelayAuthor: s.deps.GHClient.IsVerifiedRelayContributorLogin(it.Author),
	}, names) {
		return
	}
	for i := range it.DecisionNeeded.Options {
		if o := &it.DecisionNeeded.Options[i]; o.Action == decisionActionDirection {
			o.Enabled, o.ReasonIfDisabled, o.Consequence = false, decisionWhyNoDirectionCarrier, ""
		}
	}
}

// decisionForWorkerFinding asks the owner about an item a worker could not
// move, with the row actions that move it.
func decisionForWorkerFinding(it StageTrackerItem, finding string, done bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Question: finding, Since: it.StageSince, AskedBy: "a worker", BlockerReason: "worker-finding",
		Blocker: "No worker is offered this again until something changes or you decide."}
	delegate := decisionDelegateOption(false, "The hive decides under its policy, or says why it leaves it to you")
	direction := decisionOption(decisionActionDirection, "Send back", true, "")
	direction.Consequence = "Records your direction; workers are offered it again"
	if it.remainderDone {
		direction.Label = "Say what is left"
	}
	if it.Kind == "issue" {
		closeOpt := decisionOption(decisionActionCloseIssue, "Close as completed", true, "")
		closeOpt.Consequence = "Closes this issue as completed, attributed to you"
		closeOpt.Lead = done
		d.Options = []StageTrackerDecisionOption{delegate, direction, closeOpt, decisionHoldOption(false)}
		if done {
			d.Options = []StageTrackerDecisionOption{closeOpt, delegate, direction, decisionHoldOption(false)}
		}
		return d
	}
	d.Options = append([]StageTrackerDecisionOption{delegate}, takeoverDecisionOptions(it.Takeover, false)...)
	offered := func(action string) bool {
		for _, o := range d.Options {
			if o.Action == action {
				return true
			}
		}
		return false
	}
	if it.Adoptable && !offered(decisionActionAdoptNow) {
		adopt := decisionOption(decisionActionAdoptNow, decisionLabelAdoptNow, true, "")
		adopt.Consequence = "The hive opens its own PR with the author's commits and closes this one"
		d.Options = append(d.Options, adopt)
	}
	d.Options = append(d.Options, direction,
		decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, ""),
		decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
		decisionHoldOption(false))
	return d
}

// simpleEndsPartialHold reports a claim kept only because its issue is marked
// partially addressed: every covering pull request merged and the holder is not
// working on it (asked last: it reads every connection). In the simple workflow only a live claim keeps an item, so the
// claim ends (hivecommons/crux#256 stayed claimed for a day this way).
func (h *ContributeWSHub) simpleEndsPartialHold(held claimReleaseHeldReason, working func() bool) bool {
	return h.simpleWorkflow() && held == claimHoldPartiallyAddressed && !working()
}

// simpleParkIssue is simpleParkUnmoved's reading of one issue: whether to ask
// the owner now, and with which sentence.
func (s *Server) simpleParkIssue(it StageTrackerItem, itemKey string, labelled bool, now time.Time) (finding string, park bool) {
	h := s.contributeHub
	if h == nil {
		return "", false
	}
	h.simpleDropDecidedTurns(itemKey)
	h.simpleDropAnsweredBlock(itemKey)
	rec, found := h.simpleIssueFinding(itemKey, now)
	parked := labelled || it.Stage == stagelabels.IssueNeedsDecision.Number()
	switch {
	case parked && found:
		// The sentence stays for the row; the turns are answered for.
		if !rec.Asked {
			h.editNoWorkVerdict(itemKey, func(r *noWorkVerdictRecord) { r.Asked = true })
		}
		h.simpleForgetCounts(itemKey)
		return "", false
	case parked, found && ownerAnswered(rec.Asked, rec.ParkedAt, parked, now):
		h.simpleForgetIssueTurns(itemKey)
		return "", false
	case !h.simpleIssueSpent(itemKey, now), it.Stage != stagelabels.Actionable.Number() && !rec.blockerWaitOverdue(it.Labels, now),
		!s.simpleReworkUnheld(it, now), issueVerifiedDone(it):
		// An issue whose wait for the blocker a worker named ran out is still
		// out of Actionable (the `blocked` label), and is asked about all the same.
		return "", false
	case !found:
		if s.simpleIssueHasOpenPR(it) || s.simpleIssueHasTaskDraft(it) {
			return "", false
		}
		return h.simpleIssueUnmovedFinding(itemKey), true
	case !rec.ParkedAt.IsZero(), now.Sub(rec.RecordedAt) < verdictSettleTimeout,
		rec.waitsOnItsBlocker(it.Labels, now):
		// Already asked, the hive is still checking the evidence and may close
		// the issue itself, or the issue waits for the blocker the worker named.
		return "", false
	}
	return rec.workerQuestion(it.Labels, now), true
}

// simpleIssueHasOpenPR reports that an open pull request already works on the
// issue. It asks what admission asks before it offers an issue: the claim
// ledger, then the live listing, which sees a pull request marked ready before
// the ledger does. A draft does not count in either.
func (s *Server) simpleIssueHasOpenPR(it StageTrackerItem) bool {
	h, repo := s.contributeHub, s.canonicalLaneRepo(it.Repo)
	if claim, ok := h.issueClaimedByOpenPR(repo, it.Repo, it.Number); ok && !claim.MergedPR {
		return true
	}
	_, linked := h.openPRLinkingIssue(contributorAdmissionCandidate{repoFull: repo, repoName: it.Repo, number: it.Number, labels: it.Labels})
	return linked
}

// simpleIssueHasTaskDraft reports that an open draft of a hive task covers the
// issue. The draft is then what a worker finishes and what asks a person, so the
// issue does not ask that it was left without a pull request. A person's own
// draft does not count.
func (s *Server) simpleIssueHasTaskDraft(it StageTrackerItem) bool {
	repo := s.canonicalLaneRepo(it.Repo)
	claim, ok := s.contributeHub.neverMergePRClaim(repo, it.Number)
	if !ok {
		return false
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return false
	}
	for _, r := range status.Repos {
		if !sameRepoSpelling(r.Full, repo) {
			continue
		}
		for _, d := range frontendRepoDraftPRs(r) {
			if d.pr.Number == claim.PRNumber {
				return d.pr.HiveAttributed
			}
		}
	}
	return false
}

// noteSuperseded copies the forge check's result onto the record.
func (rec *clankerLaneNoWork) noteSuperseded(res ghpkg.FixerSupersededClaim, now time.Time) {
	rec.Resolution, rec.Reason, rec.Verified = res.Action, res.Reason, res.Verified
	if res.Action == ghpkg.FixerSupersededActionParked || res.Action == ghpkg.FixerSupersededActionAlreadyParked {
		// That check already asked the owner on the pull request.
		rec.ParkedAt = now
	}
	if res.HeadSHA != "" {
		// The forge's reading of the head is the one the check ran on.
		rec.HeadSHA = res.HeadSHA
	}
}

// parkUnmoved asks the owner on the forge: needs-human and one comment.
func (s *Server) parkUnmoved(ctx context.Context, it StageTrackerItem, finding string) bool {
	if detail, paused := s.repoWritesPaused(it.Repo); paused {
		s.logger.Info("simple workflow: unmoved item not parked: repository writes paused", "repo", it.Repo, "number", it.Number, "reason", detail)
		return false
	}
	if err := s.applyStallFallback(ctx, it, simpleUnmovedAction, simpleUnmovedStall(it, finding)); err != nil {
		s.logger.Warn("simple workflow: sending an unmoved item to Needs decision failed; the next sweep tries again", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	return true
}
