package dashboard

// Per-contributor, per-repository push hold.
//
// A contributor works in their own fork. When that fork is far behind
// upstream and their token lacks the `workflow` scope, any branch based on
// current upstream carries workflow-file changes the fork does not have, and
// GitHub rejects the push: no pull request can be opened in that repository,
// whatever the issue. One contributor on a production hive lost six of eleven
// tasks in two days this way, across three repositories, about ten minutes of
// agent time each, while their tasks in a fourth repository (a fresh fork)
// shipped.
//
// Nothing remembered it. The failure streak (contribute_failure_streak.go)
// counts consecutive fast or stalled failures, and these alternate with
// successes elsewhere. The tooling-failure reclassification
// (contribute_blocked_tooling.go) keeps such a report from parking the issue
// for everyone, which is the issue's side; this file is the contributor's
// side. When a task ends, failed or complete without a pull request, with a
// reason that says the push to the contributor's fork was rejected, the hub
// books a hold for that contributor and that repository: selectTask skips the
// repository for them until the hold ends, other contributors are still
// offered its issues, and the held contributor is still offered every other
// repository. The report that books the hold releases the issue as well, so
// those other contributors are offered it ten minutes later instead of after
// the completion cooldown.
//
// Deliberate boundaries:
//   - The signal is the relay's own reason text. A relay can only hold
//     itself out of a repository with it, never anyone else, so the
//     self-report is safe to act on: the issue it releases still waits its
//     ten minutes, and the sender loses the whole repository for at least
//     six hours. The client-declared failure_kind is not consulted (#2547).
//   - A failed push together with workflow-scope evidence (the `workflow`
//     scope behind the refusal, or GitHub's own "refusing to allow ... to
//     create or update workflow" refusal, which only a refused push prints)
//     books the hold at once. So does a refusal whose stated cause is the
//     fork being archived (hivecommons/hive#28935, forkPushArchivedRE): that
//     report also releases the issue without booking anything on it,
//     remembers the fork in the push-target cache and posts the one comment
//     on the issue naming the cause and the fix (contribute_push_target.go,
//     noteForkArchivedRefusal). One clause saying a push to the fork was
//     refused, with no such evidence, is only a strike: text alone cannot tell GitHub's
//     refusal from "I ran out of time before pushing", so the hold is booked
//     when a second such report arrives within 24 hours. The scope merely
//     being mentioned, or a failed push and the word fork in different parts
//     of the text, are nothing, and a reason that names a fork of another
//     repository books nothing.
//   - The key is the contributor account without the session label
//     (contributorFlapIdentity, as for the flap cool-off): a stale fork
//     belongs to the GitHub account, so every session of one contributor
//     shares the hold and a relay cannot dodge it by renaming its session.
//   - The hold ends on its own. The first lasts 6 hours, the next 24, every
//     later one 72. When it ends the contributor is offered the repository
//     once more; a pull request the hub verifies there clears the record,
//     another push failure books the next, longer hold.
//   - A failure reported while a hold stands (a task already in flight on
//     another connection of the same identity) neither extends nor escalates
//     it, and sends no second notice; its issue is released (below).
//   - A report that books a hold releases the issue: it gets the ten-minute
//     release cooldown (bookReleaseCooldownKey, "let go, not failed"), as a
//     provider-quota failure does, and not the completion cooldown a no-PR
//     idle books (releaseIdleCompletionKey) or the failure, quarantine step
//     and reclaim cooldown a task_failed books. The agent's work was lost to
//     this contributor's fork, not to anything about the issue, and the hold
//     already keeps this contributor off the whole repository. A report that
//     books nothing (no evidence, or a first strike) leaves the issue's
//     booking exactly as before. A report inside a standing hold (a task in
//     flight on another session of the account when the hold was booked)
//     releases its issue too, without touching the hold. Issues the hold
//     withholds from this contributor get nothing booked on them.
//   - No operator action clears a hold. Expiry and the verified pull request
//     are the two ways out.
//
// A fix-pr task is the same push to the same fork, on the contributor's own
// pull request (hivecommons/hive#23927). A contributor without the workflow
// scope was handed fix-pr tasks on their own PR for seven hours: every run
// reported GitHub's refusal, nothing read it, and the agent finally reverted
// 22 upstream workflow files to get a push through. Its terminal reports are
// read the same way (recordFixPushHold): a primary fix's verdict reason, a
// preempted fix's failure marker, and they book the same hold. While a hold
// stands the contributor gets no fix-pr for a PR in that repository: Nudge
// queues nothing, the dispatch check drops a queued one, the lost-rework
// requeue skips it, and the stage engine reads the hold through PushHeld as
// an author who cannot act on the PR, so it adopts the PR at once or hands
// it to a person instead of waiting out the online grace.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// contributorRepoPushHoldFirst, Second and Max are the backoff: how long
	// the first, the second and every later hold of one contributor from one
	// repository lasts.
	contributorRepoPushHoldFirst  = 6 * time.Hour
	contributorRepoPushHoldSecond = 24 * time.Hour
	contributorRepoPushHoldMax    = 72 * time.Hour
	// contributorRepoPushHoldMemory is how long a record outlives its hold.
	// While it is kept, the next push failure escalates; once it is dropped,
	// the next one starts again at contributorRepoPushHoldFirst.
	contributorRepoPushHoldMemory = 14 * 24 * time.Hour
	// contributorRepoPushStrikeWindow is how long one report of a failed
	// push with no workflow-scope evidence counts as a strike: a second such
	// report for the same contributor and repository inside it books the
	// hold, a later one is a first strike again.
	contributorRepoPushStrikeWindow = 24 * time.Hour
	// contributorRepoPushHoldLimit bounds the ledger. Past it the records
	// whose holds ended longest ago are dropped first.
	contributorRepoPushHoldLimit = 1024
	// contributorRepoPushHoldsFileName is the on-disk ledger, beside the
	// no-PR streak ledger.
	contributorRepoPushHoldsFileName = "contributor-repo-push-holds.json"
	// contributorRepoPushHoldReason names the refusal in the hub log and the
	// decision ring.
	contributorRepoPushHoldReason = "contributor-repo-push-hold"
	// contributorRepoPushHoldFix is how the contributor repairs it, the same
	// words on every surface.
	contributorRepoPushHoldFix = "bring your fork up to date (the Sync fork button on the fork's GitHub page), or give your GitHub token the workflow scope (gh auth refresh -h github.com -s workflow)"
)

// The evidence a reason can carry (classifyContributorForkPushFailure).
var (
	// forkPushScopeRefusalRE is a refused push with the workflow scope named
	// right behind it: "push to fork owner/repo rejected because the token
	// lacks workflow scope", "could not push to my fork: token lacks workflow
	// scope", or GitHub's own "refusing to allow ... to create or update
	// workflow". The refusal follows the push inside one clause and the scope
	// follows the refusal, so the scope merely being mentioned, or a push
	// that worked beside something else that failed, is not this.
	forkPushScopeRefusalRE = regexp.MustCompile(`(?i)(?:\bpush(?:ed|ing)?\b[^;:,!?]{0,60}?\b(?:rejected|denied|refused|failed|forbidden|not permitted)\b|\b(?:cannot|can't|can not|could not|couldn't|unable to|not able to|failed to)\s+push\b).{0,160}?(?:\bworkflow\b.{0,20}\bscope\b|\bcreate or update workflow\b)`)
	// forkPushGitHubWorkflowRefusalRE is GitHub's own refusal of a push that
	// touches .github/workflows without the scope, as git prints it behind
	// "! [remote rejected]": "refusing to allow a Personal Access Token to
	// create or update workflow `.github/workflows/ci.yml` without `workflow`
	// scope". Only a refused push prints it, so it is scope-backed evidence
	// on its own, wherever in the reason it stands (hivecommons/hive#23927).
	forkPushGitHubWorkflowRefusalRE = regexp.MustCompile(`(?i)\brefusing to allow an? [\w ]{1,40}? to create or update workflow\b`)
	// forkPushRefusedRE is one clause saying a push to the fork was refused:
	// "push to fork owner/repo rejected", "the push to my fork is rejected".
	// The refusal must follow the fork (and its name) directly, so a fork
	// that was pushed to and something else that failed do not add up.
	forkPushRefusedRE = regexp.MustCompile(`(?i)\bpush(?:ed|ing)?\b[^;:,!?]{0,40}?\bto\s+(?:(?:my|the|their|our|your)\s+)?fork(?:\s+(?:of\s+)?[\w.-]+/[\w.-]+)?\s+(?:(?:is|was|were|got|gets|has been|had been|being)\s+)?(?:rejected|denied|refused|failed|forbidden|not permitted)\b`)
	// forkPushCouldNotRE is the same clause the other way round: "could not
	// push to my fork", with at most four words between the push and the
	// fork, so it does not reach a later push that worked.
	forkPushCouldNotRE = regexp.MustCompile(`(?i)\b(?:cannot|can't|can not|could not|couldn't|unable to|not able to|failed to)\s+push\b(?:\s+[^\s;:,!?]+){0,4}?\s+to\s+(?:(?:my|the|their|our|your)\s+)?fork\b`)
	// forkPushForkRefusedRE is "my fork rejected the push".
	forkPushForkRefusedRE = regexp.MustCompile(`(?i)\bfork(?:\s+[\w.-]+/[\w.-]+)?\s+(?:rejected|refused|denied)\s+(?:the|my|this|that)\s+push\b`)
	// forkPushNamedForkRE finds a fork the reason names as owner/repo.
	forkPushNamedForkRE = regexp.MustCompile(`(?i)\bfork\s+(?:of\s+)?([\w.-]+)/([\w.-]+)`)
	// forkPushArchivedRE is a refused push whose stated cause is the fork
	// being archived (hivecommons/hive#28935): "push failed (fork archived,
	// 403)", "pushing failed because the contributor's fork is archived", "my
	// fork is archived so every push to it is refused". The fork and
	// "archived" must share one clause, so a repository being archived rather
	// than a fork, or the word archived anywhere else in the reason, is not
	// this; a reason that only discusses archived forks (an issue about them)
	// never reaches the classifier's tooling gate in the first place.
	forkPushArchivedRE = regexp.MustCompile(`(?i)\bfork(?:'s)?\b[^;:,!?]{0,80}\barchived\b|\barchived\b[^;:,!?]{0,80}\bfork(?:'s)?\b`)
	// forkPushUpstreamGateRE is a refusal by the upstream repository's branch
	// protection instead.
	forkPushUpstreamGateRE    = regexp.MustCompile(`(?i)\bbranch protection\b|\bprotected branch\b`)
	fixPushPermissionDeniedRE = regexp.MustCompile(`(?i)\bpermission to ([\w.-]+/[\w.-]+\.git) denied to [\w-]+`)
	fixPushGitHubForbiddenRE  = regexp.MustCompile(`(?i)unable to access 'https://github\.com/([\w.-]+/[\w.-]+)/?': the requested URL returned error: 403\b`)
	fixPushForbiddenContextRE = regexp.MustCompile(`(?i)\bgit push\b|\bpush (?:was )?(?:refused|denied|failed|rejected)\b|\b(?:refused|denied|failed to|could not) (?:the )?push\b`)
)

// recordFixPRPushDenials books holds for PRs whose rework pushes were refused.
// It reports whether a matching PR is now held for this contributor.
func (h *ContributeWSHub) recordFixPRPushDenials(c *ContributorConnection, taskID string, prs []WSFixPR, reason string) bool {
	repos := fixPushPermissionDeniedRE.FindAllStringSubmatch(reason, -1)
	directEvidence := len(repos) > 0
	if len(repos) == 0 {
		lower := strings.ToLower(reason)
		writeDenied := strings.Contains(lower, "write access to repository not granted")
		directEvidence = writeDenied
		repos = fixPushGitHubForbiddenRE.FindAllStringSubmatch(reason, -1)
		if !writeDenied && (len(repos) == 0 || !fixPushForbiddenContextRE.MatchString(reason)) {
			return false
		}
	}
	// A denial that names no repository can only be attributed when the
	// task's PRs all live in one. Fix tasks coalesce on check and signature,
	// not repository, so one task may carry PRs from two repositories; a
	// denial printed for one of them says nothing about the other.
	if len(repos) == 0 && !h.fixPRsShareOneRepo(prs) {
		return false
	}
	blocked := false
	for _, pr := range prs {
		repo := h.canonicalRepoKey(pr.Repo)
		if repo == "" || pr.Number <= 0 {
			continue
		}
		// A fork head is refused under the fork's name, so the PR's head
		// repository counts as well as its base (hivecommons/hive#24966).
		headRepo := h.fixPRHeadRepo(repo, pr.Number)
		matches := len(repos) == 0
		for _, match := range repos {
			denied := strings.TrimSuffix(strings.ToLower(match[1]), ".git")
			if strings.EqualFold(denied, repo) || (headRepo != "" && strings.EqualFold(denied, headRepo)) {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		hold, outcome := h.recordContributorPushFailure(c, repo, pr.Number, reason, directEvidence, time.Now())
		if outcome == repoPushHoldBooked || outcome == repoPushHoldBookedOnSecond {
			h.recordDecision(decisionUsername(c), decisionRefused, taskID, repo, pr.Number,
				"GitHub refused the relay's push; rework on this PR is held for this contributor until "+hold.Until.UTC().Format(time.RFC3339))
		}
		blocked = blocked || outcome == repoPushHoldBooked || outcome == repoPushHoldBookedOnSecond || outcome == repoPushInsideHold
	}
	return blocked
}

// fixPRsShareOneRepo reports whether every PR with a usable repository and
// number lives in the same canonical repository.
func (h *ContributeWSHub) fixPRsShareOneRepo(prs []WSFixPR) bool {
	shared := ""
	for _, pr := range prs {
		repo := h.canonicalRepoKey(pr.Repo)
		if repo == "" || pr.Number <= 0 {
			continue
		}
		if shared == "" {
			shared = repo
		} else if !strings.EqualFold(shared, repo) {
			return false
		}
	}
	return true
}

// forkPushEvidence is how strongly a reason says the contributor could not
// push to their fork.
type forkPushEvidence int

const (
	// forkPushNoEvidence: the reason does not say it.
	forkPushNoEvidence forkPushEvidence = iota
	// forkPushClauseOnly: one clause says a push to the fork was refused or
	// could not be made, and nothing says why. A regular expression cannot
	// tell "GitHub rejected it" from "I ran out of time before pushing", so
	// one such report is a strike and only a second books a hold.
	forkPushClauseOnly
	// forkPushScopeBacked: a failed push together with the missing workflow
	// scope, the fault this hold exists for. It books the hold at once.
	forkPushScopeBacked
	// forkPushArchivedBacked: a refused push whose stated cause is the fork
	// being archived (hivecommons/hive#28935). It books the hold at once like
	// scope-backed evidence, and carries the archived-fork handling beyond it:
	// the push-target cache entry, the tailored notice and the one comment on
	// the issue (contribute_push_target.go, noteForkArchivedRefusal).
	forkPushArchivedBacked
)

// forkPushDirectEvidence reports whether an evidence kind books the hold at
// once rather than waiting for a second report: workflow-scope or archived.
func forkPushDirectEvidence(e forkPushEvidence) bool {
	return e == forkPushScopeBacked || e == forkPushArchivedBacked
}

// classifyContributorForkPushFailure reads a task's failure or completion
// reason for the contributor being unable to push to their fork of taskRepo.
// The reason is first a tooling failure by the hub's own classifier
// (isBlockedVerdictToolingFailure); this narrows that verdict to the fork:
//
//   - forkPushScopeBacked: a refused push with workflow-scope evidence
//     right behind it (forkPushScopeRefusalRE);
//   - forkPushArchivedBacked: a refused push whose stated cause is the fork
//     being archived (forkPushArchivedRE, hivecommons/hive#28935);
//   - forkPushClauseOnly: one clause saying a push to the fork was refused,
//     with no scope evidence;
//   - when the reason names a fork as owner/repo, the repository name must
//     be taskRepo's. A fork of some other repository the agent tried to
//     patch says nothing about this one. A git ref ("origin/main") is not a
//     fork name.
//
// The scope merely being mentioned, a stale fork or a refused sync alone is
// not enough, and neither is a push the upstream repository's branch
// protection refused: that is the pull request path working, not a fork to
// repair.
func classifyContributorForkPushFailure(reason, taskRepo string) forkPushEvidence {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" || forkPushUpstreamGateRE.MatchString(reason) {
		return forkPushNoEvidence
	}
	var evidence forkPushEvidence
	switch {
	case forkPushGitHubWorkflowRefusalRE.MatchString(reason):
		evidence = forkPushScopeBacked
	case !isBlockedVerdictToolingFailure(reason):
		return forkPushNoEvidence
	case forkPushArchivedRE.MatchString(reason):
		evidence = forkPushArchivedBacked
	case forkPushScopeRefusalRE.MatchString(reason):
		evidence = forkPushScopeBacked
	case forkPushRefusedRE.MatchString(reason), forkPushCouldNotRE.MatchString(reason), forkPushForkRefusedRE.MatchString(reason):
		evidence = forkPushClauseOnly
	default:
		return forkPushNoEvidence
	}
	if strings.TrimSpace(taskRepo) == "" {
		return evidence
	}
	want, named := repoNameOnly(taskRepo), false
	for _, fork := range namedForkRepos(reason) {
		_, name, _ := strings.Cut(fork, "/")
		if strings.EqualFold(name, want) {
			return evidence
		}
		named = true
	}
	if named {
		return forkPushNoEvidence
	}
	return evidence
}

// namedForkRepos lists the forks a reason names as owner/repo, excluding git
// refs ("fork origin/main") and "the fork and/or ...", which name no fork —
// the same exclusions classifyContributorForkPushFailure's repository check
// makes. noteForkArchivedRefusal reads the first entry as the fork to name
// on the issue (hivecommons/hive#28935).
func namedForkRepos(reason string) []string {
	var forks []string
	for _, m := range forkPushNamedForkRE.FindAllStringSubmatch(reason, -1) {
		owner, name := m[1], strings.TrimSuffix(strings.TrimRight(m[2], "."), ".git")
		if strings.EqualFold(owner, "origin") || strings.EqualFold(owner, "upstream") ||
			strings.EqualFold(owner, "refs") || (strings.EqualFold(owner, "and") && strings.EqualFold(name, "or")) {
			continue
		}
		forks = append(forks, owner+"/"+name)
	}
	return forks
}

// isContributorForkPushFailure reports whether the reason carries any
// evidence that the contributor could not push to their fork of taskRepo.
func isContributorForkPushFailure(reason, taskRepo string) bool {
	return classifyContributorForkPushFailure(reason, taskRepo) != forkPushNoEvidence
}

// contributorRepoPushHold is the in-memory and on-disk shape of one
// contributor's hold from one repository.
type contributorRepoPushHold struct {
	// Identity is the contributorFlapIdentity key the hold is booked and
	// enforced under: the contributor account, never a session label.
	Identity string `json:"identity"`
	// ContributorID and Username name the registered contributor, for the
	// contributors list and the log.
	ContributorID string `json:"contributor_id,omitempty"`
	Username      string `json:"username,omitempty"`
	Repo          string `json:"repo"`
	PRNumber      int    `json:"pr_number,omitempty"` // zero for a repository-wide hold
	// Count is how many holds this contributor has had from this repository
	// without a verified pull request in between; it picks the duration.
	Count  int       `json:"count"`
	HeldAt time.Time `json:"held_at"`
	Until  time.Time `json:"until"`
	// Reason is the relay's reason for the failure that booked the hold:
	// one line, token redacted, capped at noWorkReasonMaxLen.
	Reason string `json:"reason,omitempty"`
	// StrikeAt is when a failed push with no workflow-scope evidence was
	// last reported and booked no hold; zero when there is no such strike.
	// It is cleared when a hold is booked.
	StrikeAt time.Time `json:"strike_at,omitzero"`
	// skipLogged is the Until whose selectTask skip has been logged, so a
	// hold is logged once and not on every scan.
	skipLogged time.Time
}

// holdForgotten reports whether the record's hold ended so long ago that its
// count no longer applies (or it never had one).
func (r contributorRepoPushHold) holdForgotten(now time.Time) bool {
	return r.Count <= 0 || r.Until.IsZero() || !now.Before(r.Until.Add(contributorRepoPushHoldMemory))
}

// strikeLive reports whether the record carries a strike still inside
// contributorRepoPushStrikeWindow.
func (r contributorRepoPushHold) strikeLive(now time.Time) bool {
	return !r.StrikeAt.IsZero() && now.Sub(r.StrikeAt) < contributorRepoPushStrikeWindow
}

// forgotten reports whether nothing in the record applies any more: no hold
// count worth keeping and no live strike.
func (r contributorRepoPushHold) forgotten(now time.Time) bool {
	return r.holdForgotten(now) && !r.strikeLive(now)
}

// repoPushFailureOutcome is what one reported fork push failure did.
type repoPushFailureOutcome int

const (
	// repoPushNothing: nothing was recorded (no contributor or repository
	// to key it on).
	repoPushNothing repoPushFailureOutcome = iota
	// repoPushInsideHold: a hold for this contributor and repository
	// already stands (a task that was in flight on another session of the
	// account when it was booked); the hold is not extended, escalated or
	// announced again, but the issue is released as for a booked hold.
	repoPushInsideHold
	// repoPushStrike: a first report with no scope evidence; no hold yet.
	repoPushStrike
	// repoPushHoldBooked: a hold was booked on scope-backed evidence.
	repoPushHoldBooked
	// repoPushHoldBookedOnSecond: a hold was booked on the second report
	// with no scope evidence inside the strike window.
	repoPushHoldBookedOnSecond
)

// contributorRepoPushHoldState is the ledger. pushHoldMu guards
// repoPushHolds; repoPushHoldsFile overrides the ledger's path;
// pushHoldSaveMu is held from a save's snapshot through its rename, so saves
// land in snapshot order.
type contributorRepoPushHoldState struct {
	pushHoldMu        sync.Mutex
	repoPushHolds     map[string]contributorRepoPushHold
	repoPushHoldsFile string
	pushHoldSaveMu    sync.Mutex
}

// contributorRepoPushHoldDuration is how long hold number count lasts.
func contributorRepoPushHoldDuration(count int) time.Duration {
	switch {
	case count <= 1:
		return contributorRepoPushHoldFirst
	case count == 2:
		return contributorRepoPushHoldSecond
	}
	return contributorRepoPushHoldMax
}

// contributorRepoPushHoldKey is the ledger key for one identity and one
// repository. Repository names compare case-insensitively on GitHub.
func contributorRepoPushHoldKey(identity, repo string) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if identity == "" || repo == "" {
		return ""
	}
	return identity + "\x00" + repo
}

// contributorPushHoldKey uses PR number zero for a repository-wide hold.
func contributorPushHoldKey(identity, repo string, prNumber int) string {
	key := contributorRepoPushHoldKey(identity, repo)
	if key != "" && prNumber > 0 {
		key += "#" + strconv.Itoa(prNumber)
	}
	return key
}

// normalizePushHoldReason prepares the relay's reason for the ledger, as the
// idle-completion ledger does: token redacted, one line, capped.
func normalizePushHoldReason(reason string) string {
	reason = strings.Join(strings.Fields(redactTokens(reason)), " ")
	return strings.TrimSpace(truncateReasonBytes(reason))
}

// bookContributorRepoPushHold books a hold of c's contributor from repo at
// now, as scope-backed evidence does. It returns the hold that now stands and
// whether this call booked it: a failure inside a standing hold returns that
// hold and false.
func (h *ContributeWSHub) bookContributorRepoPushHold(c *ContributorConnection, repo, reason string, now time.Time) (contributorRepoPushHold, bool) {
	rec, outcome := h.recordContributorRepoPushFailure(c, repo, reason, true, now)
	return rec, outcome == repoPushHoldBooked
}

// recordContributorRepoPushFailure applies one reported repository-wide fork push failure of
// c's contributor in repo at now. With scope-backed evidence it books the
// hold at once. Without, the first report is a strike that books nothing and
// the second inside contributorRepoPushStrikeWindow books the hold. A report
// inside a standing hold changes nothing in the ledger (repoPushInsideHold).
// It returns the record as it now stands and what happened.
func (h *ContributeWSHub) recordContributorRepoPushFailure(c *ContributorConnection, repo, reason string, scopeBacked bool, now time.Time) (contributorRepoPushHold, repoPushFailureOutcome) {
	return h.recordContributorPushFailure(c, repo, 0, reason, scopeBacked, now)
}

func (h *ContributeWSHub) recordContributorPushFailure(c *ContributorConnection, repo string, prNumber int, reason string, directEvidence bool, now time.Time) (contributorRepoPushHold, repoPushFailureOutcome) {
	identity := contributorFlapIdentity(c)
	key := contributorPushHoldKey(identity, repo, prNumber)
	if h == nil || key == "" {
		return contributorRepoPushHold{}, repoPushNothing
	}
	h.pushHoldMu.Lock()
	if h.repoPushHolds == nil {
		h.repoPushHolds = make(map[string]contributorRepoPushHold)
	}
	rec := h.repoPushHolds[key]
	if rec.Count > 0 && now.Before(rec.Until) {
		h.pushHoldMu.Unlock()
		return rec, repoPushInsideHold
	}
	secondStrike := rec.strikeLive(now)
	if rec.holdForgotten(now) {
		rec = contributorRepoPushHold{}
	}
	rec.Identity = identity
	rec.ContributorID = c.profile.ContributorID
	rec.Username = c.profile.GitHubUsername
	rec.Repo = strings.TrimSpace(repo)
	rec.PRNumber = prNumber
	outcome := repoPushStrike
	switch {
	case directEvidence:
		outcome = repoPushHoldBooked
	case secondStrike:
		outcome = repoPushHoldBookedOnSecond
	}
	if outcome == repoPushStrike {
		rec.StrikeAt = now
	} else {
		rec.Count++
		rec.HeldAt = now
		rec.Until = now.Add(contributorRepoPushHoldDuration(rec.Count))
		rec.Reason = normalizePushHoldReason(reason)
		rec.StrikeAt = time.Time{}
		rec.skipLogged = time.Time{}
	}
	h.repoPushHolds[key] = rec
	h.pruneContributorRepoPushHoldsLocked(now)
	h.pushHoldMu.Unlock()
	h.saveContributorRepoPushHolds()
	return rec, outcome
}

// pruneContributorRepoPushHoldsLocked drops forgotten records and then, past
// contributorRepoPushHoldLimit, the records whose holds ended longest ago.
// Callers must hold pushHoldMu.
func (h *ContributeWSHub) pruneContributorRepoPushHoldsLocked(now time.Time) {
	for key, rec := range h.repoPushHolds {
		if rec.forgotten(now) {
			delete(h.repoPushHolds, key)
		}
	}
	over := len(h.repoPushHolds) - contributorRepoPushHoldLimit
	if over <= 0 {
		return
	}
	keys := make([]string, 0, len(h.repoPushHolds))
	for key := range h.repoPushHolds {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := h.repoPushHolds[keys[i]], h.repoPushHolds[keys[j]]
		if !a.Until.Equal(b.Until) {
			return a.Until.Before(b.Until)
		}
		return keys[i] < keys[j]
	})
	for _, key := range keys[:over] {
		delete(h.repoPushHolds, key)
	}
}

// clearContributorRepoPushHold clears the repository-wide fork push hold.
// A verified issue PR does not establish access to a rework PR's head.
func (h *ContributeWSHub) clearContributorRepoPushHold(identity, repo string) bool {
	key := contributorRepoPushHoldKey(identity, repo)
	if h == nil || key == "" {
		return false
	}
	h.pushHoldMu.Lock()
	_, had := h.repoPushHolds[key]
	delete(h.repoPushHolds, key)
	h.pushHoldMu.Unlock()
	if had {
		h.saveContributorRepoPushHolds()
	}
	return had
}

// contributorRepoPushHoldActive reports whether identity is held from repo
// at now, with the hold. A lapsed record is left in place so the next push
// failure escalates.
func (h *ContributeWSHub) contributorRepoPushHoldActive(identity, repo string, now time.Time) (contributorRepoPushHold, bool) {
	key := contributorRepoPushHoldKey(identity, repo)
	if h == nil || key == "" {
		return contributorRepoPushHold{}, false
	}
	h.pushHoldMu.Lock()
	defer h.pushHoldMu.Unlock()
	rec, ok := h.repoPushHolds[key]
	if !ok || rec.Count <= 0 || !now.Before(rec.Until) {
		return contributorRepoPushHold{}, false
	}
	return rec, true
}

// contributorRepoPushHeldLogin is contributorRepoPushHoldActive for a
// GitHub login rather than a connection's identity: the fix queue and the
// stage engine know a PR's author by login only. A hold is booked under the
// account (contributorFlapIdentity) and records its login, so any active
// hold of that login on repo answers.
func (h *ContributeWSHub) contributorRepoPushHeldLogin(login, repo string, now time.Time) (contributorRepoPushHold, bool) {
	return h.contributorPushHeldLogin(login, repo, 0, now)
}

// contributorPushHeldLogin checks the hold for login on a specific PR.
// PR number zero checks the repository-wide hold.
func (h *ContributeWSHub) contributorPushHeldLogin(login, repo string, prNumber int, now time.Time) (contributorRepoPushHold, bool) {
	login, repo = strings.TrimSpace(login), strings.TrimSpace(repo)
	if h == nil || login == "" || repo == "" {
		return contributorRepoPushHold{}, false
	}
	h.pushHoldMu.Lock()
	defer h.pushHoldMu.Unlock()
	for _, rec := range h.repoPushHolds {
		if rec.PRNumber == prNumber && rec.Count > 0 && now.Before(rec.Until) && strings.EqualFold(rec.Username, login) && strings.EqualFold(rec.Repo, repo) {
			return rec, true
		}
	}
	return contributorRepoPushHold{}, false
}

// PushHeld implements automerge.ContributorPushHoldSource: whether login's
// relay is held from pushing to repo right now. The stage engine reads it
// as an author who cannot act on a PR there.
func (h *ContributeWSHub) PushHeld(_ context.Context, login, repo string) bool {
	_, held := h.contributorRepoPushHeldLogin(login, h.canonicalRepoKey(repo), time.Now())
	return held
}

// contributorRepoPushHoldSkip is contributorRepoPushHoldActive for selectTask:
// the third return is true the first time a hold's skip is seen, so the
// caller logs each hold once and not on every scan.
func (h *ContributeWSHub) contributorRepoPushHoldSkip(identity, repo string, now time.Time) (contributorRepoPushHold, bool, bool) {
	key := contributorRepoPushHoldKey(identity, repo)
	if h == nil || key == "" {
		return contributorRepoPushHold{}, false, false
	}
	h.pushHoldMu.Lock()
	defer h.pushHoldMu.Unlock()
	rec, ok := h.repoPushHolds[key]
	if !ok || rec.Count <= 0 || !now.Before(rec.Until) {
		return contributorRepoPushHold{}, false, false
	}
	first := !rec.skipLogged.Equal(rec.Until)
	if first {
		rec.skipLogged = rec.Until
		h.repoPushHolds[key] = rec
	}
	return rec, true, first
}

// contributorRepoPushHoldNotice is what the relay prints when a hold is
// booked: what happened, how to fix it, and when the hub tries again.
func contributorRepoPushHoldNotice(hold contributorRepoPushHold, onSecondReport bool) string {
	why := ": your agent could not push its branch to your fork of that repository, so no pull request was opened."
	if onSecondReport {
		why = ": twice within a day your agent reported that it could not push its branch to your fork of that repository, so no pull request was opened."
	}
	return contributorRepoPushHoldNoticeWith(hold, why, onSecondReport)
}

// contributorRepoPushHoldFixNotice is that notice for a hold a fix-pr task
// booked: the push that failed was the fix for the contributor's own PR.
func contributorRepoPushHoldFixNotice(hold contributorRepoPushHold, onSecondReport bool) string {
	why := ": your agent could not push its fix to your pull request's branch, so the hive stops sending you fixes for that repository's PRs and leaves them to its adoption or a maintainer."
	if onSecondReport {
		why = ": twice within a day your agent reported that it could not push its fix to your pull request's branch, so the hive stops sending you fixes for that repository's PRs and leaves them to its adoption or a maintainer."
	}
	return contributorRepoPushHoldNoticeWith(hold, why, onSecondReport)
}

func contributorRepoPushHoldNoticeWith(hold contributorRepoPushHold, why string, onSecondReport bool) string {
	diagnosis, otherClientFix := "", ""
	if !onSecondReport {
		diagnosis = " GitHub requires the workflow scope for this push when using an OAuth token."
		otherClientFix = " If you signed in through another client, authorize the workflow scope in that client, save the new sign-in, and restart the relay."
	}
	return "Tasks from " + hold.Repo + " are paused for you until " + hold.Until.UTC().Format(time.RFC3339) + why +
		diagnosis + " To fix it, " + contributorRepoPushHoldFix + "." + otherClientFix +
		" Tasks from other repositories keep arriving. This hive offers you " + hold.Repo +
		" again when the pause ends; a pull request from you there ends the pauses, another failed push starts a longer one."
}

// contributorRepoPushHoldIdleMessage rides on the no_matching_work answer when
// the scan skipped one or more held repositories and nothing else was
// admissible, so a relay that missed the notice still learns why it is idle.
func contributorRepoPushHoldIdleMessage(holds []contributorRepoPushHold) string {
	if len(holds) == 0 {
		return ""
	}
	parts := make([]string, 0, len(holds))
	for _, hold := range holds {
		parts = append(parts, hold.Repo+" until "+hold.Until.UTC().Format(time.RFC3339))
	}
	sort.Strings(parts)
	return "Tasks from these repositories are paused for you because your agent could not push to your fork: " +
		strings.Join(parts, ", ") + ". To fix it, " + contributorRepoPushHoldFix + "."
}

// repoPushHoldReport is what one terminal report's reason did to the
// reporting contributor's push hold for the task's repository. The zero
// value is a report that did nothing.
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
// repository: a failed push with workflow-scope or archived-fork evidence
// books the hold at once; a refused push with no such evidence is a strike
// the first time and books the hold the second time within
// contributorRepoPushStrikeWindow. It
// changes only the push hold ledger, so the caller can book the issue knowing
// the outcome: when a hold was booked, or already stood (releasesIssue()),
// the issue is released (the ten-minute release cooldown,
// bookReleaseCooldownKey) instead of failed or completed, because the account
// hold keeps this contributor off the whole repository. The caller then calls
// announceRepoPushHold.
func (h *ContributeWSHub) recordRepoPushHoldReport(c *ContributorConnection, task *WSTaskAssign, reason string) repoPushHoldReport {
	if h == nil || c == nil || c.profile == nil || task == nil || task.Repo == "" {
		return repoPushHoldReport{}
	}
	evidence := classifyContributorForkPushFailure(reason, task.Repo)
	if evidence == forkPushNoEvidence {
		return repoPushHoldReport{}
	}
	hold, outcome := h.recordContributorRepoPushFailure(c, task.Repo, reason, forkPushDirectEvidence(evidence), time.Now())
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
		h.forkArchivedNotes.Add(1)
		go func() {
			defer h.forkArchivedNotes.Done()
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

// ContributorRepoPushHoldView is one active hold as GET /api/contributors
// shows it, on the contributor it belongs to.
type ContributorRepoPushHoldView struct {
	Repo     string `json:"repo"`
	PRNumber int    `json:"pr_number,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Count    int    `json:"count"`
	HeldAt   string `json:"held_at"`
	Until    string `json:"until"`
}

// RepoPushHolds returns the holds active at now, keyed by ContributorID and
// sorted by repository.
func (h *ContributeWSHub) RepoPushHolds(now time.Time) map[string][]ContributorRepoPushHoldView {
	if h == nil {
		return nil
	}
	out := make(map[string][]ContributorRepoPushHoldView)
	h.pushHoldMu.Lock()
	for _, rec := range h.repoPushHolds {
		if rec.Count <= 0 || rec.ContributorID == "" || !now.Before(rec.Until) {
			continue
		}
		out[rec.ContributorID] = append(out[rec.ContributorID], ContributorRepoPushHoldView{
			Repo:     rec.Repo,
			PRNumber: rec.PRNumber,
			Reason:   rec.Reason,
			Count:    rec.Count,
			HeldAt:   rec.HeldAt.UTC().Format(time.RFC3339),
			Until:    rec.Until.UTC().Format(time.RFC3339),
		})
	}
	h.pushHoldMu.Unlock()
	for _, views := range out {
		sort.Slice(views, func(i, j int) bool {
			if views[i].Repo == views[j].Repo {
				return views[i].PRNumber < views[j].PRNumber
			}
			return views[i].Repo < views[j].Repo
		})
	}
	return out
}

// contributorRepoPushHoldsPath is where the ledger lives: the per-hub
// override, else the directory the no-PR streak ledger is written to.
func (h *ContributeWSHub) contributorRepoPushHoldsPath() string {
	if h != nil && h.repoPushHoldsFile != "" {
		return h.repoPushHoldsFile
	}
	return filepath.Join(filepath.Dir(h.noPRStreaksPath()), contributorRepoPushHoldsFileName)
}

func (h *ContributeWSHub) loadContributorRepoPushHolds() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.pushHoldMu.Lock()
	defer h.pushHoldMu.Unlock()
	data, err := os.ReadFile(h.contributorRepoPushHoldsPath())
	if err != nil {
		return
	}
	var records []contributorRepoPushHold
	if json.Unmarshal(data, &records) != nil {
		return
	}
	now := time.Now()
	for _, rec := range records {
		key := contributorPushHoldKey(rec.Identity, rec.Repo, rec.PRNumber)
		if key == "" || rec.forgotten(now) {
			continue
		}
		if h.repoPushHolds == nil {
			h.repoPushHolds = make(map[string]contributorRepoPushHold)
		}
		h.repoPushHolds[key] = rec
	}
	h.pruneContributorRepoPushHoldsLocked(now)
	h.logger.Info("[contribute-ws] loaded contributor repo push holds", "count", len(h.repoPushHolds))
}

func (h *ContributeWSHub) saveContributorRepoPushHolds() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.pushHoldSaveMu.Lock()
	defer h.pushHoldSaveMu.Unlock()
	now := time.Now()
	h.pushHoldMu.Lock()
	saved := make([]contributorRepoPushHold, 0, len(h.repoPushHolds))
	for _, rec := range h.repoPushHolds {
		if rec.forgotten(now) {
			continue
		}
		saved = append(saved, rec)
	}
	h.pushHoldMu.Unlock()
	sort.Slice(saved, func(i, j int) bool {
		if saved[i].Identity != saved[j].Identity {
			return saved[i].Identity < saved[j].Identity
		}
		return saved[i].Repo < saved[j].Repo
	})
	h.writeContributorHoldLedger(h.contributorRepoPushHoldsPath(), saved, "contributor repo push holds")
}

// writeContributorHoldLedger writes one of the contributor hold ledgers (this
// one and the quota holds) with the crash-safe idiom of the standby outcomes
// ledger (writeStandbyOutcomesFile: a unique temp file, synced and renamed
// into place). The caller holds that ledger's save mutex. A failure is logged
// and not fatal.
func (h *ContributeWSHub) writeContributorHoldLedger(path string, records any, what string) {
	data, err := json.Marshal(records)
	if err != nil {
		h.logger.Warn("[contribute-ws] "+what+" marshal failed", "error", err)
		return
	}
	if err := writeStandbyOutcomesFile(path, data); err != nil {
		h.logger.Warn("[contribute-ws] "+what+" persist failed", "error", err)
	}
}
