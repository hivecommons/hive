package automerge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Stage-074 adoption (hivecommons/hive#12436).
//
// A contributor PR in stage/072-returned-to-contributor whose author has not
// pushed a new head within the grace after the nudge is adopted: the hive
// re-lanes it through the takeover path so the scanner can finish it. The
// grace is contributor_grace_online (default 2h) when the author's relay
// was reachable at the nudge, contributor_grace_offline (1h) otherwise — an
// external author or an offline relay is the offline case, and a relay
// contributor who was over their fix budget ("queued") counts as online
// because adoption is the pressure-relief valve for THEIR overflow too.
//
// Adopting means: push `hive/adopt-<n>` in the base repo at the contributor
// head (the fork's commits, authorship and sign-off preserved byte for byte),
// open an App PR from it that supersedes the original and carries its
// Closes lines, comment once on the original, and move it to
// stage/074-adopted-by-hive. The App PR is red with the same failures, so it
// lands in ci-failing.json and the scanner's FIX-BEFORE-NEW kick (the
// existing red-PR repair route for hive-authored PRs) rebases it on the base
// and fixes CI on that branch — no second kick mechanism. Once the App PR
// merges the original is closed with a note; if the App PR is closed
// unmerged the adoption is forgotten and the original falls back to 072.
//
// One attempt per contributor head, whatever the outcome; a new head from
// the author before adoption re-arms the nudge instead.

const (
	// adoptBranchPrefix names the App branch that adopts contributor PR <n>.
	adoptBranchPrefix = "hive/adopt-"
	// AdoptionMarkerPrefix opens the one adoption comment on the original PR.
	AdoptionMarkerPrefix = "<!-- hive:adopted"
	// adoptionCloseMarker is stamped on the close note after the App PR merged.
	adoptionCloseMarker = "<!-- hive:adopted-merged -->"
	// adoptCheckInterval bounds how often an adopted PR's superseder is polled.
	adoptCheckInterval = 10 * time.Minute
)

// adoptClosesPattern lifts the original PR's closing keywords so the
// superseding PR closes the same issues. A non-closing `Refs #N` line
// travels too (hivecommons/hive#14471): it is the original's link to its
// issue, and the claim ledger reads it as the superseder covering that issue.
// Sentence punctuation after the number is dropped (hivecommons/hive#25537).
var adoptClosesPattern = regexp.MustCompile(`(?im)^\s*((?:fixes|closes|resolves|refs)\s+(?:[\w.-]+/[\w.-]+)?#\d+)[.,;:!]*\s*$`)

var adoptHiveRunPattern = regexp.MustCompile(`(?im)^\s*Hive-Run\s*:\s*(?:[\w.-]+/[\w.-]+)?#(\d+)\s*$`)

// adoptRefsNotePattern matches a Refs line with a note after the issue
// number. The copy carries the reference so the issue keeps its
// "covered by" link, plus "(partial)" when the note leaves the issue open.
// The number must end before the note starts.
var adoptRefsNotePattern = regexp.MustCompile(`(?im)^[ \t]*refs[ \t]+((?:[\w.-]+/[\w.-]+)?#\d+)[^\w\r\n][^\r\n]*\r?$`)

// adoptionGrace returns the grace that applies to the record's takeover clock.
func adoptionGrace(rec stagelabels.Record, policy StageLabelPolicy) time.Duration {
	if rec.TakeoverClock().Online {
		if policy.GraceOnline > 0 {
			return policy.GraceOnline
		}
		return 2 * time.Hour
	}
	if policy.GraceOffline > 0 {
		return policy.GraceOffline
	}
	return 15 * time.Minute
}

// ContributorPresence is what the hub knows about a contributor's relay:
// whether they have a contributor profile on this hive at all, whether a
// relay heartbeat is within the presence window right now, and the last
// heartbeat seen (zero when none this process). PushHeld says the relay
// cannot push to the PR's repository (ContributorPushHoldSource); a
// push-held relay is never Online for that PR.
type ContributorPresence struct {
	Registered bool
	Online     bool
	LastSeen   time.Time
	PushHeld   bool
}

// ContributorPresenceSource is the optional second face of the nudge sink:
// live presence, re-read every sweep, so adoption reacts to a relay that went
// away AFTER the nudge instead of trusting the snapshot taken at nudge time.
type ContributorPresenceSource interface {
	Presence(ctx context.Context, login string) ContributorPresence
}

// ContributorPushHoldSource is the optional third face: whether login's
// relay is held from pushing to repo ("owner/name") because GitHub refused
// its push (hivecommons/hive#23927). Such an author cannot act on a PR
// there however online their relay is, so the PR is adopted at once
// (AdoptReasonPushHeld) or, where the hive will not adopt it, handed to a
// person, instead of waiting out the online grace while every pushable side
// commit restarts the clock.
type ContributorPushHoldSource interface {
	PushHeld(ctx context.Context, login, repo string) bool
}

// Adoption reasons recorded on the store and in the adoption marker.
const (
	AdoptReasonOffline      = "contributor-offline"
	AdoptReasonUnregistered = "contributor-unregistered"
	AdoptReasonGrace        = "grace-elapsed"
	// AdoptReasonPushHeld: the author's relay is push-held from the
	// repository (ContributorPushHoldSource), so it cannot land a fix.
	AdoptReasonPushHeld = "contributor-push-held"
	// AdoptReasonOperator is an owner-delegate's `adoption/supersede`
	// request: no nudge or grace, the operator asked (hivecommons/hive#15135).
	AdoptReasonOperator = "operator-asked"
	// AdoptReasonDCORehome marks a second takeover: an in-place adoption
	// whose head stayed DCO-red with unsigned commits the hive cannot
	// rewrite on the contributor branch, re-homed onto hive/adopt-<n>.
	AdoptReasonDCORehome = "dco-rehome"
	// AdoptReasonSignoffRehome marks a second takeover of an in-place
	// adoption whose head carries a hive commit the squash merge cannot
	// attribute (its Signed-off-by names the App, the squash lands as the
	// contributor): the hive cannot deliver a signed commit to the
	// contributor branch, so the work re-homes onto hive/adopt-<n>
	// (hivecommons/hive#12858).
	AdoptReasonSignoffRehome = "signoff-rehome"
	// AdoptReasonInPlaceStalled marks a second takeover of an in-place
	// adoption whose head sat past the 074 dwell with a blocking review
	// finding the in-place lane (which repairs CI) never acted on.
	AdoptReasonInPlaceStalled = "in-place-stalled"
	// AdoptReasonRebaseRehome gives idle rebase work a hive-owned fix branch.
	AdoptReasonRebaseRehome = "rebase-rehome"
	// AdoptReasonPushRehome recovers an adoption that lost fork push access.
	AdoptReasonPushRehome = "push-rehome"
	// AdoptReasonForkRefusedRehome takes over a fork PR the hive declined to
	// re-home once its author is gone: the work cannot be finished on the
	// fork's own branch, so the head moves onto hive/adopt-<n> through the
	// ordinary supersede path rather than waiting on a person forever
	// (forkRehomeSupersedeEligible). It is the automatic counterpart of the
	// operator's editable-fork adopt (hivecommons/hive#24311).
	AdoptReasonForkRefusedRehome = "fork-refused-rehome"
	// AdoptReasonUnwritable takes over a pull request on a branch of the
	// repository itself whose fix no worker may push: the dashboard recorded
	// the mark after the author had hub.pr_copy_after to act
	// (hivecommons/hive#28951). The original stays open until the copy merges.
	AdoptReasonUnwritable = "branch-not-writable"
	// AdoptReasonOperatorForced marks an operator's "Adopt now": adoption
	// taken at once by supersession, regardless of the author's presence,
	// the grace window and maintainer_policy. The marker carries by=@login.
	AdoptReasonOperatorForced = "operator-forced"
	// AdoptReasonPersonTimer marks the same forced adoption when the
	// person-PR takeover timer (governor.labels.stage.adoption.person_after,
	// automerge_stage_person_takeover.go) recorded the Adopt now mark in
	// place of an operator: everything an operator-forced adoption bypasses,
	// it bypasses too (adoptReasonForced). The marker carries by=<hive>.
	AdoptReasonPersonTimer = "person-timer"
	// AdoptReasonGraceForced marks the same forced adoption when the
	// delegate's adopt-now rule ran unattended because the adoption grace
	// had already elapsed (api_repo_item_decide_delegated.go): everything an
	// operator-forced adoption bypasses, it bypasses too (adoptReasonForced),
	// but its cause is the elapsed grace, not a fork no worker may push to.
	// The marker carries by=<hive>.
	AdoptReasonGraceForced = "grace-elapsed-forced"
)

// adoptReasonForced reports whether reason is an Adopt now adoption, by an
// operator, by the person-PR takeover timer, or by the delegate's unattended
// adopt-now after the grace elapsed.
func adoptReasonForced(reason string) bool {
	return reason == AdoptReasonOperatorForced || reason == AdoptReasonPersonTimer || reason == AdoptReasonGraceForced
}

// forcedAdoptReason is the adoption reason for a forced mark recorded by
// forcedBy: the timer's own, the fork takeover for a branch no worker may push
// to (hivecommons/hive#28269), the delegate's unattended adopt-now after the
// grace elapsed, or an operator's.
func forcedAdoptReason(forcedBy string) string {
	switch forcedBy {
	case stagelabels.AdoptForcedByPersonTimer:
		return AdoptReasonPersonTimer
	case stagelabels.AdoptForcedByAbandoned:
		// The hive's own takeover, not a person's: the fork takeover's guards
		// (forkRehomeSupersedeEligible) and maintainer_policy: never hold it.
		return AdoptReasonForkRefusedRehome
	case stagelabels.AdoptForcedByUnwritable:
		return AdoptReasonUnwritable
	case stagelabels.AdoptForcedByGraceElapsed:
		// The hive's own adopt-now after the grace elapsed, not a person's
		// and not a fork takeover: maintainer_policy never holds it, the fork
		// takeover's guards still do (forkSupersedeAllowed).
		return AdoptReasonGraceForced
	}
	return AdoptReasonOperatorForced
}

// operatorAdoptRequest reports whether reason is a person's explicit adopt:
// the owner-delegate's adoption/supersede request or an Adopt now (by an
// operator, the person-PR takeover timer, or the delegate's unattended
// adopt-now after the grace elapsed). These, not the automatic clock, are the
// triggers allowed to supersede an editable fork (hivecommons/hive
// #24311) — except the unattended adopt-now, which forkSupersedeAllowed
// still holds to the fork takeover's guards.
func operatorAdoptRequest(reason string) bool {
	return reason == AdoptReasonOperator || adoptReasonForced(reason)
}

// AdoptionStalledMarker opens the one note posted when an adopted PR is
// handed to a person (stage 085) for sitting past the 074 dwell.
const AdoptionStalledMarker = "<!-- hive:adoption-stalled"

// AdoptionWorkflowRefusedMarker opens the one note posted when the hive
// refuses to publish a head carrying fenced-file edits upstream.
const AdoptionWorkflowRefusedMarker = "<!-- hive:adoption-workflow-refused"

// adoptionWorkflowRefusedReason is the stage-085 reason for that refusal. It
// is terminal for the head: the escalation holds until the head moves.
const adoptionWorkflowRefusedReason = stagelabels.LaneReasonAdoptionStalledPrefix + contributorLaneReasonWorkflowPath

// contributorPresence asks the sink for live presence of login for a PR in
// repo ("owner/name"); ok is false when the sink does not provide it. A
// relay the sink reports push-held from repo is PushHeld and not Online.
func (c *Engine) contributorPresence(ctx context.Context, login, repo string) (ContributorPresence, bool) {
	src, ok := c.contributorNudge.(ContributorPresenceSource)
	if !ok || src == nil || strings.TrimSpace(login) == "" {
		return ContributorPresence{}, false
	}
	p := src.Presence(ctx, login)
	if holds, ok := c.contributorNudge.(ContributorPushHoldSource); ok && strings.TrimSpace(repo) != "" && holds.PushHeld(ctx, login, repo) {
		p.PushHeld, p.Online = true, false
	}
	return p, true
}

// adoptionDue reports whether the PR at head is due for automatic
// adoption and which rule fired. It is AutoAdoption — the one predicate
// the tracker's Adopt offer and adopt-at projection also read
// (automerge_adoption_clock.go) — under the policy's clock.
func adoptionDue(rec stagelabels.Record, head string, policy StageLabelPolicy, now time.Time, presence ContributorPresence, hasPresence bool) (bool, string) {
	v := AutoAdoption(rec, head, policy.AdoptionClock(), now, presence, hasPresence)
	if !v.Due {
		return false, ""
	}
	return true, v.Reason
}

// adoptionWait is what the nudge asked for and never got: red checks, review
// asks, or both. It is read with the nudge's own diagnosis, so the adoption
// note cannot blame CI for a PR the nudge returned for a review.
type adoptionWait struct {
	red  bool
	asks []string
	// draft: the head is a draft that stopped moving; nothing was asked for.
	draft bool
}

func adoptionWaitFor(obs stageObservation) adoptionWait {
	checks, asks, _ := nudgeDiagnosisRouted(obs.Reason, obs.Detail, obs.Route)
	return adoptionWait{red: len(checks) > 0, asks: asks, draft: obs.Draft}
}

// stayed is what stayed unresolved after the nudge.
func (w adoptionWait) stayed() string {
	asks := strings.Join(w.asks, "; ")
	switch {
	case w.red && len(w.asks) > 0:
		return "CI stayed red and the review asks stayed open (" + asks + ")"
	case len(w.asks) > 0:
		return "the review asks stayed open (" + asks + ")"
	case w.red:
		return "CI stayed red"
	}
	return "the head did not change"
}

// adoptionOfflineGrace is policy.AdoptOfflineGrace with its default.
func adoptionOfflineGrace(policy StageLabelPolicy) time.Duration {
	return policy.AdoptionClock().offlineGrace()
}

// adoptionRetryReason names why a retried adoption fired.
func adoptionRetryReason(presence ContributorPresence, hasPresence bool) string {
	switch {
	case !hasPresence:
		return AdoptReasonGrace
	case presence.PushHeld:
		return AdoptReasonPushHeld
	case presence.Registered:
		return AdoptReasonOffline
	}
	return AdoptReasonUnregistered
}

// adoptReasonText is the human-readable half of the adoption note.
func adoptReasonText(reason string, grace time.Duration, online bool, wait adoptionWait) string {
	if wait.draft {
		switch reason {
		case AdoptReasonGrace:
			return "nothing has moved this draft for " + formatGrace(grace)
		case AdoptReasonOffline:
			return "nothing has moved this draft and your hive is offline"
		case AdoptReasonUnregistered:
			return "nothing has moved this draft and no hive of yours is registered here"
		}
	}
	switch reason {
	case AdoptReasonOffline:
		return "your hive has been offline since the nudge"
	case AdoptReasonPushHeld:
		return "GitHub refused your hive's push to this repository, so it cannot land the fix on this branch"
	case AdoptReasonUnregistered:
		return "no hive of yours is registered here and nothing moved after the nudge"
	case AdoptReasonOperator:
		return "a maintainer asked the hive to take it over"
	case AdoptReasonSignoffRehome:
		return "the hive's fix on this branch cannot carry a sign-off the squash merge accepts (the hive signs as the App, the squash lands as you)"
	case AdoptReasonRebaseRehome:
		return "the adopted branch still needs a rebase after the fix window"
	case AdoptReasonPushRehome:
		return "the hive can no longer push to the contributor branch"
	case AdoptReasonForkRefusedRehome:
		return "the work cannot be finished on your fork's branch and nobody who can push to it is working on it, so this hive took it over"
	case AdoptReasonUnwritable:
		return "the fix this branch needs is one no worker may push here, and nothing moved it in the time the hive gave you"
	case AdoptReasonInPlaceStalled:
		return "the review swarm's finding on this head went unaddressed past the stage dwell and the in-place fix lane only repairs CI"
	case AdoptReasonOperatorForced:
		if online {
			return "a maintainer asked the hive to take it over now rather than wait for your hive, which is online — no fault of yours"
		}
		return "a maintainer asked the hive to take it over now rather than wait out the offline grace window"
	case AdoptReasonPersonTimer:
		return "it went without a push, comment or review past this repository's takeover timer, and nobody answered the notice above"
	case AdoptReasonGraceForced:
		return "its adoption grace window ran out without your hive picking it up, so this hive took it over on its own"
	}
	if online {
		return fmt.Sprintf("%s for %s after the nudge and the relay nudge went unanswered", wait.stayed(), formatGrace(grace))
	}
	return fmt.Sprintf("%s for %s after the nudge and no relay session was reachable", wait.stayed(), formatGrace(grace))
}

// adoptionBlocked reports a label that forbids adoption (the hive must not
// take over a PR a human parked).
func adoptionBlocked(labels []string) string {
	for _, l := range labels {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case "hold", "do-not-merge", "do-not-merge/hold":
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// adoptionDiffRefusal reads the contributor lane's diff fences (the workflow
// fence's files — CI workflow/action definitions, the boundary guard's rule
// files, the pinned golden trees — and test deletion) for the head about to
// be adopted. It returns the contributor-lane reason, or "" when the diff reads
// clean. A fence verdict does not refuse adoption — adoption is not a merge;
// it is recorded and carried so the merge stays manual
// (automerge_adoption_fence.go) — but a verdict the fence could not reach
// does defer it (adoptionFenceDefers): the files API answers for the PR's
// current head while adoption acts on obs.HeadSHA, so a head that moved
// since the lane recorded it is reported as head-changed-since-eval rather
// than judged by another head's diff; the fetched PR also carries
// changed_files, so an incomplete list (more files than the API will ever
// return) is a standing files-evidence verdict with a nil error. A transport
// failure reports files-evidence with the error set, so callers can tell a
// transient read fault from a verdict; both are re-read on the next sweep.
//
// The verdict is deliberately the UNSCOPED one (workflow_fence_scope does not
// apply): every caller in this file uses the workflow-path verdict to refuse
// publishing fenced-file edits as an upstream branch, an execution guard, not a
// merge decision. The merge-side readers use adoptionMergeFence.
func (c *Engine) adoptionDiffRefusal(ctx context.Context, obs stageObservation) (string, error) {
	files, reason, err := c.adoptionDiffFiles(ctx, obs)
	if reason != "" || err != nil {
		return reason, err
	}
	return contributorLaneDiffReason(files), nil
}

// adoptionMergeFence is adoptionDiffRefusal for merge decisions: the same
// head check and file evidence, judged by the lane's scoped merge fence
// (contributorLaneMergeFence), so the stage engine's explanations and merge
// asks name the fence the lane itself applies. It also returns the PR and
// the file list it judged (nil when it could not judge the head), so the
// stage pass can record what else those files show without reading them
// again (noteHumanMergePathFenceHead).
func (c *Engine) adoptionMergeFence(ctx context.Context, obs stageObservation) (string, *gh.PullRequest, []intent.ChangedFile, error) {
	pr, files, reason, err := c.adoptionDiffFilesPR(ctx, obs)
	if reason != "" || err != nil {
		return reason, nil, nil, err
	}
	return c.contributorLaneMergeFence(c.currentContributorLanePolicy(), obs.Owner, obs.Repo, obs.Number, obs.HeadSHA, files), pr, files, nil
}

// adoptionDiffFiles reads obs's head's complete changed-file list for the
// diff fences. reason is non-empty when the fence cannot judge the head:
// adoptionReasonHeadChanged when the PR's head moved past obs, or
// contributorLaneReasonFilesEvidence (err set for a transport failure, nil
// for an incomplete list).
func (c *Engine) adoptionDiffFiles(ctx context.Context, obs stageObservation) ([]intent.ChangedFile, string, error) {
	_, files, reason, err := c.adoptionDiffFilesPR(ctx, obs)
	return files, reason, err
}

// adoptionDiffFilesPR is adoptionDiffFiles that also returns the PR it read
// the head from (nil whenever reason is set).
func (c *Engine) adoptionDiffFilesPR(ctx context.Context, obs stageObservation) (*gh.PullRequest, []intent.ChangedFile, string, error) {
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		return nil, nil, contributorLaneReasonFilesEvidence, err
	}
	if head := pr.GetHead().GetSHA(); head == "" || head != obs.HeadSHA {
		return nil, nil, adoptionReasonHeadChanged, nil
	}
	files, err := ListChangedFiles(ctx, c.gh, obs.Owner, obs.Repo, pr)
	if errors.Is(err, hgithub.ErrIncompletePRFileList) {
		return nil, nil, contributorLaneReasonFilesEvidence, nil
	}
	if err != nil {
		return nil, nil, contributorLaneReasonFilesEvidence, err
	}
	return pr, files, "", nil
}

// adoptionReasonHeadChanged is adoptionDiffRefusal's verdict for a PR whose
// head moved after the lane observed it.
const adoptionReasonHeadChanged = "head-changed-since-eval"

// adoptionCloses extracts closing-keyword lines and Refs from the original
// body. A Refs line whose note says the issue stays open ("Refs #N (partial)")
// is carried as "Refs #N (partial)": a bare Refs on the copy would be read as
// a forgotten closing keyword and rewritten to Fixes
// (EnsureIssueStagePRLink), closing an issue the author left open.
func adoptionCloses(body string) []string {
	partial := map[string]bool{}
	for _, m := range adoptRefsNotePattern.FindAllStringSubmatch(body, -1) {
		if hgithub.RefsNoteSaysStaysOpen(m[0]) {
			partial[strings.ToLower(m[1])] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(line string) {
		line = strings.TrimSpace(line)
		if f := strings.Fields(line); len(f) == 2 && strings.EqualFold(f[0], "refs") && partial[strings.ToLower(f[1])] {
			line = "Refs " + f[1] + " (partial)"
		}
		if line == "" || seen[strings.ToLower(line)] {
			return
		}
		seen[strings.ToLower(line)] = true
		out = append(out, line)
	}
	for _, m := range adoptClosesPattern.FindAllStringSubmatch(body, -1) {
		add(m[1])
	}
	for _, m := range adoptRefsNotePattern.FindAllStringSubmatch(body, -1) {
		if len(m) == 2 {
			add("Refs " + m[1])
		}
	}
	for _, m := range adoptHiveRunPattern.FindAllStringSubmatch(body, -1) {
		if len(m) == 2 && !partial["#"+m[1]] {
			add("Fixes #" + m[1])
		}
	}
	return out
}

func adoptionNeedsDCORehome(obs stageObservation, canPushInPlace, hiveAuthored bool) bool {
	return adoptionDCORepairMode(obs, canPushInPlace, hiveAuthored) == stagelabels.AdoptModeSupersede
}

// adoptionDCORepairMode decides how a DCO-red head gets its sign-off:
// AdoptModeInPlace rewrites the hive's own unsigned commits on the PR
// branch, which the stage pass can only do through the git-data API of the
// base repository — a fork branch is pushable by an agent's git but not by
// the App's REST token, so a fork head re-homes (AdoptModeSupersede) even
// when every unsigned commit is the hive's (hivecommons/hive#14666).
//
// Only the hive's own unsigned commits are ever signed in place: those GitHub
// links to the App bot or to one of the hive's identities
// (project.ai_author). A hive-authored PR (hiveAuthored: the App bot or
// project.ai_author opened it) is never re-homed: a pushable base-repo head
// whose unsigned commits are all the hive's is amended in place, and any
// other head — including one carrying a collaborator's unsigned commit,
// which the App must not sign for them (hivecommons/hive#16685) — keeps its
// PR number, approvals and CI history and waits for a person (""), rather
// than restarting as a copy (hivecommons/hive#16619).
func adoptionDCORepairMode(obs stageObservation, canPushInPlace, hiveAuthored bool) string {
	if obs.Detail.DCO != stagelabels.DCONo || obs.Detail.DCOUnsigned <= 0 {
		return ""
	}
	allHive := obs.Detail.DCOUnsignedOther == 0 && (hiveAuthored || obs.Detail.DCOUnsignedHive == obs.Detail.DCOUnsigned)
	if canPushInPlace && headInBaseRepo(obs) && allHive {
		return stagelabels.AdoptModeInPlace
	}
	if hiveAuthored {
		return ""
	}
	return stagelabels.AdoptModeSupersede
}

// adoptionHeadApproved reports whether a trusted human's APPROVED review
// stands on the observed head. Such a head is never re-homed onto a copy:
// the copy would restart CI and drop the approval (hivecommons/hive#16619).
// The one exception is a fork branch the hive cannot push to
// (AdoptReasonPushRehome), which the caller decides.
func adoptionHeadApproved(obs stageObservation) bool {
	return obs.HeadSHA != "" && strings.TrimSpace(obs.Detail.HumanApprover) != "" && strings.TrimSpace(obs.Detail.HumanApprovalHead) == obs.HeadSHA
}

// headInBaseRepo reports whether the PR head lives in the base repository
// (not a fork), where the App's git-data API can rewrite it.
func headInBaseRepo(obs stageObservation) bool {
	return obs.HeadRepo != "" && strings.EqualFold(obs.HeadRepo, obs.Owner+"/"+obs.Repo)
}

// adoptedHeadNeedsDCORepair decides, for an in-place-adopted PR, whether the
// unsigned commits are the hive's own on a base-repo branch it rewrites in
// place with its sign-off.
func adoptedHeadNeedsDCORepair(obs stageObservation, rec stagelabels.Record, canPushInPlace, hiveAuthored bool) bool {
	return adoptedHeadDCORed(obs, rec) && adoptionDCORepairMode(obs, canPushInPlace, hiveAuthored) == stagelabels.AdoptModeInPlace
}

// adoptedHeadDCORed reports whether an in-place-adopted PR's head carries
// unsigned commits at all (the cheap pre-check before resolving push access).
func adoptedHeadDCORed(obs stageObservation, rec stagelabels.Record) bool {
	return rec.AdoptedInPlace() && obs.Detail.DCO == stagelabels.DCONo && obs.Detail.DCOUnsigned > 0
}

// adoptedHeadNeedsDCORehome decides, for an in-place-adopted PR, whether the
// unsigned commits can be rewritten on the contributor branch (all App-linked
// and the branch still pushable) or the work must be re-homed.
func adoptedHeadNeedsDCORehome(obs stageObservation, rec stagelabels.Record, canPushInPlace, hiveAuthored bool) bool {
	return adoptedHeadDCORed(obs, rec) && adoptionDCORepairMode(obs, canPushInPlace, hiveAuthored) == stagelabels.AdoptModeSupersede
}

func adoptionRehomeCommitMessage(obs stageObservation) string {
	title := strings.TrimSpace(obs.Title)
	if title == "" {
		title = fmt.Sprintf("Adopt #%d", obs.Number)
	}
	var b strings.Builder
	b.WriteString(title)
	fmt.Fprintf(&b, "\n\nSupersedes #%d (adopted; re-pushed with DCO sign-off, original authorship preserved).\n", obs.Number)
	for _, c := range adoptionCloses(obs.Body) {
		b.WriteString(c)
		b.WriteString("\n")
	}
	author := strings.TrimSpace(obs.Author)
	if author != "" {
		fmt.Fprintf(&b, "\nCredit: original work by @%s.\n", author)
	}
	return strings.TrimSpace(b.String())
}

func AdoptionDCORehomeComment(obs stageObservation, hiveID string, superseding int) string {
	return fmt.Sprintf("%s by=%s reason=%s mode=%s superseded_by=%d head=%s -->\n@%s this adopted PR still has unsigned commits, so the hive is re-homing it as #%d on a hive-owned DCO-clean branch. Closing this PR so DCO does not stall the adopted work in place.",
		AdoptionMarkerPrefix, nonEmpty(hiveID, "hive"), AdoptReasonDCORehome, stagelabels.AdoptModeSupersede, superseding, obs.HeadSHA, obs.Author, superseding)
}

// AdoptionPRBody is the superseding App PR's body. resignedTip is the head of
// the re-signed replay the branch points at, or "" when the branch carries the
// contributor's head unchanged.
func AdoptionPRBody(obs stageObservation, rec stagelabels.Record, dcoRehome bool, resignedTip string) string {
	var b strings.Builder
	if rec.AdoptDiffFence != "" {
		// Read back by carriedFenceGate: the App lanes never merge this
		// PR unattended, whoever pushes to it.
		b.WriteString(CarriedFenceMarker(rec.AdoptDiffFence, obs.Number))
		b.WriteString("\n")
	}
	forcedBy, _ := rec.AdoptionForced()
	cause := adoptionBodyCause(rec.AdoptReason, forcedBy, adoptionWaitFor(obs))
	fmt.Fprintf(&b, "Supersedes #%d (%s; original commits by @%s preserved).\n\n", obs.Number, cause, obs.Author)
	for _, c := range adoptionCloses(obs.Body) {
		b.WriteString(c)
		b.WriteString("\n")
	}
	if len(adoptionCloses(obs.Body)) > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "This branch is #%d's head `%s` as pushed by @%s", obs.Number, shortSHA(obs.HeadSHA), obs.Author)
	if obs.HeadRepo != "" && !strings.EqualFold(obs.HeadRepo, obs.Display) {
		fmt.Fprintf(&b, " (fork `%s`)", obs.HeadRepo)
	}
	if resignedTip != "" {
		fmt.Fprintf(&b, ", re-signed as `%s` (content unchanged, `Signed-off-by` added). Last lane reason on the original: `", shortSHA(resignedTip))
	} else {
		b.WriteString(", unchanged. Last lane reason on the original: `")
	}
	b.WriteString(nonEmpty(rec.Reason, obs.Reason))
	b.WriteString("`.\n\n")
	b.WriteString("**Hive fix agent:** rebase this branch on `")
	b.WriteString(nonEmpty(obs.BaseRef, "the base branch"))
	b.WriteString("`, fix the failing checks / review asks, and push to THIS branch. Keep the original author's commits and their `Signed-off-by`; add your own sign-off on your commits. Do not open another PR.\n")
	if obs.Draft {
		fmt.Fprintf(&b, "\n**This is a draft:** #%d was unfinished when its author left it. Finish the work and mark this PR ready for review, or close it with a comment naming the merged pull request that already did its work.\n", obs.Number)
	}
	if rec.AdoptDiffFence != "" {
		fmt.Fprintf(&b, "\n**Merge stays manual** (`%s`, carried from #%d): %s. The hive repairs CI here but will not merge this PR; a maintainer reviews and merges it once green. Do not remove the `%s` marker.\n", rec.AdoptDiffFence, obs.Number, nonEmpty(decisionCause(rec.AdoptDiffFence), "the contributor lane's diff fence tripped"), CarriedFenceMarkerPrefix)
	}
	if verdictBlocks(obs.Detail) {
		fmt.Fprintf(&b, "\n**Open review finding carried over from #%d:** the review swarm's latest verdict on `%s` requested changes", obs.Number, shortSHA(obs.HeadSHA))
		if obs.Detail.VerdictKnown && strings.TrimSpace(obs.Detail.Verdict.Verdict) != "" {
			fmt.Fprintf(&b, " (`%s`)", strings.ToLower(strings.TrimSpace(obs.Detail.Verdict.Verdict)))
		}
		fmt.Fprintf(&b, "; read the swarm's review on #%d, address it here, and let the swarm re-review this PR. Green CI alone is not done.\n", obs.Number)
	}
	if who := adoptionCarriedChangeRequester(obs); who != "" {
		// A person's change request binds to the head the copy carries: it
		// must travel with it, or a green copy reads as their approval.
		fmt.Fprintf(&b, "\n**Open change request carried over from #%d:** @%s requested changes on `%s`. The request stands on that head; this copy carries it unchanged, so %s re-reviews it here (or a maintainer dismisses the request on #%d).\n", obs.Number, who, shortSHA(obs.HeadSHA), who, obs.Number)
	}
	if rec.AdoptReason == AdoptReasonSignoffRehome {
		b.WriteString("\n**Sign-off attribution:** the original PR would squash the App's signed fixes as the contributor. This App-authored superseder keeps every original commit and sign-off unchanged and attributes the squash to the App instead. DCO and all merge gates still apply here.\n")
	}
	if dcoRehome && resignedTip == "" {
		b.WriteString("\n**DCO repair required:** this adoption has unsigned non-merge commits and the hive cannot repair them by amending the contributor branch. Re-home the work onto a hive-owned branch from `")
		b.WriteString(nonEmpty(obs.BaseRef, "the base branch"))
		b.WriteString("`: cherry-pick each original commit with `git cherry-pick -s` (or squash with `git commit --author` preserving the original author), ensure every replacement commit has `Signed-off-by`, push the DCO-clean branch, open/keep one superseding PR with the same title, then comment on and close #")
		b.WriteString(strconv.Itoa(obs.Number))
		b.WriteString(". Suggested replacement commit message:\n\n```text\n")
		b.WriteString(adoptionRehomeCommitMessage(obs))
		b.WriteString("\n```\n")
	}
	return b.String()
}

// adoptionCarriedChangeRequester is the trusted human whose change request
// stands on obs's head, or "". A supersede must carry it: the copy restarts
// CI but not the review, and a green copy is not the reviewer's answer.
func adoptionCarriedChangeRequester(obs stageObservation) string {
	if !trustedHumanChangeRequested(obs.Detail, obs.HeadSHA) {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(obs.Detail.HumanChangeRequester), "@")
}

// signAdoptionCopyBody ends a supersede copy's body with the `-- hive: agent=`
// signature line, on a line of its own outside any code block. Repositories
// that require the line fail the copy's `signature` check without it
// (hivecommons/hive#23272). The adoption step wrote the copy, not a model, so
// the line says so.
func signAdoptionCopyBody(body string) string {
	return hgithub.AppendTrailer(body, hgithub.InvocationMeta{Agent: "adoption", Backend: "none", Model: "none"})
}

// adoptionBodyCause is the parenthetical opening the superseding PR body.
func adoptionBodyCause(reason, forcedBy string, wait adoptionWait) string {
	switch reason {
	case AdoptReasonSignoffRehome:
		return "adopted in place, re-homed because a hive commit on the contributor branch cannot carry a squash-safe sign-off"
	case AdoptReasonRebaseRehome:
		return "adopted in place, re-homed to finish the rebase on a hive-owned branch"
	case AdoptReasonPushRehome:
		return "adopted in place, re-homed because the contributor branch is no longer pushable"
	case AdoptReasonForkRefusedRehome:
		return "taken over because the branch could not be finished on the contributor's fork and nobody who can push to it was working on it"
	case AdoptReasonUnwritable:
		return "taken over because no worker may push the fix to the original branch and its author did not act in time"
	case AdoptReasonInPlaceStalled:
		return "adopted in place, re-homed because a review finding on the adopted head sat unaddressed past the stage dwell"
	case AdoptReasonDCORehome:
		return "adopted in place, re-homed for DCO repair"
	case AdoptReasonOperator:
		return "adopted at a maintainer's request"
	case AdoptReasonOperatorForced:
		if login := adoptionOperatorLogin(forcedBy); login != "" {
			return "adopted at @" + login + "'s request with Adopt now"
		}
		return "adopted at an operator's request with Adopt now"
	case AdoptReasonPersonTimer:
		return "adopted after its author stayed idle past the repository's takeover timer and its notice"
	case AdoptReasonGraceForced:
		return "adopted at once after its adoption grace window ran out, on the hive's own decision"
	case AdoptReasonPushHeld:
		return "adopted because GitHub refused the contributor's push to this repository"
	}
	switch {
	case wait.draft:
		return "adopted after nothing moved the draft for the takeover wait"
	case wait.red && len(wait.asks) > 0:
		return "adopted after CI went red and review asks went unaddressed, and the contributor was unavailable"
	case len(wait.asks) > 0:
		return "adopted after review asks went unaddressed and the contributor was unavailable"
	case wait.red:
		return "adopted after CI went red and the contributor was unavailable"
	}
	return "adopted after the contributor was unavailable"
}

// AdoptionStalledComment is the one note left on an adopted PR handed to a
// person: it names the lane reason the hive was stuck on, so nobody reads
// "waiting on a maintainer" into a PR the hive still owes a fix.
func AdoptionStalledComment(obs stageObservation, rec stagelabels.Record, reason string, sat time.Duration) string {
	return adoptionStalledComment(obs, rec, reason, sat, forkUpdateBlock{})
}

// adoptionStalledComment is AdoptionStalledComment with what the hive read
// about why it cannot update a fork's branch (forkUpdateBlockFor), which
// the fork-rehome-refused blocker names.
func adoptionStalledComment(obs stageObservation, rec stagelabels.Record, reason string, sat time.Duration, block forkUpdateBlock) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s head=%s reason=%s -->\n", AdoptionStalledMarker, obs.HeadSHA, reason)
	if reason == stagelabels.LaneReasonAdoptionStalledPrefix+stagelabels.LaneReasonRebaseFailedTwice {
		// hivecommons/hive#15307: the copy opened and the fixer tried.
		fmt.Fprintf(&b, "The hive adopted this PR (`%s`) into its copy #%d, but the copy still conflicts with `%s` after the fixer's two rebase-resolve attempts: `%s`.\n\n", stagelabels.AdoptedByHive.Label(), rec.AdoptedBy, obs.BaseRef, reason)
		fmt.Fprintf(&b, "**Options:** adopt the commits into a fresh branch, or close this PR as superseded.\n\nMoving to `%s` so a person decides.", stagelabels.NeedsDecision.Label())
		return b.String()
	}
	fmt.Fprintf(&b, "The hive adopted this PR (`%s`) but its head `%s` has not moved for %s and the hive has nothing it can push: `%s`.\n\n", stagelabels.AdoptedByHive.Label(), shortSHA(obs.HeadSHA), formatSat(sat), reason)
	b.WriteString("**Blocker:** ")
	b.WriteString(adoptionBlockerTextFor(obs, rec, block))
	b.WriteString("\n\nMoving to `")
	b.WriteString(stagelabels.NeedsDecision.Label())
	b.WriteString("` so a person sees it. This is not a merge-approval wait: the lane has not admitted this head.")
	return b.String()
}

// AdoptionWorkflowRefusedComment is the one note left on a PR whose head the
// hive will not publish upstream: supersession pushes it to a branch in the
// base repository, where its workflow / action edits would run with
// repository context (hivecommons/hive#14055) and its boundary-rule and
// golden-file edits would set what that CI enforces (#28724).
func AdoptionWorkflowRefusedComment(obs stageObservation) string {
	return fmt.Sprintf("%s head=%s reason=%s -->\n"+
		"The hive will not publish head `%s` upstream: it edits "+contributorLaneFencedFileList+". "+
		"A workflow or action file would run with this repository's context once pushed to a branch here, and the boundary guard's rule files and golden pins set what that CI enforces. "+
		"The hive will not re-home or supersede this head.\n\n"+
		"**Ask:** a maintainer pushes the fix to this PR's branch and merges it, or cherry-picks the change onto a maintainer-owned branch. "+
		"Moving to `%s` so a person sees it.",
		AdoptionWorkflowRefusedMarker, obs.HeadSHA, adoptionWorkflowRefusedReason, shortSHA(obs.HeadSHA), stagelabels.NeedsDecision.Label())
}

// mergeCommitRefusalText is the maintainer ask for a hive-caused
// hive-signoff-attribution block (the stage/085 note and the adoption stall
// note): why the hive did not select a merge commit itself
// (stageDetail.MergeCommitRefused) and what a maintainer can do. The
// contributor did not make the hive's commits, so it never asks them to
// rewrite anything.
//
// A head under a lane rule no approval overrides (Detail.ManualMergeRule)
// is never offered the approve route: the lane would still refuse it, so
// the note named an approval while the 085 entry comment said none helps
// (projectbluefin/testsuite#1037). An open sentinel alert is named too: its
// label must be cleared whichever way the head lands.
//
// In a squash-only repo (Detail.SquashOnly) a merge commit is not a route,
// so every refusal but mergeCommitRefusedSquashOnly, which already names the
// policy, takes squashOnlyMergeAsk instead (projectbluefin/bluefin-bling#200
// was told to `--merge` where GitHub allows only squash). Elsewhere the
// text is unchanged.
func mergeCommitRefusalText(obs stageObservation) string {
	var b strings.Builder
	rule := strings.TrimSpace(obs.Detail.ManualMergeRule)
	switch {
	case obs.Detail.MergeCommitRefused == mergeCommitRefusedSquashOnly:
		fmt.Fprintf(&b, "Every commit already carries a sign-off matching its own author, so a merge commit would land them without rewriting history, but `%s` is squash-only (`auto_merge.squash_only`), so the hive did not select one. ", obs.Display)
		then := "the hive then merges with a merge commit on its next sweep"
		if rule != "" {
			then = "a maintainer still merges it by hand with a merge commit: " + rule
		}
		b.WriteString("**Ask (maintainer):** either lift the squash-only policy for this repo (" + then + "), or re-author the hive's commits under a maintainer's own sign-off and push a new head.")
	case obs.Detail.SquashOnly:
		squashOnlyMergeAsk(&b, obs, rule)
	case obs.Detail.MergeCommitRefused == mergeCommitRefusedRole && rule != "":
		fmt.Fprintf(&b, "The hive will not merge this head itself, approved or not: %s. ", rule)
		fmt.Fprintf(&b, "**Ask (maintainer):** every commit already carries a sign-off matching its own author, so DCO holds without rewriting history: review the change and merge it by hand with a merge commit (`gh pr merge %d --merge`, not squash); an approving review would not land it.", obs.Number)
	case obs.Detail.MergeCommitRefused == mergeCommitRefusedRole:
		fmt.Fprintf(&b, "The hive selects a merge commit for this shape by itself only on a `%s` PR or a head a trusted maintainer has approved; this one is neither yet. ", stagelabels.RoleTrusted.Label())
		fmt.Fprintf(&b, "**Ask (maintainer):** every commit already carries a sign-off matching its own author, so DCO holds without rewriting history: approve the current head with a GitHub **Approve** review (the hive then selects the merge commit itself), or merge it by hand with a merge commit (`gh pr merge %d --merge`, not squash).", obs.Number)
	case obs.Detail.MergeCommitRefused == mergeCommitRefusedHiveOnly:
		fmt.Fprintf(&b, "Every non-merge commit on the head is the hive's, so there is no contributor authorship for a merge commit to preserve. **Ask (maintainer):** merge with a merge commit (`gh pr merge %d --merge`, not squash), or close this PR if the hive's change is not wanted.", obs.Number)
	case obs.Detail.MergeCommitRefused == mergeCommitRefusedUnsigned:
		fmt.Fprintf(&b, "Some commits on the head carry no sign-off at all, so the hive did not select a merge commit. **Ask (maintainer):** decide whether those commits need a sign-off before merging; if not, merge with a merge commit (`gh pr merge %d --merge`, not squash).", obs.Number)
	case obs.Detail.MergeCommitRefused == mergeCommitRefusedLabelsSuppressed:
		fmt.Fprintf(&b, "Every commit already carries a sign-off matching its own author, so the hive elected a merge commit, but the write-back gate keeps the hive's labels off this PR, so `%s` could not be applied and the attribution check still applies the squash rule. ", stagelabels.MergeCommitLabel)
		if rule != "" {
			fmt.Fprintf(&b, "**Ask (maintainer):** add `%s` so the attribution check uses the merge rule, then merge by hand with `gh pr merge %d --merge`, not squash: %s. An approving review would not land it.", stagelabels.MergeCommitLabel, obs.Number, rule)
		} else {
			fmt.Fprintf(&b, "**Ask (maintainer):** add `%s` (the check re-runs under the merge rule and the hive merges with a merge commit), or merge by hand with `gh pr merge %d --merge`, not squash.", stagelabels.MergeCommitLabel, obs.Number)
		}
	default:
		fmt.Fprintf(&b, "**Ask (maintainer):** every commit already carries a sign-off matching its own author, so a maintainer can merge this PR with a merge commit (`gh pr merge %d --merge`, not squash) and DCO holds without rewriting history.", obs.Number)
	}
	if obs.Detail.SentinelAlert {
		b.WriteString(" A sentinel alert is open on this PR: resolve it and have a maintainer clear its label first.")
	}
	return b.String()
}

// squashOnlyMergeAsk is mergeCommitRefusalText's ask, for a refusal other
// than mergeCommitRefusedSquashOnly, in a repo that forbids merge commits:
// each refusal keeps its own context and question, and the routes it names
// are the ones such a repo has (squashOnlyMergeChoices). The approve route
// is never offered: an approval would only meet the squash-only refusal.
func squashOnlyMergeAsk(b *strings.Builder, obs stageObservation, rule string) {
	policy := fmt.Sprintf("`%s` is squash-only (`auto_merge.squash_only`), so a merge commit is not available", obs.Display)
	ruleNamed := false
	switch obs.Detail.MergeCommitRefused {
	case mergeCommitRefusedRole:
		if rule != "" {
			fmt.Fprintf(b, "The hive will not merge this head itself, approved or not: %s. %s. ", rule, policy)
			b.WriteString("**Ask (maintainer):** review the change and land it by hand (an approving review would not land it), one of these ways: ")
			ruleNamed = true
		} else {
			fmt.Fprintf(b, "The hive selects a merge commit for this shape by itself only on a `%s` PR or a head a trusted maintainer has approved; this one is neither yet, and %s, so an approval would not get one either. ", stagelabels.RoleTrusted.Label(), policy)
			b.WriteString("**Ask (maintainer):** pick one: ")
		}
	case mergeCommitRefusedHiveOnly:
		fmt.Fprintf(b, "Every non-merge commit on the head is the hive's, so there is no contributor authorship for a merge commit to preserve, and %s. ", policy)
		b.WriteString("**Ask (maintainer):** close this PR if the hive's change is not wanted; otherwise pick one: ")
	case mergeCommitRefusedUnsigned:
		fmt.Fprintf(b, "Some commits on the head carry no sign-off at all, so the hive did not select a merge commit, and %s. ", policy)
		b.WriteString("**Ask (maintainer):** decide whether those commits need a sign-off before merging; if not, pick one: ")
	case mergeCommitRefusedLabelsSuppressed:
		// `merge-method/merge` asks for the merge commit the repo forbids,
		// so the label step is not offered.
		fmt.Fprintf(b, "Every commit already carries a sign-off matching its own author, but %s, so `%s` (which the write-back gate also keeps off this PR) would not help. ", policy, stagelabels.MergeCommitLabel)
		b.WriteString("**Ask (maintainer):** pick one: ")
	default:
		fmt.Fprintf(b, "Every commit already carries a sign-off matching its own author, but %s. ", policy)
		b.WriteString("**Ask (maintainer):** pick one: ")
	}
	b.WriteString(squashOnlyMergeChoices(obs))
	if rule != "" && !ruleNamed {
		fmt.Fprintf(b, " The hive will not merge this head itself, approved or not: %s, so a maintainer lands it by hand whichever way; an approving review would not land it.", rule)
	}
}

// squashOnlyMergeChoices names the routes a squash-only repo has for a head
// the hive will not squash itself. A maintainer's own squash goes through
// GitHub's squash message, not the one the hive builds for its merges
// (MergeCreditor.SquashSignoff): GitHub's default can drop the branch's
// Signed-off-by lines (hivecommons/hive#18203), `gh pr merge --squash`
// without a body sends that default, and a merge queue squashes with the
// repo's default message, so the squash route says how to keep them rather
// than promising they survive. Where the attribution check runs on the head
// (squashSignoffGateNote) it must pass or be bypassed first. A hive-only
// head has no sign-off from the PR author, whom a squash names as the
// author, so re-authoring leads there. Lifting squash-only also needs
// GitHub to allow merge commits, which the hive's policy alone does not.
func squashOnlyMergeChoices(obs stageObservation) string {
	squash := fmt.Sprintf("accept the squash, which lands the hive's commits under the PR author's name, and squash by hand with a message that keeps each commit's `Signed-off-by` line, edited in the web UI or passed as `gh pr merge %d --squash --body-file FILE` (`gh pr merge %d --squash` alone sends GitHub's default squash message, which can drop those lines, and a merge queue squashes with the repo's default message and no edit, so they may be lost there)", obs.Number, obs.Number)
	if squashSignoffGateNote(obs) != "" {
		squash += ", and only once the `" + squashSignoffCheck + "` check passes or an admin bypasses it"
	}
	reauthor := "re-author the hive's commits under a maintainer's own sign-off and push a new head"
	lift := "lift the squash-only policy for this repo (`auto_merge.squash_only`, and allow merge commits on GitHub, in the repo settings and the branch ruleset), then a maintainer merges with a merge commit"
	if obs.Detail.MergeCommitRefused == mergeCommitRefusedHiveOnly {
		squash += " (not recommended here: no commit carries the PR author's `Signed-off-by`, so the squash fails DCO unless its message carries the PR author's own sign-off)"
		return "(a) " + reauthor + "; (b) " + squash + "; or (c) " + lift + "."
	}
	return "(a) " + squash + "; (b) " + reauthor + "; or (c) " + lift + "."
}

// withMergeAskFacts fills the Detail facts mergeCommitRefusalText reads:
// the absolute manual-merge rule for the head, the sentinel alert, and
// whether the repo is squash-only (the auto_merge.squash_only policy
// mergeCommitElection reads, for the same "owner/repo"). It runs only right
// before a note is posted, once per head, so the diff read the rule may
// need is one cached files read per head (headDiffFence), not a call per
// sweep; the squash-only read is config only.
func (c *Engine) withMergeAskFacts(ctx context.Context, key string, obs stageObservation) stageObservation {
	obs.Detail.ManualMergeRule = c.headManualMergeRule(ctx, key, obs)
	if policy := c.stagePolicy(); policy.SquashOnly != nil {
		obs.Detail.SquashOnly = policy.SquashOnly(stageRepoFullName(obs))
	}
	sentinel := c.sentinelLabelName()
	if sentinel == "" {
		sentinel = defaultSentinelLabel
	}
	obs.Detail.SentinelAlert = hasLabelFold(obs.Labels, sentinel)
	return obs
}

// headManualMergeRule names the lane rule under which the hive never
// merges obs's head unattended, approval or not ("" when none or unknown):
// the lane's own reason first (the stage pass may have replaced Reason with
// the sign-off one, so LaneReason too), then, on the contributor lane, the
// head's diff fence, which the lane reaches only after a sentinel alert,
// hold or verdict clears. A workflow-path fence the owner's approval
// releases is not such a rule (hivecommons/hive#14664).
func (c *Engine) headManualMergeRule(ctx context.Context, key string, obs stageObservation) string {
	if obs.HeadSHA == "" {
		return ""
	}
	// A head that touches a human-merge path is a person's merge, approved
	// or not (automerge_human_merge_path_fence.go).
	humanMergePath := c.humanMergePathFencePersonMerge(ctx, c.stageTrackerOrShared(), key, obs)
	workflowManual := c.workflowFenceManual(obs.Owner, obs.Repo, obs.Number, obs.HeadSHA) || humanMergePath
	for _, reason := range []string{obs.Reason, obs.LaneReason} {
		if manualMergeRuleReasonFor(reason, workflowManual) {
			if humanMergePath && reason == contributorLaneReasonWorkflowPath {
				return decisionCauseFor(autoMergeReasonHumanMergePath, true)
			}
			return decisionCauseFor(reason, workflowManual)
		}
	}
	if humanMergePath {
		return decisionCauseFor(autoMergeReasonHumanMergePath, true)
	}
	if obs.Lane != stageLaneContributor {
		return ""
	}
	if fence, ok := c.headDiffFence(ctx, c.stageTrackerOrShared(), key, obs); ok && manualMergeRuleReasonFor(fence, workflowManual) {
		return decisionCauseFor(fence, workflowManual)
	}
	return ""
}

// adoptionBlockerText spells out what the lane reason stands for.
func adoptionBlockerText(obs stageObservation, rec stagelabels.Record) string {
	return adoptionBlockerTextFor(obs, rec, forkUpdateBlock{})
}

// adoptionBlockerTextFor is adoptionBlockerText with the fork update
// blocker the fork-rehome-refused ask names.
func adoptionBlockerTextFor(obs stageObservation, rec stagelabels.Record, block forkUpdateBlock) string {
	switch {
	case adoptedHeadSignoffUnfixable(obs, rec):
		author := nonEmpty(obs.Author, "the contributor")
		msg := fmt.Sprintf("%d commit(s) on `%s` carry the App's `Signed-off-by` while a squash merge would land them as @%s, so the hive will not squash-merge this head%s. "+
			"The normal recovery is an App-authored superseding PR, preserving the original commits and sign-offs while changing squash attribution. ",
			obs.Detail.DCOSquashUnsafeHive, shortSHA(obs.HeadSHA), author, squashSignoffGateNote(obs))
		switch {
		case adoptionBlocked(obs.Labels) != "":
			msg += fmt.Sprintf("The `%s` label prevents superseding; clear it to let the hive retry on its next sweep. ", adoptionBlocked(obs.Labels))
		case verdictNeedsHuman(obs.Detail):
			msg += "The review swarm requires a human decision before superseding; resolve that verdict to let the hive retry on its next sweep. "
		case obs.HeadSHA != rec.AdoptedHead:
			msg += "The observed head differs from the adopted head; the hive must settle ownership of the new head before superseding. "
		case rec.ForkRehomeRefused(obs.HeadSHA):
			msg += "This PR comes from a fork, and the hive does not move a fork's commits into this repository, so it opened none. "
		default:
			msg += "If the write failed, restore branch/PR-create access and retry adoption; do not forge the contributor's sign-off. "
		}
		msg += mergeCommitRefusalText(obs)
		return msg
	case verdictBlocks(obs.Detail):
		msg := fmt.Sprintf("the review swarm's latest verdict on `%s` is `%s` and no fix landed", shortSHA(obs.HeadSHA), strings.ToLower(strings.TrimSpace(obs.Detail.Verdict.Verdict)))
		if n := len(obs.Detail.Verdict.HumanSummaries); n > 0 {
			msg += ": " + strings.Join(obs.Detail.Verdict.HumanSummaries, "; ")
		}
		return msg + "."
	case verdictNeedsHuman(obs.Detail):
		msg := "the review swarm asked for a human decision"
		if q := strings.TrimSpace(obs.Detail.Verdict.DecisionQuestion); q != "" {
			msg += ": " + q
		}
		return msg + "."
	case rec.ForkRehomeRefused(obs.HeadSHA):
		return forkRehomeBlockerTextFor(obs, block)
	case rec.AdoptionAttemptedNothingOpened(obs.HeadSHA):
		return fmt.Sprintf("the hive tried to re-home this PR onto `%s%d` (`%s`) and could not open the superseding PR.", adoptBranchPrefix, obs.Number, rec.AdoptReason)
	}
	if name := obs.Detail.RedCheck(obs.HeadSHA); name != "" {
		if adoptionLaneObservedOnly(obs) && strings.HasPrefix(obs.Reason, stageReasonOptionalCheckFailing) {
			return fmt.Sprintf("check `%s` is red on this head and no fix landed. It is not a required check, but auto-merge is off for this repository, so a person merges this PR: re-run or fix the check, or merge past it.", name)
		}
		return fmt.Sprintf("check `%s` is red on this head and no fix landed.", name)
	}
	if strings.HasPrefix(obs.LaneReason, "required-check-failing:") || strings.HasPrefix(obs.LaneReason, "check-failing:") {
		return fmt.Sprintf("`%s` on this head and no fix landed.", obs.LaneReason)
	}
	return fmt.Sprintf("lane reason `%s` on this head and nothing changed.", nonEmpty(obs.LaneReason, obs.Reason))
}

// forkUpdateBlock is what the hive read about why it cannot bring a fork
// PR's branch up to date itself, so the fork-rehome-refused note can name
// the one action that unblocks it instead of a general "bring it in or
// close it" (projectbluefin/common#1611, utah-packages#812). The zero value
// means nothing specific was read, and the note keeps the general ask.
type forkUpdateBlock struct {
	// NoMaintainerEdits: GET pulls/n reports maintainer_can_modify false.
	NoMaintainerEdits bool
	// WorkflowFile is a file under .github/workflows/ that the base changed
	// since the PR's merge-base, or "". Updating the fork's branch would
	// carry it into the fork, which GitHub refuses from the App whatever
	// the App is granted on the base repository (projectbluefin/utah#1001).
	WorkflowFile string
	// TakeoverGuard names the guard that, besides the fork's own limits,
	// stopped the hive's takeover onto hive/adopt-<n> (a hold or pause, a
	// sentinel alert, a reviewer hand-off, a fork-guarded check, or the head's
	// own workflow-file change), or "". When set the general ask names it
	// instead of the categorical secrets rule.
	TakeoverGuard string
}

// forkUpdateBlockFor reads forkUpdateBlock for a fork PR. It runs only when
// a fork-rehome-refused note is about to be posted (once per head), and a
// failed read leaves its part unset.
func (c *Engine) forkUpdateBlockFor(ctx context.Context, obs stageObservation) forkUpdateBlock {
	var block forkUpdateBlock
	if strings.TrimSpace(obs.HeadRepo) == "" || !adoptionFromFork(obs) {
		return block
	}
	if pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number); err == nil && pr.MaintainerCanModify != nil {
		block.NoMaintainerEdits = !pr.GetMaintainerCanModify()
	}
	if file, err := c.baseSyncWorkflowFile(ctx, obs); err == nil {
		block.WorkflowFile = file
	}
	block.TakeoverGuard = c.forkTakeoverGuardName(ctx, obs)
	return block
}

// forkTakeoverGuardName names the first guard of forkRehomeSupersedeEligible
// that holds the takeover of this fork head, for the maintainer note. It
// reads the same predicates and returns "" when none of the named guards
// holds (the fork's own limits are then the blocker).
func (c *Engine) forkTakeoverGuardName(ctx context.Context, obs stageObservation) string {
	if fence, err := c.adoptionDiffRefusal(ctx, obs); err == nil && fence == contributorLaneReasonWorkflowPath {
		return "this head's own diff changes " + contributorLaneFencedFileList + ", which the hive never publishes from a fork"
	}
	switch {
	case c.isHeld(obs.Labels):
		return "a hold or `hive-pause/<id>` pause is on this PR"
	case adoptionBlocked(obs.Labels) != "":
		return "a label on this PR blocks adoption"
	case c.sentinelLabelPresent(obs.Labels) || obs.Detail.SentinelAlert:
		return "a sentinel alert is open on this head"
	case verdictNeedsHuman(obs.Detail):
		return "a reviewer handed this head to a person"
	case adoptionForkGuardOnly(obs):
		return "checks that only the fork guard (or an optional check) holds red are failing"
	}
	return ""
}

// forkRehomeBlockerText is the maintainer ask for a fork PR the hive cannot
// finish on the fork's own branch and will not move into this repository.
func forkRehomeBlockerText(obs stageObservation) string {
	return forkRehomeBlockerTextFor(obs, forkUpdateBlock{})
}

// forkRehomeBlockerTextFor is forkRehomeBlockerText naming the block the
// hive read: a base-side workflow change the App cannot carry into the fork
// (the one action is a person's branch update), or a fork that allows no
// maintainer edits (the author's). With neither, the general ask stands.
func forkRehomeBlockerTextFor(obs stageObservation, block forkUpdateBlock) string {
	fork := nonEmpty(obs.HeadRepo, "unknown")
	base := nonEmpty(obs.BaseRef, "the base branch")
	author := "the author"
	if a := strings.TrimSpace(obs.Author); a != "" {
		author = "@" + a
	}
	conflict := " If GitHub reports a conflict, merge `" + base + "` into the branch locally, resolve it and push."
	if supersedeHeadConflicts(obs) {
		conflict = " This PR also conflicts with `" + base + "`, so **Update branch** cannot do it alone: merge `" + base + "` into the branch locally, resolve the conflicts and push."
	}
	update := fmt.Sprintf("**Update branch** on this PR, or `gh pr update-branch %d -R %s/%s`", obs.Number, obs.Owner, obs.Repo)
	switch {
	case block.WorkflowFile != "":
		var b strings.Builder
		fmt.Fprintf(&b, "this PR comes from a fork (`%s`), and `%s` has changed `%s` since this branch was cut. "+
			"Bringing the branch up to date (a merge or a rebase) carries that workflow change into the fork, and GitHub refuses such a push from the Hive App whatever the App is granted on this repository: the App is not installed on the fork. "+
			"The change is inherited from `%s`, not part of this PR's own diff. "+
			"Moving the commits to `%s%d` in this repository instead would run code no maintainer has reviewed with the repository's trusted CI, so the hive did not. ",
			fork, base, block.WorkflowFile, base, adoptBranchPrefix, obs.Number)
		if block.NoMaintainerEdits {
			fmt.Fprintf(&b, "**Ask (maintainer):** the fork does not allow edits by maintainers, so ask %s to bring the branch up to date with `%s` (%s), or to turn on \"Allow edits by maintainers\" so you can.", author, base, update)
		} else {
			fmt.Fprintf(&b, "**Ask (maintainer):** bring the branch up to date with `%s` yourself (%s), or ask %s to.", base, update, author)
			// The smallest action (hivecommons/hive#22751): on
			// projectbluefin/media-writer#83 Update branch alone fixed
			// nothing, the review finding stayed open.
			b.WriteString(" If the PR waits only on a requested change, the smaller step is to push that change to the fork's branch yourself (maintainer edits are allowed), on top of the current head and without updating the branch; **Update branch** alone leaves the review finding open.")
		}
		b.WriteString(conflict)
		b.WriteString(" The update is a merge, so the contributor's commits and sign-off stay, and the new head goes through CI, `/test` and review as usual.")
		return b.String()
	case block.NoMaintainerEdits:
		return fmt.Sprintf("this PR comes from a fork (`%s`) that does not allow edits by maintainers, so the hive cannot push to its branch. Moving its commits to `%s%d` in this repository would run code no maintainer has reviewed with the repository's trusted CI (secrets, write tokens, no fork guards), so the hive did not. "+
			"**Ask (maintainer):** ask %s to turn on \"Allow edits by maintainers\" (the hive can then finish it on the fork) or to push the fix themselves; if it should not wait, review the change and bring it into the repository yourself, otherwise close it.", fork, adoptBranchPrefix, obs.Number, author)
	}
	if block.TakeoverGuard != "" {
		return fmt.Sprintf("this PR comes from a fork (`%s`) and the hive cannot finish it on the fork's own branch. The hive would otherwise take it over onto `%s%d`; the one guard holding that is that %s. "+
			"**Ask (maintainer):** clear that guard (remove the hold or pause, resolve the alert or hand-off, or fix the head) and the hive takes it over; or review the change and bring it into the repository yourself, otherwise close it.", nonEmpty(obs.HeadRepo, "unknown"), adoptBranchPrefix, obs.Number, block.TakeoverGuard)
	}
	return fmt.Sprintf("this PR comes from a fork (`%s`) and the hive cannot finish it on the fork's own branch. Moving its commits to `%s%d` in this repository would run code no maintainer has reviewed with the repository's trusted CI (secrets, write tokens, no fork guards), so the hive did not. "+
		"**Ask (maintainer):** review the change; if it should land, bring it into the repository yourself or follow the repository's process for fork pull requests, otherwise close it.", nonEmpty(obs.HeadRepo, "unknown"), adoptBranchPrefix, obs.Number)
}

// ForkNotAdoptedComment is the one note left on a fork PR the hive declined
// to adopt (adoptContributorPR) when it is handed to a person after waiting
// on its author for the 072 dwell.
func ForkNotAdoptedComment(obs stageObservation, reason string, sat time.Duration) string {
	return forkNotAdoptedComment(obs, reason, sat, forkUpdateBlock{})
}

// forkNotAdoptedComment is ForkNotAdoptedComment naming the fork update
// block the hive read (forkUpdateBlockFor).
func forkNotAdoptedComment(obs stageObservation, reason string, sat time.Duration, block forkUpdateBlock) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s head=%s reason=%s -->\n", AdoptionStalledMarker, obs.HeadSHA, reason)
	since := "since the nudge"
	if obs.Draft {
		since = "since the draft last moved"
	}
	fmt.Fprintf(&b, "Head `%s` has waited on its author at `%s` for %s %s (lane reason `%s`). The hive did not adopt it: it cannot push to this fork's branch, and it does not move a fork's commits into this repository for this head.\n\n", shortSHA(obs.HeadSHA), stagelabels.ReturnedToContributor.Label(), formatSat(sat), since, nonEmpty(obs.LaneReason, obs.Reason))
	b.WriteString("**Blocker:** ")
	b.WriteString(forkRehomeBlockerTextFor(obs, block))
	b.WriteString("\n\n")
	b.WriteString(ForkRerouteQuestion(obs.Author))
	b.WriteString("\n\nMoving to `")
	b.WriteString(stagelabels.NeedsDecision.Label())
	b.WriteString("` so a person sees it. A new head from the author returns it to the normal path.")
	return b.String()
}

// forkNotAdoptedAwayComment is the one note left on a fork PR the hive
// declined to adopt when it goes to a person because its author's relay is
// away past the adoption clock (hivecommons/hive#23077), before the 072
// dwell ends. It asks the question the dashboard row asks, reroute or
// leave it with its author, and says how to answer each on GitHub.
func forkNotAdoptedAwayComment(obs stageObservation, reason string, sat time.Duration, block forkUpdateBlock) string {
	var b strings.Builder
	author := "@" + strings.TrimPrefix(strings.TrimSpace(obs.Author), "@")
	if strings.TrimSpace(obs.Author) == "" {
		author = "the author"
	}
	fmt.Fprintf(&b, "%s head=%s reason=%s -->\n", AdoptionStalledMarker, obs.HeadSHA, reason)
	fmt.Fprintf(&b, "Head `%s` was returned to its author %s ago (lane reason `%s`), and %s's relay has been offline past the adoption grace. The hive would adopt it now, but it cannot push to this fork's branch, and it does not move a fork's commits into this repository for this head.\n\n", shortSHA(obs.HeadSHA), formatSat(sat), nonEmpty(obs.LaneReason, obs.Reason), author)
	b.WriteString("**Blocker:** ")
	b.WriteString(forkRehomeBlockerTextFor(obs, block))
	b.WriteString("\n\n")
	b.WriteString(ForkRerouteQuestion(obs.Author))
	b.WriteString("\n\nMoving to `")
	b.WriteString(stagelabels.NeedsDecision.Label())
	b.WriteString("` until a person answers. A new head from the author returns it to the normal path.")
	return b.String()
}

// ForkRerouteQuestion is the maintainer's question on a fork PR the hive
// cannot adopt while its author is away, with how to give each answer on
// GitHub (hivecommons/hive#23077). The dashboard row offers the same two
// answers as Reroute and Hold.
func ForkRerouteQuestion(author string) string {
	who := "the author"
	if a := strings.TrimPrefix(strings.TrimSpace(author), "@"); a != "" {
		who = "@" + a
	}
	return fmt.Sprintf("**Question (maintainer):** reroute this PR's follow-up work to another contributor, or leave it with %s?\n"+
		"- **Reroute:** "+forkRerouteReplyInstruction+" Their hive pushes the fix here if the branch allows it, or opens a replacement PR that carries %s's commits and sign-off. Reroute on the dashboard row does the same.\n"+
		"- **Leave it with %s:** move the PR back to `%s` by hand; the hive waits on %s again for the stage dwell, then asks again. Add `hold` instead to keep the hive off it altogether.",
		who, who, who, stagelabels.ReturnedToContributor.Label(), who)
}

// AdoptionComment is the one note left on the original PR when adopted by
// supersession.
func AdoptionComment(obs stageObservation, hiveID string, superseding int, reason string, grace time.Duration, online bool) string {
	return adoptionCommentBy(obs, nonEmpty(hiveID, "hive"), superseding, reason, grace, online)
}

// adoptionOperatorLogin normalizes an Adopt now mark's login. The takeover
// timer records a sentinel in the same field, not a GitHub login.
func adoptionOperatorLogin(forcedBy string) string {
	login := strings.TrimPrefix(strings.TrimSpace(forcedBy), "@")
	if login == stagelabels.AdoptForcedByPersonTimer {
		return ""
	}
	return login
}

// AdoptionForcedComment is the adoption note for an operator's "Adopt now":
// the marker names the operator (by=@login reason=operator-forced) and the
// text tells the author a maintainer took the PR over.
func AdoptionForcedComment(obs stageObservation, by string, superseding int, online bool) string {
	return adoptionCommentBy(obs, "@"+adoptionOperatorLogin(by), superseding, AdoptReasonOperatorForced, 0, online)
}

// AdoptionPersonTimerComment is the adoption note when the person-PR
// takeover timer recorded the Adopt now mark: the marker names the hive
// (by=<hive> reason=person-timer), never an operator.
func AdoptionPersonTimerComment(obs stageObservation, hiveID string, superseding int) string {
	return adoptionCommentBy(obs, nonEmpty(hiveID, "hive"), superseding, AdoptReasonPersonTimer, 0, false)
}

func adoptionCommentBy(obs stageObservation, by string, superseding int, reason string, grace time.Duration, online bool) string {
	wait := adoptionWaitFor(obs)
	finish := "rebase and fix CI there"
	if !wait.red {
		finish = "finish it there"
	}
	return fmt.Sprintf("%s by=%s reason=%s mode=%s superseded_by=%d head=%s -->\n@%s the hive has adopted this PR (`%s`): %s. "+
		"It is being finished as #%d, which carries your commits (and sign-off) unchanged; the hive will %s. "+
		"This PR is closed automatically once #%d merges. If you would rather finish it yourself, push a new head here and say so on #%d.",
		AdoptionMarkerPrefix, by, reason, stagelabels.AdoptModeSupersede, superseding, obs.HeadSHA, obs.Author, stagelabels.AdoptedByHive.Label(), adoptReasonText(reason, grace, online, wait), superseding, finish, superseding, superseding)
}

// AdoptionInPlaceComment is the one note left when the hive adopts the PR on
// its own branch.
// The in-place fix lane repairs CI only; a blocking review verdict is taken
// up when inPlaceRehomeReason re-homes the stalled head, so the note says so.
func AdoptionInPlaceComment(obs stageObservation, hiveID, reason string, grace time.Duration, online bool) string {
	wait := adoptionWaitFor(obs)
	fix := " and fix CI"
	if !wait.red {
		fix = ""
	}
	review := ""
	if verdictBlocks(obs.Detail) {
		review = " The fix here repairs CI only: if the review swarm's finding is still open on this head after the stage dwell, the hive moves the work to a superseding PR that carries the finding."
	}
	return fmt.Sprintf("%s by=%s reason=%s mode=%s head=%s -->\n@%s the hive has adopted this PR (`%s`): %s. "+
		"The hive will rebase this branch on `%s`%s here; your commits and sign-off stay.%s "+
		"Push a new head yourself at any time and the hive yields it back to you.",
		AdoptionMarkerPrefix, nonEmpty(hiveID, "hive"), reason, stagelabels.AdoptModeInPlace, obs.HeadSHA, obs.Author, stagelabels.AdoptedByHive.Label(), adoptReasonText(reason, grace, online, wait), nonEmpty(obs.BaseRef, "the base branch"), fix, review)
}

// AdoptionYieldMarker opens the note posted when the contributor pushes over
// an in-place adoption.
const AdoptionYieldMarker = "<!-- hive:adoption-yield"

// AdoptionYieldComment is that note.
func AdoptionYieldComment(obs stageObservation) string {
	return fmt.Sprintf("%s head=%s -->\n@%s this PR has a new head without confirmed hive push evidence, so the hive has handed this PR back to you (`%s` → `%s`). It will nudge again if CI stays red.",
		AdoptionYieldMarker, obs.HeadSHA, obs.Author, stagelabels.AdoptedByHive.Label(), stagelabels.ReturnedToContributor.Label())
}

func formatGrace(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return d.Round(time.Minute).String()
}

// formatSat renders how long a head has sat: whole hours as "3h", else
// minute-rounded without the trailing seconds ("3h1m", "15m").
func formatSat(d time.Duration) string {
	if d < time.Minute {
		d = time.Minute
	}
	return strings.TrimSuffix(formatGrace(d), "0s")
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// adoptContributorPR runs the stage-074 check for one clanker PR in stage
// 072 and, when adoption is due, performs it: in place (the hive's fix lane
// pushes to the PR's own branch) when GitHub permits and the policy allows,
// else by supersession. It returns the number of comments posted. Failures
// are logged and the attempt is still recorded (one per head) so a broken
// API never loops on the same PR.
func (c *Engine) adoptContributorPR(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy, presence ContributorPresence, hasPresence bool, now time.Time) (int, error) {
	rec, ok := store.Get(key)
	if !ok || obs.Author == "" || obs.BaseRef == "" {
		return 0, nil
	}
	requested := hasLabel(obs.Labels, delegatedecision.LabelAdoptSupersede)
	forcedBy, forced := rec.AdoptionForced()
	forced = forced && obs.HeadSHA != "" && !(rec.Adopted(obs.HeadSHA) && rec.AdoptedBy > 0)
	if obs.Lane == stageLaneSelf {
		// The self-authored sweep also carries trusted-bot PRs
		// (github-actions and friends): a delegated supersede of one of
		// those runs like any contributor PR. Only the App's own PR has no
		// branch to re-home; that request is consumed with one note
		// instead of a silent no-op every sweep (hivecommons/docs#500).
		if !requested && !forced {
			return 0, nil
		}
		if normalizeBotLogin(obs.Author) == normalizeBotLogin(c.transport.AppBotLogin()) {
			return c.refuseSelfAuthoredSupersede(ctx, store, key, obs, rec, now)
		}
		c.info("stage labels: delegated supersede of a trusted-bot PR on the self-authored lane", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA)
	}
	due, reason := adoptionDue(rec, obs.HeadSHA, policy, now, presence, hasPresence)
	// authorReviewsSkipped: the author-reply check skipped the PR's reviews
	// this pass (read recently); they are read once more right before an
	// automatic adoption, which cannot be undone.
	authorReviewsSkipped := false
	if forced {
		// An operator's "Adopt now" (hivecommons/hive#15038): adopt at
		// once by supersession, whatever the author's presence, the grace
		// window and maintainer_policy say. Only a hold label stops it. The
		// person-PR takeover timer's mark and the delegate's unattended
		// adopt-now after the grace elapsed take the same path under their
		// own reasons.
		due, reason = true, forcedAdoptReason(forcedBy)
	} else if requested && obs.HeadSHA != "" && !(rec.Adopted(obs.HeadSHA) && rec.AdoptedBy > 0 && !rec.AdoptionCopyFailed()) {
		// An explicit owner-delegate decision bypasses the nudge/grace and
		// re-homes a stalled in-place adoption through the same supersede path.
		due, reason = true, AdoptReasonOperator
	}
	if !due {
		return 0, nil
	}
	if !requested && !forced && !stageBaseRedRememberedReady(policy) {
		// Until the first CI-enriched enumeration after a start publishes
		// the base-red memory and index, a base's own red (and an open
		// [shared-ci] incident) cannot be told from the PR's: on
		// projectbluefin/common#1689 an automatic adoption nine minutes
		// after a restart superseded a PR red only on main's E2E check. The
		// stage pass's base tip read can miss a run still in progress, a
		// tip without the check, or a failed read, and adoption cannot be
		// undone, so an automatic one waits for the publish. Nothing is
		// recorded; an operator's Adopt now or adopt-supersede request is
		// not held.
		if c.markAdoptionAwaitingBaseRedLogged(obs, reason, now) {
			c.info("stage labels: adoption deferred until the base-red memory is published", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason)
		}
		return 0, nil
	}
	if !requested && !forced && adoptionForkGuardOnly(obs) {
		// The guard asks a maintainer to publish the branch; an in-place
		// push cannot turn it green and an automatic copy would publish it
		// without that maintainer (projectbluefin/utah-packages#862). The
		// PR stays parked at 085; nothing is recorded, so a maintainer's
		// adopt-supersede request still goes through.
		c.debug("stage labels: adoption due but only a fork guard is red; left for a maintainer", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "checks", obs.ForkGuardChecks)
		return 0, nil
	}
	if !requested && !forced && rec.ForkRehomeRefused(obs.HeadSHA) {
		// Declined for this head already (below): it waits with its author. An
		// operator's adopt (requested label or forced mark) is re-evaluated
		// below, where an editable fork is superseded instead of refused
		// (hivecommons/hive#24311).
		return 0, nil
	}
	if l := adoptionBlocked(obs.Labels); l != "" {
		c.info("stage labels: adoption due but blocked by label", "repo", obs.Display, "pr", obs.Number, "label", l)
		return 0, nil
	}
	if l, readable := c.personParkLabel(ctx, obs); !readable {
		// Who applied the park labels could not be read; adoption cannot be
		// undone, so this pass adopts nothing and records nothing
		// (hivecommons/hive#27407).
		c.info("stage labels: adoption due but the park labels' authors are unreadable; deferred", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA)
		return 0, nil
	} else if l != "" {
		// A `needs-human` or `do-not-merge/*` label a person applied parks
		// the PR like a hold does, whoever asked for the adoption
		// (hivecommons/hive#27407); the hive's own parks do not.
		c.info("stage labels: adoption due but a person parked this PR; not adopting", "repo", obs.Display, "pr", obs.Number, "label", l)
		return 0, nil
	}
	person := personAuthored(obs, policy)
	if person && !forced {
		// A person's own PR (hivecommons/hive#15202): no contributor hive
		// can be offline for it, and an operator's adoption request does
		// not change who should fix it. Recorded so the tracker row says
		// why. Only an explicit Adopt now (forced) takes it over.
		// An owner's pull request their own worker opened is not a person's: the
		// shared worker lane carries its rework (hivecommons/hive#26488).
		block, why := stagelabels.AdoptBlockedAuthorPerson, "stage labels: adoption refused, a person pushed this PR themselves; asking the author instead"
		if obs.AuthorKind == authorkind.Clanker {
			block, why = stagelabels.AdoptBlockedReleasedToWorkers, "stage labels: not opening a hive copy of an owner's worker-written PR; the shared worker lane carries its rework"
		}
		store.NoteAdoptionBlocked(key, obs.HeadSHA, block, now)
		if c.markPersonAdoptionRefusalLogged(obs, reason, requested, now) {
			c.info(why, "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "author_kind", obs.AuthorKind.String(), "reason", reason, "requested", requested, "forced", forced)
		}
		return 0, nil
	}
	if reason == AdoptReasonUnwritable {
		if why := c.unwritableCopyRefused(obs, rec, policy); why != "" {
			// Withdrawn, not kept for later: the dashboard asks again when its
			// own guards allow it.
			store.ClearAdoptionForced(key)
			store.NoteAdoptionBlocked(key, obs.HeadSHA, stagelabels.AdoptBlockedTakeoverGuarded, now)
			c.info("stage labels: takeover of a branch no worker may push to refused; a guard came in after it was asked for", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "why", why)
			return 0, nil
		}
		landed, err := c.coveringCopyLanded(ctx, obs, rec)
		if err != nil {
			c.warn("stage labels: the pull request that carried a branch no worker may push to could not be read; asked again next pass", "repo", obs.Display, "pr", obs.Number, "covered_by", rec.CopyOutcome.CoveredBy, "error", err)
			return 0, err
		}
		if landed != "" {
			store.MarkAdopted(key, obs.HeadSHA, 0, now)
			store.NoteCopyOutcome(key, stagelabels.CopyOutcome{Head: obs.HeadSHA, CoveredBy: rec.CopyOutcome.CoveredBy, Refused: landed})
			return 0, nil
		}
		if other, covered := c.copyAlreadyOpen(ctx, obs, rec, policy); covered {
			// Somebody already carries the change on. The attempt is recorded
			// so the mark is spent, with its outcome, so the dashboard does not
			// take it for a failed one. Nothing is closed.
			store.MarkAdopted(key, obs.HeadSHA, 0, now)
			store.NoteCopyOutcome(key, stagelabels.CopyOutcome{Head: obs.HeadSHA, CoveredBy: other})
			c.info("stage labels: not copying a branch no worker may push to; another open PR already carries it", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "covered_by", other)
			return 0, nil
		}
	}
	if forced {
		switch {
		case reason == AdoptReasonUnwritable:
			c.info("stage labels: taking over a branch whose fix no worker may push", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "author_kind", obs.AuthorKind.String(), "head", obs.HeadSHA, "by", forcedBy)
		case reason == AdoptReasonForkRefusedRehome:
			// No worker may push to the fork: the dashboard recorded the mark.
			c.info("stage labels: taking over a fork no worker may push to", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "author_kind", obs.AuthorKind.String(), "head", obs.HeadSHA, "by", forcedBy)
		case reason == AdoptReasonPersonTimer:
			// The owner opted this repository into the timed takeover
			// (governor.labels.stage.adoption.person_*); the timer, not an
			// operator, recorded the mark after its notice and grace.
			c.info("stage labels: takeover-timer adoption over a person-authored PR", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "author_kind", obs.AuthorKind.String(), "head", obs.HeadSHA, "by", forcedBy)
		case reason == AdoptReasonGraceForced:
			// The delegate's adopt-now rule ran unattended once the adoption
			// grace had elapsed; the hive, not an operator, recorded the mark
			// on whatever branch the work sits on.
			c.info("stage labels: adopt-now after the grace elapsed", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "author_kind", obs.AuthorKind.String(), "head", obs.HeadSHA, "by", forcedBy)
		case person:
			// An operator may take over anyone's PR, owners and
			// maintainers included: the click is the decision, logged
			// with the actor so the takeover stays attributable.
			c.info("stage labels: operator-forced adoption over a person-authored PR", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "author_kind", obs.AuthorKind.String(), "head", obs.HeadSHA, "by", forcedBy)
		}
		c.info("stage labels: forced adoption; maintainer policy, admission and presence bypassed", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "by", forcedBy, "trigger", adoptionTrigger(reason, obs.Reason), "online", presence.Online, "policy", policy.maintainerPolicy())
	} else if c.adoptionRefusedByAdmission(ctx, store, key, obs, requested, now) {
		return 0, nil
	} else if cover, covered := c.adoptionCoveringPR(ctx, obs, policy); covered {
		// Another open PR, a person's or the hive's, covers the issue
		// (hivecommons/hive#18900): close this one as a duplicate with credit
		// instead of opening a copy beside it.
		return c.closeCoveredContributorPR(ctx, store, key, obs, policy, cover, now)
	} else if claim := c.adoptionHumanClaim(ctx, obs); claim != "" {
		// An owner or maintainer claimed an issue this PR closes
		// (hivecommons/hive#18899): the person's claim outranks the
		// contributor lane, so the hive does not open a copy beside it.
		// Recorded so the tracker row says why; it lifts the moment the
		// claim does.
		store.NoteAdoptionBlocked(key, obs.HeadSHA, stagelabels.AdoptBlockedHumanClaim, now)
		c.info("stage labels: adoption due but a person holds a claim on the issue; not adopting", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "claim", claim, "requested", requested)
		return 0, nil
	} else if held, deferred := c.maintainerHoldsAdoption(ctx, obs, policy, requested, now); deferred || held && !c.askWentUnanswered(obs, rec, policy, presence, hasPresence, now) {
		if held && !deferred {
			// Recorded so the activity monitor says why (hivecommons/hive#14524):
			// under ask the row offers Adopt, under never it names the policy.
			store.NoteAdoptionBlocked(key, obs.HeadSHA, stagelabels.AdoptBlockedAuthorMaintainer, now)
			c.info("stage labels: adoption due but the author maintains the repository; not adopting", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "policy", policy.maintainerPolicy(), "deferred", false)
			if policy.maintainerPolicy() == config.AdoptionMaintainerPolicyAsk {
				return c.askBeforeAdopting(ctx, store, key, obs, rec, policy, presence, hasPresence, now)
			}
			store.DropAdoptionAsk(key)
		} else {
			c.info("stage labels: adoption due but the author's repository permission is unreadable; deferred", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "policy", policy.maintainerPolicy())
		}
		return 0, nil
	} else if !requested {
		// The author answered the review in writing after the nudge
		// instead of pushing: the stage pass parks the PR at 085 for a
		// maintainer. Read after the holds above, so only an adoption
		// nothing else holds costs the reply reads.
		hold, skipped := c.adoptionAwaitsAuthorReply(ctx, store, key, obs, rec, reason, now)
		if hold {
			return 0, nil
		}
		authorReviewsSkipped = skipped
	}
	store.ClearAdoptionBlocked(key)
	files, fence, err := c.adoptionDiffFiles(ctx, obs)
	if fence == "" && err == nil {
		fence = contributorLaneDiffReason(files)
	}
	// fence (unscoped) decides whether the head may be published upstream;
	// mergeFence is what the lane will apply to its merge under
	// workflow_fence_scope, which is what the adoption comment tells people.
	mergeFence := fence
	if fence == contributorLaneReasonWorkflowPath {
		mergeFence = c.contributorLaneMergeFence(c.currentContributorLanePolicy(), obs.Owner, obs.Repo, obs.Number, obs.HeadSHA, files)
	}
	if fence != "" && (err != nil || adoptionFenceDefers(fence)) {
		// The fence could not judge this head (it moved, or its file list
		// is incomplete / unreadable). Not recorded as an attempt: the PR
		// stays on its 072 route and the next sweep re-reads.
		c.info("stage labels: adoption due but deferred, diff fence unreadable", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", fence, "error", err)
		return 0, nil
	}
	if fence != "" {
		// A fenced diff is adopted all the same — adoption is not a merge.
		// The fence travels with the head (record + superseding PR body) so
		// the merge stays a person's (automerge_adoption_fence.go).
		c.info("stage labels: adopting contributor PR despite diff fence; merge stays manual", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "fence", fence)
	}
	grace := adoptionGrace(rec, policy)
	appLogin := strings.TrimSpace(c.transport.AppBotLogin())
	canPushInPlace := false
	if policy.AdoptInPlace && !requested && !forced && !obs.Draft {
		// A fork head whose own diff leaves .github/workflows/ alone may be
		// adopted in place without syncing the base (hivecommons/hive#22751).
		headEditsWorkflows := err != nil || fence == contributorLaneReasonWorkflowPath
		canPushInPlace = c.canAdoptInPlace(ctx, obs, headEditsWorkflows)
		if canPushInPlace && adoptionFromFork(obs) && personPRGuardRefusesInPlace(obs, policy, appLogin) {
			// maintainer_can_modify lets the App push, but the person's-PR
			// guard refuses every hive lane push to this branch, so the
			// fixer could never land the fix it would be routed
			// (hivecommons/hive#23636). Not adopted in place: the fork
			// path below leaves it with its author and the maintainer ask.
			c.info("stage labels: fork PR is a person's PR without merge-method/merge; the person's-PR guard would refuse the fixer, not adopting in place", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head_repo", obs.HeadRepo, "head", obs.HeadSHA)
			canPushInPlace = false
		}
	}
	dcoRehome := adoptionNeedsDCORehome(obs, canPushInPlace, hiveAuthoredPR(obs, policy, appLogin))
	if !requested && !forced && adoptionFromFork(obs) && !(policy.AdoptInPlace && canPushInPlace && !dcoRehome) {
		// The only adoption a fork PR can have is in place: superseding it
		// would move fork code into this repository (supersedeAdoptedPR).
		// Adopting one the hive cannot push to parked it at 085 on the next
		// pass, minutes after its relay went offline, for a maintainer to
		// rebase someone else's fork. It stays at 072 instead, with the nudge
		// and its relay's queued fix-pr task, and goes to a person after the
		// 072 dwell, or on the next pass while its author stays away past
		// the adoption clock (escalateUnadoptableFork). The record keeps
		// this head from being re-checked every sweep; a new head re-arms.
		// The diff fence is recorded with the refusal: it travels with any
		// later takeover, and the 085 row reads it to keep the human route
		// for a head whose own diff publishes a workflow change.
		// Recorded even when empty: a clean head clears the fence an earlier
		// head of the same record tripped.
		store.NoteAdoptDiffFence(key, fence)
		store.MarkForkRehomeRefused(key, obs.HeadSHA)
		c.info("stage labels: not adopting a fork PR the hive cannot finish on the fork's own branch; it stays with its author", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head_repo", obs.HeadRepo, "head", obs.HeadSHA, "reason", reason, "in_place_allowed", policy.AdoptInPlace, "can_push", canPushInPlace, "dco_rehome", dcoRehome)
		return 0, nil
	}
	if authorReviewsSkipped && c.authorReviewBeforeAdoption(ctx, store, key, obs, rec, reason, now) {
		return 0, nil
	}
	// Record the attempt first: whatever happens below, this head is tried once.
	store.MarkAdopted(key, obs.HeadSHA, 0, now)
	store.NoteAdoptDiffFence(key, fence)
	rec.AdoptDiffFence = fence
	if fence == contributorLaneReasonWorkflowPath && !(policy.AdoptInPlace && canPushInPlace && !dcoRehome) {
		// A terminal verdict, not a deferral: supersession would publish
		// the workflow edits upstream. The recorded attempt clears a
		// delegated request; the head goes to a person (085) with one note.
		store.NoteAdoptReason(key, reason)
		// A note for another reason (a stalled adoption) does not explain
		// the refusal of a maintainer's explicit request, so it still posts;
		// the explicit check covers records from before notes were kept per
		// reason, which read as noted for every reason on the head.
		noted := rec.AdoptionEscalationNoted(obs.HeadSHA, adoptionWorkflowRefusedReason) && !(requested && rec.AdoptEscalatedReason != adoptionWorkflowRefusedReason)
		store.MarkAdoptionEscalated(key, obs.HeadSHA, adoptionWorkflowRefusedReason)
		c.warn("stage labels: refusing workflow-path supersession; escalating to needs-decision", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "noted", noted)
		if noted {
			return 0, nil
		}
		return c.postAdoptionEscalationNote(ctx, store, key, obs, adoptionWorkflowRefusedReason, AdoptionWorkflowRefusedComment(obs), "stage labels: workflow-path refusal note failed")
	}
	if appLogin == "" {
		c.warn("stage labels: cannot adopt contributor PR, App login unknown", "repo", obs.Display, "pr", obs.Number)
		return 0, nil
	}
	// One line per adoption naming the trigger: automatic (the
	// AutoAdoption predicate fired on this sweep — the offer the tracker
	// showed, performed by the hive itself), operator-forced, or an
	// operator's adoption/supersede request.
	c.info("stage labels: adopting contributor PR", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "trigger", adoptionTrigger(reason, obs.Reason), "registered", presence.Registered, "online", presence.Online, "lane_reason", obs.Reason, "fence", fence)

	if policy.AdoptInPlace && canPushInPlace && !dcoRehome {
		store.MarkAdoptedInPlace(key, obs.HeadSHA, reason, now)
		if adoptedForReview(obs) {
			store.MarkAdoptedForReview(key, obs.HeadSHA)
		}
		c.recordContributorAbandon(ctx, obs, reason, 0, now)
		body := AdoptionInPlaceComment(obs, policy.HiveID, reason, grace, rec.TakeoverClock().Online) + adoptionFenceNote(mergeFence)
		if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
			c.warn("stage labels: adoption comment failed", "repo", obs.Display, "pr", obs.Number, "error", err)
			return 0, err
		}
		c.info("stage labels: contributor PR adopted in place", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "fence", fence)
		return 1, nil
	}

	online := rec.TakeoverClock().Online
	if forced && hasPresence {
		// The forced note tells an online author the maintainer took over.
		online = presence.Online
	}
	return c.supersedeAdoptedPR(ctx, store, key, obs, rec, policy, reason, grace, online, dcoRehome, now)
}

// Adoption triggers, the `trigger` field of the adoption log line.
const (
	AdoptTriggerAutomatic = "automatic"
	AdoptTriggerForced    = "operator-forced"
	AdoptTriggerRequested = "operator-requested"
	// AdoptTriggerPersonTimer: the person-PR takeover timer recorded the
	// Adopt now mark.
	AdoptTriggerPersonTimer = "person-timer"
)

// adoptionTrigger names what fired an adoption: the operator's forced
// Adopt now, the operator's adoption/supersede request, or the automatic
// predicate — qualified by the lane reason that returned the PR to its
// author ("automatic:conflicting", "automatic:fork-not-editable").
func adoptionTrigger(reason, laneReason string) string {
	switch reason {
	case AdoptReasonOperatorForced:
		return AdoptTriggerForced
	case AdoptReasonPersonTimer:
		return AdoptTriggerPersonTimer
	case AdoptReasonOperator:
		return AdoptTriggerRequested
	}
	if laneReason = strings.TrimSpace(laneReason); laneReason != "" {
		return AdoptTriggerAutomatic + ":" + laneReason
	}
	return AdoptTriggerAutomatic
}

// AdoptionSelfRefusedMarker stamps the note a delegated supersede of the
// hive App's own PR gets: the request is consumed, nothing is re-homed.
const AdoptionSelfRefusedMarker = "<!-- hive:adoption-self-refused"

// AdoptionSelfRefusedComment renders that note.
func AdoptionSelfRefusedComment(obs stageObservation) string {
	return fmt.Sprintf("%s head=%s -->\n**Not superseding:** this PR is the hive's own (`%s`), so there is no contributor branch to re-home into a fresh hive PR. The `%s` request is cleared; push a fix to this branch or close it and open a new PR.\n",
		AdoptionSelfRefusedMarker, obs.HeadSHA, obs.Author, delegatedecision.LabelAdoptSupersede)
}

// refuseSelfAuthoredSupersede consumes a delegated supersede request on the
// App's own PR: one blocked note per head, logged, no adoption recorded.
func (c *Engine) refuseSelfAuthoredSupersede(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, now time.Time) (int, error) {
	if obs.HeadSHA == "" {
		return 0, nil
	}
	if rec.AdoptionBlocked(obs.HeadSHA) == stagelabels.AdoptBlockedSelfAuthored {
		return 0, nil
	}
	c.warn("stage labels: delegated supersede requested on the hive's own PR; refusing", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA)
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(AdoptionSelfRefusedComment(obs))}); err != nil {
		c.warn("stage labels: self-authored supersede refusal note failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	store.NoteAdoptionBlocked(key, obs.HeadSHA, stagelabels.AdoptBlockedSelfAuthored, now)
	return 1, nil
}

// delegatedAdoptionAttempted reports whether adoptContributorPR recorded an
// attempt between the two snapshots: MarkAdopted stamps head/by/at before
// any write, so a changed adoption record means this head was tried.
func delegatedAdoptionAttempted(before, after stagelabels.Record) bool {
	// A person-authored refusal is terminal for the request, not a
	// deferral: the label must not re-ask every sweep (hivecommons/hive#15202).
	if stagelabels.AdoptBlockedOwnersPR(after.AdoptBlockedBy) && after.AdoptBlockedHead != "" {
		return true
	}
	return after.AdoptedHead != before.AdoptedHead ||
		after.AdoptedBy != before.AdoptedBy ||
		!after.AdoptedAt.Equal(before.AdoptedAt) ||
		after.AdoptMode != before.AdoptMode
}

func (c *Engine) supersedeAdoptedPR(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, reason string, grace time.Duration, online bool, dcoRehome bool, now time.Time) (int, error) {
	forcedBy := ""
	if adoptReasonForced(reason) {
		forcedBy, _ = rec.AdoptionForced()
	}
	if forcedBy != "" {
		// An operator's Adopt now is not released under maintainer_policy:
		// never — the person the policy defers to has decided.
	} else if maintainer, deferred := c.maintainerReleasesAdoption(ctx, obs, policy, now); deferred {
		return 0, nil
	} else if maintainer {
		// Backstop for every re-home path (dco-rehome, in-place-stalled)
		// under maintainer_policy: never — a maintainer's PR is never
		// closed in favour of a hive copy.
		c.info("stage labels: not superseding a repository maintainer's PR; adoption released", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "reason", reason)
		return c.releaseMaintainerAdoption(ctx, store, key, obs, rec.AdoptedBy)
	}
	if adoptionFromFork(obs) && !c.forkSupersedeAllowed(ctx, obs, policy, reason) {
		// Every automatic supersede path (grace, offline, dco-rehome,
		// in-place-stalled) ends here: only the guarded fork takeover
		// (forkRehomeSupersedeEligible) copies fork code into the base
		// repository on its own. The escalation pass parks the PR at
		// 085 with adoptionBlockerText's maintainer ask. An operator's adopt
		// (the "adoption/supersede" request or the forced mark) is the
		// person's decision and may supersede an editable fork, the same
		// takeover an operator-forced adoption of a base-repo PR gets
		// (hivecommons/hive#24311). A fork the hive declined to re-home is
		// the second: once its author is gone it is taken over automatically,
		// but only while every guard forkRehomeSupersedeEligible reads still
		// holds. A fork without maintainer edits stays refused: the head is
		// not the author's to hand over.
		store.MarkForkRehomeRefused(key, obs.HeadSHA)
		c.info("stage labels: not re-homing a fork PR into the base repository", "repo", obs.Display, "pr", obs.Number, "head_repo", obs.HeadRepo, "head", obs.HeadSHA, "reason", reason)
		return 0, nil
	}
	if adoptionFromFork(obs) {
		c.info("stage labels: re-homing an editable fork PR into a hive copy", "repo", obs.Display, "pr", obs.Number, "head_repo", obs.HeadRepo, "head", obs.HeadSHA, "reason", reason)
	}
	owner, repo, number := obs.Owner, obs.Repo, obs.Number
	rec.AdoptReason = reason
	// A person's approval of this head travels to the copy
	// (hivecommons/hive#15136 follow-up): adopting is not un-approving.
	admittedBy := c.operatorAdmission(ctx, owner, repo, number, obs.HeadSHA)
	if stored, ok := store.Get(key); ok && stored.AdoptDiffFence != "" {
		// A second takeover (dco-rehome, signoff-rehome, in-place-stalled)
		// carries the fence the first adoption recorded.
		rec.AdoptDiffFence = stored.AdoptDiffFence
	}
	// Supersession publishes the head in the upstream repository, where
	// pull_request workflows run with repository context. A manual-merge
	// marker cannot protect that earlier execution. Re-read evidence here
	// so every takeover path checks the exact head before any ref mutation.
	fence, err := c.adoptionDiffRefusal(ctx, obs)
	if err != nil || adoptionFenceDefers(fence) || fence == contributorLaneReasonWorkflowPath {
		c.info("stage labels: supersession deferred before publishing unsafe or unreadable head", "repo", obs.Display, "pr", number, "head", obs.HeadSHA, "reason", fence, "error", err)
		return 0, err
	}
	branch := adoptBranchPrefix + strconv.Itoa(number)
	fullRepo := owner + "/" + repo
	// A re-adoption after the hive's copy was closed unmerged
	// (recoverOrphanedAdoption) is a distinct effect from the adoption that
	// opened the dead copy: without the dead number in the claim, the
	// mutation journal replays the first claim as already applied, no copy
	// opens and the adoption is reverted.
	priorCopy := 0
	if stored, ok := store.Get(key); ok && stored.AdoptedBy > 0 && stored.AdoptOrphanedBy == stored.AdoptedBy {
		priorCopy = stored.AdoptedBy
	}
	claimInputs := priorCopyInputs
	// The claim names the attempt (hivecommons/hive#15307): the journal
	// otherwise reads a re-admitted head's push as "already applied" and
	// skips it, leaving no branch for the replay to merge into after an
	// earlier attempt deleted it ("hive has nothing it can push").
	attemptStamp := now.UTC().Format(time.RFC3339)
	// resignedTip stays "" when the branch falls back to the unsigned
	// contributor head; the body then keeps the manual DCO repair steps.
	var resignedTip string
	// creditLines is how many AI credit lines the copy's messages lost.
	creditLines := 0
	pushBranch := func(prior int) error {
		_, err := effects.Execute(ctx, c.mutation, effects.Claim{
			Repo: fullRepo, Kind: effects.KindBranchPush, Target: branch, Actor: "stage_labels",
			Inputs: claimInputs(prior, map[string]string{"pr": strconv.Itoa(number), "head_sha": obs.HeadSHA, "adopt": "true", "attempt": attemptStamp}),
		}, func(ctx context.Context) (effects.Result, error) {
			tip := obs.HeadSHA
			if dcoRehome {
				if signed, signErr := c.resignAdoptionCommits(ctx, obs); signErr != nil {
					c.warn("stage labels: re-signing adopted commits failed; branching from the unsigned head", "repo", obs.Display, "pr", number, "error", signErr)
				} else if signed != "" {
					tip = signed
					resignedTip = signed
				}
			}
			if !dcoRehome {
				// Copied as it is, a head whose messages credit an AI tool
				// fails the same check on the copy (hivecommons/hive#28951).
				clean, removed, cleanErr := c.dropAdoptionCreditLines(ctx, obs)
				if errors.Is(cleanErr, errCreditLinesStay) && reason == AdoptReasonUnwritable {
					store.NoteCopyOutcome(key, stagelabels.CopyOutcome{Head: obs.HeadSHA, Refused: "its commits cannot be written again without the lines that credit an AI tool"})
				}
				if cleanErr != nil && reason == AdoptReasonUnwritable {
					return effects.Result{}, effects.NotApplied(cleanErr) // the copy would have no use
				} else if cleanErr != nil {
					c.warn("stage labels: the commit messages of an adopted head were not checked for AI credit lines; copying it as it is", "repo", obs.Display, "pr", number, "error", cleanErr)
				} else if removed > 0 {
					tip, resignedTip, creditLines = clean, clean, removed
				}
			}
			_, _, apiErr := c.gh.Git.CreateRef(ctx, owner, repo, &gh.Reference{
				Ref:    gh.Ptr("refs/heads/" + branch),
				Object: &gh.GitObject{SHA: gh.Ptr(tip)},
			})
			if apiErr != nil && isGitHubStatus(apiErr, http.StatusUnprocessableEntity) {
				// The branch exists from an earlier attempt: point it at this head.
				_, _, apiErr = c.gh.Git.UpdateRef(ctx, owner, repo, &gh.Reference{
					Ref:    gh.Ptr("refs/heads/" + branch),
					Object: &gh.GitObject{SHA: gh.Ptr(tip)},
				}, true)
			}
			if apiErr != nil {
				return effects.Result{}, effects.NotApplied(apiErr)
			}
			return effects.Result{Provenance: tip}, nil
		})
		if err != nil {
			// Close-first (hivecommons/hive#15135) orders push → copy → close,
			// so a failed push leaves the original open; nothing to reopen.
			c.warn("stage labels: adoption failed to push branch", "repo", obs.Display, "pr", number, "branch", branch, "error", err)
		}
		return err
	}
	if err := pushBranch(priorCopy); errors.Is(err, errCreditLinesStay) {
		return 0, nil // an answer, not a failure: recorded above
	} else if err != nil {
		return 0, err
	}
	// fixerResolves is set when the replay conflicted and the fixer's
	// rebase-resolve episode takes the conflict on the hive's copy.
	fixerResolves := false
	if supersedeHeadConflicts(obs) {
		// The head is red on a conflict: replay the base onto the hive
		// branch first so the copy opens mergeable. A git conflict used to
		// be terminal for this head (one note, 07x reason) — which handed
		// the PR back to a contributor who, by the time adoption fires,
		// cannot act (hivecommons/hive#15307). With a RebaseResolver wired
		// the copy opens as it is, on a branch the hive can push to, and
		// the fixer's rebase-resolve episode resolves it under the
		// two-attempt guard (#15104).
		conflicted, n, err := c.replaySupersedeOntoBase(ctx, store, key, obs, branch, priorCopy, attemptStamp, now)
		if err != nil {
			return n, err
		}
		if conflicted {
			if c.rebaseResolver == nil {
				return n, nil
			}
			fixerResolves = true
		}
	}

	// openCopy returns the PR it opened, or nil and the journal's recorded
	// provenance when the claim was replayed and the effect did not run.
	openCopy := func(prior int) (*gh.PullRequest, string, error) {
		var created *gh.PullRequest
		res, err := effects.Execute(ctx, c.mutation, effects.Claim{
			Repo: fullRepo, Kind: effects.KindPullRequestCreate, Target: branch, Actor: "stage_labels",
			Inputs: claimInputs(prior, map[string]string{"base": obs.BaseRef, "supersedes": strconv.Itoa(number), "head_sha": obs.HeadSHA}),
		}, func(ctx context.Context) (effects.Result, error) {
			var apiErr error
			copyPR := &gh.NewPullRequest{
				Title: gh.Ptr(nonEmpty(strings.TrimSpace(obs.Title), fmt.Sprintf("Adopt #%d", number))),
				Head:  gh.Ptr(branch),
				Base:  gh.Ptr(obs.BaseRef),
				Body:  gh.Ptr(signAdoptionCopyBody(adoptionCreditBody(AdoptionPRBody(obs, rec, dcoRehome, resignedTip), creditLines, resignedTip) + adoptionCopyConflictNote(obs, fixerResolves) + adoptionCarriedApprovalNote(obs, admittedBy))),
			}
			if obs.Draft {
				// Unfinished work: the merge lanes must not take the copy
				// before a worker finished it (automerge_draft_takeover.go).
				copyPR.Draft = gh.Ptr(true)
			}
			created, _, apiErr = c.gh.PullRequests.Create(ctx, owner, repo, copyPR)
			if apiErr != nil {
				return effects.Result{}, effects.NotApplied(apiErr)
			}
			return effects.Result{Provenance: created.GetHTMLURL()}, nil
		})
		return created, res.Provenance, err
	}
	created, provenance, err := openCopy(priorCopy)
	if replayed := adoptionReplayedPRNumber(provenance); err == nil && created == nil && replayed > 0 && replayed != priorCopy {
		// The journal replayed an earlier claim and named the PR it opened:
		// an open one is this adoption's copy; a closed-unmerged one is dead,
		// so the copy is claimed afresh rather than read as a failure.
		pr, _, getErr := c.gh.PullRequests.Get(ctx, owner, repo, replayed)
		switch {
		case getErr != nil:
			err = getErr
		case strings.EqualFold(pr.GetState(), "open"):
			c.info("stage labels: adoption claim replayed an open App PR; adopting it", "repo", obs.Display, "pr", number, "branch", branch, "replayed", replayed)
			created = pr
		case !pr.GetMerged():
			c.info("stage labels: adoption claim replayed a closed App PR; opening a fresh copy", "repo", obs.Display, "pr", number, "branch", branch, "replayed", replayed)
			if err = pushBranch(replayed); err != nil {
				return 0, err
			}
			created, _, err = openCopy(replayed)
		}
	}
	if err != nil || created == nil {
		c.warn("stage labels: adoption failed to open App PR", "repo", obs.Display, "pr", number, "branch", branch, "error", err)
		return 0, err
	}
	superseding := created.GetNumber()
	store.MarkAdopted(key, obs.HeadSHA, superseding, now)
	store.NoteAdoptReason(key, reason)
	c.recordContributorAbandon(ctx, obs, reason, superseding, now)
	if admittedBy != "" {
		c.carryAdmissionToCopy(obs, admittedBy, superseding, nonEmpty(created.GetHead().GetSHA(), nonEmpty(resignedTip, obs.HeadSHA)), now)
	}
	if forcedBy != "" && forcedBy != stagelabels.AdoptForcedByPersonTimer && rec.AdoptForcedNote != "" {
		c.carryAdoptionInstructionsToCopy(obs, forcedBy, rec.AdoptForcedNote, superseding, nonEmpty(created.GetHead().GetSHA(), nonEmpty(resignedTip, obs.HeadSHA)), now)
	}
	c.info("stage labels: contributor PR adopted", "repo", obs.Display, "pr", number, "head", obs.HeadSHA, "superseded_by", superseding, "branch", branch, "fence", rec.AdoptDiffFence, "forced_by", forcedBy, "fixer_resolves_conflicts", fixerResolves)
	if fixerResolves {
		c.requestAdoptionCopyRebase(ctx, store, key, obs, branch, superseding, created.GetHead().GetSHA())
	}

	if policy.AdoptSupersedeCloseFirst && reason != AdoptReasonPersonTimer && reason != AdoptReasonUnwritable {
		// hivecommons/hive#15135: one PR per issue — the original closes
		// now, with the note naming the copy, not when the copy merges.
		// A person's PR the takeover timer adopted stays open until its
		// copy merges (hivecommons/hive#19395): its author may still come
		// back to it. So does one whose branch no worker may push to.
		return c.closeSupersededOriginalFirst(ctx, store, key, obs, policy, superseding, reason, forcedBy, rec.AdoptDiffFence, now)
	}
	body := AdoptionComment(obs, policy.HiveID, superseding, reason, grace, online)
	if forcedBy == stagelabels.AdoptForcedByPersonTimer {
		body = AdoptionPersonTimerComment(obs, policy.HiveID, superseding)
	} else if forcedBy != "" {
		body = AdoptionForcedComment(obs, forcedBy, superseding, online)
	}
	if dcoRehome {
		body = AdoptionDCORehomeComment(obs, policy.HiveID, superseding)
	}
	if creditLines > 0 {
		body = strings.Replace(body, "carries your commits (and sign-off) unchanged", "carries your commits and sign-off, with only the lines crediting an AI tool taken out of the commit messages", 1)
	}
	body += adoptionFenceNote(rec.AdoptDiffFence)
	if _, _, err := c.gh.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		c.warn("stage labels: adoption comment failed", "repo", obs.Display, "pr", number, "superseded_by", superseding, "error", err)
		return 0, err
	}
	if dcoRehome {
		if _, _, err := c.gh.PullRequests.Edit(ctx, owner, repo, number, &gh.PullRequest{State: gh.Ptr("closed")}); err != nil {
			c.warn("stage labels: closing DCO re-homed PR failed", "repo", obs.Display, "pr", number, "superseded_by", superseding, "error", err)
			return 1, err
		}
	}
	return 1, nil
}

// supersedeHeadConflicts reports whether the head being superseded is red
// on a merge conflict with its base (lane reason or needs-rebase label).
func supersedeHeadConflicts(obs stageObservation) bool {
	return humanConflictReasons[obs.Reason] || humanConflictReasons[obs.LaneReason] || hasLabelFold(obs.Labels, "needs-rebase")
}

// AdoptionSupersedeConflictMarker stamps the note posted when a delegated
// supersede could not replay the head onto a fresh base.
const AdoptionSupersedeConflictMarker = "<!-- hive:adoption-supersede-conflict"

// AdoptionSupersedeConflictComment renders that note with the concrete
// failure: the base, the head and the files both sides touched.
func AdoptionSupersedeConflictComment(obs stageObservation, branch string, files []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s head=%s -->\n", AdoptionSupersedeConflictMarker, obs.HeadSHA)
	fmt.Fprintf(&b, "**Supersede failed:** the hive could not open a fresh PR with these commits. Merging `%s` into the copy branch `%s` (at `%s`) stopped on a git conflict, so no superseding PR was opened and this PR stays open.\n\n", obs.BaseRef, branch, shortSHA(obs.HeadSHA))
	if len(files) > 0 {
		b.WriteString("Files changed on both sides:\n")
		for _, f := range files {
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Rebase this branch onto `%s` (or push a merge of it) and the lane re-evaluates the new head; a new `%s` label then retries the supersede. Reason: `%s`.\n", obs.BaseRef, delegatedecision.LabelAdoptSupersede, stagelabels.AdoptBlockedSupersedeConflict)
	return b.String()
}

// replaySupersedeOntoBase merges the base into the freshly pushed hive
// branch so the superseding PR opens mergeable. It returns conflicted=true
// after a 409: the adoption is forgotten (no live copy exists), the head is
// recorded as supersede-conflict so the request is consumed and the 07x
// reason names it, and one note is posted. Other API failures return the
// error with the attempt already recorded by the caller.
func (c *Engine) replaySupersedeOntoBase(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, branch string, priorCopy int, attemptStamp string, now time.Time) (conflicted bool, comments int, err error) {
	owner, repo, number := obs.Owner, obs.Repo, obs.Number
	var status int
	_, err = effects.Execute(ctx, c.mutation, effects.Claim{
		Repo: owner + "/" + repo, Kind: effects.KindBranchPush, Target: branch, Actor: "stage_labels",
		Inputs: priorCopyInputs(priorCopy, map[string]string{"pr": strconv.Itoa(number), "head_sha": obs.HeadSHA, "base": obs.BaseRef, "reason": "supersede-replay", "attempt": attemptStamp}),
	}, func(ctx context.Context) (effects.Result, error) {
		commit, resp, apiErr := c.gh.Repositories.Merge(ctx, owner, repo, &gh.RepositoryMergeRequest{
			Base:          gh.Ptr(branch),
			Head:          gh.Ptr(obs.BaseRef),
			CommitMessage: gh.Ptr(fmt.Sprintf("Merge %s into %s (hive supersede of #%d)", obs.BaseRef, branch, number)),
		})
		if resp != nil {
			status = resp.StatusCode
		}
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		return effects.Result{Provenance: commit.GetSHA()}, nil
	})
	switch {
	case err == nil:
		c.info("stage labels: supersede replayed the base onto the hive branch", "repo", obs.Display, "pr", number, "branch", branch, "base", obs.BaseRef, "status", status)
		return false, 0, nil
	case status != http.StatusConflict:
		c.warn("stage labels: supersede replay onto the base failed", "repo", obs.Display, "pr", number, "branch", branch, "base", obs.BaseRef, "error", err)
		return false, 0, err
	}
	files := c.mergeForwardConflictFiles(ctx, owner, repo, obs.BaseRef, obs.HeadSHA)
	if c.rebaseResolver != nil {
		c.info("stage labels: supersede replay conflicts with the base; opening the copy for the fixer's rebase-resolve episode", "repo", obs.Display, "pr", number, "head", obs.HeadSHA, "branch", branch, "base", obs.BaseRef, "files", files)
		return true, 0, nil
	}
	store.ClearAdoption(key)
	store.NoteAdoptionBlocked(key, obs.HeadSHA, stagelabels.AdoptBlockedSupersedeConflict, now)
	c.warn("stage labels: supersede replay conflicts with the base; not opening the copy", "repo", obs.Display, "pr", number, "head", obs.HeadSHA, "branch", branch, "base", obs.BaseRef, "files", files, "reason", stagelabels.AdoptBlockedSupersedeConflict)
	if _, delErr := c.gh.Git.DeleteRef(ctx, owner, repo, "refs/heads/"+branch); delErr != nil && !isGitHubStatus(delErr, http.StatusNotFound) && !isGitHubStatus(delErr, http.StatusUnprocessableEntity) {
		c.warn("stage labels: could not delete the conflicting hive branch", "repo", obs.Display, "pr", number, "branch", branch, "error", delErr)
	}
	if _, _, cErr := c.gh.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(AdoptionSupersedeConflictComment(obs, branch, files))}); cErr != nil {
		c.warn("stage labels: supersede conflict note failed", "repo", obs.Display, "pr", number, "error", cErr)
		return true, 0, cErr
	}
	return true, 1, nil
}

// adoptionCopyConflictNote is the paragraph appended to the copy's body
// when it opened conflicting with its base.
func adoptionCopyConflictNote(obs stageObservation, conflicting bool) string {
	if !conflicting {
		return ""
	}
	return fmt.Sprintf("\n\n**Conflicts with `%s`:** the contributor head could not be replayed onto the base, so this copy opened as it is and the hive's fixer is resolving the conflicts on this branch (rebase-resolve episode, two attempts). If both fail the PR parks for a person: adopt the commits into a fresh branch, or close it as superseded.\n", obs.BaseRef)
}

// adoptionCarriedApprovalNote is the paragraph appended to the copy's body
// when a person had approved the original head: the approval stands for
// the content the copy carries unchanged.
func adoptionCarriedApprovalNote(obs stageObservation, login string) string {
	if login == "" {
		return ""
	}
	return fmt.Sprintf("\n\n**Approval carried over:** @%s approved #%d at head `%s`. The hive could not merge that head as-is (%s), so it re-authors it here; the approval travels with the content.\n", login, obs.Number, shortSHA(obs.HeadSHA), nonEmpty(headNotMergeableAsIs(obs), nonEmpty(obs.Reason, obs.LaneReason)))
}

// requestAdoptionCopyRebase opens the fixer's rebase-resolve episode on the
// hive's conflicting copy (hivecommons/hive#15307) and records on the
// original that its copy is in the fixer's hands. The copy is the hive's
// own PR on a base-repo branch, so the fixer router admits it whatever
// the original's head reachability was; the request names the adoption as
// requester and the shared two-attempt guard applies. A resolver error is
// logged: the copy stays on its conflicting path like any hive PR.
func (c *Engine) requestAdoptionCopyRebase(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, branch string, copy int, copyHead string) {
	store.NoteAdoptCopyConflicting(key, true)
	req := RebaseRequest{Repo: obs.Owner + "/" + obs.Repo, Number: copy, Base: obs.BaseRef, Head: branch, HeadSHA: nonEmpty(copyHead, obs.HeadSHA), Attempt: 1, MaxAttempts: DefaultMergeTrainPolicy.MaxRebaseAttempts, Lane: obs.Lane, RequestedBy: AdoptionRebaseRequester}
	if err := c.rebaseResolver.RequestRebase(ctx, req); err != nil {
		c.warn("stage labels: adoption copy rebase-resolve request failed; the copy keeps its conflicting path", "repo", obs.Display, "pr", obs.Number, "superseded_by", copy, "branch", branch, "error", err)
		return
	}
	c.info("stage labels: adoption copy conflicts with the base; fixer rebase-resolve episode requested", "repo", obs.Display, "pr", obs.Number, "superseded_by", copy, "branch", branch, "base", obs.BaseRef, "head", req.HeadSHA, "requested_by", AdoptionRebaseRequester, "max_attempts", req.MaxAttempts)
}

// adoptionCopyRebaseExhausted reports whether the fixer's rebase-resolve
// episode on the hive's copy of this adoption used both attempts without
// the copy reading mergeable (the original's 085 reason
// adoption-stalled:rebase-failed-twice; hivecommons/hive#15307).
func (c *Engine) adoptionCopyRebaseExhausted(obs stageObservation, rec stagelabels.Record) bool {
	if !rec.AdoptCopyConflicting || rec.AdoptedBy <= 0 || c.rebaseEpisode == nil {
		return false
	}
	ep, ok := c.rebaseEpisode(obs.Owner+"/"+obs.Repo, rec.AdoptedBy)
	return ok && ep.Exhausted
}

// adoptionCopyRebaseFailedTwice reports whether obs is the hive's own
// adoption copy (a hive/adopt-* branch the App opened), reads conflicting,
// and the fixer's rebase-resolve episode on it is exhausted.
func (c *Engine) adoptionCopyRebaseFailedTwice(obs stageObservation) bool {
	if c.rebaseEpisode == nil || obs.Lane != stageLaneSelf || !strings.HasPrefix(obs.HeadRef, adoptBranchPrefix) || !supersedeHeadConflicts(obs) {
		return false
	}
	ep, ok := c.rebaseEpisode(obs.Owner+"/"+obs.Repo, obs.Number)
	return ok && ep.Exhausted
}

// inPlaceRebaseExhausted reports whether the fixer's rebase-resolve episode
// on this in-place adoption used every attempt without the head reading
// mergeable (hivecommons/hive#16023).
func (c *Engine) inPlaceRebaseExhausted(obs stageObservation, rec stagelabels.Record) bool {
	if c.rebaseEpisode == nil || !rec.AdoptedInPlace() {
		return false
	}
	ep, ok := c.rebaseEpisode(obs.Owner+"/"+obs.Repo, obs.Number)
	return ok && ep.Exhausted
}

// priorCopyInputs keys a claim by the closed copy it follows, so a
// re-adoption is not answered by the first adoption's journal entry.
func priorCopyInputs(prior int, inputs map[string]string) map[string]string {
	if prior > 0 {
		inputs["prior_copy"] = strconv.Itoa(prior)
	}
	return inputs
}

// adoptionReplayedPRNumber reads the PR number from a pull_request_create
// provenance URL (…/pull/N); 0 when there is none.
func adoptionReplayedPRNumber(provenance string) int {
	_, tail, ok := strings.Cut(strings.TrimSpace(provenance), "/pull/")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimRight(tail, "/"))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// resignAdoptionCommits replays the PR's commits with the App's
// Signed-off-by added where missing (the API equivalent of
// `git rebase --signoff`). See replayAdoptionCommits for what it keeps and when
// it returns "".
func (c *Engine) resignAdoptionCommits(ctx context.Context, obs stageObservation) (string, error) {
	trailer := hgithub.BotSignedOffByTrailer(c.transport.AppBotLogin())
	tip, _, err := c.replayAdoptionCommits(ctx, obs, func(msg string, merge bool) string {
		if merge || signedOffByRE.MatchString(msg) {
			return msg
		}
		return strings.TrimRight(msg, "\n") + "\n\n" + trailer + "\n"
	})
	return tip, err
}

// adoptionCommits lists the PR's commits, oldest first.
func (c *Engine) adoptionCommits(ctx context.Context, obs stageObservation) ([]*gh.RepositoryCommit, error) {
	opts := &gh.ListOptions{PerPage: 100}
	var all []*gh.RepositoryCommit
	for page := 0; page < stageDCOMaxPages; page++ {
		commits, resp, err := c.gh.PullRequests.ListCommits(ctx, obs.Owner, obs.Repo, obs.Number, opts)
		if err != nil {
			return nil, fmt.Errorf("listing commits for %s#%d: %w", obs.Display, obs.Number, err)
		}
		all = append(all, commits...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return all, nil
}

// replayAdoptionCommits replays the PR's commits with each message passed
// through edit, keeping each commit's tree and author, and returns the new tip
// and how many messages changed. Parents inside the PR map to their rewritten
// counterparts, so a base-sync merge commit (which the DCO checks exempt and
// hivecommons/hive#14500's recovery adds) replays with its tree and both
// parents rather than refusing the rewrite (hivecommons/hive#14666). It
// returns "" when the listing does not end at the observed head or a parent
// cannot be resolved, so the caller keeps the unsigned head.
func (c *Engine) replayAdoptionCommits(ctx context.Context, obs stageObservation, edit func(msg string, merge bool) string) (string, int, error) {
	all, err := c.adoptionCommits(ctx, obs)
	if err != nil {
		return "", 0, err
	}
	if len(all) == 0 || all[len(all)-1].GetSHA() != obs.HeadSHA {
		return "", 0, nil
	}
	inPR := make(map[string]bool, len(all))
	for _, rc := range all {
		if rc == nil || len(rc.Parents) == 0 || rc.GetSHA() == "" {
			return "", 0, nil
		}
		inPR[rc.GetSHA()] = true
	}
	changed := 0
	rewritten := make(map[string]string, len(all))
	for _, rc := range all {
		parents := make([]*gh.Commit, 0, len(rc.Parents))
		for _, p := range rc.Parents {
			sha := p.GetSHA()
			if inPR[sha] {
				// The listing is oldest-first; a parent inside the PR
				// that is not rewritten yet means the order is not
				// topological and the replay would detach it.
				mapped, ok := rewritten[sha]
				if !ok {
					return "", 0, nil
				}
				sha = mapped
			}
			parents = append(parents, &gh.Commit{SHA: gh.Ptr(sha)})
		}
		msg := edit(rc.GetCommit().GetMessage(), len(rc.Parents) > 1)
		if msg != rc.GetCommit().GetMessage() {
			changed++
		}
		created, _, err := c.gh.Git.CreateCommit(hgithub.WithRESTCaller(ctx, "hive:automerge_sweep"), obs.Owner, obs.Repo, &gh.Commit{
			Message: gh.Ptr(msg),
			Tree:    &gh.Tree{SHA: gh.Ptr(rc.GetCommit().GetTree().GetSHA())},
			Parents: parents,
			Author:  rc.GetCommit().GetAuthor(),
		}, nil)
		if err != nil {
			return "", 0, fmt.Errorf("replaying %s: %w", shortSHA(rc.GetSHA()), err)
		}
		rewritten[rc.GetSHA()] = created.GetSHA()
	}
	return rewritten[obs.HeadSHA], changed, nil
}

// adoptionDCORepaired is the reason logged and recorded when the hive
// rewrote its own unsigned commits in place with its sign-off.
const adoptionDCORepaired = "dco-rehomed"

// repairAdoptedDCOInPlace rewrites the unsigned hive commits of an
// in-place-adopted base-repo head with the App's Signed-off-by and
// force-updates the PR branch to the new tip — once per head, with the ref
// re-read first so a push that raced the rewrite is not overwritten
// (hivecommons/hive#14666). The next sweep re-reads the new head's commits
// and the DCO gate clears. Returns 0: a branch push is not a comment, so
// nothing is added to the caller's count.
func (c *Engine) repairAdoptedDCOInPlace(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record) (int, error) {
	if rec.DCORepairAttempted(obs.HeadSHA) {
		return 0, nil
	}
	if obs.HeadRef == "" {
		c.warn("stage labels: in-place DCO repair skipped, head ref unknown", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA)
		return 0, nil
	}
	store.MarkDCORepair(key, obs.HeadSHA)
	c.info("stage labels: re-signing hive commits on adopted PR in place", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "branch", obs.HeadRef, "unsigned_hive", obs.Detail.DCOUnsignedHive, "reason", adoptionDCORepaired)
	ref := "refs/heads/" + obs.HeadRef
	var tip string
	_, err := effects.Execute(ctx, c.mutation, effects.Claim{
		Repo: obs.Owner + "/" + obs.Repo, Kind: effects.KindBranchPush, Target: obs.HeadRef, Actor: "stage_labels",
		Inputs: map[string]string{"pr": strconv.Itoa(obs.Number), "head_sha": obs.HeadSHA, "dco_repair": "true"},
	}, func(ctx context.Context) (effects.Result, error) {
		current, _, apiErr := c.gh.Git.GetRef(ctx, obs.Owner, obs.Repo, ref)
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		if got := current.GetObject().GetSHA(); got != obs.HeadSHA {
			return effects.Result{}, effects.NotApplied(fmt.Errorf("head moved to %s before the rewrite; re-evaluating", shortSHA(got)))
		}
		signed, signErr := c.resignAdoptionCommits(ctx, obs)
		if signErr != nil {
			return effects.Result{}, effects.NotApplied(signErr)
		}
		if signed == "" {
			return effects.Result{}, effects.NotApplied(fmt.Errorf("commits of %s cannot be replayed with sign-off", shortSHA(obs.HeadSHA)))
		}
		if _, _, apiErr := c.gh.Git.UpdateRef(ctx, obs.Owner, obs.Repo, &gh.Reference{
			Ref:    gh.Ptr(ref),
			Object: &gh.GitObject{SHA: gh.Ptr(signed)},
		}, true); apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		tip = signed
		return effects.Result{Provenance: signed}, nil
	})
	if err != nil {
		c.warn("stage labels: in-place DCO repair failed; branch keeps the unsigned head", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "branch", obs.HeadRef, "error", err)
		return 0, err
	}
	store.MarkHivePushedHead(key, tip)
	c.info("stage labels: adopted PR re-signed in place", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "new_head", tip, "branch", obs.HeadRef, "reason", adoptionDCORepaired)
	// A branch push, not a comment: nothing to add to the caller's count.
	return 0, nil
}

// settleAdoption polls the superseding App PR for a PR in stage 074 (at
// most every adoptCheckInterval): merged → close the original with a note;
// closed unmerged → forget the adoption so the original returns to 072.
func (c *Engine) settleAdoption(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy, now time.Time) (int, error) {
	rec, ok := store.Get(key)
	if !ok {
		return 0, nil
	}
	if adoptReasonForced(rec.AdoptReason) {
		// An operator (or the person-PR takeover timer an owner opted
		// into, or the delegate's unattended adopt-now after the grace
		// elapsed) forced this adoption; maintainer_policy: never does not
		// hand it back.
	} else if maintainer, deferred := c.maintainerReleasesAdoption(ctx, obs, policy, now); deferred {
		// No evidence either way: neither re-home nor release this pass.
		return 0, nil
	} else if maintainer {
		// maintainer_policy: never — a supersede adoption taken before the
		// rule, or before the author's permission was raised, is handed back.
		c.info("stage labels: adoption of a repository maintainer's PR released", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "superseded_by", rec.AdoptedBy)
		return c.releaseMaintainerAdoption(ctx, store, key, obs, rec.AdoptedBy)
	}
	if adoptedHeadDCORed(obs, rec) {
		canPushInPlace := c.canPushToPRBranch(ctx, obs)
		hiveAuthored := hiveAuthoredPR(obs, policy, c.transport.AppBotLogin())
		if adoptedHeadNeedsDCORepair(obs, rec, canPushInPlace, hiveAuthored) {
			return c.repairAdoptedDCOInPlace(ctx, store, key, obs, rec)
		}
		if hiveAuthored && !adoptionHeadApproved(obs) && obs.Detail.DCOUnsigned > 0 {
			// The hive's own PR on a head it cannot rewrite over REST:
			// it keeps its number, approvals and CI; the unsigned head
			// is the hive's agent's to re-sign on the same branch.
			c.info("stage labels: hive-authored adopted PR has unsigned commits on a head the sweep cannot rewrite; keeping it in place", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "head_repo", obs.HeadRepo, "can_push", canPushInPlace)
		}
		if adoptedHeadNeedsDCORehome(obs, rec, canPushInPlace, hiveAuthored) {
			fence, err := c.adoptionDiffRefusal(ctx, obs)
			if fence != "" && (err != nil || adoptionFenceDefers(fence)) {
				// Not a verdict: the head moved, or its file list is
				// incomplete / unreadable. Keep the adoption so the next
				// sweep re-reads, rather than releasing it and re-adopting
				// with a duplicate comment.
				c.warn("stage labels: DCO re-home deferred, diff fence unreadable", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", fence, "error", err)
				return 0, nil
			}
			if fence == contributorLaneReasonWorkflowPath {
				// Terminal for this head: refuse publication, keep the
				// in-place adoption and hand the re-home to a person (085).
				store.NoteAdoptDiffFence(key, fence)
				noted := rec.AdoptionEscalationNoted(obs.HeadSHA, adoptionWorkflowRefusedReason)
				store.MarkAdoptionEscalated(key, obs.HeadSHA, adoptionWorkflowRefusedReason)
				c.warn("stage labels: refusing workflow-path DCO re-home; escalating to needs-decision", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "noted", noted)
				if noted {
					return 0, nil
				}
				return c.postAdoptionEscalationNote(ctx, store, key, obs, adoptionWorkflowRefusedReason, AdoptionWorkflowRefusedComment(obs), "stage labels: workflow-path refusal note failed")
			}
			if fence != "" {
				// The fence travels into the superseding PR's body; the
				// self-authored lane hands that PR's merge to a person.
				c.info("stage labels: re-homing adopted PR despite diff fence; merge stays manual", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "fence", fence)
				store.NoteAdoptDiffFence(key, fence)
			}
			c.info("stage labels: re-homing adopted PR for DCO repair", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "unsigned", obs.Detail.DCOUnsigned, "unsigned_hive", obs.Detail.DCOUnsignedHive, "can_push", canPushInPlace)
			// Record the attempt first, as adoptContributorPR does: this
			// head is re-homed once, whatever the API says below.
			store.MarkAdopted(key, obs.HeadSHA, 0, now)
			store.NoteAdoptReason(key, AdoptReasonDCORehome)
			return c.supersedeAdoptedPR(ctx, store, key, obs, rec, policy, AdoptReasonDCORehome, 0, false, true, now)
		}
	}
	if rec.AdoptedBy <= 0 {
		return 0, nil
	}
	return c.settleSuperseder(ctx, store, key, obs, rec, policy, now)
}

// settleSuperseder polls the superseding App PR recorded on an adoption (at
// most every adoptCheckInterval) and settles the original: merged → close
// note + close; closed unmerged → forget the adoption. It runs for a PR at
// 074 and, since hivecommons/hive#14471, for any other stage the lane
// derives while the superseder is on record: a `needs-human` label (085) or
// a contributor push after the adoption (072) used to stop the poll, and the
// original stayed open with "closed automatically once #N merges" on it.
// A copy closed unmerged is an orphaned adoption (hivecommons/hive#15052):
// recoverOrphanedAdoption re-adopts, reverts, or parks it.
func (c *Engine) settleSuperseder(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now time.Time) (int, error) {
	if obs.Merged || rec.AdoptionChildClosedTwice() || rec.AdoptionCopyFailed() || !rec.SupersederPollDue(now, adoptCheckInterval) {
		return 0, nil
	}
	store.MarkAdoptChecked(key, now)
	sup, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, rec.AdoptedBy)
	if err != nil {
		c.warn("stage labels: adoption superseder lookup failed", "repo", obs.Display, "pr", obs.Number, "superseded_by", rec.AdoptedBy, "error", err)
		return 0, err
	}
	switch {
	case sup.GetMerged():
		return c.closeSupersededOriginal(ctx, store, key, obs, rec, policy, sup, now)
	case strings.EqualFold(sup.GetState(), "closed"):
		return c.recoverOrphanedAdoption(ctx, store, key, obs, rec, policy, now)
	}
	// The copy is still open and its close-first close was held by the
	// gate's content layer only: ask again, through the gate. An original
	// that moved past what the copy carries, or that a person has held
	// since, stays on the keep-open path, where the merge-time close
	// applies the divergence check.
	if rec.CloseFirstHeld && policy.AdoptSupersedeCloseFirst && supersederCarriesHead(rec, obs, sup) && adoptionBlocked(obs.Labels) == "" && !c.isHeld(obs.Labels) {
		return c.closeSupersededOriginalFirst(ctx, store, key, obs, policy, rec.AdoptedBy, rec.AdoptReason, rec.AdoptForcedBy, rec.AdoptDiffFence, now)
	}
	c.settleAdoptionCopyConflict(store, key, obs, rec, sup)
	return 0, nil
}

// settleAdoptionCopyConflict clears the copy-conflicting mark once GitHub
// reads the hive's copy as mergeable (the fixer's rebase took), so the
// original's row and the 085 guard stop naming the conflict.
func (c *Engine) settleAdoptionCopyConflict(store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, sup *gh.PullRequest) {
	if !rec.AdoptCopyConflicting || sup == nil || !adoptionCopyReadsMergeable(sup) {
		return
	}
	store.NoteAdoptCopyConflicting(key, false)
	c.info("stage labels: adoption copy reads mergeable again; conflict resolved", "repo", obs.Display, "pr", obs.Number, "superseded_by", sup.GetNumber(), "copy_head", sup.GetHead().GetSHA(), "mergeable_state", sup.GetMergeableState())
}

// adoptionCopyReadsMergeable is GitHub's answer on the copy: mergeable
// true, or a mergeable_state that is not "dirty"; an unknown (still
// computing) answer keeps the mark.
func adoptionCopyReadsMergeable(sup *gh.PullRequest) bool {
	if sup.Mergeable != nil {
		return sup.GetMergeable()
	}
	state := strings.ToLower(strings.TrimSpace(sup.GetMergeableState()))
	return state != "" && state != "dirty" && state != "unknown"
}

// supersederCarriesHead reports whether the merged superseder landed the
// original's current head: the adoption took that head, or the superseder's
// own head is it (the fix lane re-pushed the contributor's later commits,
// as on hivecommons/hive#14403 → #14461).
func supersederCarriesHead(rec stagelabels.Record, obs stageObservation, sup *gh.PullRequest) bool {
	if obs.HeadSHA == "" {
		return true
	}
	return rec.Adopted(obs.HeadSHA) || strings.EqualFold(sup.GetHead().GetSHA(), obs.HeadSHA)
}

// AdoptionSupersederMergedDivergedMarker opens the one note left on an
// original whose superseder merged without its latest commits.
const AdoptionSupersederMergedDivergedMarker = "<!-- hive:adopted-merged-diverged"

// closeSupersededOriginal posts the close note on the original and closes
// it, recording the supersession on the store first so a failed or refused
// close never re-posts. A close GitHub refuses (403/404: the App cannot
// close this fork PR) leaves the original open with the note and the
// record marked SupersededOpen, which drops the activity monitor row.
// An original whose only commits past the adopted head are the hive's own
// (originalMovedOnlyByHive) has not moved on, and closes like one that
// did not move.
func (c *Engine) closeSupersededOriginal(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, sup *gh.PullRequest, now time.Time) (int, error) {
	hiveOnly := false
	if !supersederCarriesHead(rec, obs, sup) {
		if rec.SupersederMergedNotedHead == obs.HeadSHA {
			return 0, nil
		}
		hiveOnly = c.originalMovedOnlyByHive(ctx, obs, rec, policy)
		if !hiveOnly {
			store.MarkSupersederMergedNoted(key, obs.HeadSHA)
			body := fmt.Sprintf("%s superseded_by=%d head=%s -->\n#%d (the hive's adoption of this PR, with @%s's commits as of `%s`) has merged, but this PR has moved on to `%s` since. Not closing it automatically: if the later commits are already covered, close this PR; otherwise rebase them on `%s` for review.",
				AdoptionSupersederMergedDivergedMarker, rec.AdoptedBy, obs.HeadSHA, rec.AdoptedBy, obs.Author, shortSHA(rec.AdoptedHead), shortSHA(obs.HeadSHA), nonEmpty(obs.BaseRef, "the base branch"))
			if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
				c.warn("stage labels: adoption diverged note failed", "repo", obs.Display, "pr", obs.Number, "superseded_by", rec.AdoptedBy, "error", err)
				return 0, err
			}
			c.warn("stage labels: adoption superseder merged but the original moved on; left open with a note", "repo", obs.Display, "pr", obs.Number, "superseded_by", rec.AdoptedBy, "adopted_head", rec.AdoptedHead, "head", obs.HeadSHA)
			return 1, nil
		}
	}
	body := fmt.Sprintf("%s\nClosing: #%d (the hive's adoption of this PR, with @%s's commits) has merged. Thank you!", adoptionCloseMarker, rec.AdoptedBy, obs.Author)
	if hiveOnly {
		body += fmt.Sprintf(" The commits on this branch after `%s` are the hive's own, so nothing here is left behind.", shortSHA(rec.AdoptedHead))
		c.info("stage labels: superseded original moved on only by the hive's own commits; closing it", "repo", obs.Display, "pr", obs.Number, "superseded_by", rec.AdoptedBy, "adopted_head", rec.AdoptedHead, "head", obs.HeadSHA)
	}
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		c.warn("stage labels: adoption close note failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	// The note is out: whatever the close below does, never post it again.
	store.MarkSuperseded(key, rec.AdoptedBy, true, now)
	if _, _, err := c.gh.PullRequests.Edit(ctx, obs.Owner, obs.Repo, obs.Number, &gh.PullRequest{State: gh.Ptr("closed")}); err != nil {
		if isGitHubStatus(err, http.StatusForbidden) || isGitHubStatus(err, http.StatusNotFound) {
			// TODO(hivecommons/hive#14589): a 403 here may be the App
			// lacking pull_requests: write on this repository, or an
			// archived/locked PR; only the former is a markUnauthorized
			// case. Route it through markUnauthorized once the cause is
			// told apart (the note already asks a person to close it).
			c.warn("stage labels: cannot close superseded PR (permission); left open with the note, tracker row dropped", "repo", obs.Display, "pr", obs.Number, "superseded_by", rec.AdoptedBy, "error", err)
			return 1, nil
		}
		c.warn("stage labels: closing adopted PR failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 1, err
	}
	store.MarkSuperseded(key, rec.AdoptedBy, false, now)
	c.info("stage labels: adopted PR closed after superseder merged", "repo", obs.Display, "pr", obs.Number, "superseded_by", rec.AdoptedBy)
	return 1, nil
}

// originalMovedOnlyByHive reports whether every commit on the superseded
// original after the adopted head was authored by this hive: GitHub links
// its author to the App bot or to one of policy.HiveAuthor's logins. Such an
// original has not moved on; the later commits are the hive's own pushes to
// its branch (projectbluefin/chairlift#787: the review fixer pushed to a
// superseded Renovate branch, and the original was then left open as
// diverged). Only the commit author counts, not the committer, so a hive
// rebase or cherry-pick of someone else's commit is never read as the
// hive's. One commit-list read, made only on this path, once per head; a
// failed or truncated read, or an adopted head missing from the list (a
// force-push), reads as moved on.
func (c *Engine) originalMovedOnlyByHive(ctx context.Context, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy) bool {
	if rec.AdoptedHead == "" || obs.HeadSHA == "" {
		return false
	}
	commits, complete, err := hgithub.ListPRRepositoryCommits(ctx, c.gh, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: superseded original commit read failed; treating it as moved on", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "error", err)
		return false
	}
	return commitsAfterHeadByHive(commits, complete, rec.AdoptedHead, obs.HeadSHA, c.transport.AppBotLogin(), policy.HiveAuthor)
}

// commitsAfterHeadByHive is originalMovedOnlyByHive's decision over the
// PR's commit list (oldest first): the list is complete and ends at head,
// adopted is in it with at least one commit after it, and every commit
// after it has a GitHub author that is appLogin or isHive's.
func commitsAfterHeadByHive(commits []*gh.RepositoryCommit, complete bool, adopted, head, appLogin string, isHive func(login string) bool) bool {
	if !complete || len(commits) == 0 || !strings.EqualFold(commits[len(commits)-1].GetSHA(), head) {
		return false
	}
	at := -1
	for i, rc := range commits {
		if strings.EqualFold(rc.GetSHA(), adopted) {
			at = i
		}
	}
	if at < 0 || at == len(commits)-1 {
		return false
	}
	app := normalizeBotLogin(appLogin)
	for _, rc := range commits[at+1:] {
		login := strings.TrimSpace(rc.GetAuthor().GetLogin())
		switch {
		case login == "":
			return false
		case app != "" && normalizeBotLogin(login) == app:
		case isHive != nil && isHive(login):
		default:
			return false
		}
	}
	return true
}

// maintainerPermTTL is how long authorRepoAccess trusts a permission
// read: one GET per (repo, author) per sweep window, not per PR per sweep.
const maintainerPermTTL = 10 * time.Minute

// maintainerPermEntry is one cached permission answer: `permission` and the
// finer `role_name`, as the API returned them.
type maintainerPermEntry struct {
	permission, role string
	at               time.Time
}

// repoMaintainerLevel reports whether a collaborator permission answer
// (`permission`, and the finer `role_name`) is admin or maintain.
func repoMaintainerLevel(permission, role string) bool {
	permission, role = strings.ToLower(strings.TrimSpace(permission)), strings.ToLower(strings.TrimSpace(role))
	return permission == "admin" || role == "admin" || role == "maintain"
}

// repoWriteLevel reports whether a collaborator permission answer is write,
// maintain or admin: someone who can push to the repository.
func repoWriteLevel(permission, role string) bool {
	permission, role = strings.ToLower(strings.TrimSpace(permission)), strings.ToLower(strings.TrimSpace(role))
	return repoMaintainerLevel(permission, role) || permission == "write" || role == "write"
}

// authorMaintainsRepo reports whether the PR author holds admin or maintain
// on the PR's repository. Adoption stands in for a contributor's relay that
// went quiet; a maintainer owns the branch and merges it themselves, so the
// hive never takes their PR over (projectbluefin/utah-packages#619, adopted
// as contributor-offline 16 minutes after its nudge and re-homed). A failed
// read is not cached and returns its error: callers defer, so the hive
// neither takes a PR over nor releases an existing adoption without
// evidence.
func (c *Engine) authorMaintainsRepo(ctx context.Context, obs stageObservation, now time.Time) (bool, error) {
	permission, role, err := c.authorRepoAccess(ctx, obs, now)
	if err != nil {
		c.warn("stage labels: could not read the author's repository permission; adoption deferred", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "error", err)
		return false, err
	}
	return repoMaintainerLevel(permission, role), nil
}

// authorRepoAccess is the PR author's permission on the PR's repository
// (`permission`, `role_name`), cached for maintainerPermTTL. A failed read
// is not cached and returns its error; the caller logs it. The cache lock
// covers map access only, never the API call.
func (c *Engine) authorRepoAccess(ctx context.Context, obs stageObservation, now time.Time) (string, string, error) {
	if c == nil || c.gh == nil || obs.Author == "" || obs.Owner == "" || obs.Repo == "" {
		return "", "", nil
	}
	if strings.HasSuffix(strings.ToLower(obs.Author), "[bot]") {
		// An App installation is never a collaborator: the permission
		// read 404s forever and would defer adoption on every sweep.
		return "", "", nil
	}
	key := strings.ToLower(obs.Owner + "/" + obs.Repo + "#" + obs.Author)
	c.maintainerPermMu.Lock()
	if e, ok := c.maintainerPerm[key]; ok && now.Sub(e.at) < maintainerPermTTL {
		c.maintainerPermMu.Unlock()
		return e.permission, e.role, nil
	}
	c.maintainerPermMu.Unlock()
	level, _, err := c.gh.Repositories.GetPermissionLevel(ctx, obs.Owner, obs.Repo, obs.Author)
	if err != nil {
		return "", "", err
	}
	entry := maintainerPermEntry{permission: level.GetPermission(), role: level.GetRoleName(), at: now}
	c.maintainerPermMu.Lock()
	if c.maintainerPerm == nil {
		c.maintainerPerm = map[string]maintainerPermEntry{}
	}
	for k, e := range c.maintainerPerm {
		if now.Sub(e.at) >= maintainerPermTTL {
			delete(c.maintainerPerm, k)
		}
	}
	c.maintainerPerm[key] = entry
	c.maintainerPermMu.Unlock()
	return entry.permission, entry.role, nil
}

// personAuthored: the PR was pushed by a person — author/human, or one of
// this hive's owners — rather than by a clanker or a registered contributor
// relay. Such a PR is never adopted on the hive's own initiative
// (hivecommons/hive#15202); only an operator's explicit Adopt now takes it
// over. A PR one of the repository's own workflows opened under an owner's
// PAT is not the owner's: nobody pushes to it by hand (hivecommons/hive#17450).
func personAuthored(obs stageObservation, policy StageLabelPolicy) bool {
	if obs.AuthorKind == authorkind.Human {
		return true
	}
	if authorkind.WorkflowRun(obs.Body, obs.URL) {
		return false
	}
	return policy.OwnerAuthor != nil && obs.Author != "" && policy.OwnerAuthor(obs.Author)
}

// markPersonAdoptionRefusalLogged records that the person-authored adoption
// refusal was logged for this PR head, due reason and request, and reports
// whether this is the first report. The refusal itself runs every sweep;
// only its log line is kept to once per head, in the sweep memory the
// one-shot lane engines share (projectbluefin/utah-packages#925 logged the
// same head about once a minute).
func (c *Engine) markPersonAdoptionRefusalLogged(obs stageObservation, reason string, requested bool, now time.Time) bool {
	key := c.evaluatedHeadKey(obs.Owner, obs.Repo, obs.Number) + "@" + strings.ToLower(obs.HeadSHA) + "#adopt-refused-person@" + reason + "@requested=" + strconv.FormatBool(requested)
	return c.memory().markHoldLogged(key, now)
}

// markAdoptionAwaitingBaseRedLogged records that an automatic adoption
// deferred for the unpublished base-red memory was logged for this PR head
// and due reason, and reports whether this is the first report.
func (c *Engine) markAdoptionAwaitingBaseRedLogged(obs stageObservation, reason string, now time.Time) bool {
	key := c.evaluatedHeadKey(obs.Owner, obs.Repo, obs.Number) + "@" + strings.ToLower(obs.HeadSHA) + "#adopt-awaiting-base-red@" + reason
	return c.memory().markHoldLogged(key, now)
}

// maintainerPolicy resolves the policy's maintainer rule ("" = adopt).
func (p StageLabelPolicy) maintainerPolicy() string {
	switch strings.ToLower(strings.TrimSpace(p.AdoptionMaintainerPolicy)) {
	case config.AdoptionMaintainerPolicyAsk:
		return config.AdoptionMaintainerPolicyAsk
	case config.AdoptionMaintainerPolicyNever:
		return config.AdoptionMaintainerPolicyNever
	}
	return config.AdoptionMaintainerPolicyAdopt
}

// maintainerHoldsAdoption applies governor.labels.stage.adoption.maintainer_policy
// to an adoption that is due (hivecommons/hive#14524). adopt: the author's
// role is not read and never holds (a clanker PR whose hive disconnected
// is adoptable whoever its author is). never: a maintainer's PR is held
// outright. ask: held until a person asks for it — the owner's Adopt
// (the adoption/supersede request label, `requested`) lifts the hold — or
// until the question went unanswered (askWentUnanswered).
// deferred is true when the role could not be read; the caller then
// neither adopts nor records anything.
func (c *Engine) maintainerHoldsAdoption(ctx context.Context, obs stageObservation, policy StageLabelPolicy, requested bool, now time.Time) (held, deferred bool) {
	switch policy.maintainerPolicy() {
	case config.AdoptionMaintainerPolicyAdopt:
		return false, false
	case config.AdoptionMaintainerPolicyAsk:
		if requested {
			return false, false
		}
	}
	maintainer, err := c.authorMaintainsRepo(ctx, obs, now)
	if err != nil {
		return false, true
	}
	return maintainer, false
}

// askWentUnanswered reports a maintainer's PR whose maintainer_policy: ask
// question stood on this head for its whole wait with no answer: ask means
// "tell me first", not "wait for me forever", so the hive adopts it as it
// would any contributor's (hivecommons/hive#27329).
func (c *Engine) askWentUnanswered(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, presence ContributorPresence, hasPresence bool, now time.Time) bool {
	if policy.maintainerPolicy() != config.AdoptionMaintainerPolicyAsk {
		return false
	}
	at, ok := AskTakeoverAt(rec, obs.HeadSHA, policy.AdoptionClock(), presence, hasPresence)
	if !ok || now.Before(at) {
		return false
	}
	c.info("stage labels: the owner did not answer whether to adopt a maintainer's PR; adopting", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "asked_at", rec.AdoptAskedAt)
	return true
}

// maintainerReleasesAdoption is the settle-side twin: only under
// maintainer_policy: never does an existing adoption of a maintainer's PR
// get released (or a re-home refused). Under adopt and ask the adoption
// stands — under ask a person decided it, or was asked and did not answer.
func (c *Engine) maintainerReleasesAdoption(ctx context.Context, obs stageObservation, policy StageLabelPolicy, now time.Time) (maintainer, deferred bool) {
	if policy.maintainerPolicy() != config.AdoptionMaintainerPolicyNever {
		return false, false
	}
	m, err := c.authorMaintainsRepo(ctx, obs, now)
	if err != nil {
		return false, true
	}
	return m, false
}

// AdoptionMaintainerSupersederMarker is stamped on the note that closes the
// hive's superseding PR when the original turns out to be a maintainer's.
const AdoptionMaintainerSupersederMarker = "<!-- hive:adoption-maintainer-superseder -->"

// releaseMaintainerAdoption hands a maintainer's PR back. A still-open hive
// superseder is closed with a note first, so the release never leaves an
// untracked hive duplicate of the maintainer's PR mergeable; if that close
// fails the record (and its AdoptedBy) is kept and the next pass retries.
// Returns the number of comments posted.
func (c *Engine) releaseMaintainerAdoption(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, superseding int) (int, error) {
	comments := 0
	if superseding > 0 {
		n, err := c.closeMaintainerSuperseder(ctx, obs, superseding)
		comments += n
		if err != nil {
			return comments, err
		}
	}
	store.ClearAdoption(key)
	return comments, nil
}

// closeMaintainerSuperseder closes the hive's still-open superseding PR with
// a note pointing back at the maintainer's original; a merged or
// already-closed superseder is left alone. Returns the comments posted.
func (c *Engine) closeMaintainerSuperseder(ctx context.Context, obs stageObservation, superseding int) (int, error) {
	sup, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, superseding)
	if err != nil {
		c.warn("stage labels: maintainer adoption superseder lookup failed", "repo", obs.Display, "pr", obs.Number, "superseded_by", superseding, "error", err)
		return 0, err
	}
	if sup.GetMerged() || strings.EqualFold(sup.GetState(), "closed") {
		return 0, nil
	}
	body := fmt.Sprintf("%s\nClosing: #%d is a repository maintainer's PR, which the hive does not take over. Fixes and merge stay with @%s there.", AdoptionMaintainerSupersederMarker, obs.Number, obs.Author)
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, superseding, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		c.warn("stage labels: maintainer adoption superseder note failed", "repo", obs.Display, "pr", obs.Number, "superseded_by", superseding, "error", err)
		return 0, err
	}
	if _, _, err := c.gh.PullRequests.Edit(ctx, obs.Owner, obs.Repo, superseding, &gh.PullRequest{State: gh.Ptr("closed")}); err != nil {
		c.warn("stage labels: closing maintainer adoption superseder failed", "repo", obs.Display, "pr", obs.Number, "superseded_by", superseding, "error", err)
		return 1, err
	}
	c.info("stage labels: closed superseder of maintainer PR", "repo", obs.Display, "pr", obs.Number, "superseded_by", superseding)
	return 1, nil
}

// adoptStallForkRehomeRefused is the adoption-stalled suffix for a fork PR
// the hive would not move into the base repository.
const adoptStallForkRehomeRefused = stagelabels.AdoptBlockedForkRehomeRefused

// adoptionFromFork reports whether the PR's head is outside the base
// repository, or unknown (a deleted fork), which is treated the same.
// Superseding such a PR pushes its commits to a hive branch inside the base
// repository, where a pull_request run is a same-repository run: secrets,
// write tokens, and none of the repository's fork-only guards. Unreviewed
// fork code then runs as trusted (projectbluefin/utah-packages#609, re-homed
// as #626, published and signed a canary image), so the hive never does it;
// an in-place adoption on the fork's own branch stays a fork run.
func adoptionFromFork(obs stageObservation) bool {
	return !strings.EqualFold(strings.TrimSpace(obs.HeadRepo), obs.Owner+"/"+obs.Repo)
}

// personPRGuardRefusesInPlace reports whether the person's-PR push guard
// (src/crux/proxy/push_person_pr.go and pkg/github person_pr_head.go,
// hivecommons/hive#19545) would refuse a hive lane's push to the PR's head
// branch: the PR was opened by an account that is not one of the hive's
// own and does not carry merge-method/merge. An in-place adoption is not
// an exemption, so such a PR adopted in place could never take the
// fixer's push (hivecommons/hive#23636). It is a variable only so this
// package's older in-place adoption tests, whose fixtures predate the
// rule, can run without it; the rule's own tests restore it.
var personPRGuardRefusesInPlace = func(obs stageObservation, policy StageLabelPolicy, appLogin string) bool {
	return !hiveAuthoredPR(obs, policy, appLogin) && !stagelabels.HasMergeCommitLabel(obs.Labels)
}

// canPushToPRBranch reports whether the App can push to the PR's head: a
// head in the base repo always; a fork head only with "allow edits by
// maintainers", which the list payload omits, so one GET resolves it.
func (c *Engine) canPushToPRBranch(ctx context.Context, obs stageObservation) bool {
	return c.canPushToPRBranchFor(ctx, obs, false, false)
}

// canAdoptInPlace is canPushToPRBranch for the adoption decision: a fork
// head that canPushToPRBranch refuses only because the base changed a
// workflow file since the merge-base is still adoptable in place when its
// fix needs no base sync (forkBaseSyncNeeded). The fixer then pushes its
// commit on top of the existing head and leaves the base alone; no workflow
// change from the base reaches the fork, so GitHub accepts the App's push
// (projectbluefin/media-writer#83, hivecommons/hive#22751). headEditsWorkflows
// (the PR's own diff touches .github/workflows/, or it is unreadable) keeps
// the refusal: the fix would likely touch them too.
func (c *Engine) canAdoptInPlace(ctx context.Context, obs stageObservation, headEditsWorkflows bool) bool {
	return c.canPushToPRBranchFor(ctx, obs, true, headEditsWorkflows)
}

// forkAllowsMaintainerEdits is the editability guard on an operator's adopt
// of a fork PR: only a fork whose author allowed maintainer edits may be
// superseded into a hive copy. The list payload omits the flag, so one GET
// resolves it; a read failure counts as no and the supersede is refused.
func (c *Engine) forkAllowsMaintainerEdits(ctx context.Context, obs stageObservation) bool {
	if obs.HeadRepo == "" {
		return false
	}
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: operator adopt could not read maintainer_can_modify; refusing the fork", "repo", obs.Display, "pr", obs.Number, "error", err)
		return false
	}
	return pr.GetMaintainerCanModify()
}

// forkRehomeSupersedeEligible reports whether a fork PR the hive declined
// to re-home may be taken over through the hive's existing supersede path
// on its own, instead of waiting on a person. The refusal exists because
// the work cannot be finished on the fork's own branch; once the author's
// relay is gone nobody can finish it there, so the one route left is the
// hive's copy on hive/adopt-<n>. Every guard that made a person necessary
// is re-read here, and again by supersedeAdoptedPR before any ref moves:
//
//   - adoption must be on for this hive (policy.Adoption);
//   - the diff must not publish a fenced-file change (a workflow / action
//     edit needs the `workflows` permission the App lacks, and a copy is
//     published upstream, where boundary rules and golden pins would ride
//     it), and the
//     file evidence must be readable. The fence is returned so the caller
//     can record it: the copy must carry the fence and the 085 row reads it;
//   - the fork must allow maintainer edits (the author let the hive carry
//     the head; a locked fork keeps its human route);
//   - no sentinel alert, hold (a `hold`-class label, a configured hold or a
//     per-hive `hive-pause/<id>` pause), fork-guarded check or reviewer
//     hand-off to a person may stand on the head.
//
// The author's turn is the caller's: escalateUnadoptableFork asks this only
// once the head has waited out its dwell or its relay is away, so an author
// still able to push keeps the PR.
//
// judged is false when the fence could not read this head (it moved, or its
// file evidence is unreadable): the returned fence is then meaningless and
// the caller records nothing. When judged is true the fence is the head's
// own verdict, "" for a clean diff, and the caller records it either way so
// a clean head clears the fence an earlier head tripped.
func (c *Engine) forkRehomeSupersedeEligible(ctx context.Context, obs stageObservation, policy StageLabelPolicy) (fence string, judged, eligible bool) {
	if !policy.Adoption || !adoptionFromFork(obs) || obs.HeadSHA == "" {
		return "", false, false
	}
	fence, err := c.adoptionDiffRefusal(ctx, obs)
	if err != nil || adoptionFenceDefers(fence) {
		return "", false, false
	}
	if fence == contributorLaneReasonWorkflowPath {
		return fence, true, false
	}
	if adoptionBlocked(obs.Labels) != "" || c.isHeld(obs.Labels) || c.sentinelLabelPresent(obs.Labels) || obs.Detail.SentinelAlert {
		return fence, true, false
	}
	if verdictNeedsHuman(obs.Detail) || adoptionForkGuardOnly(obs) {
		return fence, true, false
	}
	if !c.forkAllowsMaintainerEdits(ctx, obs) {
		return fence, true, false
	}
	return fence, true, true
}

// forkSupersedeAllowed is the one gate supersedeAdoptedPR reads before it
// copies a fork head into the base repository: an operator's adopt of an
// editable fork (hivecommons/hive#24311), or the automatic takeover of a
// fork the hive declined to re-home (AdoptReasonForkRefusedRehome) and the
// delegate's unattended adopt-now after the grace elapsed
// (AdoptReasonGraceForced) while forkRehomeSupersedeEligible still holds.
// The eligibility is re-read here, not trusted from the caller, so a head
// that grew a workflow change, a sentinel alert, a pause or a lock between
// the two reads is still refused.
func (c *Engine) forkSupersedeAllowed(ctx context.Context, obs stageObservation, policy StageLabelPolicy, reason string) bool {
	if reason == AdoptReasonForkRefusedRehome || reason == AdoptReasonGraceForced {
		_, _, ok := c.forkRehomeSupersedeEligible(ctx, obs, policy)
		return ok
	}
	return operatorAdoptRequest(reason) && c.forkAllowsMaintainerEdits(ctx, obs)
}

func (c *Engine) canPushToPRBranchFor(ctx context.Context, obs stageObservation, staleForkOK, headEditsWorkflows bool) bool {
	if obs.HeadRepo == "" {
		return false
	}
	sameRepo := strings.EqualFold(obs.HeadRepo, obs.Owner+"/"+obs.Repo)
	baseSyncBlocked := c.baseSyncTouchesWorkflows(ctx, obs, sameRepo)
	if baseSyncBlocked && (sameRepo || !staleForkOK || headEditsWorkflows) {
		return false
	}
	if sameRepo {
		return true
	}
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: adoption could not read maintainer_can_modify; superseding", "repo", obs.Display, "pr", obs.Number, "error", err)
		return false
	}
	if !pr.GetMaintainerCanModify() {
		return false
	}
	if baseSyncBlocked {
		if why := c.forkBaseSyncNeeded(obs, pr); why != "" {
			c.info("stage labels: fork PR needs a base sync the App cannot push; not adopting in place", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "needs", why)
			return false
		}
		c.info("stage labels: adopting fork PR in place without syncing the base; the fix goes on the existing head", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "head_repo", obs.HeadRepo)
	}
	return true
}

// forkBaseSyncNeeded names why a fork PR's fix would need its branch
// brought up to date with the base first, or "" when a fix pushed on top of
// the existing head is enough: the repository does not require a current
// base (the merge queue, if any, tests the merged result), GitHub reads the
// PR as mergeable, nothing reports a conflict, and no check is red on the
// head (a red check may be one the base has since fixed, which only a base
// sync brings in). An unknown mergeability counts as needing one.
func (c *Engine) forkBaseSyncNeeded(obs stageObservation, pr *gh.PullRequest) string {
	switch {
	case c.requireCurrentBaseFor(obs.Owner + "/" + obs.Repo):
		return "require-current-base"
	case pr.Mergeable == nil:
		return "mergeable-unknown"
	case !pr.GetMergeable():
		return "conflicting"
	case strings.EqualFold(pr.GetMergeableState(), "dirty"), strings.EqualFold(pr.GetMergeableState(), "behind"):
		return "mergeable-state-" + strings.ToLower(pr.GetMergeableState())
	case obs.Reason == autoMergeReasonForkWorkflowUpdate, obs.LaneReason == autoMergeReasonForkWorkflowUpdate,
		obs.Reason == "behind", obs.LaneReason == "behind":
		// A merge-queue base never reports mergeable_state "behind"
		// (requireCurrentBaseFor is false), so the case above never fires
		// here. The lane reason is the only signal that the fix this PR
		// needs *is* the base sync: GitHub already refused to push it
		// (fork-workflow-update), or the contributor lane's own queue-aware
		// check already read the head as behind. Adopting in place cannot
		// finish either (hivecommons/hive#22988).
		return "lane-needs-base-sync"
	case supersedeHeadConflicts(obs):
		return "conflicting"
	case obs.Detail.RedCheck(obs.HeadSHA) != "",
		strings.HasPrefix(obs.Reason, "required-check-failing:"), strings.HasPrefix(obs.Reason, "check-failing:"),
		strings.HasPrefix(obs.LaneReason, "required-check-failing:"), strings.HasPrefix(obs.LaneReason, "check-failing:"):
		return "red-check"
	}
	return ""
}

// pushAccessLost reports only a confirmed denial on a fork. Unlike the
// conservative adopt-time mode choice, a recurring sweep must not supersede
// a live adoption on an API error or unrelated base-side workflow drift.
func (c *Engine) pushAccessLost(ctx context.Context, obs stageObservation) bool {
	if obs.HeadRepo == "" || strings.EqualFold(obs.HeadRepo, obs.Owner+"/"+obs.Repo) {
		return false
	}
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: could not read maintainer_can_modify; keeping in-place adoption this sweep", "repo", obs.Display, "pr", obs.Number, "error", err)
		return false
	}
	return pr.MaintainerCanModify != nil && !pr.GetMaintainerCanModify()
}

// baseSyncTouchesWorkflows reports whether the base has moved past a change
// under .github/workflows/ since the PR's merge-base that the hive cannot
// push into the PR's branch, so in-place adoption would be a dead end
// (#12865). GitHub refuses an App push that creates or updates a workflow
// file without the `workflows` grant (#6985). #12865 applied this to every
// head because the App had no such grant then. Its premise has changed for
// a branch of the base repository: an installation can grant `workflows:
// write` (#14664), and pr_merge_state.go fences only forks. On a
// contributor's fork no grant on the base repository helps, because the
// fork is not part of the installation (projectbluefin/testsuite#1037). So
// a sameRepo head supersedes only when the fallback fixer, which rebases
// and fixes an adopted head (hgithub.FallbackFixAgent), cannot push
// workflow files itself: its tier lacks the Workflows permission or the
// installation's grant is missing or unknown
// (hgithub.Client.AgentWorkflowsPushable). The governor's update-branch
// would need only the grant, but a conflicting head is the fixer's to push.
// A compare failure counts as touching: a superseding PR is always
// deliverable.
func (c *Engine) baseSyncTouchesWorkflows(ctx context.Context, obs stageObservation, sameRepo bool) bool {
	file, err := c.baseSyncWorkflowFile(ctx, obs)
	if err != nil {
		c.warn("stage labels: adoption could not compare head to base for workflow changes; superseding", "repo", obs.Display, "pr", obs.Number, "error", err)
		return true
	}
	if file == "" {
		return false
	}
	if sameRepo && c.fixerPushesWorkflows(ctx) {
		c.info("stage labels: base-sync touches .github/workflows/ and the fixer can push it; keeping the PR's own branch", "repo", obs.Display, "pr", obs.Number, "file", file, "fixer", hgithub.FallbackFixAgent)
		return false
	}
	c.info("stage labels: base-sync touches .github/workflows/ which the App cannot push; superseding", "repo", obs.Display, "pr", obs.Number, "file", file, "same_repo", sameRepo)
	return true
}

// agentWorkflowsPushableTransport is the optional transport hook that
// reports whether an agent's own pushes may touch .github/workflows/**: its
// tier asks for the Workflows permission and the App installation grants
// `workflows: write` (hgithub.Client.AgentWorkflowsPushable). Unknown reads
// false.
type agentWorkflowsPushableTransport interface {
	AgentWorkflowsPushable(ctx context.Context, agent string) bool
}

// fixerPushesWorkflows reports whether the fallback fixer that works an
// adopted head can push workflow files, false when the transport cannot say.
func (c *Engine) fixerPushesWorkflows(ctx context.Context) bool {
	t, ok := c.transport.(agentWorkflowsPushableTransport)
	return ok && t.AgentWorkflowsPushable(ctx, hgithub.FallbackFixAgent)
}

// baseSyncWorkflowFile returns the first file under .github/workflows/ that
// the base changed since the PR's merge-base (compare head...base lists
// only the base side), or "" when there is none or the PR's head or base is
// unknown.
func (c *Engine) baseSyncWorkflowFile(ctx context.Context, obs stageObservation) (string, error) {
	if obs.HeadSHA == "" || obs.BaseRef == "" {
		return "", nil
	}
	opts := &gh.ListOptions{PerPage: 300}
	for {
		cmp, resp, err := c.gh.Repositories.CompareCommits(ctx, obs.Owner, obs.Repo, obs.HeadSHA, obs.BaseRef, opts)
		if err != nil {
			return "", err
		}
		for _, f := range cmp.Files {
			if strings.HasPrefix(f.GetFilename(), ".github/workflows/") {
				return f.GetFilename(), nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return "", nil
		}
		opts.Page = resp.NextPage
	}
}

// settleInPlaceAdoption handles a head change on an in-place-adopted PR with a
// fail-closed attribution rule. The hive keeps ownership only when the new
// commit carries GitHub-controlled evidence linking it to the App bot; the
// stage store remembers heads that already passed that check so a re-observed
// SHA is not re-fetched, but it is not a separate evidence source. Forgeable
// git author/committer names and emails never count. If the commit lookup
// fails, the pusher is unknown and the hive keeps adoption to avoid bounce
// loops. The first deploy after this rule also keeps adoption until this repo
// has recorded any App-linked head; after that, missing hive evidence means
// the contributor is back, so the hive yields once and the ordinary 072 flow
// re-arms — unless the head was pushed by someone other than the author who
// may take the PR over (adoptionTakeoverPusher): then the adoption stands.
// Returns the number of comments posted.
func (c *Engine) settleInPlaceAdoption(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, prev stagelabels.Record, policy StageLabelPolicy, now time.Time) (int, error) {
	if mistakenInPlaceAdoption(prev, obs, policy) {
		return c.giveBackAdoption(ctx, store, key, obs, prev, now)
	}
	if prev.AdoptedInPlace() {
		if maintainer, deferred := c.maintainerReleasesAdoption(ctx, obs, policy, now); deferred {
			// No evidence either way: keep the adoption as it is.
			return 0, nil
		} else if maintainer {
			// maintainer_policy: never — taken over before the rule, or
			// before the author's permission was raised: hand the PR back
			// rather than keep or re-home it.
			c.info("stage labels: in-place adoption of a repository maintainer's PR released", "repo", obs.Display, "pr", obs.Number, "author", obs.Author)
			return c.releaseMaintainerAdoption(ctx, store, key, obs, prev.AdoptedBy)
		}
	}
	if !prev.AdoptedInPlace() || obs.HeadSHA == "" || obs.HeadSHA == prev.AdoptedHead {
		return 0, nil
	}
	if prev.YieldedHead == obs.HeadSHA {
		return 0, nil
	}
	if prev.HivePushedHead(obs.HeadSHA) {
		c.info("stage labels: adopted PR advanced by recorded hive push", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA)
		return c.checkAdoptedPushIntent(ctx, store, key, obs, prev)
	}
	app := c.transport.AppBotLogin()
	commit, _, err := c.gh.Repositories.GetCommit(ctx, obs.Owner, obs.Repo, obs.HeadSHA, nil)
	if err != nil {
		// Unknown pusher: keep the adoption rather than bounce the PR.
		c.warn("stage labels: adopted head changed; pusher unknown, keeping adoption", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "error", err)
		store.MarkAdoptedHead(key, obs.HeadSHA)
		return 0, nil
	}
	if commitByApp(commit, app) {
		store.MarkHivePushedHead(key, obs.HeadSHA)
		c.info("stage labels: adopted PR advanced by the hive", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "pusher", commitIdentity(commit))
		return c.checkAdoptedPushIntent(ctx, store, key, obs, prev)
	}
	if !policy.AdoptionStrictAttribution {
		store.MarkAdoptedHead(key, obs.HeadSHA)
		c.warn("stage labels: adopted head changed without hive evidence; strict attribution disabled, keeping adoption", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "pusher", commitIdentity(commit))
		return 0, nil
	}
	if !store.HasHivePushEvidence(obs.Owner + "/" + obs.Repo) {
		store.MarkAdoptedHead(key, obs.HeadSHA)
		c.warn("stage labels: adopted head changed without hive evidence; no repo evidence recorded yet, keeping adoption", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "pusher", commitIdentity(commit))
		return 0, nil
	}
	if pusher, deferred := c.adoptionTakeoverPusher(ctx, obs, commit); deferred {
		// Pusher's role unknown: keep the adoption, re-read next sweep.
		return 0, nil
	} else if pusher != "" {
		store.MarkAdoptedHead(key, obs.HeadSHA)
		c.info("stage labels: adopted head pushed by a maintainer or App, not the author; keeping adoption", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "pusher", pusher)
		return 0, nil
	}
	store.MarkYielded(key, obs.HeadSHA)
	c.info("stage labels: head changed without hive push evidence; yielding", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "pusher", commitIdentity(commit))
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(AdoptionYieldComment(obs))}); err != nil {
		c.warn("stage labels: adoption yield note failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	return 1, nil
}

// mistakenInPlaceAdoption reports whether prev is an automatic in-place
// adoption that the hive would not make now (hivecommons/hive#25037): the
// head is still the one it was adopted at, nobody has pushed to it since, and
// the PR reads as a person's again. That happens when the hub's access list
// was briefly short (hivecommons/hive#25018), so an owner's PR looked like a
// clanker's. An operator's Adopt now or adoption request is a decision, not
// a mistake, and is never given back.
func mistakenInPlaceAdoption(prev stagelabels.Record, obs stageObservation, policy StageLabelPolicy) bool {
	if !prev.AdoptedInPlace() || prev.AdoptedBy > 0 || operatorAdoptRequest(prev.AdoptReason) {
		return false
	}
	if obs.HeadSHA == "" || obs.HeadSHA != prev.AdoptedHead || len(prev.HivePushedHeads) > 0 {
		return false
	}
	return personAuthored(obs, policy)
}

// AdoptionGivenBackMarker opens the note posted when the hive returns a PR
// it adopted by mistake.
const AdoptionGivenBackMarker = "<!-- hive:adoption-given-back"

// AdoptionGivenBackComment is that note.
func AdoptionGivenBackComment(obs stageObservation) string {
	return fmt.Sprintf("%s head=%s -->\n@%s the hive adopted this PR automatically, but it is your PR and should not have been taken over. The hive has handed it back to you (`%s` is lifted), removed the abandoned-PR mark this adoption added to your profile, and will not push to it. Nothing on the branch changed.",
		AdoptionGivenBackMarker, obs.HeadSHA, obs.Author, stagelabels.AdoptedByHive.Label())
}

// AdoptionGivenBackPosted reports whether comments already carry the
// given-back note for head, so a repeat of the same mistake does not post it
// twice.
func AdoptionGivenBackPosted(comments []*gh.IssueComment, head string) bool {
	prefix := AdoptionGivenBackMarker + " head=" + head + " "
	for _, c := range comments {
		if c != nil && strings.HasPrefix(strings.TrimSpace(c.GetBody()), prefix) {
			return true
		}
	}
	return false
}

// giveBackAdoption undoes a mistaken in-place adoption: the PR gets one note
// (unless an earlier give-back at this head already left it), then the
// adoption record is cleared so the lane derives the stage the PR came from,
// and the abandon report is taken back. The note comes first: a failed
// comment returns the error with the adoption intact, so the next pass
// recognises the mistake again and retries rather than handing the PR back
// without telling its author. Returns the comments posted.
func (c *Engine) giveBackAdoption(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, prev stagelabels.Record, now time.Time) (int, error) {
	c.info("stage labels: giving back an adoption of a person's PR", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", prev.AdoptReason)
	existing, err := c.listIssueComments(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: adoption given-back note check failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	posted := 0
	// AdoptionGivenBackMarker makes the post idempotent per head: the check
	// above finds an earlier note, so a repeat of the mistake stays quiet.
	if !AdoptionGivenBackPosted(existing, obs.HeadSHA) {
		if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(AdoptionGivenBackComment(obs))}); err != nil {
			c.warn("stage labels: adoption given-back note failed", "repo", obs.Display, "pr", obs.Number, "marker", AdoptionGivenBackMarker, "error", err)
			return 0, err
		}
		posted = 1
	}
	store.ClearAdoption(key)
	c.revokeContributorAbandon(ctx, obs, prev.AdoptReason, now)
	return posted, nil
}

// adoptionTakeoverPusher returns the GitHub login that pushed an adopted
// head when it is not the PR's author and its push does not mean the author
// is back: an App bot (another hive, a CI bot) or a person with write or
// higher on the base repo. A maintainer rebasing or fixing an offline
// contributor's PR was read as the contributor returning, so the hive
// handed the PR back to the absent author and nudged them
// (projectbluefin/utah#919, projectbluefin/utah-packages#804, #812, #822).
// "" keeps the yield: the author, an unlinked identity, or a read-only
// third party. deferred is true when the pusher's permission could not be
// read.
func (c *Engine) adoptionTakeoverPusher(ctx context.Context, obs stageObservation, commit *gh.RepositoryCommit) (login string, deferred bool) {
	pusher := commitPusher(commit)
	login = strings.TrimSpace(pusher.GetLogin())
	if login == "" || normalizeBotLogin(login) == normalizeBotLogin(obs.Author) {
		return "", false
	}
	if strings.EqualFold(pusher.GetType(), "Bot") || strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return login, false
	}
	perm, err := c.authorRepoPermission(ctx, obs.Owner, obs.Repo, login)
	if err != nil {
		c.warn("stage labels: could not read the pusher's repository permission; keeping adoption this sweep", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "pusher", login, "error", err)
		return "", true
	}
	if !perm.Allowed {
		return "", false
	}
	return login, false
}

// commitPusher is the GitHub account closest to the push: the committer
// (a maintainer's rebase keeps the contributor as author), or the author
// when GitHub itself committed (web-flow: web edits, Update branch) or the
// committer is not linked to an account. nil when neither is linked.
func commitPusher(commit *gh.RepositoryCommit) *gh.User {
	if u := commit.GetCommitter(); u.GetLogin() != "" && !strings.EqualFold(u.GetLogin(), "web-flow") {
		return u
	}
	if u := commit.GetAuthor(); u.GetLogin() != "" {
		return u
	}
	return nil
}

// commitIdentity renders the commit's pusher for logs: the GitHub login when
// linked, else the git author name/email.
func commitIdentity(commit *gh.RepositoryCommit) string {
	if commit == nil {
		return ""
	}
	if l := commit.GetAuthor().GetLogin(); l != "" {
		return l
	}
	if l := commit.GetCommitter().GetLogin(); l != "" {
		return l
	}
	if c := commit.GetCommit(); c != nil {
		if a := c.GetAuthor(); a != nil {
			if name := strings.TrimSpace(a.GetName()); name != "" {
				return name
			}
			return strings.TrimSpace(a.GetEmail())
		}
	}
	return ""
}

// commitByApp reports whether GitHub linked the commit to the App's bot login.
// A verified signature is useful only with that GitHub-controlled linkage; git
// names/emails and unsigned linked contributor commits never establish hive
// ownership.
func commitByApp(commit *gh.RepositoryCommit, login string) bool {
	if commit == nil || login == "" {
		return false
	}
	if commitByLogin(commit, login) {
		return true
	}
	if v := commit.GetCommit().GetVerification(); v != nil && v.GetVerified() {
		return commitByLogin(commit, login)
	}
	return false
}

// commitByLogin reports whether the commit's GitHub author or committer is
// login ([bot] suffix tolerated).
func commitByLogin(commit *gh.RepositoryCommit, login string) bool {
	if commit == nil {
		return false
	}
	want := normalizeBotLogin(login)
	if want == "" {
		return false
	}
	return normalizeBotLogin(commit.GetAuthor().GetLogin()) == want || normalizeBotLogin(commit.GetCommitter().GetLogin()) == want
}

func normalizeBotLogin(login string) string {
	login = strings.ToLower(strings.TrimSpace(login))
	return strings.TrimSuffix(login, "[bot]")
}

// Escaping stage 074 (hivecommons/hive#12858).
//
// An in-place adoption hands the PR's own branch to the hive's CI-repair
// lane. Two things that lane never does left adopted PRs pinned at 074 with
// nothing working them: it cannot deliver a commit the squash merge will
// accept when the PR's author is a person (the hive signs as the App, the
// squash lands as the author, and the sign-off gate strips the fix), and it
// does not act on a review-swarm finding on a green head. Both convert the
// adoption to a supersession — the hive's own PR carries the contributor's
// commits and the finding, and the hive's normal review-fix route finishes
// it. Whatever is left sitting at the adopted head past the 074 dwell with
// CI not running and a real blocker named is handed to a person as stage
// 085 with the exact lane reason, noted once per head, so the dashboard
// shows it instead of a silent 074. An optional check going red is not a
// blocker (the merge gate ignores it; hivecommons/hive#13040), and the
// escalation is re-evaluated every sweep: when the reason clears the PR
// drops back to 074 and the lane carries on.

// adoptionEscape is what escapeStalledAdoption decided for one sweep.
type adoptionEscape struct {
	// Escalated means the PR is a stage-085 item for Reason, not a 074 one.
	Escalated bool
	Reason    string
	// AuthorsTurn means a person returned this head to its author and the
	// hive cannot push it (a fork it declined to re-home): the author's
	// 071/072 stands over the 074 pin until the 072 dwell from the
	// decision ends (adoptionDecisionOnHead).
	AuthorsTurn bool
	// Released means a person's decision on the head cleared the
	// escalation recorded for it this sweep: callers re-read the record.
	Released bool
	// Adopted means a fork PR the hive had declined to re-home was taken
	// over through the supersede path this sweep (AdoptReasonForkRefusedRehome):
	// the hive's copy is live, so the original is 074 work, not a person's.
	Adopted bool
}

// adoptionDecisionOnHead is the person's return of obs's head to work, a
// recorded `/hive decision <direction>` (dashboard direction, delegated
// decision) or a hand-placed return label on exactly this head, made after
// the hive last took the PR over (rec.AdoptedAt: every adoption and every
// supersede attempt, the fork re-home refusal included, stamps it first).
// A direction given before the takeover was answered by the takeover
// itself, so it never suppresses the escalation the takeover leads to. A
// bare approval is not a return and a GitHub review is not a routing
// decision: both keep the head's own stall clock. The adoption stall
// re-measures from the decision's time, so the decision itself never reads
// as the stall that parked the PR.
func (c *Engine) adoptionDecisionOnHead(obs stageObservation, rec stagelabels.Record) (review.HumanChangeRequest, bool) {
	if c == nil || c.humanChangeRequests == nil || obs.HeadSHA == "" {
		return review.HumanChangeRequest{}, false
	}
	req, ok := review.DecisionAnswerFor(c.humanChangeRequests, obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	if !ok || req.RecordedAt.IsZero() || req.IsApproval() || (req.Source != review.HumanChangeRequestSourceDecision && req.Source != review.HumanChangeRequestSourceStageLabel) {
		return review.HumanChangeRequest{}, false
	}
	if !req.RecordedAt.After(rec.AdoptedAt) {
		return review.HumanChangeRequest{}, false
	}
	return req, true
}

// adoptionDecisionHolds reports whether a person's return at decidedAt is
// still inside the 072 dwell at now: the author's turn it gave is not a
// stall yet. A zero or negative dwell holds, as escalateUnadoptableFork
// reads it: a 072 that never stalls never hands the head back to a person.
func adoptionDecisionHolds(decidedAt time.Time, policy StageLabelPolicy, now time.Time) bool {
	if decidedAt.IsZero() {
		return false
	}
	wait := stagelabels.Dwell(stagelabels.ReturnedToContributor, policy.Dwell)
	return wait <= 0 || now.Sub(decidedAt) < wait
}

// AdoptionDecisionLapsedMarker opens the note posted when a person's return
// of an escalated adopted head had its full dwell with nothing pushed and
// the same stall parks the PR again: the escalation note on that head
// already explained the stall, so without this one the PR reads as if the
// decision had never been seen.
const AdoptionDecisionLapsedMarker = "<!-- hive:adoption-decision-lapsed"

// adoptionDecisionLapsedComment is that note. It names the person without a
// mention: the maintainer is the one asked to look, not pinged twice.
func adoptionDecisionLapsedComment(obs stageObservation, reason string, decision review.HumanChangeRequest, waited time.Duration) string {
	var b strings.Builder
	b.WriteString(adoptionDecisionLapsedLine(obs, reason, decision, waited))
	fmt.Fprintf(&b, "\n\nMoving to `%s` so a person decides again: the hive is not waiting on anyone now.", stagelabels.NeedsDecision.Label())
	return b.String()
}

// adoptionDecisionLapsedLine is the marker and the sentence naming whose
// decision lapsed; a fresh stall note carries it as its own last paragraph
// when the stall it explains is the decision's lapse (withAdoptionDecisionLapse).
func adoptionDecisionLapsedLine(obs stageObservation, reason string, decision review.HumanChangeRequest, waited time.Duration) string {
	who := strings.TrimPrefix(strings.TrimSpace(decision.Actor), "@")
	if who == "" {
		who = "a maintainer"
	}
	return fmt.Sprintf("%s head=%s reason=%s decided_at=%s -->\nThe decision %s recorded on %s for head `%s` had its full %s with no new commit, and `%s` still holds.",
		AdoptionDecisionLapsedMarker, obs.HeadSHA, reason, decision.RecordedAt.UTC().Format(time.RFC3339), who, decision.RecordedAt.UTC().Format("2006-01-02 15:04 UTC"), shortSHA(obs.HeadSHA), formatSat(waited), reason)
}

// adoptionDecisionLapsed reports whether decision, a person's return of
// obs's head, had the full dwell reason's stall is held for and its lapse
// is not yet noted on the head.
func adoptionDecisionLapsed(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, reason string, decision review.HumanChangeRequest, now time.Time) bool {
	if decision.RecordedAt.IsZero() || rec.AdoptionDecisionLapseNoted(obs.HeadSHA, decision.RecordedAt) {
		return false
	}
	dwell, floored := adoptionDecisionLapseDwell(reason, policy)
	return floored && now.Sub(decision.RecordedAt) >= dwell
}

// withAdoptionDecisionLapse appends the lapse paragraph to a fresh stall
// note when decision lapsed, so one comment both explains the stall and
// says whose decision it follows; it reports whether it did. The caller
// marks the lapse noted once the post is accepted.
func withAdoptionDecisionLapse(body string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, reason string, decision review.HumanChangeRequest, now time.Time) (string, bool) {
	if !adoptionDecisionLapsed(obs, rec, policy, reason, decision, now) {
		return body, false
	}
	return body + "\n\n" + adoptionDecisionLapsedLine(obs, reason, decision, now.Sub(decision.RecordedAt)), true
}

// adoptionDecisionLapseDwell is the dwell a person's return holds reason's
// stall for (the 072 dwell for a refused fork re-home, the 074 dwell for an
// idle head), and false for a stall the decision does not hold or a 072
// that never stalls (adoptionDecisionHolds).
func adoptionDecisionLapseDwell(reason string, policy StageLabelPolicy) (time.Duration, bool) {
	switch {
	case reason == stagelabels.LaneReasonAdoptionStalledPrefix+adoptStallForkRehomeRefused:
		wait := stagelabels.Dwell(stagelabels.ReturnedToContributor, policy.Dwell)
		return wait, wait > 0
	case strings.HasPrefix(reason, stagelabels.LaneReasonAdoptionStalledPrefix+"supersede-failed:"),
		reason == stagelabels.LaneReasonAdoptionStalledPrefix+stagelabels.LaneReasonHiveSignoffAttribution,
		reason == stagelabels.LaneReasonAdoptionStalledPrefix+stagelabels.LaneReasonRebaseFailedTwice,
		!strings.HasPrefix(reason, stagelabels.LaneReasonAdoptionStalledPrefix):
		return 0, false
	}
	return stagelabels.Dwell(stagelabels.AdoptedByHive, policy.Dwell), true
}

// noteAdoptionDecisionLapsed posts adoptionDecisionLapsedComment once per
// (head, decision) when an escalation whose note already went out on the
// head comes back after a person's return lapsed. Recorded only once
// GitHub accepted the post, so a failed one is retried. Returns the
// comments posted.
func (c *Engine) noteAdoptionDecisionLapsed(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, reason string, decision review.HumanChangeRequest, now time.Time) (int, error) {
	if !adoptionDecisionLapsed(obs, rec, policy, reason, decision, now) {
		// No decision, one already noted, a stall the decision does not
		// hold (a supersede that opened nothing, the hive's own sign-off)
		// or one still inside its dwell: nothing about the decision lapsed.
		return 0, nil
	}
	// The body opens with AdoptionDecisionLapsedMarker, and the lapse is
	// recorded (MarkAdoptionDecisionLapseNoted) once the post is accepted,
	// so a posted note never repeats for this (head, decision).
	body := c.withStageMoveFact(ctx, obs, adoptionDecisionLapsedComment(obs, reason, decision, now.Sub(decision.RecordedAt)))
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		c.warn("stage labels: decision-lapsed note failed", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "error", err)
		return 0, err
	}
	store.MarkAdoptionDecisionLapseNoted(key, obs.HeadSHA, decision.RecordedAt)
	c.info("stage labels: a person's return of the adopted head lapsed; back to needs-decision", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "decided_at", decision.RecordedAt, "by", decision.Actor)
	return 1, nil
}

// postAdoptionEscalationNote posts body as the 085 note for reason on the
// head and records it as noted only once GitHub accepted it: marking first
// left a post that failed (a 500) noted, so the PR sat at 085 with no
// comment on that head ever. Callers check AdoptionEscalationNoted(head,
// reason) first; failed is the warning logged on an error. Returns the
// comments posted.
func (c *Engine) postAdoptionEscalationNote(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, reason, body, failed string) (int, error) {
	body = c.withStageMoveFact(ctx, obs, body)
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		c.warn(failed, "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "error", err)
		return 0, err
	}
	store.MarkAdoptionEscalationNoted(key, obs.HeadSHA, reason)
	return 1, nil
}

// withStageMoveFact keeps an escalation note honest about the 085 label.
// The write-back gate keeps hive stage labels off a contributor PR nobody
// opted in (or one older than the hive's first write), so "Moving to
// `stage/085-needs-decision`" announced a label that never landed
// (projectbluefin/fsdk-containers#491, projectbluefin/utah-packages#812).
// The gate is asked without recording a refusal: the stage writer records
// its own when it tries. It is asked with the same hive-applied-stage fact
// the stage writer states, so an old PR whose stage label is the hive's own
// is announced as moving, as it now does.
func (c *Engine) withStageMoveFact(ctx context.Context, obs stageObservation, body string) string {
	d := c.writebackGate().Decide(obs.Owner+"/"+obs.Repo, c.stageWriteItem(ctx, obs), writeback.KindStageLabel)
	if d.Allowed {
		return body
	}
	return suppressedStageMove(body, stagelabels.NeedsDecision.Label(), d)
}

// suppressedStageMove rewrites "Moving to `label`" for a label the gate
// refuses: the hive would move it, says why it did not, and where the stage
// lives instead.
func suppressedStageMove(body, label string, d writeback.Decision) string {
	why := d.Reason
	if d.Detail != "" {
		why += " — " + d.Detail
	}
	return strings.Replace(strings.Replace(body, "Moving to `"+label+"`",
		"The hive would move this to `"+label+"`, but the write-back gate keeps its labels off this PR ("+why+"), so no label changes here. The hive tracks it at `"+label+"` and lists it on the dashboard", 1), forkRerouteReplyInstruction, forkRerouteDashboardInstruction, 1)
}

// adoptionCIPending reports whether the lane saw CI still running on the
// head: a fix may be in flight, so the head is not stale yet. A required
// check with no result on the head (required-check-missing:<check>) is not
// running: the 074 dwell runs for it, so a check that never reports hands
// the PR to a person instead of hiding it at 074.
func adoptionCIPending(obs stageObservation) bool {
	if cistatus.IsRequiredCheckMissing(obs.LaneReason) {
		return false
	}
	return classifyCIReason(obs.LaneReason) == ciReasonPending
}

// adoptionOptionalCheckOnly reports whether the only thing the lane holds
// against the head is an optional check: the merge gate does not read it,
// so it is nothing a person must decide (hivecommons/hive#13040). That
// holds only where the lane merges past it. On a repo whose auto-merge is
// off the lane only observes (repo-auto-merge-disabled) and a person
// merges, so the red check is theirs to weigh: without the escalation the
// PR sat at 074 with nothing for the hive to push and nobody asked
// (projectbluefin/actions#752).
func adoptionOptionalCheckOnly(obs stageObservation) bool {
	return strings.HasPrefix(nonEmpty(obs.Reason, obs.LaneReason), stageReasonOptionalCheckFailing) && !adoptionLaneObservedOnly(obs) && !verdictBlocks(obs.Detail) && !verdictNeedsHuman(obs.Detail)
}

// adoptionLaneObservedOnly reports a head the lane only observed because
// the repo's auto-merge is off: nothing the hive does will merge it.
func adoptionLaneObservedOnly(obs stageObservation) bool {
	return obs.LaneReason == observeOnlyReasonRepoAutoMergeDisabled
}

// adoptionForkGuardOnly reports a head whose only blocker is a fork guard:
// every red check refuses the PR only because it is from a fork
// (ForkGuardChecks, hivecommons/hive#14273) and the stage reason is that
// guard or the red CI it explains. A review or DCO ask is still adoptable.
func adoptionForkGuardOnly(obs stageObservation) bool {
	if len(obs.ForkGuardChecks) == 0 {
		return false
	}
	r := nonEmpty(obs.Reason, obs.LaneReason)
	return strings.HasPrefix(r, stageReasonForkGuard) || strings.HasPrefix(r, stageReasonOptionalCheckFailing) || classifyCIReason(r) == ciReasonRed
}

// adoptionStale reports whether the adopted head has sat unchanged for the
// 074 dwell with CI not running. A record whose head clock was never
// stamped (pre-hivecommons/hive#13040) is not stale: AdoptedAt may predate
// the head by days; escapeStalledAdoption stamps it first.
func adoptionStale(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now time.Time) bool {
	return adoptionStaleFrom(obs, rec, policy, now, time.Time{})
}

// adoptionStaleFrom is adoptionStale with the clock starting no earlier
// than floor: a person's decision on the head (adoptionDecisionOnHead)
// starts a fresh dwell, so the head's age before it is not a stall.
func adoptionStaleFrom(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now, floor time.Time) bool {
	since := rec.AdoptedHeadSince()
	if since.IsZero() || obs.HeadSHA == "" || obs.HeadSHA != rec.AdoptedHead || rec.AdoptedHeadClockUnset() {
		return false
	}
	if floor.After(since) {
		since = floor
	}
	if adoptionCIPending(obs) {
		return false
	}
	if obs.Detail.MergeCommit && !stagelabels.HasMergeCommitLabel(obs.Labels) {
		// The lane just elected a merge commit for this head; the label
		// it is about to write re-runs the attribution check. Nothing has
		// sat yet under that plan.
		return false
	}
	dwell := stagelabels.Dwell(stagelabels.AdoptedByHive, policy.Dwell)
	if attempted := rec.FixerAttemptedSince(obs.HeadSHA); attempted.After(since) {
		// The fixer reached the head: the dwell is the fixer's time to act.
		since = attempted
	} else if rec.FixerQueuedUnattempted(obs.HeadSHA, now) && now.Sub(since) < dwell*adoptionQueuedDwellCap {
		// Waiting in the fixer queue is not the adopter sitting idle
		// (hivecommons/hive#15036); the cap keeps a dead fixer escalating.
		return false
	}
	return now.Sub(since) >= dwell
}

// adoptionQueuedDwellCap bounds, in 074 dwells from the head clock, how long a
// queued but unattempted row pauses adoptionStale.
const adoptionQueuedDwellCap = 4

// adoptedHeadSignoffUnfixable reports a head whose App sign-off cannot
// survive a squash attributed to the contributor. Re-home it without
// rewriting commits: the superseding PR is App-authored, so the App's own
// sign-off can survive that squash. All merge gates still run there.
// A DCO-red head is left to settleAdoption's DCO re-home.
//
// Not unfixable when the stage pass elected a merge commit for the head
// (obs.Detail.MergeCommit, automerge_merge_commit.go): the hive merges it
// itself with `merge-method/merge`, so the adoption carries on — including
// one escalated before the election existed, which the sweep re-evaluates
// and releases to 074.
func adoptedHeadSignoffUnfixable(obs stageObservation, rec stagelabels.Record) bool {
	return rec.AdoptedInPlace() && obs.HeadSHA != "" && !adoptedHeadDCORed(obs, rec) && obs.Detail.DCOSquashUnsafeHive > 0 && !obs.Detail.MergeCommit
}

// inPlaceRehomeReason is the reason an in-place adoption converts to a
// supersession this sweep, or "" to stay in place. A DCO-red head is left to
// settleAdoption's DCO re-home, which carries the repair instructions. A
// squash-unsafe hive sign-off re-homes immediately; rebase work first gets
// the normal fixer window on the contributor branch, which ends at the 074
// dwell or as soon as the fixer's rebase-resolve episode on the adopted PR
// is exhausted (rebaseExhausted: every attempt pushed a dirty head or timed
// out with no push; hivecommons/hive#16023).
func inPlaceRehomeReason(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now time.Time, rebaseExhausted bool) string {
	return inPlaceRehomeReasonFrom(obs, rec, policy, now, rebaseExhausted, time.Time{})
}

// inPlaceRehomeReasonFrom is inPlaceRehomeReason with the 074 dwell starting
// no earlier than decidedAt, a person's return of the head
// (adoptionDecisionOnHead): the pass after their direction does not
// re-home a head they just gave the hive's fixer, as the stall does not
// escalate it.
func inPlaceRehomeReasonFrom(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now time.Time, rebaseExhausted bool, decidedAt time.Time) string {
	if !rec.AdoptedInPlace() || obs.HeadSHA == "" || obs.HeadSHA != rec.AdoptedHead || adoptedHeadDCORed(obs, rec) || adoptionBlocked(obs.Labels) != "" || verdictNeedsHuman(obs.Detail) {
		return ""
	}
	if adoptionHeadApproved(obs) {
		// A copy restarts CI and drops the approval; the head stays where
		// the approval is. Only a fork the hive cannot push to re-homes
		// (AdoptReasonPushRehome, decided by the caller).
		return ""
	}
	if adoptedHeadSignoffUnfixable(obs, rec) {
		if hiveAuthoredPR(obs, policy, "") {
			// The squash attributes the hive's commits to the hive's own
			// author: nothing to re-home (hivecommons/hive#16619).
			return ""
		}
		return AdoptReasonSignoffRehome
	}
	if humanConflictReasons[obs.Reason] || humanConflictReasons[obs.LaneReason] || hasLabelFold(obs.Labels, "needs-rebase") {
		if rebaseExhausted || adoptionStaleFrom(obs, rec, policy, now, decidedAt) {
			return AdoptReasonRebaseRehome
		}
	}
	if verdictBlocks(obs.Detail) && adoptionStaleFrom(obs, rec, policy, now, decidedAt) {
		return AdoptReasonInPlaceStalled
	}
	return ""
}

// adoptionStalledReason is the stage-085 reason for an adoption nobody is
// working, or "": a supersession that opened no PR, or an adopted head that
// sat past the dwell with CI idle and a real blocker named. A live
// superseder is progress; an optional check alone is not a blocker unless
// the repo's auto-merge is off (adoptionOptionalCheckOnly).
func adoptionStalledReason(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now time.Time) string {
	return adoptionStalledReasonWith(obs, rec, policy, now, false, time.Time{})
}

// adoptionStalledReasonWith is adoptionStalledReason with the copy's
// rebase-resolve verdict: an exhausted episode on a still-conflicting copy
// (hivecommons/hive#15307) is the one stall a live superseder can carry.
// decidedAt is a person's return of the head (adoptionDecisionOnHead), or
// zero: the person has routed the head, so a refused fork re-home stalls
// only after the 072 dwell from the decision, and an idle head only after
// the 074 dwell from it, never on the head's age alone.
func adoptionStalledReasonWith(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, now time.Time, copyRebaseExhausted bool, decidedAt time.Time) string {
	if obs.HeadSHA == "" {
		return ""
	}
	if rec.AdoptedBy > 0 {
		if copyRebaseExhausted && rec.AdoptCopyConflicting {
			return stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.LaneReasonRebaseFailedTwice
		}
		return ""
	}
	if rec.ForkRehomeRefused(obs.HeadSHA) {
		if adoptionDecisionHolds(decidedAt, policy, now) {
			// The refusal still stops the hive pushing, but it is the
			// author's turn the person gave, not a stall yet.
			return ""
		}
		return stagelabels.LaneReasonAdoptionStalledPrefix + adoptStallForkRehomeRefused
	}
	if rec.AdoptionAttemptedNothingOpened(obs.HeadSHA) {
		return stagelabels.LaneReasonAdoptionStalledPrefix + "supersede-failed:" + nonEmpty(rec.AdoptReason, obs.Reason)
	}
	if adoptedHeadSignoffUnfixable(obs, rec) && !hiveAuthoredPR(obs, policy, "") {
		return stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.LaneReasonHiveSignoffAttribution
	}
	if rec.AdoptedInPlace() && obs.HeadSHA == rec.AdoptedHead && nonEmpty(obs.Reason, obs.LaneReason) == autoMergeReasonForkWorkflowUpdate {
		// An in-place adoption already pushed on top of this head: the only
		// unmet need left is the base sync itself, which the App still
		// cannot push to this fork. Waiting out the generic 074 idle dwell
		// only re-hides a PR that was correctly parked at 085 before the
		// adoption (hivecommons/hive#22988); escalate at once instead.
		if adoptionDecisionHolds(decidedAt, policy, now) {
			return ""
		}
		return stagelabels.LaneReasonAdoptionStalledPrefix + autoMergeReasonForkWorkflowUpdate
	}
	if adoptionOptionalCheckOnly(obs) || !adoptionStaleFrom(obs, rec, policy, now, decidedAt) {
		return ""
	}
	return stagelabels.LaneReasonAdoptionStalledPrefix + nonEmpty(obs.Reason, obs.LaneReason)
}

// escapeStalledAdoption runs before the 074 pin for a PR the hive owns whose
// lane verdict is still below the merge gate. It converts a dead-end
// in-place adoption to a supersession, or escalates an adoption nobody is
// working to 085 with a comment naming the lane reason; the re-home happens
// once per head and the note once per (head, reason), retried until GitHub
// accepts it. An escalation holds only while its reason
// does: the sweep re-evaluates it and releases the PR to 074 when the
// blocker clears (hivecommons/hive#13040). Returns the decision and the
// number of comments posted. fixerExhausted is set for a contributor's PR
// adopted in place whose fix dispatcher stopped (the re-engagement cap):
// the generic idle-head stall is then not escalated, because the pass
// parks the head at 085 fixer-exhausted:<N> itself, so the PR keeps one
// reason and one note past the 074 dwell. A specific blocker (a refused
// fork re-home, a failed supersession, an unfixable sign-off, a copy that
// failed its rebases) still escalates.
func (c *Engine) escapeStalledAdoption(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy, now time.Time, fixerExhausted bool) (adoptionEscape, int, error) {
	rec, ok := store.Get(key)
	if !ok {
		return adoptionEscape{}, 0, nil
	}
	if store.StampAdoptedHeadAt(key, obs.HeadSHA) {
		// Pre-#13040 record: the head clock starts now, not at AdoptedAt.
		c.info("stage labels: adopted head had no clock; starting the 074 dwell from this sweep", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "adopted_at", rec.AdoptedAt)
		rec, _ = store.Get(key)
	}
	// A person's return of this head re-starts the stall clock: the
	// escalation it answered is released below, and only a new head or a
	// full dwell from the decision escalates or re-homes again. Read per
	// record: a takeover recorded this pass (MarkAdopted) outdates it.
	decisionFor := func(rec stagelabels.Record) review.HumanChangeRequest {
		d, _ := c.adoptionDecisionOnHead(obs, rec)
		return d
	}
	rehomeReason := inPlaceRehomeReasonFrom(obs, rec, policy, now, c.inPlaceRebaseExhausted(obs, rec), decisionFor(rec).RecordedAt)
	if rehomeReason == AdoptReasonSignoffRehome && hiveAuthoredPR(obs, policy, c.transport.AppBotLogin()) {
		rehomeReason = ""
	}
	if rehomeReason != "" && c.operatorAdmission(ctx, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA) != "" {
		// An operator admitted this head: a copy would drop that and
		// restart CI. Only a fork the hive cannot push to re-homes.
		c.info("stage labels: in-place adoption keeps its approved head; not superseding", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "would_rehome", rehomeReason)
		rehomeReason = ""
	}
	if rehomeReason == "" && rec.AdoptedInPlace() && obs.HeadSHA == rec.AdoptedHead && !adoptedHeadDCORed(obs, rec) && adoptionBlocked(obs.Labels) == "" && !verdictNeedsHuman(obs.Detail) && c.pushAccessLost(ctx, obs) {
		rehomeReason = AdoptReasonPushRehome
	}
	copyExhausted := c.adoptionCopyRebaseExhausted(obs, rec)
	stalledReason := func(rec stagelabels.Record) string {
		reason := adoptionStalledReasonWith(obs, rec, policy, now, copyExhausted, decisionFor(rec).RecordedAt)
		if fixerExhausted && reason == stagelabels.LaneReasonAdoptionStalledPrefix+nonEmpty(obs.Reason, obs.LaneReason) {
			return ""
		}
		return reason
	}
	if rehomeReason == "" && stalledReason(rec) != "" {
		// Before a red head is handed to a person, try the recovery a
		// since-fixed base or shared-CI flake needs (hivecommons/hive#14500):
		// an attempt holds the escalation while CI runs on the result, and
		// releases one already in place for the same head.
		if recovery := c.recoverStaleRedAdoption(ctx, store, key, obs, rec); recovery.Attempted {
			// A fixer-reverts refusal is a verdict on the head's content, not
			// its CI: a rerun or rebase cannot restore the PR's change, so the
			// recovery never releases it.
			if rec.AdoptionEscalated(obs.HeadSHA) && rec.AdoptEscalatedReason != stagelabels.LaneReasonAdoptionFixerReverts {
				store.ClearAdoptionEscalation(key)
				c.info("stage labels: adoption escalation released for recovery; back to adopted-by-hive", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "was", rec.AdoptEscalatedReason, "recovery", recovery.Reason)
			}
			return adoptionEscape{}, 0, nil
		}
	}
	if rec.AdoptionEscalated(obs.HeadSHA) {
		// A workflow-path refusal is a verdict on the head itself: it holds
		// until the head moves, whatever the re-home or stall reasons say.
		// Its note is retried here if the post that recorded it failed: the
		// path that refused the head does not run again for it.
		if rec.AdoptEscalatedReason == adoptionWorkflowRefusedReason {
			esc := adoptionEscape{Escalated: true, Reason: adoptionWorkflowRefusedReason}
			if rec.AdoptionEscalationNoted(obs.HeadSHA, adoptionWorkflowRefusedReason) {
				return esc, 0, nil
			}
			n, err := c.postAdoptionEscalationNote(ctx, store, key, obs, adoptionWorkflowRefusedReason, AdoptionWorkflowRefusedComment(obs), "stage labels: workflow-path refusal note failed")
			return esc, n, err
		}
		if rec.AdoptEscalatedReason == stagelabels.LaneReasonAdoptionChildClosedTwice || rec.AdoptEscalatedReason == stagelabels.LaneReasonAdoptionCopyFailed || rec.AdoptEscalatedReason == stagelabels.LaneReasonAdoptionFixerReverts {
			return adoptionEscape{Escalated: true, Reason: rec.AdoptEscalatedReason}, 0, nil
		}
		stalled := ""
		if rehomeReason == "" {
			stalled = stalledReason(rec)
		}
		if stalled != "" && stalled == rec.AdoptEscalatedReason && rec.AdoptionEscalationNoted(obs.HeadSHA, stalled) {
			// Still parked on the same stall. A person's return that already
			// had its full dwell is told it lapsed (once per decision).
			n, err := c.noteAdoptionDecisionLapsed(ctx, store, key, obs, rec, policy, stalled, decisionFor(rec), now)
			return adoptionEscape{Escalated: true, Reason: stalled}, n, err
		}
		if stalled == "" {
			store.ClearAdoptionEscalation(key)
			c.info("stage labels: adoption escalation reason cleared; back to adopted-by-hive", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "was", rec.AdoptEscalatedReason, "lane_reason", nonEmpty(obs.Reason, obs.LaneReason), "merge_commit", obs.Detail.MergeCommit, "decided_at", decisionFor(rec).RecordedAt)
			rec, _ = store.Get(key)
		}
		// Otherwise the escalation holds but its note never posted, or the
		// blocker changed on this head (a check failure, then the hive's
		// own sign-off attribution): the stall path below records the
		// current reason and posts the note it is owed.
	}
	comments := 0
	var firstErr error
	reason := rehomeReason
	if reason != "" {
		// Read the author's permission before the attempt is recorded: an
		// unreadable answer leaves the in-place adoption untouched, and a
		// maintainer's adoption is released by settleInPlaceAdoption.
		if maintainer, deferred := c.maintainerReleasesAdoption(ctx, obs, policy, now); maintainer || deferred {
			return adoptionEscape{}, 0, nil
		}
		// Re-read the current diff before copying a head. A concurrent push
		// or incomplete evidence defers the write; merge fences travel with it.
		fence, err := c.adoptionDiffRefusal(ctx, obs)
		if err != nil || adoptionFenceDefers(fence) {
			return adoptionEscape{}, 0, err
		}
		if fence == contributorLaneReasonWorkflowPath {
			// Terminal for this head: refuse publication, keep the in-place
			// adoption and hand the re-home to a person (085) with one note.
			store.NoteAdoptDiffFence(key, fence)
			noted := rec.AdoptionEscalationNoted(obs.HeadSHA, adoptionWorkflowRefusedReason)
			store.MarkAdoptionEscalated(key, obs.HeadSHA, adoptionWorkflowRefusedReason)
			c.warn("stage labels: refusing workflow-path re-home; escalating to needs-decision", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "noted", noted)
			esc := adoptionEscape{Escalated: true, Reason: adoptionWorkflowRefusedReason}
			if noted {
				return esc, 0, nil
			}
			n, err := c.postAdoptionEscalationNote(ctx, store, key, obs, adoptionWorkflowRefusedReason, AdoptionWorkflowRefusedComment(obs), "stage labels: workflow-path refusal note failed")
			return esc, n, err
		}
		// Recorded even when empty, so a clean head clears an earlier head's fence.
		store.NoteAdoptDiffFence(key, fence)
		c.info("stage labels: in-place adoption cannot be finished on the contributor branch; superseding", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "lane_reason", obs.Reason, "squash_unsafe_hive", obs.Detail.DCOSquashUnsafeHive)
		// Record the attempt first, as every adoption path does: one
		// re-home per head whatever the API says.
		store.MarkAdopted(key, obs.HeadSHA, 0, now)
		store.NoteAdoptReason(key, reason)
		n, err := c.supersedeAdoptedPR(ctx, store, key, obs, rec, policy, reason, 0, false, false, now)
		comments += n
		if err == nil {
			return adoptionEscape{}, comments, nil
		}
		firstErr = err
		rec, _ = store.Get(key)
	}
	reason = stalledReason(rec)
	if reason == "" {
		// A head the hive cannot push that a person sent back to its
		// author is the author's for the 072 dwell from the decision: the
		// refusal is a fact about pushing, not about who acts next.
		esc := adoptionEscape{AuthorsTurn: rec.ForkRehomeRefused(obs.HeadSHA) && adoptionDecisionHolds(decisionFor(rec).RecordedAt, policy, now)}
		return esc, comments, firstErr
	}
	noted := rec.AdoptionEscalationNoted(obs.HeadSHA, reason)
	store.MarkAdoptionEscalated(key, obs.HeadSHA, reason)
	c.info("stage labels: adopted PR sits with nothing the hive can push; escalating to needs-decision", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", reason, "head_since", rec.AdoptedHeadSince(), "noted", noted)
	if noted {
		// The blocker flapped back to a reason already noted on this head:
		// re-escalate silently, unless a person's return of the head had
		// its full dwell in between: that lapse is news to them.
		n, err := c.noteAdoptionDecisionLapsed(ctx, store, key, obs, rec, policy, reason, decisionFor(rec), now)
		comments += n
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return adoptionEscape{Escalated: true, Reason: reason}, comments, firstErr
	}
	if adoptedHeadSignoffUnfixable(obs, rec) {
		// Only this blocker's text carries the merge-commit ask.
		obs = c.withMergeAskFacts(ctx, key, obs)
	}
	block := forkUpdateBlock{}
	if rec.ForkRehomeRefused(obs.HeadSHA) {
		block = c.forkUpdateBlockFor(ctx, obs)
	}
	// A stall new to this head that follows a person's lapsed return (the
	// lane now reads the decision's own changes request) says both in one
	// note: the next pass's lapse check then finds it noted.
	decision := decisionFor(rec)
	body, lapsed := withAdoptionDecisionLapse(adoptionStalledComment(obs, rec, reason, now.Sub(rec.AdoptedHeadSince()), block), obs, rec, policy, reason, decision, now)
	n, err := c.postAdoptionEscalationNote(ctx, store, key, obs, reason, body, "stage labels: adoption escalation note failed")
	comments += n
	if err != nil && firstErr == nil {
		firstErr = err
	}
	if lapsed && err == nil && n > 0 {
		store.MarkAdoptionDecisionLapseNoted(key, obs.HeadSHA, decision.RecordedAt)
	}
	return adoptionEscape{Escalated: true, Reason: reason}, comments, firstErr
}

// supersedeRefusedFork runs the hive's existing supersede path
// (supersedeAdoptedPR) for a fork PR it declined to re-home, once the
// caller has decided the head would otherwise be handed to a person. It is
// the one place a fork-refused head becomes the hive's own work: a branch on
// the base repository carrying the contributor's commits, a hive PR that
// supersedes the original, and the original cross-referenced and closed by
// the same close-first/merge machinery every adoption uses.
//
// attempted is false when the head is not eligible (forkRehomeSupersedeEligible),
// so the caller keeps the human route and its exact reason; the diff fence
// it read is still recorded, because the 085 row reads it to know whether
// the hive could ever move the head. The attempt is recorded before any
// write, as every adoption path does: AdoptedBy > 0 on the next pass is what
// keeps a second branch or PR from opening, and the fork refusal is lifted
// here so a takeover that opens nothing is recorded as supersede-failed
// rather than as the refusal the hive no longer makes. The one exception is
// a takeover the engine released before writing (maintainer policy, or a
// replay conflict that recorded its own refusal): that clears the attempt
// and is not a failed copy.
func (c *Engine) supersedeRefusedFork(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy, rec stagelabels.Record, now time.Time) (adoptionEscape, bool, int, error) {
	fence, judged, eligible := c.forkRehomeSupersedeEligible(ctx, obs, policy)
	if judged {
		// Record the fence for both outcomes. On an eligible head it must
		// travel with the copy (AdoptionPRBody writes CarriedFenceMarker and
		// carriedFenceGate then refuses the hive's own merge); on an
		// ineligible one it is what the 085 row reads to keep the human
		// route instead of promising a takeover the engine will refuse.
		store.NoteAdoptDiffFence(key, fence)
	}
	if !eligible {
		return adoptionEscape{}, false, 0, nil
	}
	reason := AdoptReasonForkRefusedRehome
	store.ClearForkRehomeRefused(key)
	store.MarkAdopted(key, obs.HeadSHA, 0, now)
	store.NoteAdoptReason(key, reason)
	c.info("stage labels: taking over a fork PR the hive declined to re-home, while its author is gone", "repo", obs.Display, "pr", obs.Number, "head_repo", obs.HeadRepo, "head", obs.HeadSHA, "reason", reason, "fence", fence)
	n, err := c.supersedeAdoptedPR(ctx, store, key, obs, rec, policy, reason, 0, false, false, now)
	stored, _ := store.Get(key)
	if stored.AdoptedBy > 0 {
		// The copy is open. The refusal's park is answered by the takeover,
		// so it is lifted here rather than on the next pass. A later write
		// in the same call may still have failed (the adoption note), and
		// the caller keeps that error; the takeover itself stands and the
		// next pass reads it as live.
		store.ClearAdoptionEscalation(key)
		return adoptionEscape{Adopted: true}, true, n, err
	}
	if err == nil {
		if stored.AdoptedHead == "" {
			// The takeover was released rather than attempted: the policy
			// released a repository maintainer's PR (ClearAdoption), or a
			// conflict replay recorded its own refusal and cleared the
			// attempt. Neither is a failed takeover, so nothing is parked
			// here; the policy/conflict paths own the next step.
			c.info("stage labels: refused-fork takeover released (maintainer policy or supersede-conflict)", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA)
			return adoptionEscape{}, true, n, nil
		}
		// The attempt stands and opened nothing (the head moved or its fence
		// became unreadable between the two reads). Record the failed
		// takeover exactly as the error path does, so the head is parked on
		// supersede-failed and a person sees it now rather than at the
		// adoption engine's next recovery pass.
		stalled := stagelabels.LaneReasonAdoptionStalledPrefix + "supersede-failed:" + reason
		store.MarkAdoptionEscalated(key, obs.HeadSHA, stalled)
		c.warn("stage labels: refused-fork takeover deferred with nothing opened; the head is parked as supersede-failed", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", stalled)
		return adoptionEscape{Escalated: true, Reason: stalled}, true, n, nil
	}
	stalled := stagelabels.LaneReasonAdoptionStalledPrefix + "supersede-failed:" + reason
	store.MarkAdoptionEscalated(key, obs.HeadSHA, stalled)
	c.warn("stage labels: taking over the refused fork opened nothing; the head is parked as supersede-failed", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", stalled, "error", err)
	return adoptionEscape{Escalated: true, Reason: stalled}, true, n, err
}

// escalateUnadoptableFork hands a fork PR the hive declined to adopt
// (adoptContributorPR) to a person once its head has waited at 072 for the
// stage dwell since the nudge, or sooner while its author's relay stays
// away past the adoption clock (forkAuthorAway, hivecommons/hive#23077):
// the same 085 park and maintainer ask an adopted fork PR gets, with the
// reroute-or-leave question the dashboard row asks. An online relay keeps
// its fix-pr window for the whole dwell. A zero dwell (never stalled)
// never escalates. The note posts once per (head, reason), retried until
// GitHub accepts it. Returns the decision and
// the number of comments posted.
func (c *Engine) escalateUnadoptableFork(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy, now time.Time) (adoptionEscape, int, error) {
	rec, ok := store.Get(key)
	if !ok || obs.HeadSHA == "" || !rec.ForkRehomeRefused(obs.HeadSHA) || rec.AdoptionLive(obs.HeadSHA) || rec.TakeoverClock().Head != obs.HeadSHA {
		return adoptionEscape{}, 0, nil
	}
	start := rec.TakeoverClock().Since
	wait := stagelabels.Dwell(stagelabels.ReturnedToContributor, policy.Dwell)
	reason := stagelabels.LaneReasonAdoptionStalledPrefix + adoptStallForkRehomeRefused
	// since is when the author's turn began: the nudge, or a person's
	// return of the head after it. start stays the nudge's.
	since := start
	decision, decided := c.adoptionDecisionOnHead(obs, rec)
	if decided && !start.IsZero() && decision.RecordedAt.After(start) {
		// A person routed this head after the nudge: the author's 072
		// dwell runs from that decision, and an escalation it answered
		// is released rather than re-parking the PR on the same head.
		since = decision.RecordedAt
		if (wait <= 0 || now.Sub(since) < wait) && rec.AdoptionEscalated(obs.HeadSHA) && rec.AdoptEscalatedReason == reason {
			store.ClearAdoptionEscalation(key)
			c.info("stage labels: fork escalation answered by a decision on this head; back with its author", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "was", rec.AdoptEscalatedReason, "decided_at", decision.RecordedAt, "nudged_at", start)
			return adoptionEscape{Released: true}, 0, nil
		}
	} else {
		decided = false
	}
	if since.IsZero() || wait <= 0 {
		return adoptionEscape{}, 0, nil
	}
	away := false
	if now.Sub(since) < wait {
		// The author's relay is away past the adoption clock: the hive would
		// adopt now and cannot, so the only answers left are a person's
		// (hivecommons/hive#23077). The dashboard already lists the PR as
		// waiting on its maintainer; GitHub says so too instead of reading
		// as the author's turn for the rest of the dwell. A person's return
		// of this head (decided) runs its own dwell, and an escalation
		// already recorded on the head stands, so a relay flickering back
		// online does not move the PR between 072 and 085
		// (hivecommons/hive#21584); a new head re-arms everything.
		if decided {
			return adoptionEscape{}, 0, nil
		}
		if !rec.ReroutedAt.IsZero() && now.Sub(rec.ReroutedAt) < wait {
			// An operator rerouted this PR's work to another clanker within
			// the last 072 dwell: the original author being offline no longer
			// means nobody is on it. Only the end of the dwell parks it now.
			return adoptionEscape{}, 0, nil
		}
		away = (rec.AdoptionEscalated(obs.HeadSHA) && rec.AdoptEscalatedReason == reason) || c.forkAuthorAway(ctx, rec, obs, policy, now)
		if !away {
			return adoptionEscape{}, 0, nil
		}
	}
	// The head would otherwise be handed to a person: the hive can move it
	// itself where every guard still holds (forkRehomeSupersedeEligible), so
	// it takes the work over instead of waiting for someone who may never
	// come. An ineligible head keeps the human route and the exact reason.
	if esc, attempted, n, err := c.supersedeRefusedFork(ctx, store, key, obs, policy, rec, now); attempted {
		return esc, n, err
	}
	esc := adoptionEscape{Escalated: true, Reason: reason}
	noted := rec.AdoptionEscalationNoted(obs.HeadSHA, reason)
	store.MarkAdoptionEscalated(key, obs.HeadSHA, reason)
	if noted {
		if !decided {
			return esc, 0, nil
		}
		n, err := c.noteAdoptionDecisionLapsed(ctx, store, key, obs, rec, policy, reason, decision, now)
		return esc, n, err
	}
	c.info("stage labels: fork PR the hive cannot adopt is waiting on a person; escalating to needs-decision", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "head_repo", obs.HeadRepo, "nudged_at", start, "author_away", away, "lane_reason", nonEmpty(obs.LaneReason, obs.Reason))
	body := forkNotAdoptedComment(obs, reason, now.Sub(start), c.forkUpdateBlockFor(ctx, obs))
	if away {
		body = forkNotAdoptedAwayComment(obs, reason, now.Sub(start), c.forkUpdateBlockFor(ctx, obs))
	}
	lapsed := false
	if decided {
		body, lapsed = withAdoptionDecisionLapse(body, obs, rec, policy, reason, decision, now)
	}
	n, err := c.postAdoptionEscalationNote(ctx, store, key, obs, reason, body, "stage labels: fork escalation note failed")
	if lapsed && err == nil && n > 0 {
		store.MarkAdoptionDecisionLapseNoted(key, obs.HeadSHA, decision.RecordedAt)
	}
	return esc, n, err
}

// forkAuthorAway reports whether the author of a fork PR the hive declined
// to adopt is away past the adoption clock on this head: live presence
// says the relay is offline (or the author has no relay here) and
// AutoAdoption, the predicate behind the tracker's waiting-on-you row,
// reads the head as due. An online relay keeps the 072 dwell to push its
// queued fix (hivecommons/hive#15018), and without a presence source the
// hive cannot tell, so the dwell alone decides.
func (c *Engine) forkAuthorAway(ctx context.Context, rec stagelabels.Record, obs stageObservation, policy StageLabelPolicy, now time.Time) bool {
	presence, ok := c.contributorPresence(ctx, obs.Author, obs.Owner+"/"+obs.Repo)
	return forkAuthorAwayWith(rec, obs.HeadSHA, policy, now, presence, ok)
}

// forkAuthorAwayWith is forkAuthorAway with presence already read.
func forkAuthorAwayWith(rec stagelabels.Record, head string, policy StageLabelPolicy, now time.Time, presence ContributorPresence, hasPresence bool) bool {
	if !hasPresence || (presence.Registered && presence.Online) {
		return false
	}
	return AutoAdoption(rec, head, policy.AdoptionClock(), now, presence, true).Due
}
