package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/cipressure"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Stage-072 contributor nudge → relay `fix-pr` task (hivecommons/hive#12436).
//
// The automerge stage engine calls Nudge when a contributor's PR enters
// stage/072-returned-to-contributor. The hub resolves the author to their
// live relay connection(s), decides presence from the relay heartbeat, and —
// through the per-contributor fixqueue.Scheduler — dispatches a `fix-pr`
// task_assign with priority `interrupt` as either a parallel sub-session
// (`spawn`, relay advertised parallel_sessions) or a preemption of the
// primary task (`preempt`). Beyond the contributor's capacity the PR waits in
// their fix queue; queued fixes are handed out BEFORE any new issue at every
// task boundary ("contributors should clean up their mess before taking on
// new stuff").

const (
	// capFixPRInterrupt is the relay→hub capability token that says the relay
	// understands `fix-pr` task_assign messages. Relays without it only get
	// the GitHub comment; the queue still orders their next task.
	capFixPRInterrupt = "fix_pr_interrupt_v1"
	// capParallelSessions is the relay→hub token for "I can run a fix
	// sub-session beside the primary session" (spawn mode).
	capParallelSessions = "parallel_sessions"

	// taskKindFixPR is the task_assign kind for a red-PR fix.
	taskKindFixPR = "fix-pr"
	// taskPriorityInterrupt marks a task_assign that must not wait for the
	// relay's next `ready`.
	taskPriorityInterrupt = "interrupt"
	// taskPriorityQueued marks a fix handed out at a task boundary.
	taskPriorityQueued = "queued"

	// taskUnavailableFixInFlight is the task_unavailable reason when a
	// contributor's queued fixes exist but every slot is busy: new work waits.
	taskUnavailableFixInFlight = "fix_pr_in_flight"
	// taskUnavailableFixOnlyNoFix answers a fix-only `ready` when no queued
	// fix can be handed out now (hivecommons/hive#22785).
	taskUnavailableFixOnlyNoFix = "fix_only_no_fix"

	// fixTaskAckGrace is how long Nudge waits after an interrupt dispatch for
	// the relay to refuse it before reporting the nudge as delivered; relays
	// that cannot take the task fail it within ~100ms (hivecommons/hive#14668).
	fixTaskAckGrace = time.Second
	// fixTaskRetryBackoff keeps a failed fix from being interrupted straight
	// back into a relay that may be mid-turn; a task boundary still serves it.
	fixTaskRetryBackoff = 5 * time.Minute
	// fixTaskMaxAttempts is how many failed dispatches a PR gets before it
	// leaves the fix queue and the stage engine's re-nudge / adoption path
	// takes over.
	fixTaskMaxAttempts = 3

	// fixPRStateRESTCaller tags the one PR read a fix dispatch may make
	// when the state cache cannot answer.
	fixPRStateRESTCaller = "hive:contribute_fix_dispatch"
	// fixPRStateTimeout bounds that read.
	fixPRStateTimeout = 10 * time.Second
)

// fixPRState is what the hub knows about a queued PR right before it is
// handed to a relay.
type fixPRState int

const (
	// fixPRStateUnchecked: no GitHub client or no owner/name to read (a
	// hub built without one, as in unit tests); dispatch as before.
	fixPRStateUnchecked fixPRState = iota
	fixPRStateOpen
	// fixPRStateGone: merged, closed or deleted; the fix is dropped.
	fixPRStateGone
	fixPRStateHeadMoved
	// fixPRStateArchived: the PR's repository is archived and read-only;
	// the fix is dropped (hivecommons/hive#24291).
	fixPRStateArchived
)

// WSFixPR is one red PR inside a fix-pr task_assign.
type WSFixPR struct {
	Repo          string   `json:"repo"`
	Number        int      `json:"number"`
	URL           string   `json:"url,omitempty"`
	HeadSHA       string   `json:"head_sha"`
	Title         string   `json:"title,omitempty"`
	FailingChecks []string `json:"failing_checks,omitempty"`
	ReviewAsks    []string `json:"review_asks,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	// RerouteFrom / RerouteBy / RerouteReason are set when this is another
	// contributor's PR an operator rerouted to this relay (contribute_reroute.go).
	RerouteFrom   string `json:"rerouted_from,omitempty"`
	RerouteBy     string `json:"rerouted_by,omitempty"`
	RerouteReason string `json:"reroute_reason,omitempty"`
	// Author is the PR author's login (hivecommons/hive#24967): the rework
	// run record keeps it so the contributor run history can say whose PR
	// each rework run was for, and the fix-pr prompt names them when the
	// fix lands on another contributor's relay (hivecommons/hive#25016).
	// Empty when the hive never learned it.
	Author string `json:"author,omitempty"`
	// ReleasedToQueue says the item was released to the unclaimed queue
	// rather than rerouted to this relay: the prompt words the hand-off as
	// unclaimed work nobody was addressed with.
	ReleasedToQueue bool `json:"released_to_queue,omitempty"`
	// BaseRef is the branch the PR targets, and QueueGated says a merge
	// queue gates it: the prompt then says not to sync the base
	// (hivecommons/hive#22647). Both are empty when no queue-gate check is
	// installed or the base could not be read.
	BaseRef    string `json:"base_ref,omitempty"`
	QueueGated bool   `json:"queue_gated,omitempty"`
	// LentPush says the hive lends this task a push key for this PR
	// (hivecommons/hive#25022): its contributor cannot push to the branch
	// with their own login. HeadRepo is the full name of the repository the
	// branch is in and HeadRef the branch. The key itself never rides in
	// task_assign; it follows task_accepted as fix_push_credential.
	LentPush bool   `json:"lent_push,omitempty"`
	HeadRepo string `json:"head_repo,omitempty"`
	HeadRef  string `json:"head_ref,omitempty"`
	// MessageRewrite says this task may rewrite commit messages on the PR's
	// branch, and nothing else of its history, to take out lines crediting an
	// AI tool (hivecommons/hive#28004): the PR is the contributor's own, or the
	// hive's and contribute.hive_pr_rewrite_logins names them. BaseRef,
	// HeadRepo and HeadRef are set with it, lent key or not.
	MessageRewrite bool `json:"message_rewrite,omitempty"`
	// headUnread says the head could not be read at hand-out, so HeadSHA may
	// be older than the PR's head was then (hivecommons/hive#28094).
	headUnread bool
}

// handedFixHead is the head the task running it was handed. An item noted by
// neither HandedHead nor HeadUnread was recorded by a hub from before
// NoteHandOut, whose record holds that head in HeadSHA.
func handedFixHead(it fixqueue.Item) string {
	if it.HandedHead != "" || it.HeadUnread {
		return it.HandedHead
	}
	return it.HeadSHA
}

// fixPRInstruction is the prompt shipped with a fix-pr task.
func fixPRInstruction(prs []WSFixPR, mode fixqueue.Mode) string {
	return fixPRInstructionFor("", prs, mode)
}

// fixPRInstructionFor is fixPRInstruction for the relay's contributor login.
// A PR whose author is known and is not login — and is not rerouted — is
// someone else's: the prompt says who opened it, that the relay can push to
// its branch, and to sign off only the commits it adds, never to squash or
// rewrite the author's (hivecommons/hive#25016). An empty login, a PR the
// relay's own, an unknown author or a rerouted PR keeps today's text.
func fixPRInstructionFor(login string, prs []WSFixPR, mode fixqueue.Mode) string {
	var b strings.Builder
	theirs := func(pr WSFixPR) bool {
		// An empty login (fixPRInstruction, the compatibility wrapper)
		// knows nothing about the relay, so every PR keeps today's text.
		return login == "" || pr.Author == "" || pr.RerouteFrom != "" || strings.EqualFold(pr.Author, login)
	}
	others := 0
	for _, pr := range prs {
		if !theirs(pr) {
			others++
		}
	}
	// hivecommons/hive#25022: a lent PR is always alone in its task.
	lent := len(prs) == 1 && prs[0].LentPush
	switch {
	case lent:
		fmt.Fprintf(&b, "PR %s#%d is off the happy path and the hive has given it to you. %s opened it, not you. You cannot push to its branch with your own login, so the hive has lent this task a key for it.\n\n", prs[0].Repo, prs[0].Number, fixPRAuthorWords(prs[0].Author))
	case len(prs) == 1 && others == 1:
		fmt.Fprintf(&b, "PR %s#%d is off the happy path and the hive has given it to you. @%s opened it, not you. You can push to its branch.\n\n", prs[0].Repo, prs[0].Number, prs[0].Author)
	case others > 0:
		fmt.Fprintf(&b, "%d PRs are off the happy path for the same cause and the hive has given them to you.\n\n", len(prs))
	case len(prs) == 1:
		fmt.Fprintf(&b, "Your PR %s#%d is off the happy path and the hive has returned it to you.\n\n", prs[0].Repo, prs[0].Number)
	default:
		fmt.Fprintf(&b, "%d of your PRs are off the happy path for the same cause and the hive has returned them to you.\n\n", len(prs))
	}
	for _, pr := range prs {
		fmt.Fprintf(&b, "- %s#%d", pr.Repo, pr.Number)
		if !theirs(pr) && !lent {
			fmt.Fprintf(&b, " (opened by @%s)", pr.Author)
		}
		if head := shortSHA(pr.HeadSHA); head != "" {
			fmt.Fprintf(&b, " (head %s)", head)
		}
		if pr.URL != "" {
			fmt.Fprintf(&b, " %s", pr.URL)
		}
		b.WriteString("\n")
		for _, c := range pr.FailingChecks {
			fmt.Fprintf(&b, "  - failing check: %s\n", c)
		}
		for _, a := range pr.ReviewAsks {
			fmt.Fprintf(&b, "  - review ask: %s\n", a)
		}
		if pr.QueueGated {
			fmt.Fprintf(&b, "  - merge queue: %s\n", github.QueueGatedBaseSyncNote(pr.BaseRef))
		}
	}
	if lent {
		b.WriteString(fixPRLentPushInstruction(prs[0]))
	} else if len(prs) > 0 && prs[0].RerouteFrom != "" {
		if prs[0].ReleasedToQueue {
			b.WriteString(fixPRReleasedInstruction(prs[0]))
		} else {
			b.WriteString(fixPRRerouteInstruction(prs[0]))
		}
	} else if others > 0 {
		fmt.Fprintf(&b, "\nWork on the EXISTING PR branch: run \"gh pr checkout %d --repo %s\", fix the cause and push to that same branch. ", prs[0].Number, prs[0].Repo)
		b.WriteString("Sign off only the commits you add. Do not squash the author's commits or change their author or Signed-off-by lines. ")
		b.WriteString("Do not open a new PR. When the new head is green the PR returns to the normal review and merge path automatically.\n")
	} else {
		b.WriteString("\nWork on the EXISTING PR branch: check it out, fix the cause, and push a new head to the same branch with the same DCO sign-off. ")
		b.WriteString("Do not open a new PR. When the new head is green the PR returns to the normal review → merge path automatically.\n")
	}
	for _, pr := range prs {
		b.WriteString(fixPRCreditRepairInstruction(pr, login))
	}
	// hivecommons/hive#22622 and #22615: a cancelled or cut-off run is
	// infrastructure, not a broken change. The empty "retrigger CI" commit
	// this task used to invite discards the run's cache and starts every
	// workflow from scratch; the hub re-runs a wholly-runner-noise failing
	// set itself through the Actions API, and the stack rules in the
	// constant keep the agent from restarting a stack PR's CI or a
	// saturated runner queue.
	b.WriteString(fixPRCIRetriggerRules + fixPRBaseMergeRule)
	if !lent {
		// Its last sentence is about the contributor's own token; a lent
		// push reports its refusals through $HIVE_FIX_PUSH.
		b.WriteString(fixPRRefusedPushRule)
	}
	if len(prs) == 1 && mode == fixqueue.ModeBoundary {
		b.WriteString(fixPRNoWorkRule)
	}
	switch mode {
	case fixqueue.ModeSpawn:
		b.WriteString("\nThis task runs in a parallel fix session; your primary session keeps its current task.\n")
	case fixqueue.ModePreempt:
		b.WriteString("\nThis task preempts your current work: park it (its claim stays alive), fix the PR, then resume.\n")
	}
	return b.String()
}

// fixPRCIRetriggerRules closes every fix-pr instruction
// (hivecommons/hive#22615): relays once answered a runner shutdown with an
// empty "ci: re-run" commit, which queued a full new run on PRs that gated
// nothing and starved the stack PR that did.
// The runner-queue count skips runs queued more than 24 hours, as
// github.ProbeCIPressure does (hivecommons/hive#25505, #22974).
const fixPRCIRetriggerRules = "\nCI infrastructure failures (runner shutdown or lost, cancelled run, timeout before any step ran) are not yours to fix with a commit. " +
	"NEVER push an empty, no-op or amend-only commit to restart CI. If every failing check was cancelled or cut off by a runner shutdown (infrastructure, not this change), do NOT push an empty or \"retrigger CI\" commit: the hive re-runs the failed jobs itself; verify the failure is real before changing code. " +
	"For a failure that is yours, re-run only the failed jobs of that run through the API (`gh run rerun <run-id> --failed`, i.e. POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs), and only when: " +
	"(1) no other open PR carries this PR's head (a stack PR) — if one does, stop: the stack PR's CI is the one that matters; " +
	"(2) the repository's runner queue is not saturated — count only runs queued in the last 24 hours, because GitHub can leave a run that never started listed as queued for good (hivecommons/hive#25505): " +
	"`gh api 'repos/{owner}/{repo}/actions/runs?status=queued&per_page=100' --jq '[.workflow_runs[] | select(((.run_started_at // .created_at) | fromdateiso8601) > (now - 86400))] | length'`; " +
	"if it is 20 or more, do not re-run: report the PR as waiting on runners and stop. Never use the raw `total_count` for this check. " +
	"If your gh refuses the re-run (`surface_allowlist` or `contributor_api_write`), you cannot re-run: do not try another route. " +
	"If you cannot re-run (refused or no permission), leave one PR comment naming the run, unless a comment on this head already names it, and stop.\n" +
	"If the PR is a layer of a GitHub native stack, never rebase, force-push or update-branch that one layer: GitHub re-stacks after a lower layer merges, or use `gh stack rebase` / `gh stack push` for the whole stack. A failure that also fails on a lower layer belongs to that lower layer.\n"

// fixPRRefusedPushRule closes every fix-pr instruction
// (hivecommons/hive#23927): an agent whose push GitHub refused for the
// missing workflow scope kept the PR's .github/workflows files at their old
// versions to get a push through, so the PR reverted 22 upstream workflow
// files, broke CI and grew from 15 files to 33. The refusal is the
// contributor's tooling, not the PR's to work around; the hub reads it from
// the run's report and books a push hold.
const fixPRRefusedPushRule = "\nIf GitHub refuses your push (for example `refusing to allow ... to create or update workflow ... without workflow scope`), do NOT change the PR to get a push through: " +
	"never revert, drop or keep at an older version any file the base branch changed (workflow files under .github/ included), and never rewrite the branch so those files are left out. " +
	"Stop, push nothing else, and end the run reporting the refused push as your tooling failure, with GitHub's refusal quoted word for word as the reason. " +
	"The hive then stops sending you this repository's fixes, and the PR goes to the hive's adoption or a maintainer.\n"

// fixPRLentPushInstruction is the work paragraph of a fix-pr task the hive
// lent a push key (hivecommons/hive#25022). $HIVE_FIX_PUSH is a placeholder
// the relay replaces with its push command, which pushes with the lent key.
func fixPRLentPushInstruction(pr WSFixPR) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nWork on the EXISTING PR: run \"gh pr checkout %d --repo %s\", fix the cause, and commit with your own name and sign-off. Do not run \"git push\": it will be refused. When your commits are ready, run this from the checkout:\n\n", pr.Number, pr.Repo)
	fmt.Fprintf(&b, "    $HIVE_FIX_PUSH --pr %s#%d\n\n", pr.Repo, pr.Number)
	b.WriteString("It adds your commits on top of the PR's branch. ")
	if pr.MessageRewrite {
		// The repair paragraph below asks for one rewrite, so the rule names
		// it (hivecommons/hive#28004).
		b.WriteString("Never rebase, squash or amend the author's commits yourself: this command does not push that. The one exception is the --drop-ai-credit run described below, which rewrites the commit messages for you and is allowed. When the PR needs the base branch, merge it. ")
	} else {
		b.WriteString("It cannot force-push, so never rebase, squash or amend the author's commits; when the PR needs the base branch, merge it instead. ")
	}
	b.WriteString("It cannot push changes under .github/workflows/, including ones a merge of the base branch brings in. If the fix needs them, stop and report it as blocked, with a reason that begins `" + fixNeedsWorkflowsMarker + ":` and names the file and the change; the hive then lends no other key for this commit. ")
	b.WriteString("Do not open a new PR. If the command reports a refusal, do not work around it: end the run and quote its message.\n")
	return b.String()
}

// fixPRAuthorWords names a PR's author for the lent prompt.
func fixPRAuthorWords(author string) string {
	if author == "" {
		return "Another contributor"
	}
	return "@" + author
}

// fixPRRerouteInstruction is the work paragraph of a rerouted fix: the PR
// is another contributor's, whose fork branch this relay most likely cannot
// push to, so the fix lands as a replacement PR that carries the original
// commits and sign-off.
func fixPRRerouteInstruction(pr WSFixPR) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nThis PR is NOT yours: it belongs to @%s, whose hive has not acted on it", pr.RerouteFrom)
	if pr.RerouteBy != "" {
		fmt.Fprintf(&b, ", and @%s rerouted the follow-up work to you", pr.RerouteBy)
	}
	b.WriteString(".")
	if pr.RerouteReason != "" {
		fmt.Fprintf(&b, " Return reason: %s.", pr.RerouteReason)
	}
	b.WriteString("\n\n")
	b.WriteString(fixPRForeignCarryInstruction(pr))
	return b.String()
}

// fixPRReleasedInstruction is the work paragraph of a released fix: the PR
// was released to the unclaimed queue rather than addressed to this relay,
// so any relay, hive lane or person may take it; this relay is the one
// picking it up. The carrying rule is the reroute's.
func fixPRReleasedInstruction(pr WSFixPR) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nThis PR is NOT yours: it belongs to @%s", pr.RerouteFrom)
	if pr.RerouteBy != "" {
		fmt.Fprintf(&b, " and @%s released its follow-up work to the unclaimed fix queue", pr.RerouteBy)
	} else {
		b.WriteString(", whose follow-up work was released to the unclaimed fix queue")
	}
	b.WriteString(", so any relay, hive lane or person may take it; you are the one picking it up.")
	if pr.RerouteReason != "" {
		fmt.Fprintf(&b, " Why it needs work: %s.", pr.RerouteReason)
	}
	b.WriteString("\n\n")
	b.WriteString(fixPRForeignCarryInstruction(pr))
	return b.String()
}

// fixPRForeignCarryInstruction is how a relay carries another author's PR:
// push to the branch when GitHub allows it, else open a replacement PR that
// carries the original commits and sign-off. Shared by the reroute and the
// unclaimed-queue release paragraphs.
func fixPRForeignCarryInstruction(pr WSFixPR) string {
	var b strings.Builder
	b.WriteString("Fetch the PR's head and work from it. If you can push to its branch (same-repo head, or maintainer_can_modify), fix the cause there and push a new head with your DCO sign-off added to your commits only. ")
	fmt.Fprintf(&b, "Otherwise open a replacement PR from a branch that carries @%s's commits UNCHANGED (their authorship and Signed-off-by stay), add your fix commits with your own sign-off on top, and put `Supersedes %s#%d` in the body so the hive links and closes the original when yours merges. ", pr.RerouteFrom, pr.Repo, pr.Number)
	b.WriteString("Do not rewrite or squash the original author's commits.\n")
	return b.String()
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// fixPRAuthor is the author of repo#number as the stage record holds it
// (hivecommons/hive#24967), for a queued item whose enqueueing path did not
// know the author. The stage lane maintains Record.Author precisely so the
// hub can answer author questions from the store alone, with no GitHub call
// (hivecommons/hive#12502). Empty when there is no record or no author: the
// rework row then renders without one, as before.
func (h *ContributeWSHub) fixPRAuthor(repo string, number int) string {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return ""
	}
	store := h.stageStoreOrShared()
	if store == nil {
		return ""
	}
	rec, _ := store.Get(stagelabels.Key(h.canonicalRepoKey(repo), number))
	return strings.TrimSpace(rec.Author)
}

// fixQueue returns the hub's scheduler, creating it lazily so tests that build
// a hub by struct literal still get one.
func (h *ContributeWSHub) fixQueue() *fixqueue.Scheduler {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixSched == nil {
		h.fixSched = fixqueue.New(fixqueue.Options{
			MinFocusWindow: h.minFocusWindow(),
			// Saturated-mode admission (#22651) ranks queued fixes by how
			// close their PR is to merging, from the facts the eval cycle
			// publishes.
			Closeness: cipressure.DefaultBook.Get,
		})
		h.fixSched.SetLogger(func(event, user string, d fixqueue.Dispatch, queued int) {
			prs := make([]string, 0, len(d.Items))
			for _, it := range d.Items {
				prs = append(prs, it.Key())
			}
			args := []any{"username", user, "dispatch", d.ID, "mode", d.Mode, "prs", prs, "queued", queued}
			if d.Reason != "" {
				args = append(args, "reason", d.Reason)
			}
			h.logger.Info("[contribute-ws] fix queue "+event, args...)
		})
	}
	h.fixSched.SetMinFocusWindow(h.minFocusWindow())
	return h.fixSched
}

func (h *ContributeWSHub) minFocusWindow() time.Duration {
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Contribute.EffectiveMinFocusWindow()
	}
	return fixqueue.DefaultMinFocusWindow
}

func (h *ContributeWSHub) presenceWindow() time.Duration {
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Governor.Labels.Stage.EffectivePresenceWindow()
	}
	return 15 * time.Minute
}

func (h *ContributeWSHub) maxParallelFixes() int {
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.Contribute.EffectiveMaxParallelFixes()
	}
	return 2
}

// fixCapacity derives the relay connection's fix capacity from what it
// advertised, bounded by contribute.max_parallel_fixes. The relay's
// `max_parallel_fixes` counts fix sub-sessions BESIDE its primary session
// (the relay's HIVE_MAX_PARALLEL_FIXES), so total sessions = declared+1; the
// config leaf is the ceiling on that same count. The ceiling is per relay
// connection (hivecommons/hive#25905): a contributor running several relays
// can hold that many fixes on each, so their fleet-wide total is relays ×
// capacity. An unadvertised relay reads as capacity 1 without parallel
// sessions (preempt mode).
func (h *ContributeWSHub) fixCapacity(c *ContributorConnection) fixqueue.Capacity {
	cap := fixqueue.Capacity{Max: 1}
	if c == nil {
		return cap
	}
	// The queue is global; the slots are this connection's own, not its
	// contributor's (#24841, hivecommons/hive#25905).
	if c.profile != nil {
		cap.Holder = strings.ToLower(c.profile.GitHubUsername)
	}
	if c.capabilities == nil {
		return cap
	}
	if c.capabilities.DeclaresCapability(capParallelSessions) {
		fixes := c.capabilities.MaxParallelFixes
		if fixes < 1 {
			fixes = 1
		}
		if ceiling := h.maxParallelFixes(); fixes > ceiling {
			fixes = ceiling
		}
		if fixes >= 1 {
			cap.Parallel = true
			cap.Max = fixes + 1
		}
	}
	return cap
}

// relaySupportsFixPR reports whether the relay understands fix-pr tasks.
func relaySupportsFixPR(c *ContributorConnection) bool {
	return c != nil && c.capabilities != nil && c.capabilities.DeclaresCapability(capFixPRInterrupt)
}

// liveConnectionsFor returns the author's live connections, freshest pong
// first, and whether any heartbeat is within the presence window.
func (h *ContributeWSHub) liveConnectionsFor(username string, now time.Time) (conns []*ContributorConnection, online bool) {
	window := h.presenceWindow()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		match := c.profile != nil && strings.EqualFold(c.profile.GitHubUsername, username)
		pong := c.lastPong
		c.mu.Unlock()
		if !match {
			continue
		}
		conns = append(conns, c)
		if !pong.IsZero() && now.Sub(pong) <= window {
			online = true
		}
	}
	return conns, online
}

// isRelayContributor reports whether username has a contributor profile on
// this hive (so a fix can wait in their queue even while they are offline).
func isRelayContributor(username string) bool {
	p, err := loadContributorProfile(username)
	return err == nil && p != nil && p.GitHubUsername != "" && p.TrustTier != "revoked"
}

var _ automerge.ContributorPresenceSource = (*ContributeWSHub)(nil)

// Presence implements automerge.ContributorPresenceSource: whether username
// has a contributor profile here, whether a relay heartbeat is within the
// presence window now, and the freshest heartbeat seen on any live
// connection (falls back to the profile's last_active for a relay that has
// since disconnected).
func (h *ContributeWSHub) Presence(_ context.Context, username string) automerge.ContributorPresence {
	return h.presenceAt(time.Now(), username)
}

// presenceAt is Presence against a caller-supplied clock, so a sweep that
// judges presence at its own `now` (a test's driven clock, or a tick that
// bounds the whole pass) reads the SAME instant it releases at.
func (h *ContributeWSHub) presenceAt(now time.Time, username string) automerge.ContributorPresence {
	username = strings.TrimSpace(username)
	if username == "" {
		return automerge.ContributorPresence{}
	}
	conns, online := h.liveConnectionsFor(username, now)
	out := automerge.ContributorPresence{Online: online, Registered: len(conns) > 0}
	for _, c := range conns {
		c.mu.Lock()
		pong := c.lastPong
		c.mu.Unlock()
		if pong.After(out.LastSeen) {
			out.LastSeen = pong
		}
	}
	if p, err := loadContributorProfile(username); err == nil && p != nil && p.GitHubUsername != "" && p.TrustTier != "revoked" {
		out.Registered = true
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(p.LastActive)); err == nil && t.After(out.LastSeen) {
			out.LastSeen = t
		}
	}
	return out
}

// Nudge implements automerge.ContributorNudgeSink.
func (h *ContributeWSHub) Nudge(_ context.Context, n automerge.ContributorNudge) automerge.ContributorNudgeOutcome {
	out := automerge.ContributorNudgeOutcome{Mode: string(fixqueue.ModeComment)}
	author := strings.TrimSpace(n.Author)
	if author == "" {
		return out
	}
	now := time.Now()
	conns, online := h.liveConnectionsFor(author, now)
	out.Online = online
	if len(conns) == 0 && !isRelayContributor(author) {
		// External contributor: GitHub comment only.
		return out
	}
	repo := h.canonicalRepoKey(nudgeFixRepo(n))
	// hivecommons/hive#24966: a hold on this one PR keeps it off the author's
	// relay only (takeableFixes). The PR is still queued, so any other relay
	// can take its new head.
	_, prHeld := h.contributorPushHeldLogin(author, repo, n.Number, now)
	out.PRPushHeld = prHeld
	if hold, held := h.contributorRepoPushHeldLogin(author, repo, now); held {
		// hivecommons/hive#23927: the author's relay cannot push to this
		// repository, so a fix-pr would only be refused again or worked
		// around. Nothing is queued; the stage engine reads the same hold
		// (PushHeld) and adopts the PR or hands it to a person.
		out.PushHeld = true
		h.logger.Info("[contribute-ws] fix queue: nudge not queued, the author is push-held from the repository",
			"username", author, "pr", fixqueue.Key(nudgeFixRepo(n), n.Number), "held_until", hold.Until.UTC().Format(time.RFC3339))
		return out
	}
	item := fixqueue.Item{
		Repo: nudgeFixRepo(n), Number: n.Number, HeadSHA: n.HeadSHA, Title: n.Title, URL: n.URL,
		OpenedAt: n.OpenedAt, HumanChangesRequested: n.HumanChangesRequested,
		Cause:   fixqueue.Cause{Check: firstOf(n.FailingChecks), Signature: n.Reason},
		Summary: strings.Join(append(append([]string(nil), n.FailingChecks...), n.ReviewAsks...), "; "),
		// The nudge's author is the PR's author (#24967).
		Author: author,
	}
	sched := h.fixQueue()
	// Enqueue to global queue (user parameter is ignored in global queue).
	sched.Enqueue(author, item)
	h.rememberFixOwner(author, item.Key())
	out.Mode = "queued"
	if online && !prHeld {
		failed := h.beginFixWait()
		defer h.endFixWait()
		if msg := h.dispatchFixes(conns, false); msg != nil {
			out.Mode = msg.Mode
			if reason, refused := h.awaitFixTaskRefusal(msg.TaskID, failed); refused {
				out.Mode = "queued"
				out.RelayFailed = true
				out.RelayError = reason
			}
		}
	}
	if _, held := h.FixWorkFor(author, item.Repo, item.Number); !held {
		// The dispatch check found the PR merged or closed and dropped it.
		out.Mode = string(fixqueue.ModeComment)
	}
	st := sched.Status("", fixqueue.Capacity{Max: 1})
	out.QueueDepth = st.Queued
	return out
}

// nudgeFixRepo is the owner/name a nudged PR is queued under. Resolve keys
// on owner/name, and the relay records the fix task's repo as the one it
// is authorized for, so the queue never takes the bare configured name the
// nudge's Display carries on a hive whose repos are listed without the org
// (that spelling left a merged PR in the queue: Resolve could not find it).
func nudgeFixRepo(n automerge.ContributorNudge) string {
	owner, repo := strings.TrimSpace(n.Owner), strings.TrimSpace(n.Repo)
	if owner != "" && repo != "" {
		return owner + "/" + repo
	}
	if display := strings.TrimSpace(n.Display); display != "" {
		return display
	}
	return owner + "/" + repo
}

// Resolve implements automerge.ContributorNudgeSink: the PR left stage 072.
// It keeps the PR's rework requeue budget: the budget is per head, and a PR
// that leaves 072 and comes back on the same head must not get a fresh one
// (hivecommons/hive#25169).
func (h *ContributeWSHub) Resolve(_ context.Context, owner, repo string, number int) {
	full := owner + "/" + repo
	key := fixqueue.Key(full, number)
	h.fixQueueMu.Lock()
	sched := h.fixSched
	owners := map[string]bool{}
	for user, owned := range h.fixOwners {
		if owned[key] {
			owners[user] = true
		}
	}
	h.fixQueueMu.Unlock()
	if sched == nil || len(owners) == 0 {
		return
	}
	if now := time.Now(); h.fixRunsWhileChecksPending(full, number, now) || h.fixRunsForReviewAsk(full, number, now) || h.fixRunsForFailedCheck(full, number, now) {
		return
	}
	// Global queue uses empty string as the scheduler's user key, but Nudge
	// recorded ownership under the author and a reroute under its target:
	// every entry for the key must go, or a stale owner keeps the PR looking
	// owned (contribute_rework_lookup.go) after it left stage 072.
	sched.RemoveFor("", full, number, fixRemoveLeftStage072)
	for user := range owners {
		h.forgetFixOwner(user, key)
	}
}

// fixRunsWhileChecksPending reports that repo#number left stage 072 only
// because a check is not yet finished on the head a live fix dispatch works
// on — running, queued, or a read of it the API could not verify (the head
// is as red as it was either way), so the worker keeps its task and push
// key until it finishes. A new head, a head no longer waiting on a check
// (one that stays review-pending only for review has finished its checks,
// and a confirmed reporting stall has stopped them without a verdict) or an
// ended dispatch does not count. The stage pass writes the record before it
// calls Resolve, so the last hop is the move being reported and the record's
// reason is the one that pass classified the PR at; the pass also notes its
// activity — the PR's own head — before the report, so the ActivityHead read
// here is never a pass behind the head move that ends the keep.
func (h *ContributeWSHub) fixRunsWhileChecksPending(repo string, number int, now time.Time) bool {
	rec, ok := h.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	if !ok || rec.Stage != stagelabels.ReviewPending || len(rec.History) == 0 {
		return false
	}
	hop := rec.History[len(rec.History)-1]
	if hop.From != stagelabels.ReturnedToContributor || hop.Head == "" {
		return false
	}
	// The hop names the wait that earned the keep — a check not yet finished
	// on this head — and the record's own reason must still be one, judged
	// by the same cistatus.ReasonAwaitsCheck the report side (resolveNudge's
	// leftReviewPendingAfterPendingCheck) uses, so a removal that report
	// asks for is never re-kept. A green head waiting only on review stays
	// at ReviewPending under review-gate:… and a same-stage reason change
	// appends no hop, so the hop alone would keep naming a finished check;
	// and a pending reason commit_ci.go rewrites to ci-reporting-unverified
	// after an API read error still waits on the check, while
	// ci-reporting-stalled — a check that has provably stopped — does not
	// (review of hivecommons/hive#27141).
	if !cistatus.ReasonAwaitsCheck(hop.Reason) || !cistatus.ReasonAwaitsCheck(rec.Reason) {
		return false
	}
	d, live := h.liveFixDispatchFor(repo, number, now)
	if !live {
		return false
	}
	for _, it := range d.Items {
		if it.Number == number && sameLaneRepo(it.Repo, repo) {
			// The dispatch must work on the PR's own head (ActivityHead,
			// noted by the reporting pass before it reports): a check
			// running on a newer head is not the check the dispatch works
			// on. The hop's head can be older than both: a push at the same
			// stage appends no hop, and a fix is also handed out while the
			// PR already waits on a check. It stands in only when no
			// activity was noted.
			head := rec.ActivityHead
			if head == "" {
				head = hop.Head
			}
			return strings.EqualFold(it.HeadSHA, head)
		}
	}
	return false
}

// fixRunsForReviewAsk reports that a live fix dispatch works on a change a
// reviewer asked for on repo#number's own head, while the PR sits at
// review-pending. The rework lane reads one blocking perspective before the
// stage pass reads the review, so the pass can still say the head only waits
// for a verdict. The lane would offer the same head again at once. A new head
// or a move to another stage does not count, and the task ends.
func (h *ContributeWSHub) fixRunsForReviewAsk(repo string, number int, now time.Time) bool {
	rec, ok := h.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	if !ok || rec.Stage != stagelabels.ReviewPending || rec.ActivityHead == "" {
		return false
	}
	d, live := h.liveFixDispatchFor(repo, number, now)
	if !live {
		return false
	}
	for _, it := range d.Items {
		if it.Number == number && sameLaneRepo(it.Repo, repo) {
			return strings.EqualFold(it.HeadSHA, rec.ActivityHead) && strings.Contains(it.Summary, laneReworkReviewLead)
		}
	}
	return false
}

// fixRunsForFailedCheck reports that a live fix dispatch works on a check that
// failed on repo#number's own head while other checks of that head still run.
// The reviewers can approve the head meanwhile, which moves the PR to
// reviewed, but the failed check is still there and the rework lane would
// offer the same head again at once. Review-pending counts too: the PR is
// there before the approval, and again if the approval is withdrawn. A new
// head, or checks that all finished, does not count, and the task ends: the
// stage pass reports from a reviewed record, or one that fell from reviewed
// back to review-pending, on every pass while its reason still waits on a
// check (resolveNudge's reviewedWaitsOnCheck), so this keep is re-judged each
// pass and ends when its wait does instead of riding out the worker's lease.
func (h *ContributeWSHub) fixRunsForFailedCheck(repo string, number int, now time.Time) bool {
	rec, ok := h.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	if !ok || rec.ActivityHead == "" || !cistatus.ReasonAwaitsCheck(rec.Reason) ||
		(rec.Stage != stagelabels.ReviewPending && rec.Stage != stagelabels.Reviewed) {
		return false
	}
	d, live := h.liveFixDispatchFor(repo, number, now)
	if !live {
		return false
	}
	for _, it := range d.Items {
		if it.Number == number && sameLaneRepo(it.Repo, repo) {
			// A dispatch built from the stage reason names the check in
			// Cause and lists bare check names; the lane's own ask for a
			// waiting head clears Cause.Check and opens with a lead.
			return strings.EqualFold(it.HeadSHA, rec.ActivityHead) &&
				(it.Cause.Check != "" || strings.HasPrefix(it.Summary, laneReworkChecksLead) || strings.HasPrefix(it.Summary, laneReworkCheckAsk))
		}
	}
	return false
}

func firstOf(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

// rememberFixOwner records that user's queue holds key so Resolve can find it.
func (h *ContributeWSHub) rememberFixOwner(user, key string) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixOwners == nil {
		h.fixOwners = map[string]map[string]bool{}
	}
	u := strings.ToLower(user)
	if h.fixOwners[u] == nil {
		h.fixOwners[u] = map[string]bool{}
	}
	h.fixOwners[u][key] = true
}

func (h *ContributeWSHub) forgetFixOwner(user, key string) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	u := strings.ToLower(user)
	if h.fixOwners[u] != nil {
		delete(h.fixOwners[u], key)
	}
}

// dispatchFixes hands out as many queued fixes as capacity allows,
// to the freshest fix-pr-capable connection. boundary=true means the relay
// asked for its next task (nothing running); the first dispatched message is
// returned so the caller can reply with it instead of an issue.
func (h *ContributeWSHub) dispatchFixes(conns []*ContributorConnection, boundary bool) *WSMessage {
	msg, _ := h.dispatchFixesHeld(conns, boundary)
	return msg
}

// dispatchFixesHeld is dispatchFixes that also reports whether dispatch
// stopped without serving anything the target can take: a queued PR's state
// could not be read (dropClosedFixes), or work is queued and none of it is
// offerable to this relay (another author's recorded direction, a repository
// the target is push-held from, or a PR whose branch the target's contributor
// cannot push to — hivecommons/hive#25016).
func (h *ContributeWSHub) dispatchFixesHeld(conns []*ContributorConnection, boundary bool) (*WSMessage, bool) {
	// One dispatch pass at a time, hub-wide. The held count this pass books
	// against is derived from the target's fixTasks, which the send records
	// only at the end of the pass, so two racing passes (a nudge, a refill,
	// the relay's own `ready`) could both read an empty slot set and book two
	// fix tasks for one connection's capacity (hivecommons/hive#25905). The
	// send stays inside the lock so the next pass sees the task this one
	// booked.
	verdict := newFixVerdict(h.server, time.Now()) // #28659; read before the lock, never inside it
	h.fixDispatchMu.Lock()
	defer h.fixDispatchMu.Unlock()
	var target *ContributorConnection
	var targetPong time.Time
	for _, c := range conns {
		if !relaySupportsFixPR(c) || h.relayWriteHold(c) != "" {
			continue
		}
		// hivecommons/hive#26207: no pushed fix to a socket whose read loop
		// has exited either. The pull paths (selectTask, selectFixTask)
		// give up on a cancelled connection; a nudge or a completion
		// refill must not lease a queue item to a relay nobody reads,
		// recovered only by lease TTL. A just-dropped relay can be the
		// freshest target — its lastPong predates the close by seconds —
		// so it is skipped here, not outranked.
		if c.selectionCancelled.Load() {
			continue
		}
		c.mu.Lock()
		pong := c.lastPong
		// #24113 / #24191: a relay still pending its model, or held on one
		// the hive refuses, takes no fix either.
		pending := c.modelHeldLocked()
		c.mu.Unlock()
		if pending {
			continue
		}
		// hivecommons/hive#26207: a pushed fix is consumer work too; a
		// producer role with no work lane is not a target for it.
		if h.producerWithoutLane(c) {
			continue
		}
		// hivecommons/hive#26131: a pushed fix (a nudge, a completion
		// refill) is new work too, and Drain mode holds this relay's role.
		if _, _, drained := h.producerDrainHoldsConnection(c, time.Now().UTC()); drained {
			continue
		}
		// hivecommons/hive#26195: nor to a relay whose role the governor's
		// cadence is holding.
		if _, waiting := h.roleCadenceHoldsConnection(c, time.Now().UTC()); waiting {
			continue
		}
		// A contributor whose provider account is out of quota takes no fix
		// either (contribute_quota_hold.go): every fix handed to an exhausted
		// plan fails in seconds and used to burn the PR's relay-delivery
		// attempts (#26175). The hold is identity-wide, so this one check
		// covers every repository; the issue path refuses the same
		// contributor in selectTaskPass with the hold's notice.
		if _, quotaHeld := h.contributorQuotaHoldActive(identityOf(c), time.Now()); quotaHeld {
			continue
		}
		if target == nil || h.betterFixTarget(c, target, pong.After(targetPong)) {
			target, targetPong = c, pong
		}
	}
	if target == nil {
		return nil, false
	}
	sched := h.fixQueue()
	cap := h.fixCapacity(target)
	var first *WSMessage
	held := false
	for {
		// Slots are this connection's own, not the whole queue's and not its
		// contributor's: several relays of one contributor share the global
		// queue, and one relay holding a fix must not fill every other
		// relay's slots (hivecommons/hive#25905). Recomputed each turn
		// because sendFixTask adds the dispatch to the connection.
		heldNow := h.connectionHeldFixes(target)
		cap.Held = &heldNow
		// hivecommons/hive#22732: a push to a relay that runs nothing has
		// nothing to park or run beside, so it is a boundary dispatch too:
		// no preempt/spawn sentence in the prompt, no preemption booked.
		// Unlike a `ready`, it still waits out a refused fix's backoff.
		atBoundary := boundary || fixTargetIdle(target)
		// Work out what this relay can take BEFORE asking the scheduler:
		// the Accept filter runs with the scheduler's lock held, so it must
		// not call GitHub (hivecommons/hive#25016). Rebuilt each turn; the
		// access caches make that cheap.
		queued := sched.Queued("")
		takeable := h.takeableFixes(target, queued)
		// One PR, one fixer (hivecommons/hive#25978): a PR somebody is
		// fixing already is not this relay's to take, so the preview skips to
		// the next candidate. bookFixDispatch decides again under the
		// exclusion lock.
		takeable = h.withoutHeldFixes(target, boundary, takeable, queued)
		// Fixes outside merge trains first (#26263); none the one verdict gives another worker (#28659).
		takeable = h.withoutVerdictWithheldFixes(verdict, h.withoutTrainWaitingFixes(takeable, queued, time.Now()), queued)
		// At a `ready`, rework nobody holds is shared in turn across the
		// contributors waiting for it, after the pull request's own
		// contributor had its window (hivecommons/hive#26265). A push to a
		// connected relay is not an ask and is not rotated.
		if boundary {
			takeable = h.withoutTurnWithheldFixes(target, takeable, queued)
		}
		// Own work first: the PRs the relay's contributor can push with
		// their own login (hivecommons/hive#25022).
		accept := func(it fixqueue.Item) bool { return takeable[it.Key()] == fixTakeOwn }
		if atBoundary && !boundary && sched.BackingOffFor(accept) {
			break
		}
		next := sched.NextFor(cap, atBoundary, accept)
		lent := false
		if len(next) == 0 {
			// Then one PR the hive lends a push key for, alone: the key is
			// for one repository and one task, so it is never coalesced
			// with another PR.
			if key := firstLentFix(queued, takeable); key != "" {
				lentAccept := func(it fixqueue.Item) bool { return it.Key() == key }
				if next = sched.NextFor(cap, atBoundary, lentAccept); len(next) > 0 {
					accept, lent = lentAccept, true
				}
			}
		}
		if len(next) == 0 {
			// Work is queued, and none of it is for this relay: let it take
			// ordinary work. Busy slots are not a hold (selectFixTask
			// answers fix_pr_in_flight for those on its own).
			held = len(takeable) == 0 && sched.Pending("")
			break
		}
		dropped, hold := h.dropClosedFixes("", next)
		if hold {
			held = true
			break
		}
		if dropped {
			// The queue changed under the preview: look again.
			continue
		}
		d := h.bookFixDispatch(sched, cap, atBoundary, next, accept, fixerAsker{relay: target, idle: boundary})
		if d == nil {
			continue // A concurrent nudge or dispatch changed the preview.
		}
		if boundary {
			h.rotationRelayGrantFixes(target, d)
		}
		// At a boundary the `ready` handler ships the returned message
		// itself; pushing it here as well delivered the same task twice,
		// and the relay ran it both as its primary task and in a parallel
		// fix session.
		// A lent hand-out reads the head in markFixTaskLent.
		if !lent {
			h.refreshFixHeads(d)
		}
		msg := h.sendFixTaskFor(target, d, !boundary, lent)
		if !boundary {
			// A relay handed a fix outside a `ready` is busy now: it no
			// longer waits for a turn in the round-robin.
			h.rotationRelayForget(target)
			h.logPushedFix(target, msg)
			h.recordPushedFix(target, msg)
		}
		if first == nil {
			first = &msg
		}
		if boundary {
			// One fix per `ready`: the relay asks again when it is done.
			break
		}
	}
	return first, held
}

// bookFixDispatch pops the previewed items into a dispatch and marks it as
// being sent in the same step: releaseOrphanedFixes reads the scheduler's
// in-flight set under fixSendMu too, so it never sees the dispatch booked
// but unmarked. The mark lasts until sendFixTask returns, by which time the
// connection holds the dispatch (hivecommons/hive#24085). accept is the same
// filter NextFor previewed with (hivecommons/hive#25016). nil also means a
// lane worker claimed one of the previewed PRs in the meantime.
func (h *ContributeWSHub) bookFixDispatch(sched *fixqueue.Scheduler, cap fixqueue.Capacity, boundary bool, next []fixqueue.Item, accept fixqueue.Accept, asker fixerAsker) *fixqueue.Dispatch {
	// The fix queue's half of "one PR, one fixer" (hivecommons/hive#25978),
	// decided here because this is the only place a dispatch is booked: the
	// lane is re-read and the items popped under fixerExclusionMu, which a
	// lane claim also holds from its own check to its own write. A PR a lane
	// worker claimed since the preview is not booked; the pass looks again
	// and its filter then skips it. Taken before fixSendMu
	// (fixer_exclusivity.go has the order).
	unlockFixers, free := h.lockFixersForDispatch(next, asker)
	defer unlockFixers()
	if !free {
		return nil
	}
	h.fixSendMu.Lock()
	defer h.fixSendMu.Unlock()
	d := sched.DispatchCheckedFor("", cap, boundary, next, accept)
	if d == nil {
		return nil
	}
	if h.fixSending == nil {
		h.fixSending = map[string]bool{}
	}
	h.fixSending[d.ID] = true
	return d
}

// fixTargetIdle reports whether c runs no task: no primary task from this
// hub, no fix-pr it has not reported on, no refilled primary fix still
// unseen, and no other hive's task (busy_elsewhere). A fix pushed to it
// becomes its primary task (bin/contributor-relay.js, "running as the
// primary task"), so it interrupts nothing.
func fixTargetIdle(c *ContributorConnection) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentTask == nil && len(c.fixTasks) == 0 && c.unseenPrimaryFix == "" && !c.busyElsewhere
}

// connectionHeldFixes is how many fix tasks occupy the connection's slots: the
// ones it holds, plus any of its contributor's dispatches that no live
// connection holds (an orphan released at the next `ready`). It fills
// fixqueue.Capacity.Held so the scheduler tests this connection's slots rather
// than a queue-wide or contributor-wide in-flight count
// (hivecommons/hive#25905). Counting orphans keeps a dispatch booked on a
// dropped socket filling its contributor's slot instead of silently letting
// two fixes run for one capacity (hivecommons/hive#21890). Read under
// fixDispatchMu (dispatchFixesHeld), so no concurrent send can record a task
// between this count and the booking that tests it.
func (h *ContributeWSHub) connectionHeldFixes(c *ContributorConnection) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	held := len(c.fixTasks)
	login := ""
	if c.profile != nil {
		login = c.profile.GitHubUsername
	}
	c.mu.Unlock()
	return held + h.orphanFixDispatches(login)
}

// orphanFixDispatches counts login's in-flight dispatches no live connection
// holds and that are not still being sent. It is the same reading
// releaseOrphanedFixes acts on, taken under fixSendMu so a dispatch mid-send
// is never mistaken for an orphan (hivecommons/hive#24085).
func (h *ContributeWSHub) orphanFixDispatches(login string) int {
	login = strings.TrimSpace(login)
	if login == "" {
		return 0
	}
	h.fixSendMu.Lock()
	inFlight := slices.DeleteFunc(h.fixQueue().InFlight(""), func(d fixqueue.Dispatch) bool { return h.fixSending[d.ID] })
	h.fixSendMu.Unlock()
	if len(inFlight) == 0 {
		return 0
	}
	held := h.heldFixTaskIDs()
	n := 0
	for _, d := range inFlight {
		if !held[d.ID] && strings.EqualFold(strings.TrimSpace(d.Holder), login) {
			n++
		}
	}
	return n
}

// dropClosedFixes removes PRs whose queued work no longer applies (closed,
// superseded CI head, carried in a stack or conflict cleared). A read error
// holds the fix until the next pass; at a boundary the relay gets ordinary
// work meanwhile.
func (h *ContributeWSHub) dropClosedFixes(user string, items []fixqueue.Item) (dropped, hold bool) {
	sched := h.fixQueue()
	for _, it := range items {
		if h.repoArchived(it.Repo) {
			h.dropArchivedFix("", it)
			h.noteReleaseDropped(it, fixRemoveRepoArchived)
			dropped = true
			continue
		}
		if winner := h.stageStoreOrShared().DuplicateHeldBy(h.canonicalRepoKey(it.Repo), it.Number); winner > 0 {
			sched.RemoveFor("", it.Repo, it.Number, fixRemoveDuplicate)
			h.forgetFixOwner("", it.Key())
			h.rotationUnkeepFix(it)
			h.noteReleaseDropped(it, fixRemoveDuplicate)
			h.logger.Info("[contribute-ws] fix queue: dropped a PR held as a duplicate", "pr", it.Key(), "winner", winner)
			dropped = true
			continue
		}
		// In the global queue model, push-held checks are done at dispatch time
		// by selecting only relays that can push to the repo.
		if it.Cause.Signature == authorDirectionReason {
			// The direction the item was queued on is re-read from its source
			// rather than trusted from the queue copy: the row can leave
			// 085-needs-decision or the direction can be cleared, replaced
			// or expire without moving the head (hivecommons/hive#24372).
			ask, owed := h.authorDirectionOwed(it, time.Now())
			if !owed {
				sched.RemoveFor("", it.Repo, it.Number, fixRemoveReasonCleared)
				h.forgetFixOwner("", it.Key())
				h.logger.Info("[contribute-ws] fix queue: dropped a direction whose row left 085 or whose direction no longer holds", "pr", it.Key(), "head", shortSHA(it.HeadSHA))
				dropped = true
				continue
			}
			if ask != it.Summary {
				// Replaced after queueing: the relay gets the text the source
				// holds now. Enqueue updates the queued item in place.
				fresh := it
				fresh.Summary = ask
				sched.Enqueue("", fresh)
				dropped = true
				continue
			}
		}
		state, reason, err := h.fixPRStateOf(context.Background(), it)
		if err != nil {
			if fixPRReadDeferred(err) {
				h.logger.Debug("[contribute-ws] fix queue: PR state read deferred by api pacing; holding the dispatch", "pr", it.Key(), "error", err)
			} else {
				h.logger.Warn("[contribute-ws] fix queue: could not read the PR's state; holding the dispatch", "pr", it.Key(), "error", err)
			}
			return dropped, true
		}
		if state == fixPRStateArchived {
			h.noteRepoArchived(it.Repo)
			h.dropArchivedFix("", it)
			h.noteReleaseDropped(it, fixRemoveRepoArchived)
			dropped = true
			continue
		}
		if state == fixPRStateHeadMoved {
			if sched.RemoveQueued("", it, fixRemoveReasonCleared) {
				h.forgetFixOwner("", it.Key())
				h.rotationUnkeepFix(it)
				h.noteReleaseDropped(it, releaseDroppedHeadMoved)
				h.logger.Info("[contribute-ws] fix queue: dropped work queued for a superseded head", "pr", it.Key(), "queued_head", shortSHA(it.HeadSHA), "current_head", shortSHA(reason))
			}
			dropped = true
			continue
		}
		if state != fixPRStateGone {
			if stack, carried := h.fixCarriedIn(it.Repo, it.Number, it.HeadSHA); carried {
				// Queued before a stack PR picked it up: the stack's CI is
				// the one to fix, so no fix-pr for the constituent.
				sched.RemoveFor("", it.Repo, it.Number, fixRemoveCarried)
				h.forgetFixOwner("", it.Key())
				h.rotationUnkeepFix(it)
				h.noteReleaseDropped(it, fixRemoveCarried)
				h.logger.Info("[contribute-ws] fix queue: dropped a PR carried by an open stack PR", "pr", it.Key(), "stack", stack, "head", shortSHA(it.HeadSHA))
				dropped = true
				continue
			}
			if stale := h.fixReasonStale(context.Background(), it); stale != "" {
				sched.RemoveFor("", it.Repo, it.Number, fixRemoveReasonCleared)
				h.forgetFixOwner("", it.Key())
				h.rotationUnkeepFix(it)
				h.noteReleaseDropped(it, stale)
				h.logger.Info("[contribute-ws] fix queue: dropped a PR whose queued reason no longer holds", "pr", it.Key(), "reason", it.Cause.Signature, "why", stale, "head", shortSHA(it.HeadSHA))
				dropped = true
				continue
			}
			if fresh, owed := h.currentFixAsk(it); !owed {
				sched.RemoveFor("", it.Repo, it.Number, fixRemoveOnlyTrustGate)
				h.forgetFixOwner("", it.Key())
				h.rotationUnkeepFix(it)
				h.noteReleaseDropped(it, fixRemoveOnlyTrustGate)
				h.logger.Info("[contribute-ws] fix queue: dropped a PR with only a trust gate and no defect on its head", "pr", it.Key(), "reason", it.Cause.Signature, "head", shortSHA(it.HeadSHA))
				dropped = true
			} else if fresh != it {
				// Enqueue updates the queued item in place.
				sched.Enqueue("", fresh)
				dropped = true
			}
			continue
		}
		sched.RemoveFor("", it.Repo, it.Number, fixRemovePRClosed)
		h.forgetFixOwner("", it.Key())
		h.rotationUnkeepFix(it)
		h.noteReleaseDropped(it, fixRemovePRClosed)
		h.logger.Info("[contribute-ws] fix queue: dropped a PR that is no longer open", "pr", it.Key(), "state", reason, "head", shortSHA(it.HeadSHA))
		dropped = true
	}
	return dropped, false
}

// fixCarriedIn reports whether repo#number, at head, is carried by an open
// stack PR as of the governor's last enumeration (hivecommons/hive#22615).
// No client means "not carried": the fix dispatches as before.
func (h *ContributeWSHub) fixCarriedIn(repo string, number int, head string) (int, bool) {
	if h.fixCarriedHook == nil && h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		if train, held := h.server.deps.GHClient.TrainHold(h.canonicalRepoKey(repo), number); held {
			return train, true
		}
	}
	return h.stackCarriedIn(repo, number, head)
}

// fixPRStateOf answers whether the queued PR is still open, from the state
// cache when it holds the repo (a cached copy inside its freshness bound
// costs nothing; an older one is re-read once), else with one PR read.
// reason says "merged" or "closed" for a gone PR. A read that fails is an
// error, never "open". For a check failure, a review finding, a fork branch
// update or a lane rework row tied to a head, read the live PR even if
// cached: after a restart the persisted nudge can predate a fix push, and a
// queued row can outlive its commit.
func (h *ContributeWSHub) fixPRStateOf(ctx context.Context, it fixqueue.Item) (fixPRState, string, error) {
	// A bare configured name is qualified here so it is never read as
	// "unchecked" (and so dispatched) for lack of an owner.
	repo, number := h.canonicalRepoKey(it.Repo), it.Number
	if h.fixPRStateHook != nil {
		return h.fixPRStateHook(ctx, repo, number)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return fixPRStateUnchecked, "", nil
	}
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || number <= 0 {
		return fixPRStateUnchecked, "", nil
	}
	client := h.server.deps.GHClient
	ctx, cancel := context.WithTimeout(github.WithRESTCaller(ctx, fixPRStateRESTCaller), fixPRStateTimeout)
	defer cancel()
	// A review finding is read on one head, like a check failure, so a queued
	// one is not handed out once the head moved (hivecommons/hive#27936).
	// The summary is read too: the lane can queue a finding under another reason.
	reviewAsk := stagelabels.IsReviewerChangesRequestedReason(it.Cause.Signature) || strings.Contains(it.Summary, laneReworkReviewLead)
	verifyHead := it.HeadSHA != "" && (it.HeadBound || reviewAsk || it.Cause.Check != "" || stagelabels.NudgeReasonSlug(it.Cause.Signature) == stagelabels.NudgeReasonCIFailure || it.Cause.Signature == authorDirectionReason || it.Cause.Signature == stageengineprstage.AutoMergeReasonForkWorkflowUpdate)
	if view := client.ForgeStateView(); !verifyHead && view != nil {
		if _, held := view.Snapshot(repo); held {
			_, open, err := view.ReadThrough(ctx, repo, forgestate.KindPR, number, 0)
			switch {
			case err == nil && open:
				return fixPRStateOpen, "", nil
			case err == nil:
				// The cache holds open PRs only: absent after a fresh read
				// means merged, closed or deleted.
				return fixPRStateGone, "merged or closed", nil
			case !errors.Is(err, forgestate.ErrStale) && !errors.Is(err, forgestate.ErrNotReady) && !errors.Is(err, forgestate.ErrUnknownRepo):
				return fixPRStateUnchecked, "", err
			}
			// A stale or not-yet-ready cache made no call: read the PR below.
		}
	}
	gh := client.GoGitHub()
	if gh == nil {
		return fixPRStateUnchecked, "", nil
	}
	pr, resp, err := gh.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		if resp != nil && resp.Response != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
			return fixPRStateGone, "not found", nil
		}
		return fixPRStateUnchecked, "", err
	}
	switch {
	case pr.GetMerged() || !pr.GetMergedAt().Time.IsZero():
		return fixPRStateGone, "merged", nil
	case pr.GetBase().GetRepo().GetArchived():
		return fixPRStateArchived, "archived", nil
	case !strings.EqualFold(pr.GetState(), "open"):
		return fixPRStateGone, "closed", nil
	}
	if verifyHead {
		head := pr.GetHead().GetSHA()
		if head == "" {
			return fixPRStateUnchecked, "", errors.New("open PR has no head SHA")
		}
		if !strings.EqualFold(head, it.HeadSHA) {
			return fixPRStateHeadMoved, head, nil
		}
	}
	return fixPRStateOpen, "", nil
}

// refreshFixHeads puts on d the head each of its PRs has now, before the task
// is built. A queued item can hold an older head (one that went back to the
// queue keeps the head of its first hand-out), and the relay counts any head
// other than the one it was handed as its own push. A read that fails or is
// deferred keeps the queued head.
func (h *ContributeWSHub) refreshFixHeads(d *fixqueue.Dispatch) {
	items := slices.Clone(d.Items)
	for i := range items {
		pr, err := h.fixPRRead(context.Background(), items[i].Repo, items[i].Number)
		if err != nil && !fixPRReadDeferred(err) {
			h.logger.Warn("[contribute-ws] fix queue: could not read the PR's head; the task goes out with the queued one", "pr", items[i].Key(), "error", err)
		}
		head := strings.TrimSpace(pr.GetHead().GetSHA())
		if head != "" {
			items[i].HeadSHA = head
		}
		items[i].HeadUnread = head == ""
	}
	d.Items = items
}

// sendFixTask builds the fix-pr task_assign for d and, when push is true,
// sends it on c (a boundary dispatch is sent by the `ready` handler). It
// clears d's being-sent mark (bookFixDispatch) when it returns: c holds the
// dispatch by then, so from there a dropped socket orphans it.
func (h *ContributeWSHub) sendFixTask(c *ContributorConnection, d *fixqueue.Dispatch, push bool) WSMessage {
	return h.sendFixTaskFor(c, d, push, false)
}

// sendFixTaskFor is sendFixTask for a dispatch the hive may lend a push key
// (hivecommons/hive#25022): when lent is true and d carries one PR, that PR
// says so with its head repository and branch from the cached PR facts, the
// prompt is the lent one, and the task's key entry is opened. The key itself
// is minted and sent only after task_accepted (deliverFixPushKey).
func (h *ContributeWSHub) sendFixTaskFor(c *ContributorConnection, d *fixqueue.Dispatch, push, lent bool) WSMessage {
	defer h.fixSent(d.ID)
	// Set the lease on the dispatch: owner is the relay's contributor, relayID is the
	// connection ID. The lease TTL is clamped to [LeaseTTLMin, LeaseTTLMax].
	owner := ""
	if c.profile != nil {
		owner = c.profile.GitHubUsername
	}
	h.fixQueue().SetLease(owner, d.ID, owner, c.connID, fixqueue.DefaultLeaseTTL)
	prs := make([]WSFixPR, 0, len(d.Items))
	for _, it := range d.Items {
		pr := WSFixPR{Repo: it.Repo, Number: it.Number, URL: it.URL, HeadSHA: it.HeadSHA, Title: it.Title, Reason: it.Cause.Signature,
			RerouteFrom: it.RerouteFrom, RerouteBy: it.RerouteBy, RerouteReason: it.RerouteReason, ReleasedToQueue: it.ReleasedToQueue,
			// #24967: a rerouted item's RerouteFrom is the PR's author; any
			// other item carries the author its enqueueing path knew, or the
			// stage record's, so the rework run record can name whose PR this
			// dispatch reworked.
			Author: nonEmpty(it.Author, it.RerouteFrom), headUnread: it.HeadUnread}
		if it.Cause.Check != "" {
			pr.FailingChecks = []string{it.Cause.Check}
		}
		if it.Summary != "" && it.Cause.Check == "" {
			pr.ReviewAsks = []string{it.Summary}
		}
		if pr.Title == "" || pr.URL == "" || pr.HeadSHA == "" {
			// hivecommons/hive#22742: a requeued item (requeueLostRework)
			// carries no title or URL, and no head before the stage engine
			// has nudged one. Fill what is missing from the PR as it reads now.
			title, url, head := h.fixPRMeta(context.Background(), it.Repo, it.Number)
			pr.Title, pr.URL, pr.HeadSHA = nonEmpty(pr.Title, title), nonEmpty(pr.URL, url), nonEmpty(pr.HeadSHA, head)
		}
		if pr.Author == "" {
			// An item queued before #24967, or by a path that did not know
			// the author: the stage record keeps it (stagelabels.Record.Author).
			pr.Author = h.fixPRAuthor(it.Repo, it.Number)
		}
		h.takeBaseMerge(owner, it, &pr)
		if github.QueueGatedBaseCheckInstalled() {
			// Read the base only when an answer could change the prompt.
			pr.BaseRef = h.fixPRBaseRef(context.Background(), it.Repo, it.Number)
			pr.QueueGated = github.QueueGatedBase(h.canonicalRepoKey(it.Repo), pr.BaseRef)
		}
		prs = append(prs, pr)
		h.rememberFixOwner(owner, it.Key())
		if it.ReleasedToQueue {
			h.noteReleaseTaken(it, owner, d.ID)
		}
	}
	if lent && len(prs) == 1 {
		h.markFixTaskLent(c, d.ID, &prs[0])
	}
	for i := range prs {
		h.noteMessageRewrite(context.Background(), c, owner, &prs[i])
	}
	// prs is built from d.Items in order.
	for i, pr := range prs {
		d.Items[i].HandedHead, d.Items[i].HeadUnread = pr.HeadSHA, pr.headUnread
	}
	h.fixQueue().NoteHandOut(d.ID, d.Items)
	h.recordFixTask(owner, c.session, d)
	priority := taskPriorityInterrupt
	if d.Mode == fixqueue.ModeBoundary {
		priority = taskPriorityQueued
	}
	assign := &WSTaskAssign{
		TaskID: d.ID, Kind: taskKindFixPR, Priority: priority, Mode: string(d.Mode),
		Repo: prs[0].Repo, Number: prs[0].Number, Title: prs[0].Title, URL: prs[0].URL, FixPRs: prs,
	}
	gen := h.nextTaskGen()
	c.mu.Lock()
	// hivecommons/hive#22181: a refill (not a `ready` answer) reaching a
	// relay that holds no task at all becomes its primary task, unknown to
	// the `ready` the relay may already have in flight. On a parallel-capable
	// relay a multi-fix refill runs the first fix as the primary and the later
	// ones beside it, so only the first may be marked. Key that on the marker
	// itself, not on whether any fix is held: a set marker names a fix the
	// relay has not reported on yet, so a fix arriving after it runs beside
	// it, while a refill onto a primary slot freed beside a still-running
	// parallel fix must still be marked.
	primary := push && c.currentTask == nil && c.unseenPrimaryFix == ""
	if c.fixTasks == nil {
		c.fixTasks = map[string]*WSTaskAssign{}
	}
	c.fixTasks[d.ID] = assign
	if c.fixTasksAt == nil {
		c.fixTasksAt = map[string]time.Time{}
	}
	c.fixTasksAt[d.ID] = time.Now()
	// A dispatched fix is work: the relay is no longer idle on an empty queue.
	c.clearIdleReasonLocked()
	if c.fixTaskGens == nil {
		c.fixTaskGens = map[string]uint64{}
	}
	c.fixTaskGens[d.ID] = gen
	h.noteConsoleTask(c, d.ID, gen)
	if primary {
		c.unseenPrimaryFix = d.ID
	}
	c.mu.Unlock()
	msg := WSMessage{
		Type: "task_assign", Seq: h.nextSeq(), TaskID: d.ID, TaskGen: gen,
		Kind: taskKindFixPR, Priority: priority, Mode: string(d.Mode),
		Repo: assign.Repo, Number: assign.Number, Title: assign.Title, URL: assign.URL,
		Forge: repoScopeDefaultForge, Host: h.assignmentHost(),
		FixPRs: prs, Prompt: fixPRInstructionFor(owner, prs, d.Mode),
		PlainTextAgentFooter: h.plainTextAgentFooter(),
	}
	if h.fixDispatched != nil {
		h.fixDispatched(c, msg)
	}
	if push && c.ws != nil {
		if err := c.send(msg); err != nil {
			h.logger.Warn("[contribute-ws] fix-pr task send failed", "task", d.ID, "error", err)
		}
	}
	h.logger.Info("[contribute-ws] fix-pr task dispatched", "task", d.ID, "mode", d.Mode, "priority", priority, "prs", len(prs))
	return msg
}

// fixSent clears dispatch id's being-sent mark (bookFixDispatch).
func (h *ContributeWSHub) fixSent(id string) {
	h.fixSendMu.Lock()
	defer h.fixSendMu.Unlock()
	delete(h.fixSending, id)
}

// selectFixTask is the task-boundary hook: queued fixes are served before any
// new issue. nil means "no fix to serve, select an issue".
func (h *ContributeWSHub) selectFixTask(c *ContributorConnection) *WSMessage {
	if c == nil || c.profile == nil || !relaySupportsFixPR(c) {
		return nil
	}
	// hivecommons/hive#26207: no fix for a socket whose read loop has exited,
	// nor for a producer role with no work lane (selectTask and
	// selectFixOnlyTask answer that relay before they get here; this keeps
	// every other caller to the same rule).
	if c.selectionCancelled.Load() || h.producerWithoutLane(c) {
		return nil
	}
	user := c.profile.GitHubUsername
	sched := h.fixQueue()
	// hivecommons/hive#22181: a completion refill handed this relay a fix as
	// its primary task while the `ready` it sent after that completion was
	// still in flight. This is that `ready`: the relay is busy with the fix,
	// and an issue assigned now is refused ("Already has active task").
	c.mu.Lock()
	unseen := c.unseenPrimaryFix
	c.unseenPrimaryFix = ""
	_, held := c.fixTasks[unseen]
	c.mu.Unlock()
	if unseen != "" && held {
		h.logger.Info("[contribute-ws] ready crossed a refilled primary fix; not assigning an issue", "task", unseen)
		return h.taskUnavailable(taskUnavailableFixInFlight)
	}
	// A `ready` says nothing is running on this relay. A fix dispatch the
	// scheduler still books that no live connection holds (its socket dropped
	// before the relay reported on it) would otherwise occupy the only slot
	// forever: nothing dispatched, new work refused with fix_pr_in_flight.
	// Put it back at the head of the queue.
	h.releaseOrphanedFixes(sched, time.Now())
	// Open stage-072 rework that lost its delivery (hub restart, revoked
	// dispatch, a relay that gave up earlier) goes back in the queue here,
	// within its requeue budget, instead of waiting for the stage engine's
	// re-nudge (hivecommons/hive#21890). The asking relay's login spends the
	// budget only on PRs it could push to (hivecommons/hive#25016).
	h.requeueLostReworkFor(c, user, sched)
	// A PR parked at 085-needs-decision whose head carries a recorded
	// direction is the author's work too, but 085 is not a fix-queue stage:
	// before this, a relay that was offline when the direction was recorded
	// came back to an empty queue and the row stayed parked
	// (hivecommons/hive#24343). The item joins the global queue; only this
	// author's rows are considered, and the dispatch filter in
	// dispatchFixesHeld keeps the queued item offerable only to that
	// author's relay.
	h.requeueDirectedWork(user, sched)
	if !sched.Pending("") {
		return nil
	}
	msg, held := h.dispatchFixesHeld([]*ContributorConnection{c}, true)
	if msg != nil {
		return msg
	}
	if !sched.Pending("") {
		// Every queued fix was for a PR that has since merged or closed.
		return nil
	}
	if held {
		// A queued PR's state could not be read this tick (GitHub trouble or
		// a low API budget), or every queued fix is another contributor's
		// recorded direction, a fix in a repository this relay is push-held
		// from, or a PR whose branch this relay's contributor cannot push to
		// (hivecommons/hive#25016). The fix stays queued and is tried again
		// on the next ready; meanwhile the relay takes ordinary work rather
		// than sitting idle. The worst case is a fix that starts a little
		// late.
		return nil
	}
	// Fixes are queued and none could be handed to this relay. Refuse new
	// work only when THIS connection is actually working a fixing claim: a
	// live dispatch it holds (a live lease, or inside the acceptance window).
	// A raw in-flight record outlives its relay — and an item queued from a
	// stage-072 PR records itself, not a worker — so reading one as "in
	// flight" refused the whole fixing lane for exactly the items that needed
	// it (measured live, 2026-12-21). A fix another connection holds, even
	// one of this contributor's, does not fill this connection's slots
	// (hivecommons/hive#25905).
	if h.connectionFixClaims(c, time.Now()) == 0 {
		return nil
	}
	// This connection holds a live fixing claim: no new work until it finishes.
	return h.taskUnavailable(taskUnavailableFixInFlight)
}

// fixHolderLiveAt reports whether holder has live presence at now through the
// hub's presence source (a relay heartbeat inside the presence window on a
// live contributor connection). It is the ONE liveness reading the fix lanes
// use; connectionFixClaims' presence check and the fix sweeps read the same source, so there is no second notion
// of "live". The clock is the caller's, so a sweep judges the holder at the
// instant it is releasing. An empty holder is never live.
func (h *ContributeWSHub) fixHolderLiveAt(now time.Time, holder string) bool {
	holder = strings.TrimSpace(holder)
	if h == nil || holder == "" {
		return false
	}
	// Read from the connections alone: whoIsFixing asks under
	// fixerExclusionMu, where Presence's profile file must not be read.
	_, online := h.liveConnectionsFor(holder, now)
	return online
}

// fixDispatchOwned builds the sweep's ownership predicate from a snapshot of
// the tasks live connections hold. A dispatch is owned when one of those
// connections records it, or when the relay its lease was bound to is still
// connected. A lease with no relay binding (a direct scheduler lease) leaves
// presence as the only reading. Presence alone is not enough: one login can
// run several relay lanes, and a surviving lane must not keep the dispatch the
// dropped lane owned.
func (h *ContributeWSHub) fixDispatchOwned(held map[string]bool) func(id, relayID string) bool {
	return func(id, relayID string) bool {
		if held[id] {
			return true
		}
		if relayID == "" {
			return true
		}
		h.mu.RLock()
		_, ok := h.connections[relayID]
		h.mu.RUnlock()
		return ok
	}
}

// liveFixDispatches returns the fix dispatches somebody is actually working:
// the scheduler's LiveInFlight reading (a live lease, or inside the
// acceptance window) whose holder has live presence. The raw in-flight set
// outlives its relay, so every lane surface — the release gate, the rework
// hold, the pickup check — reads this, never LiveInFlight alone
// (hivecommons/hive#25724: a dispatch whose holder's presence expired kept
// claiming the lane held PR #25460, and Release to the fix queue refused to
// clear it).
func (h *ContributeWSHub) liveFixDispatches(now time.Time) []fixqueue.Dispatch {
	if h == nil {
		return nil
	}
	live := h.fixQueue().LiveInFlight(now, h.reworkAcceptWindow())
	out := make([]fixqueue.Dispatch, 0, len(live))
	for _, d := range live {
		// The caller's clock, not the wall clock: the holder is judged at
		// the SAME instant the dispatch set was read (a test's driven clock, or
		// a tick that bounds the whole pass), never the wall clock beside it.
		if h.fixHolderLiveAt(now, d.Holder) {
			out = append(out, d)
		}
	}
	return out
}

// connectionFixClaims counts the fix dispatches c is actually working now:
// the dispatch is live by the scheduler's own reading (LiveInFlight - a live
// lease or inside the acceptance window, so a dispatch nobody took cannot
// count), c holds it, and its holder still has live presence. Counting is per
// connection, so one relay's in-flight fix never refuses every other relay of
// the same contributor (hivecommons/hive#25905).
func (h *ContributeWSHub) connectionFixClaims(c *ContributorConnection, now time.Time) int {
	if h == nil || c == nil {
		return 0
	}
	c.mu.Lock()
	held := make(map[string]bool, len(c.fixTasks))
	login := ""
	if c.profile != nil {
		login = c.profile.GitHubUsername
	}
	for id := range c.fixTasks {
		held[id] = true
	}
	c.mu.Unlock()
	if len(held) == 0 || login == "" {
		return 0
	}
	// A dispatch whose holder's presence expired is not a claim: the relay
	// stopped ponging, so new work is assignable again (hivecommons/hive#25724).
	if p := h.Presence(context.Background(), login); !p.Registered || !p.Online {
		return 0
	}
	claims := 0
	for _, d := range h.fixQueue().LiveInFlight(now, h.reworkAcceptWindow()) {
		if !held[d.ID] {
			continue
		}
		claims++
	}
	return claims
}

// selectFixOnlyTask answers a `ready` that set fix_only
// (hivecommons/hive#22785): the relay has used up its batch of new tasks and
// takes rework only. It gets the queued fix a task boundary would serve, or
// task_unavailable; never an issue or an eval.
func (h *ContributeWSHub) selectFixOnlyTask(c *ContributorConnection) *WSMessage {
	// The round-robin follows this `ready` to its answer exactly as selectTask
	// follows an ordinary one (hivecommons/hive#26265): a fix-only relay is an
	// idle worker asking for rework, so its contributor waits on rework, a
	// queued fix that is another contributor's turn is left for that
	// contributor, and a fix it is handed is booked as the hand-out and undone
	// when it does not ship. Without this wrap the fix_only path served the
	// queue with no pass, so it skipped the turn filter and the booking
	// altogether — the steady state of every relay that used up its batch.
	turn := h.rotationRelayBegin(c)
	return h.rotationRelaySettle(c, turn, h.selectFixOnlyTaskInTurn(c), time.Now())
}

// selectFixOnlyTaskInTurn is the fix-only selection itself, inside the
// rotation's record of the `ready`.
func (h *ContributeWSHub) selectFixOnlyTaskInTurn(c *ContributorConnection) *WSMessage {
	if msg := h.selectionAdmissionGate(c); msg != nil {
		return msg
	}
	if msg := h.modelPendingGate(c); msg != nil {
		return msg
	}
	// hivecommons/hive#26207: a producer role with no work lane takes no
	// fix work either.
	if msg := h.producerNothingDueGate(c); msg != nil {
		return msg
	}
	// hivecommons/hive#26131: Drain mode holds producers. A relay whose role
	// is `produces` is handed no rework either, until it ends.
	if msg := h.producerDrainGate(c); msg != nil {
		return msg
	}
	// hivecommons/hive#26195: a fix-only ask is paced by the role's cadence
	// like any other, and a fix that goes out is the role's turn.
	if msg := h.roleCadenceGate(c); msg != nil {
		return msg
	}
	// The gates this path has let the connection through, and it asks for
	// rework only: that is what makes its contributor wait on rework in the
	// round-robin.
	h.rotationRelayAskFixOnly(c, time.Now())
	if msg := h.selectFixTask(c); msg != nil {
		h.noteRoleTurnHandedOut(c, msg)
		return msg
	}
	return h.taskUnavailable(taskUnavailableFixOnlyNoFix)
}

// fixTaskOnConnection reports whether taskID is a fix task held on this
// connection. It is the identification failFixTask itself makes, peeked
// without settling so a caller can act (terminal model provenance,
// #23828) only for a frame naming work the connection actually holds.
func (h *ContributeWSHub) fixTaskOnConnection(c *ContributorConnection, taskID string) bool {
	if c == nil || taskID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.fixTasks[taskID]
	return ok
}

// schedulerFixDispatch returns the scheduler's in-flight dispatch taskID
// booked to user, if any. It is the one scan behind both paths to a fix
// handed out on an earlier socket (the 1006 flap):
// fixTaskHeldForComplete (peek) and completeFixTask's scheduler fallback
// (settle), which rebuilds its PRs (in dispatch order) and dispatchedAt
// (d.At) from the entry. Dispatch IDs are unique per contributor, so the
// first match is the only match.
//
// The peek and the settle deliberately remain separate critical sections
// rather than one combined lookup-and-settle: handleTaskComplete must
// apply terminal provenance only once the peek identifies a held fix,
// but before completeFixTask settles and snapshot-records it; and
// completeFixTask first drops the task from c.fixTasks under c.mu,
// releasing it, before it ever consults the scheduler. Folding the two
// together would either record provenance after settlement (missing
// from the snapshot it records) or hold c.mu across the apply and the
// scheduler scan.
func (h *ContributeWSHub) schedulerFixDispatch(user, taskID string) (fixqueue.Dispatch, bool) {
	for _, d := range h.fixQueue().InFlight(user) {
		if d.ID == taskID {
			return d, true
		}
	}
	return fixqueue.Dispatch{}, false
}

// fixTaskHeldForComplete is fixTaskOnConnection plus completeFixTask's
// scheduler fallback: a fix dispatched on an earlier socket (the 1006
// flap) that this connection never saw assigned but the scheduler still
// books to this contributor. Peeking both lets the terminal-provenance
// apply in handleTaskComplete precede the settlement that records it,
// without applying it for a frame naming no held fix at all.
func (h *ContributeWSHub) fixTaskHeldForComplete(c *ContributorConnection, taskID string) bool {
	if h.fixTaskOnConnection(c, taskID) {
		return true
	}
	if c == nil || c.profile == nil || taskID == "" {
		return false
	}
	h.restoreFixTask(c, taskID)
	_, ok := h.schedulerFixDispatch(c.profile.GitHubUsername, taskID)
	return ok
}

// completeFixTask settles a fix-pr task the relay reported done/failed. It
// returns false when taskID is not a fix task on this connection. reason is
// the completion's verdict reason: one that says GitHub refused the push
// returns the PRs to the queue for a relay that can push them.
func (h *ContributeWSHub) completeFixTask(c *ContributorConnection, taskID, reason string) bool {
	return h.completeFixTaskFrame(c, WSMessage{TaskID: taskID, VerdictReason: reason})
}

// completeFixTaskFrame is completeFixTask for the whole terminal frame: its
// PR URL and completion signal say whether the fix was pushed, which the
// rework run record keeps (#24302).
func (h *ContributeWSHub) completeFixTaskFrame(c *ContributorConnection, msg WSMessage) bool {
	taskID, reason := msg.TaskID, msg.VerdictReason
	c.mu.Lock()
	assign, ok := c.fixTasks[taskID]
	dispatchedAt := c.fixTasksAt[taskID]
	if ok {
		c.dropFixTaskLocked(taskID)
	}
	c.mu.Unlock()
	if c.profile == nil {
		return ok
	}
	user := c.profile.GitHubUsername
	sched := h.fixQueue()
	var prs []WSFixPR
	if ok {
		prs = assign.FixPRs
	} else {
		// The relay finished a fix it was handed on an earlier socket (the
		// 1006 flap): this connection never saw the task_assign, but the
		// scheduler still books the dispatch under this contributor. Settle
		// it there rather than leaving the slot occupied for good.
		d, found := h.schedulerFixDispatch(user, taskID)
		if !found {
			return false
		}
		dispatchedAt = d.At
		for _, it := range d.Items {
			prs = append(prs, WSFixPR{Repo: it.Repo, Number: it.Number, HeadSHA: handedFixHead(it), headUnread: it.HeadUnread, Author: nonEmpty(it.Author, it.RerouteFrom), RerouteFrom: it.RerouteFrom, ReleasedToQueue: it.ReleasedToQueue})
		}
	}
	h.recordFixTaskFinished(c, taskID, prs, dispatchedAt)
	// hivecommons/hive#25022: a task the hive lent a push key. Its key ends
	// with the task, whatever the outcome.
	lentKey := h.fixPushKeyOf(taskID)
	defer h.endFixPushKey(taskID)
	relayPush := fixRunPushState(prs, msg.PRURL, msg.CompletionSignal)
	if lentKey == nil && relayPush == fixPushPushed && len(prs) > 1 {
		// In a coalesced run, evidence of a push clears only that PR.
		repo, number := parsePRURL(msg.PRURL)
		otherPRs := slices.DeleteFunc(slices.Clone(prs), func(pr WSFixPR) bool {
			return pr.Number == number && strings.EqualFold(strings.TrimSpace(pr.Repo), repo)
		})
		h.recordFixPRPushDenials(c, taskID, otherPRs, reason)
	}
	blocked := lentKey == nil && relayPush != fixPushPushed && h.recordFixPRPushDenials(c, taskID, prs, reason)
	res := fixRunResult{
		Outcome:          outcomeCompleted,
		CompletionSignal: msg.CompletionSignal,
		HeadSHA:          msg.HeadSHA,
		ReleaseReason:    msg.ReleaseReason,
		Reason:           strings.TrimSpace(reason),
		ModelVersion:     msg.ModelVersion,
		DifficultyLevel:  msg.DifficultyLevel,
		DifficultyModel:  msg.DifficultyModel,
		LentPush:         lentKey != nil,
	}
	if blocked {
		res.Outcome, res.Push = outcomeBlocked, fixPushRefused
		h.recordFixTaskRun(c, taskID, prs, dispatchedAt, res)
	} else {
		// #25017: verify the push with GitHub off the session read loop.
		h.recordFixTaskRunAfterPushCheck(c, user, taskID, prs, dispatchedAt, res, func(push string, checked bool) (string, bool) {
			release := push
			if !checked {
				// The run log keeps the relay's own report when GitHub gave
				// no answer (#25017), but the operator's row does not take
				// a relay's word for a push: an end GitHub could not
				// confirm reads as unknown (hivecommons/hive#26254).
				push = relayPush
				release = ""
			}
			// hivecommons/hive#26254: a released PR's row reads this answer.
			h.noteReleaseEnded(prs, taskID, release)
			return push, checked
		})
	}
	// hivecommons/hive#25016: a completion whose push GitHub refused is not
	// a finished fix. The PRs go back in the queue with the retry backoff
	// and nothing counted, so another relay that can push them is offered
	// them; their owner entries stay (Resolve removes PRs that still have
	// one), and the requeue budget is not spent on a run that could never
	// have pushed.
	refused := blocked
	// hivecommons/hive#28151: a lent worker that says its fix needs a
	// workflow file is returned like a refused push, and is not a report
	// that the head needs no push.
	needsWorkflows := h.noteLentFixNeedsWorkflows(user, taskID, lentKey, msg)
	if lentKey != nil {
		// The push used the hive's key: a refusal says nothing about the
		// contributor's own token, so no push hold is booked.
		refused = h.noteLentPushRefused(user, taskID, lentKey, msg)
	} else if !blocked {
		refused = len(h.recordFixPushHold(c, taskID, prs, reason)) > 0
	}
	if !refused && !needsWorkflows && relayPush != fixPushPushed {
		// Before the dispatch is settled: the next hand-out can follow at once.
		h.recordFixNoWork(c, prs, msg)
	}
	settled := false
	if refused || needsWorkflows {
		sched.Return(user, taskID, fixTaskRetryBackoff)
		if needsWorkflows {
			h.dropUnpushableFix(user, lentKey.repo, lentKey.number)
		}
		settled = true
	} else {
		settled = sched.CompleteDispatch(user, taskID)
	}
	if settled {
		if !refused && !needsWorkflows {
			now := time.Now()
			for _, pr := range prs {
				h.forgetFixOwner(user, fixqueue.Key(pr.Repo, pr.Number))
				h.holdFixRecovery(fixqueue.Key(pr.Repo, pr.Number), now)
				h.holdAuthorDirection(fixqueue.Key(pr.Repo, pr.Number), now)
			}
		}
		// Refill the freed slot with the next queued fix.
		if conns, online := h.liveConnectionsFor(user, time.Now()); online {
			h.dispatchFixes(conns, false)
		}
	}
	return true
}

// recordFixPushHold reads a fix-pr task's terminal reason for a refused push
// to the contributor's fork (hivecommons/hive#23927), as the issue handlers
// do (recordRepoPushHoldReport, announceRepoPushHold), once per repository
// the task's PRs live in. It returns the repositories the contributor is now
// held from, booked by this report or already standing: the caller returns
// the task's PRs to the queue instead of completing them, and the dispatch
// filter (takeableFixes) skips this contributor for those repositories while
// the hold stands (hivecommons/hive#25016).
func (h *ContributeWSHub) recordFixPushHold(c *ContributorConnection, taskID string, prs []WSFixPR, reason string) map[string]bool {
	if strings.TrimSpace(reason) == "" {
		return nil
	}
	var held map[string]bool
	seen := map[string]bool{}
	for _, pr := range prs {
		repo := h.canonicalRepoKey(pr.Repo)
		key := strings.ToLower(repo)
		if repo == "" || seen[key] {
			continue
		}
		seen[key] = true
		task := &WSTaskAssign{TaskID: taskID, Kind: taskKindFixPR, Repo: repo, Number: pr.Number}
		report := h.recordRepoPushHoldReport(c, task, reason)
		h.announceRepoPushHold(c, task, reason, report)
		if report.releasesIssue() {
			if held == nil {
				held = map[string]bool{}
			}
			held[repo] = true
		}
	}
	return held
}

// recordFixTaskFinished books a settled fix-pr task in the audit log
// (hivecommons/hive#23086). It runs once per task: completeFixTask reaches it
// only after taking the task off the connection or the scheduler. The
// contributor activity row is booked with the rework run record instead
// (fixAttemptActivity), once the push result is known
// (hivecommons/hive#28095). Its feed action is deliberately not "completed":
// that one reads as a merged PR on the battle log and feeds the success
// streaks, while a finished fix attempt proves neither CI nor merge.
// Nothing here touches currentTask, rewards or the primary run ledger.
//
// Decision recorded for #23828: fix-pr settlements write no TaskRunRecord to
// the primary task-run log. A fix attempt is not a completed primary run —
// one dispatch can cover several PRs (a run record names one repo/number),
// a finished attempt proves neither CI nor merge, and a failed attempt is
// requeued for a retry rather than terminal. Booking it as a completed or
// failed run would distort run history and model stats. The terminal
// frame's model provenance (#23828) is still recorded: the caller applies
// it before settlement, so the activity snapshot and the live
// contributor/profile carry it. #24302 then asked for
// rework runs to count in the model rankings: the caller also writes a
// rework record to the separate rework log (recordFixTaskRun), which only
// the model rankings read.
func (h *ContributeWSHub) recordFixTaskFinished(c *ContributorConnection, taskID string, prs []WSFixPR, dispatchedAt time.Time) {
	if c == nil || c.profile == nil {
		return
	}
	refs := make([]string, 0, len(prs))
	for _, pr := range prs {
		refs = append(refs, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
	}
	c.mu.Lock()
	cli, model := c.cliBackend, c.model
	c.mu.Unlock()
	task := &WSTaskAssign{TaskID: taskID}
	if len(prs) > 0 {
		task.Repo, task.Number = prs[0].Repo, prs[0].Number
	}
	kv := []any{"kind", taskKindFixPR, "prs", strings.Join(refs, " "),
		"backend", auditRelayText(cli), "model", auditRelayText(model)}
	if d, ok := runDurationSeconds(dispatchedAt, time.Now()); ok {
		kv = append(kv, "duration_s", int(d))
	}
	h.auditRelay(c, agentaudit.AuditRelayFixTaskFinished, task, kv...)
}

// recordPushedFix records a fix task pushed to c outside a `ready` the way
// the `ready` answer records one it ships: the relay_task_assigned audit row,
// the connection's task count, the "picked up" activity row and the log line
// (hivecommons/hive#27874).
func (h *ContributeWSHub) recordPushedFix(c *ContributorConnection, msg WSMessage) {
	if c == nil || c.profile == nil {
		return
	}
	c.mu.Lock()
	c.auditTasks++
	role, cli, model := c.role, c.cliBackend, c.model
	effort, effortSource, adv := c.reasoningEffort, c.reasoningEffortSource, c.advisor()
	c.mu.Unlock()
	h.auditRelay(c, agentaudit.AuditRelayTaskAssigned,
		&WSTaskAssign{TaskID: msg.TaskID, Repo: msg.Repo, Number: msg.Number},
		"generation", msg.TaskGen, "kind", msg.Kind, "mcp", false)
	desc := assignDesc(msg.Kind, fmt.Sprintf("%s#%d", msg.Repo, msg.Number), msg.Title, msg.TaskID)
	h.addActivity(c.profile.GitHubUsername, "picked up", role, cli, model, effort, effortSource, desc, adv)
	h.logger.Info("[contribute-ws] task assigned",
		"username", c.profile.GitHubUsername,
		"task", msg.TaskID,
		"repo", msg.Repo,
		"number", msg.Number,
	)
}

// activityFixAttemptFinished is the feed action for a fix-pr task the relay
// reported done (hivecommons/hive#23086).
const activityFixAttemptFinished = "finished fix attempt"

// activityFixAttemptFailed is the feed action for a fix-pr task the relay
// reported failed (hivecommons/hive#28095). It is not "failed", which breaks
// the contributor's success streak: the attempt is requeued and is not a
// primary run.
const activityFixAttemptFailed = "failed fix attempt"

// adoptInFlightFixTask records on c a fix-pr dispatch the scheduler still
// books to c's contributor but that c never saw assigned (the relay
// reconnected on a new socket). It reports whether taskID was such a
// dispatch; the task then holds no lease, like any fix-pr task.
func (h *ContributeWSHub) adoptInFlightFixTask(c *ContributorConnection, taskID string) bool {
	if c == nil || c.profile == nil || taskID == "" {
		return false
	}
	restored := h.restoreFixTask(c, taskID)
	for _, d := range h.fixQueue().InFlight(c.profile.GitHubUsername) {
		if d.ID != taskID || len(d.Items) == 0 {
			continue
		}
		prs := make([]WSFixPR, 0, len(d.Items))
		for _, it := range d.Items {
			prs = append(prs, WSFixPR{Repo: it.Repo, Number: it.Number, URL: it.URL, HeadSHA: handedFixHead(it), headUnread: it.HeadUnread, Title: it.Title})
		}
		if len(prs) == 1 {
			// hivecommons/hive#25022: a lent task keeps saying so.
			h.fillLentFixPR(d.ID, &prs[0])
		}
		assign := &WSTaskAssign{
			TaskID: d.ID, Kind: taskKindFixPR, Mode: string(d.Mode),
			Repo: prs[0].Repo, Number: prs[0].Number, Title: prs[0].Title, URL: prs[0].URL, FixPRs: prs,
		}
		c.mu.Lock()
		if c.fixTasks == nil {
			c.fixTasks = map[string]*WSTaskAssign{}
		}
		if c.fixTasksAt == nil {
			c.fixTasksAt = map[string]time.Time{}
		}
		c.fixTasks[d.ID] = assign
		c.fixTasksAt[d.ID] = d.At
		// The generation it was first sent under went with the old socket.
		delete(c.fixTaskGens, d.ID)
		h.noteConsoleTask(c, d.ID, 0)
		c.mu.Unlock()
		h.logger.Info("[contribute-ws] fix-pr task resumed on a new connection", "username", c.profile.GitHubUsername, "task", d.ID)
		if restored {
			// The old hub's push key is not renewed any more: lend a new one.
			h.deliverFixPushKey(c, d.ID)
		}
		return true
	}
	return false
}

// dropFixTaskLocked forgets fix-pr task taskID on c. c.mu must be held.
func (c *ContributorConnection) dropFixTaskLocked(taskID string) {
	delete(c.fixTasks, taskID)
	delete(c.fixTasksAt, taskID)
	delete(c.fixTaskGens, taskID)
	c.noteFixReportedLocked(taskID)
}

// noteFixReportedLocked records that the relay has reported on fix-pr task
// taskID, so any later `ready` was sent knowing about it (hivecommons/hive
// #22181). c.mu must be held.
func (c *ContributorConnection) noteFixReportedLocked(taskID string) {
	if c.unseenPrimaryFix == taskID {
		c.unseenPrimaryFix = ""
	}
}

// fixGenerationAccepted reports whether a fix-pr report echoing clientGen
// belongs to the fix dispatched under fixGen. fixGen is zero for a fix
// adopted on a new socket and clientGen is zero from an unversioned relay;
// either way the fix's own id, already matched, identifies it.
func fixGenerationAccepted(clientGen, fixGen uint64) bool {
	return clientGen == 0 || fixGen == 0 || clientGen == fixGen
}

// revokeFixTask settles fix-pr task taskID that the hub is revoking on c:
// it leaves the connection and goes back to the head of the contributor's
// fix queue, so the fleet view keeps no phantom in-flight slot
// (hivecommons/hive#22181).
func (h *ContributeWSHub) revokeFixTask(c *ContributorConnection, taskID string) {
	c.mu.Lock()
	_, ok := c.fixTasks[taskID]
	if ok {
		c.dropFixTaskLocked(taskID)
	}
	c.mu.Unlock()
	if !ok || c.profile == nil {
		return
	}
	h.endFixPushKey(taskID)
	user := c.profile.GitHubUsername
	if items := h.fixQueue().Release(user, taskID); len(items) > 0 {
		h.logger.Warn("[contribute-ws] fix-pr task revoked; requeued", "username", user, "task", taskID, "prs", len(items))
	}
}

// declineFixTask settles a spawned fix-pr task the relay declined before
// starting it (task_declined, hivecommons/hive#22629). Only a decline naming a
// fix this connection holds, under the nonzero generation it was dispatched
// with, counts: a stale, unknown, or unversioned decline releases nothing and
// leaves every other task on the connection alone. The dispatch leaves the
// connection and the scheduler's in-flight set without counting a failed
// attempt. Out-of-scope work is not requeued; a fix pushed to a relay that is
// out of quota or logged out is. A queued-fix preflight decline
// names the PR it checked; other PRs in the batch and newer nudges survive.
func (h *ContributeWSHub) declineFixTask(c *ContributorConnection, msg WSMessage) bool {
	if c == nil || msg.TaskID == "" || msg.TaskGen == 0 {
		return false
	}
	c.mu.Lock()
	assign, held := c.fixTasks[msg.TaskID]
	gen := c.fixTaskGens[msg.TaskID]
	ok := held && gen != 0 && gen == msg.TaskGen
	if ok {
		c.dropFixTaskLocked(msg.TaskID)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}
	h.endFixPushKey(msg.TaskID)
	reason := auditRelayText(msg.Reason)
	h.auditRelay(c, agentaudit.AuditRelayTaskDeclined, assign, "reason", reason)
	if c.profile == nil {
		h.logger.Info("[contribute-ws] fix-pr task declined by relay", "username", identityOf(c), "task", msg.TaskID, "reason", reason)
		return true
	}
	user := c.profile.GitHubUsername
	if msg.Reason == taskDeclinedLocalCapacity && assign.Mode != string(fixqueue.ModeBoundary) {
		// hivecommons/hive#27495: the relay has no quota to spare or no
		// login. That says nothing about the PR, so it keeps its place in the
		// queue for a relay that can take it. A fix handed out at a task
		// boundary is dropped below as before: the boundary serves queued fixes
		// first and at once, so it would only get this one again.
		for _, it := range h.fixQueue().Return(user, msg.TaskID, fixTaskRetryBackoff) {
			h.logger.Info("[contribute-ws] fix-pr task declined by relay; requeued without counting an attempt",
				"username", user, "task", msg.TaskID, "pr", it.Key(), "attempts", it.Attempts, "retry_after", it.NotBefore, "reason", reason)
		}
		h.pulseFixFailed(msg.TaskID, reason)
		return true
	}
	var target *fixqueue.Item
	switch msg.Reason {
	case "fix_pr_closed", "fix_pr_head_moved", "fix_pr_no_failing_checks", "fix_pr_state_unverified":
		for _, pr := range assign.FixPRs {
			if strings.EqualFold(pr.Repo, msg.Repo) && pr.Number == msg.Number {
				target = &fixqueue.Item{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
					Cause: fixqueue.Cause{Check: firstOf(pr.FailingChecks), Signature: pr.Reason}, Author: pr.Author}
				break
			}
		}
	}
	dropped := h.fixQueue().DropTarget(user, msg.TaskID, target)
	for _, it := range dropped {
		h.forgetFixOwner(user, it.Key())
		if target != nil {
			// A ready may arrive before the stage pass sees the fix. Do not
			// immediately rebuild the assignment the relay just handed back.
			h.holdFixRecovery(it.Key(), time.Now())
			h.holdAuthorDirection(it.Key(), time.Now())
		}
	}
	h.logger.Info("[contribute-ws] fix-pr task declined by relay",
		"username", user, "task", msg.TaskID, "prs", len(dropped), "reason", reason)
	if len(dropped) > 0 || target != nil {
		// Refill the freed slot with another queued fix, if any.
		if conns, online := h.liveConnectionsFor(user, time.Now()); online {
			h.dispatchFixes(conns, false)
		}
	}
	return true
}

// heldFixTaskIDs returns the fix-pr task IDs every live connection currently holds.
// It is the authoritative definition of "held": FleetSnapshot repeats the loop
// inline because it already holds h.mu, so change both together.
func (h *ContributeWSHub) heldFixTaskIDs() map[string]bool {
	held := map[string]bool{}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		for id := range c.fixTasks {
			held[id] = true
		}
		c.mu.Unlock()
	}
	return held
}

// sweepExpiredFixLeases releases every expired fix dispatch lease whose task
// no live connection holds, and requeues its PRs (hivecommons/hive#24607).
// It is the hub-owned backstop for the contributor lane being absent:
// releaseOrphanedFixes runs the release only when a fix-capable relay hits a
// task boundary, so a lease whose relay went offline with no successor ready
// would otherwise stay booked in flight forever — holding its slot and
// keeping its PRs out of the global queue another relay or the hive
// adoption lane reads. ReleaseExpiredLeases records the release (reason
// "lease-expired", releaser "scheduler", ReleasedAt) and requeues the items
// with the standard retry backoff.
//
// A dispatch a live connection still holds is NOT released outright when its
// lease expires: the relay may be running a long fix, and requeueing it
// mid-run would offer the same PRs to a second relay (#24787 review). Its
// lease is re-armed instead, so the task_progress renewal path (RenewLease,
// which only extends an active lease) keeps it alive; once the holder's
// connection drops, heldFixTaskIDs no longer contains the dispatch and the
// next sweep releases it. But the re-arm is progress-gated
// (hivecommons/hive#24852): a live connection alone is not proof of life, and
// re-arming unconditionally let a relay that had gone quiet hold its dispatch
// — and, with every relay's in-flight fixes counting against every other
// relay's slots, stall rework across the hive — until its socket dropped. A
// dispatch whose holder reported no task_progress since the lease was last
// armed is revoked on that connection and released the way a dropped socket
// releases it (reason relay-never-reported); one whose holder did report
// progress keeps its re-arm.
func (h *ContributeWSHub) sweepExpiredFixLeases(sched *fixqueue.Scheduler) {
	held := h.heldFixTaskIDs()
	for _, d := range sched.ExpiredLeases("") {
		if !held[d.ID] {
			continue
		}
		if sched.LeaseProgressSinceArm("", d.ID) {
			if sched.SetLease("", d.ID, d.Lease.Owner, d.Lease.RelayID, fixqueue.DefaultLeaseTTL) {
				h.logger.Info("[contribute-ws] fix-pr lease expired but the relay reported progress since the last arm; re-armed",
					"task", d.ID,
					"owner", d.Lease.Owner,
					"relay", d.Lease.RelayID)
			}
			continue
		}
		h.revokeQuietFixLease(d)
	}
	released := sched.ReleaseExpiredLeases("")
	for _, lease := range released {
		h.logger.Warn("[contribute-ws] fix-pr lease expired; requeued",
			"owner", lease.Owner,
			"relay", lease.RelayID,
			"reason", lease.Reason,
			"released_by", lease.ReleasedBy,
			"released_at", lease.ReleasedAt.UTC().Format(time.RFC3339))
	}
	// hivecommons/hive#25022: a lent key lives exactly as long as its
	// dispatch is in flight.
	h.endStaleFixPushKeys(sched)
}

// fixTaskHolder returns the live connection that holds fix-pr task taskID,
// or nil when no connection lists it. It reads the same per-connection
// fixTasks records heldFixTaskIDs does, one dispatch at a time.
func (h *ContributeWSHub) fixTaskHolder(taskID string) *ContributorConnection {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		_, ok := c.fixTasks[taskID]
		c.mu.Unlock()
		if ok {
			return c
		}
	}
	return nil
}

// revokeQuietFixLease settles an expired fix dispatch whose live holder has
// reported no task_progress since the lease was armed
// (hivecommons/hive#24852): the relay is told to stop (task_revoke, so it
// drops the credential) and the dispatch is released the way a dropped
// socket releases it — reason relay-never-reported, no attempt counted, no
// backoff — so the PRs return to the global queue for the next relay that
// goes ready instead of waiting for the holder's socket to drop.
func (h *ContributeWSHub) revokeQuietFixLease(d *fixqueue.Dispatch) {
	holder := h.fixTaskHolder(d.ID)
	if holder == nil {
		// The holder's connection dropped between the held-task read and
		// here; ReleaseExpiredLeases in the sweep requeues the dispatch as
		// lease-expired.
		return
	}
	h.revokeFixTask(holder, d.ID)
	if holder.ws != nil {
		// Best-effort stop notice, so the relay drops the credential
		// instead of running the fix on to its own completion.
		_ = holder.send(WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: d.ID, Reason: "fix lease expired with no progress reported"})
	}
	h.logger.Warn("[contribute-ws] fix-pr lease expired with no progress from the relay; revoked and requeued",
		"task", d.ID,
		"owner", d.Lease.Owner,
		"relay", d.Lease.RelayID)
}

// releaseOrphanedFixes returns to the global queue every dispatch the scheduler
// books in flight that no live connection holds. It runs at a task boundary
// (when the relay has just said it is running nothing), from the cleanup tick
// (contribute_ws.go) and from the role-work lane listing
// (api_clanker_role_work.go), and the operator release route calls it directly
// (contribute_reroute.go), so all four surfaces release on the same rules.
//
// A dispatch still being sent is not orphaned: sendFixTask may read the PR
// from GitHub before its connection records it, and releasing it then
// handed the PR to another lane while the first send still went out
// (hivecommons/hive#24085). Only the being-sent marks are snapshotted under
// fixSendMu; the in-flight walk itself runs under the scheduler's own lock. A
// dispatch unmarked in that snapshot was recorded on its connection before the
// mark was cleared, so the read of held IDs below sees it unless that
// connection has gone.
func (h *ContributeWSHub) releaseOrphanedFixes(sched *fixqueue.Scheduler, now time.Time) {
	if h.draining.Load() {
		// This hub is stopping and has closed its relays' sockets. Their
		// tasks go on with the next hub: nothing here is orphaned.
		return
	}
	// First, release any expired leases.
	h.sweepExpiredFixLeases(sched)

	// Then release every dispatch that is not being worked: no live holder,
	// no live lease inside the acceptance window, or a holder whose presence
	// expired mid-item. Presence — the same source connectionFixClaims and the
	// shared clanker lane read — is the authority, so a dispatch recorded on
	// a connection whose heartbeat lapsed is stale even though the socket
	// object still exists (hivecommons/hive#25724). A dispatch still being
	// sent is never recalled (#24085).
	h.fixSendMu.Lock()
	sending := make(map[string]bool, len(h.fixSending))
	for id := range h.fixSending {
		sending[id] = true
	}
	h.fixSendMu.Unlock()
	released := sched.SweepStaleInFlight(now, h.reworkAcceptWindow(), func(holder string) bool {
		return h.fixHolderLiveAt(now, holder)
	}, func(id string) bool { return sending[id] }, h.fixDispatchOwned(h.heldFixTaskIDs()))
	for _, d := range released {
		// Info, not Warn (#25984, the same rule the pre-sweep release loop
		// got in #25991): a dispatch with no live holder is its holder's
		// socket or presence lapsing, not a failure of the work (#4260, the
		// same rule as the disconnect release in contribute_ws.go), and the
		// requeue is the designed recovery — the next `ready` takes the PR
		// over. The release is already booked at Info by the scheduler's own
		// event log ("fix queue release", booked by SweepStaleInFlight). At
		// Warn the slog feed filed it fleet-wide as
		// unclassified_error_repeated whenever one relay flapped (6 requeues
		// in 10m on one hosted hive). The attempt-cap give-up in
		// giveUpDeadHolderFixes below is a real delivery failure and stays at
		// Warn.
		h.logger.Info("[contribute-ws] fix-pr dispatch had no live holder; released to the global queue",
			"task", d.ID, "holder", d.Holder, "dispatched_at", d.At.UTC().Format(time.RFC3339),
			"prs", len(d.Items), "reason", fixqueue.ReasonHolderNotLive)
		h.giveUpDeadHolderFixes(sched, d, now)
	}
	// A lent push key lives exactly as long as its dispatch is in flight.
	h.endStaleFixPushKeys(sched)
	h.dropEndedFixRecords(sched, now)
}

// giveUpDeadHolderFixes applies the fix queue's attempt cap to a dispatch the
// stale-in-flight sweep released. The sweep counts an attempt for every PR of
// a dispatch whose worker took the lease and then vanished; a PR that has
// lost its worker fixTaskMaxAttempts times leaves the queue for the stage
// engine's re-nudge and adoption path, exactly as one the relay reported
// failed that many times does (failFixTask). Without the cap a PR that kills
// its worker every time would be handed out again on every sweep forever.
func (h *ContributeWSHub) giveUpDeadHolderFixes(sched *fixqueue.Scheduler, d fixqueue.Dispatch, now time.Time) {
	for _, it := range d.Items {
		if it.Attempts < fixTaskMaxAttempts {
			continue
		}
		sched.RemoveFor(d.Holder, it.Repo, it.Number, fixRemoveRelayGaveUp)
		h.forgetFixOwner(d.Holder, it.Key())
		h.exhaustFixRecovery(it.Key(), it.HeadSHA, now)
		h.holdAuthorDirection(it.Key(), now)
		h.logger.Warn("[contribute-ws] fix-pr dispatch lost its holder again; giving up on relay delivery",
			"holder", d.Holder, "task", d.ID, "pr", it.Key(), "attempts", it.Attempts, "reason", fixqueue.ReasonHolderNotLive)
	}
}

// failFixTask settles a fix-pr task the relay reported failed: its PRs go
// back in the queue with backoff, and a PR that has failed
// fixTaskMaxAttempts times leaves the queue for the stage engine's re-nudge
// and adoption path. A failure that says GitHub refused the push returns the
// PRs without counting an attempt instead (hivecommons/hive#25016): the
// refusal is the contributor's tooling, not the PR's. The freed slot is not
// refilled here — that would hand the same fix straight back. It returns
// false when msg.TaskID is not a fix task on this connection.
func (h *ContributeWSHub) failFixTask(c *ContributorConnection, msg WSMessage) bool {
	c.mu.Lock()
	assign, ok := c.fixTasks[msg.TaskID]
	dispatchedAt := c.fixTasksAt[msg.TaskID]
	if ok {
		c.dropFixTaskLocked(msg.TaskID)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}
	reason := relayFailureReason(msg)
	if c.profile == nil {
		h.logger.Info("[contribute-ws] fix-pr task failed", "username", identityOf(c), "task", msg.TaskID, "reason", reason)
		return true
	}
	user := c.profile.GitHubUsername
	sched := h.fixQueue()
	lentKey := h.fixPushKeyOf(msg.TaskID)
	defer h.endFixPushKey(msg.TaskID)
	if relayDidNotTakeFix(msg) || lentPushUnusable(lentKey, msg) {
		// The relay never started the fix (relayDidNotTakeFix), or
		// handed it back because it could not use its push key: nothing about the PR failed, so no attempt is booked toward
		// fixTaskMaxAttempts.
		returned := sched.Return(user, msg.TaskID, fixTaskRetryBackoff)
		for _, it := range returned {
			h.logger.Info("[contribute-ws] fix-pr task not taken by the relay; requeued without counting an attempt", "username", user, "task", msg.TaskID, "pr", it.Key(), "attempts", it.Attempts, "retry_after", it.NotBefore, "reason", reason)
		}
		if len(returned) == 0 {
			h.logger.Info("[contribute-ws] fix-pr task failed", "username", user, "task", msg.TaskID, "reason", reason)
		} else {
			h.retryReturnedFixAfter(user, fixTaskRetryBackoff)
		}
		h.pulseFixFailed(msg.TaskID, reason)
		return true
	}
	// #24302: the attempt the relay did take is a rework
	// run for its model, whatever happens to the PRs next.
	var failedPRs []WSFixPR
	if assign != nil {
		failedPRs = assign.FixPRs
	}
	// A failure that is the provider saying this contributor's account is
	// out of quota, or a CLI that cannot run at all, says nothing about the
	// PRs: the contributor is held out of all work until the quota is back
	// (contribute_quota_hold.go, the same hold the issue path books), and the
	// PRs return below without counting an attempt, exactly like a refused
	// push (#25016): the refusal is the contributor's tooling, not the PR's.
	// Without this, one exhausted plan burned a PR's three relay-delivery
	// attempts in seconds and handed it to the adoption path (#26175).
	quotaExhausted := isProviderQuotaExhaustion(msg.Reason) || isContributorEnvironmentFailure(msg.Reason)
	if quotaExhausted {
		h.holdContributorForQuota(c, fixQuotaHoldTask(msg, failedPRs), msg.Reason)
	}
	failureKind := recordedTaskFailureKind(msg)
	if quotaExhausted {
		// #21751: the account's refusal is not charged to the model.
		failureKind = TaskFailureKindEnvironment
	}
	blocked := lentKey == nil && h.recordFixPRPushDenials(c, msg.TaskID, failedPRs, reason)
	res := fixRunResult{
		Outcome:         outcomeFailed,
		FailureKind:     failureKind,
		FailureReason:   msg.FailureReason,
		Reason:          reason,
		ModelVersion:    msg.ModelVersion,
		DifficultyLevel: msg.DifficultyLevel,
		DifficultyModel: msg.DifficultyModel,
		LentPush:        lentKey != nil,
		Failed:          true,
	}
	if blocked {
		res.Outcome, res.Push = outcomeBlocked, fixPushRefused
		h.recordFixTaskRun(c, msg.TaskID, failedPRs, dispatchedAt, res)
	} else {
		// #25017: a verified push counts even if the run later failed,
		// but only a task failure on the merits is charged for no push.
		h.recordFixTaskRunAfterPushCheck(c, user, msg.TaskID, failedPRs, dispatchedAt, res, func(push string, checked bool) (string, bool) {
			switch {
			case checked && push == fixPushPushed:
			case checked && push == fixPushNone && fixFailedPushState(failureKind) == fixPushNone:
			default:
				return fixFailedPushState(failureKind), false
			}
			return push, true
		})
	}
	// hivecommons/hive#23927: a failure that says GitHub refused the push
	// holds the contributor out of the repository. hivecommons/hive#25016:
	// the refusal is the contributor's tooling, not a failed attempt on the
	// PR — the PRs go back with the backoff and nothing counted, and the
	// dispatch filter skips this contributor's relay for the held
	// repositories while another relay that can push is offered them.
	var held map[string]bool
	// hivecommons/hive#28151: the relay's parallel and preempt fixes say
	// "needs a workflow file" in their failure line.
	needsWorkflows := h.noteLentFixNeedsWorkflows(user, msg.TaskID, lentKey, msg)
	if lentKey != nil {
		// hivecommons/hive#25022: never a push hold for a lent push; a
		// refused one goes back without counting an attempt.
		if h.noteLentPushRefused(user, msg.TaskID, lentKey, msg) {
			held = map[string]bool{h.canonicalRepoKey(lentKey.repo): true}
		}
	} else if !blocked {
		held = h.recordFixPushHold(c, msg.TaskID, failedPRs, reason)
	}
	var requeued []fixqueue.Item
	if blocked || quotaExhausted || needsWorkflows || len(held) > 0 {
		// A quota refusal returns the PRs the same way a refused push does:
		// with the backoff, but nothing counted toward fixTaskMaxAttempts,
		// so the PR waits for a relay whose provider still has quota
		// instead of aging out to the adoption path.
		requeued = sched.Return(user, msg.TaskID, fixTaskRetryBackoff)
	} else {
		requeued = sched.Requeue(user, msg.TaskID, fixTaskRetryBackoff)
	}
	if len(requeued) == 0 {
		h.logger.Info("[contribute-ws] fix-pr task failed", "username", user, "task", msg.TaskID, "reason", reason)
	}
	// A give-up caused by the contributor's own runtime is that contributor's
	// to fix, not this hive's, so it stays at INFO and out of the fleet
	// self-report feed (hivecommons/hive#19816). The PR is not lost either
	// way: the stage engine's re-nudge and adoption path takes it over.
	giveUpLevel := slog.LevelWarn
	if relayEnvironmentFailure(msg, reason) {
		giveUpLevel = slog.LevelInfo
	}
	for _, it := range requeued {
		if quotaExhausted {
			// The contributor's provider was out of quota: returned above
			// without counting an attempt, waiting out the quota hold.
			h.logger.Info("[contribute-ws] fix-pr task failed on the contributor's provider quota; returned without counting an attempt", "username", user, "task", msg.TaskID, "pr", it.Key(), "attempts", it.Attempts, "retry_after", it.NotBefore, "reason", reason)
			continue
		}
		if needsWorkflows {
			// Returned above without counting an attempt.
			continue
		}
		repo := h.canonicalRepoKey(it.Repo)
		_, prHeld := h.contributorPushHeldLogin(user, repo, it.Number, time.Now())
		if held[repo] || prHeld {
			// A refused push: returned above without counting an attempt,
			// waiting for a relay that can push it.
			h.logger.Info("[contribute-ws] fix-pr task failed with a refused push; returned for a relay that can push it", "username", user, "task", msg.TaskID, "pr", it.Key(), "attempts", it.Attempts, "retry_after", it.NotBefore, "reason", reason)
			continue
		}
		if it.Attempts >= fixTaskMaxAttempts {
			sched.RemoveFor(user, it.Repo, it.Number, fixRemoveRelayGaveUp)
			h.forgetFixOwner(user, it.Key())
			h.exhaustFixRecovery(it.Key(), it.HeadSHA, time.Now())
			h.holdAuthorDirection(it.Key(), time.Now())
			h.logger.Log(context.Background(), giveUpLevel, "[contribute-ws] fix-pr task failed; giving up on relay delivery", "username", user, "task", msg.TaskID, "pr", it.Key(), "attempts", it.Attempts, "reason", reason)
			continue
		}
		h.logger.Info("[contribute-ws] fix-pr task failed; requeued", "username", user, "task", msg.TaskID, "pr", it.Key(), "attempts", it.Attempts, "retry_after", it.NotBefore, "reason", reason)
	}
	if needsWorkflows {
		h.dropUnpushableFix(user, lentKey.repo, lentKey.number)
	}
	h.pulseFixFailed(msg.TaskID, reason)
	return true
}

// relayRefusedNotActiveSlot is the task_failed reason a relay sends for an
// assignment from a hive it is not polling (bin/contributor-relay.js, the
// task_assign handler). Relays from before projectbluefin/utah-packages#972
// send it for a fix-pr too.
const relayRefusedNotActiveSlot = "Hub is not the active polling slot"

// relayRefusedIntakeStopped and relayRefusedShuttingDown are the task_failed
// reasons of the same handler while `hivectl relay intake --stop` is in force
// for the hive and while the relay process ends.
const (
	relayRefusedIntakeStopped = "contributor relay is taking no new tasks from this hive"
	relayRefusedShuttingDown  = "contributor relay is shutting down"
)

// fixQuotaHoldTask is the assignment context holdContributorForQuota logs and
// records its decision under, built from a fix-pr task_failed: the task's own
// id and, when the dispatch carried PRs, the first one's repository and number.
func fixQuotaHoldTask(msg WSMessage, prs []WSFixPR) *WSTaskAssign {
	task := &WSTaskAssign{TaskID: msg.TaskID, Kind: taskKindFixPR}
	if len(prs) > 0 {
		task.Repo, task.Number = prs[0].Repo, prs[0].Number
	}
	return task
}

// relayDidNotTakeFix reports a fix-pr task_failed that says the relay never
// started the task because it was polling another hive, takes no new tasks
// from this one or is shutting down, not that the fix was tried. On
// projectbluefin/utah-packages#972 one such refusal booked attempts=1, a
// third of the way to handing the PR to adoption.
func relayDidNotTakeFix(msg WSMessage) bool {
	reason := strings.TrimSpace(msg.Reason)
	return strings.EqualFold(reason, relayRefusedNotActiveSlot) ||
		strings.EqualFold(reason, relayRefusedIntakeStopped) ||
		strings.EqualFold(reason, relayRefusedShuttingDown)
}

// relayFailureReason is the relay's own words for a task_failed.
func relayFailureReason(msg WSMessage) string {
	for _, r := range []string{msg.Message, msg.Reason, msg.FailureKind} {
		if r = strings.TrimSpace(r); r != "" {
			return r
		}
	}
	return ""
}

// relayCLICredentialFailures are lower-cased phrases agent CLIs print when
// they cannot authenticate to their own model provider: Claude Code's expired
// OAuth session and missing login, an API key the provider rejects. They name
// the contributor's credential, never the scoped GitHub token this hub mints,
// so a generic "401" or "bad credentials" is deliberately not listed.
var relayCLICredentialFailures = []string{
	"failed to authenticate",
	"oauth session expired",
	"oauth token has expired",
	"not logged in",
	"please run /login",
	"invalid api key",
}

// relayHeadlessCLIErrorPrefix opens the relay's lower-cased reason when its
// headless agent CLI itself exited with an error.
const relayHeadlessCLIErrorPrefix = "headless cli exited with error:"

// relayCLIModelUnavailable is the lower-cased refusal an agent CLI prints
// when the model the contributor configured is unknown to its provider or
// not granted to the contributor's account ("model `x` does not exist or you
// lack access"). A fix-pr assignment names no model, so the model is the
// contributor's own setting (hivecommons/hive#23459).
const relayCLIModelUnavailable = "does not exist or you lack access"

// relayEnvironmentFailure reports whether a relay's task_failed blames the
// contributor's runtime rather than the work: the relay declared
// failure_kind "environment", or reason shows its agent CLI could not
// authenticate, has exhausted its organization's monthly spend limit, or
// cannot reach the model the contributor configured.
// The relay may send no kind for these failures, hence the reason match.
// The answer picks a log level and the run record's failure kind
// (recordedTaskFailureKind); it never touches retries or cooldowns.
func relayEnvironmentFailure(msg WSMessage, reason string) bool {
	if NormalizeTaskFailureKind(msg.FailureKind) == TaskFailureKindEnvironment {
		return true
	}
	lower := strings.ToLower(reason)
	// Match the CLI's own refusal, not a generic mention of a spend limit or
	// a missing model in task output. This is the contributor's provider
	// account, not the hub.
	if strings.Contains(lower, relayHeadlessCLIErrorPrefix) &&
		(strings.Contains(lower, "you've hit your org's monthly spend limit") ||
			strings.Contains(lower, relayCLIModelUnavailable)) {
		return true
	}
	for _, phrase := range relayCLICredentialFailures {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

// recordedTaskFailureKind is the failure kind a task_failed is recorded with.
// A relay that sent no usable kind but whose reason shows its own AI account
// refused the run (spend limit, login) is recorded as environment, so model
// stats do not charge the account's refusal to the model (#21751). Inferring
// the kind requires the CLI's own exit prefix: the credential phrases alone
// can come from a real task failure, such as quoted test output.
func recordedTaskFailureKind(msg WSMessage) string {
	kind := NormalizeTaskFailureKind(msg.FailureKind)
	if kind != TaskFailureKindUnspecified {
		return kind
	}
	reason := relayFailureReason(msg)
	if strings.Contains(strings.ToLower(reason), relayHeadlessCLIErrorPrefix) && relayEnvironmentFailure(msg, reason) {
		return TaskFailureKindEnvironment
	}
	return kind
}

// beginFixWait registers a Nudge waiting to learn whether its dispatch is
// refused and returns the channel closed at the next fix-pr failure. Call it
// BEFORE dispatching so a failure racing the dispatch is not missed; pair it
// with endFixWait. Failures are only remembered while someone waits.
func (h *ContributeWSHub) beginFixWait() <-chan struct{} {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	h.fixWaiters++
	return h.fixFailedSignalLocked()
}

func (h *ContributeWSHub) endFixWait() {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixWaiters > 0 {
		h.fixWaiters--
	}
	if h.fixWaiters == 0 {
		h.fixFailures = nil
	}
}

func (h *ContributeWSHub) fixFailedSignalLocked() chan struct{} {
	if h.fixFailedSig == nil {
		h.fixFailedSig = make(chan struct{})
	}
	return h.fixFailedSig
}

// pulseFixFailed records why taskID failed (while a Nudge waits) and wakes
// every waiter.
func (h *ContributeWSHub) pulseFixFailed(taskID, reason string) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	if h.fixWaiters > 0 {
		if h.fixFailures == nil {
			h.fixFailures = map[string]string{}
		}
		h.fixFailures[taskID] = reason
	}
	if h.fixFailedSig != nil {
		close(h.fixFailedSig)
		h.fixFailedSig = nil
	}
}

// takeFixFailure reports (and forgets) whether taskID failed, and why.
func (h *ContributeWSHub) takeFixFailure(taskID string) (string, bool) {
	h.fixQueueMu.Lock()
	defer h.fixQueueMu.Unlock()
	reason, ok := h.fixFailures[taskID]
	delete(h.fixFailures, taskID)
	return reason, ok
}

// awaitFixTaskRefusal waits up to the ack grace for the relay to fail the
// fix-pr task it was just handed. refused=true means it did, so the nudge
// was not delivered as a task.
func (h *ContributeWSHub) awaitFixTaskRefusal(taskID string, failed <-chan struct{}) (reason string, refused bool) {
	grace := h.fixAckGrace
	if grace <= 0 {
		grace = fixTaskAckGrace
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		if r, ok := h.takeFixFailure(taskID); ok {
			return r, true
		}
		select {
		case <-failed:
			h.fixQueueMu.Lock()
			failed = h.fixFailedSignalLocked()
			h.fixQueueMu.Unlock()
		case <-timer.C:
			return h.takeFixFailure(taskID)
		}
	}
}

// FixQueueStatus is the contributor's fix-queue view for the profile API.
// The view is fleet-wide, not per connection: it reports the queue and the
// in-flight set as the scheduler sees them, while dispatch tests each
// connection's own slots against the same capacity
// (hivecommons/hive#25905).
func (h *ContributeWSHub) FixQueueStatus(username string) fixqueue.Status {
	conns, _ := h.liveConnectionsFor(username, time.Now())
	cap := fixqueue.Capacity{Max: 1}
	if len(conns) > 0 {
		cap = h.fixCapacity(conns[0])
	}
	return h.fixQueue().Status("", cap)
}

// FixQueueItems returns the global queued red PRs (dispatch order).
func (h *ContributeWSHub) FixQueueItems(username string) []fixqueue.Item {
	return h.fixQueue().Queued("")
}

// FixWorkFor reports where the fix work for repo#number stands in
// the global fix queue: waiting behind other fixes (Queued, with how many
// are ahead) or handed to a relay as a fix-pr task (InFlight, with when
// and in which mode). NoPusher says nobody connected can push to the PR's
// branch (hivecommons/hive#25016); it is answered for a queued PR and for a
// 072 PR that is in no queue, so the tracker can say the rework waits for
// someone who can. The stage tracker reads FixWorkFor as the
// rework-pickup signal on a waiting-on row (hivecommons/hive#15280). ok is
// false when the PR is in neither and nobody-connected-cannot-push does not
// apply.
func (h *ContributeWSHub) FixWorkFor(username, repo string, number int) (StageTrackerFixWork, bool) {
	if h == nil || repo == "" || number <= 0 {
		return StageTrackerFixWork{}, false
	}
	key := fixqueue.Key(repo, number)
	sched := h.fixQueue()
	// liveFixDispatches, not InFlight: a dispatch whose lease expired — or that
	// nobody ever leased inside the acceptance window — is not work in
	// progress, and neither is one whose holder's presence expired mid-item.
	// Either must not read as the lane holding the rework
	// (hivecommons/hive#25168, #25724).
	for _, d := range h.liveFixDispatches(time.Now()) {
		for _, it := range d.Items {
			if it.Key() == key {
				return StageTrackerFixWork{InFlight: true, DispatchedAt: d.At, Mode: string(d.Mode), Holder: d.Holder, LentPush: h.fixTaskLent(d.ID), Worker: fixDispatchWorker(d)}, true
			}
		}
	}
	for i, it := range sched.Queued("") {
		if it.Key() == key {
			return StageTrackerFixWork{Queued: true, QueuedAt: it.EnqueuedAt, Ahead: i, NoPusher: h.fixNoPusher(repo, number)}, true
		}
	}
	// A 072 PR that is in no queue still answers whether nobody connected
	// can push to it.
	if rec, ok := h.stageStoreOrShared().Get(key); ok && rec.Stage == stagelabels.ReturnedToContributor && h.fixNoPusher(repo, number) {
		return StageTrackerFixWork{NoPusher: true}, true
	}
	return StageTrackerFixWork{}, false
}

// ContributorFixQueue is the profile-API view of a contributor's fix budget.
type ContributorFixQueue struct {
	fixqueue.Status
	// PRs are the queued (not yet dispatched) red PRs, oldest first.
	PRs []ContributorFixPR `json:"prs,omitempty"`
}

// ContributorFixPR is one queued red PR as shown on the contribute page.
type ContributorFixPR struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Cause  string `json:"cause,omitempty"`
}

// contributorFixQueue returns nil when the contributor has nothing queued or
// in flight.
func (s *Server) contributorFixQueue(username string) *ContributorFixQueue {
	if s == nil || s.contributeHub == nil {
		return nil
	}
	st := s.contributeHub.FixQueueStatus(username)
	if st.Queued == 0 && st.InFlight == 0 {
		return nil
	}
	out := &ContributorFixQueue{Status: st}
	for _, it := range s.contributeHub.FixQueueItems(username) {
		cause := it.Cause.Check
		if cause == "" {
			cause = it.Summary
		}
		out.PRs = append(out.PRs, ContributorFixPR{Repo: it.Repo, Number: it.Number, URL: it.URL, Title: it.Title, Cause: cause})
	}
	return out
}

// fixDispatchWorker is the login working dispatch d: the lease's owner (the
// relay's contributor as it signed in), else the holder the dispatch was
// booked for. The global queue hands a PR to any relay that can push it, so
// this is not always the PR's author (hivecommons/hive#26249).
func fixDispatchWorker(d fixqueue.Dispatch) string {
	if d.Lease != nil {
		if owner := strings.TrimSpace(d.Lease.Owner); owner != "" {
			return owner
		}
	}
	return strings.TrimSpace(d.Holder)
}
