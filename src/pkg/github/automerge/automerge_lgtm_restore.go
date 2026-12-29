package automerge

// Prow `lgtm` restore (hivecommons/hive#27770).
//
// Tide's pool machinery can consume a PR's `lgtm` label without completing
// the merge batch: on hivecommons/hive, 2026-12-28, three fully-labelled
// green PRs (#27706, #27707, #27653) had `lgtm` removed by
// `kubestellar-prow[bot]` minutes after a person applied `lgtm`+`approved`,
// with no push and no human interaction in between. `approved` survived
// while `lgtm` alone vanished, Tide then reported "Not mergeable. Needs lgtm
// label", and the PR stalled silently until a person relabelled it by hand.
//
// The self-satisfaction pass cannot pick these up: its labels stand for the
// hive's own approval, so it only writes on `author/hive`/`role/trusted`
// PRs below size/XL whose stage records a hive review — a person's PR is
// `untrusted-author` there by design. This pass restores what machinery
// consumed instead of manufacturing an approval: the authority is the
// person's own labels, read from the PR's label events. It re-applies
// `lgtm` — nothing else — when every one of these holds:
//
//   - the PR is open, not draft, on the default branch, conflict-free, and
//     every required check on the current head is green;
//   - it still carries `approved` and no longer carries `lgtm`, so exactly
//     the one label Tide waits for is missing;
//   - on the current head, `lgtm` was applied (by anyone — a person, Prow's
//     own lgtm plugin, or the App) and then removed by a bot account other
//     than the App. Every non-App `[bot]` removal counts as machinery
//     consuming the label; the deliberate bot removals the repo knows of
//     are each excluded by construction — a push-triggered stale drop has
//     no application on the head that follows it, a reviewer's change
//     request is caught by the review gate below, and a person's
//     `/lgtm cancel` by the comments read below — and anything else a bot
//     keeps taking is bounded by the per-head cap. A person's take-back
//     (or the App's) is final for the head; a new push re-arms nothing,
//     because a label applied before the push was never applied to this
//     head — "on this head" is measured against the head's first
//     server-side observation (headObservedAt, the pinned PR updated_at),
//     never the pusher-written commit date headPushedAt can return, so a
//     backdated force-push cannot inherit a label a reviewer gave the head
//     it replaced. A person's `/lgtm cancel` is a take-back too, even
//     though the label event's actor is Prow: the pass reads the PR's
//     comments and review bodies and never restores past a human cancel at
//     or after the application it would restore;
//   - the bot's removal is older than the self-satisfaction soak, so the
//     pass does not race an in-flight pool reset;
//   - a bot has consumed `lgtm` at most lgtmRestoreMaxConsumptions times on
//     this head: beyond that the pass stops restoring (a pool that keeps
//     eating the label is an incident a person must look at, not a loop to
//     feed) and says so in the log;
//   - the same gates every merge-bound write passes: no hold/do-not-merge/
//     needs-human/WIP label, no stage that records a non-review refusal
//     (060, 070-074, 085, 090), no open change request from a writer
//     (reviewgate), no sentinel alert, no open train pull request on the
//     base, Tide reports a `tide` status, and the write-back gate allows
//     the write (`self_satisfy_approval`, L6 — the same floor the
//     self-satisfaction pass writes under).
//
// Like the self-satisfaction pass it never merges: Tide does. It rides the
// same governor.merge_gate_self_satisfy_* policy (enabled, soak, per-pass
// cap), so the one kill switch turns both off.

import (
	"context"
	"errors"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// lgtmRestoreMaxConsumptions bounds how often this pass restores `lgtm` on
// one head: it restores while a bot has consumed the label at most this
// many times there, and a further consumption reports the head as
// exhausted, so a Tide pool that keeps eating the label surfaces as a
// stall instead of an endless label write loop (hivecommons/hive#27770).
const lgtmRestoreMaxConsumptions = 2

// lgtmRestoreBotLogin reports whether login is a bot account: Prow, Tide
// and GitHub Actions act as "<slug>[bot]" app identities. A plain user
// account is never assumed to be machinery — fail closed, the label stays
// off and a person decides.
//
// Every non-App bot removal on the head is classified as a consumption: no
// bot login is allow-listed as "deliberate", because each deliberate
// removal this repo knows of is excluded by construction rather than by
// login — Prow's push-triggered stale drop removes a label that was never
// applied to the head that follows the push, the change-request drop is
// caught by the reviewgate, a relayed `/lgtm cancel` by the comments read
// — and a deliberate removal nobody has named yet is bounded by
// lgtmRestoreMaxConsumptions instead of silently never restoring.
func lgtmRestoreBotLogin(login string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

// lgtmRestoreConsumption is what the PR's label events say about `lgtm` on
// the current head.
type lgtmRestoreConsumption struct {
	// AppliedAt is when `lgtm` was last applied on the head (zero when it
	// never was, e.g. the label predates the current push).
	AppliedAt time.Time
	// ConsumedAt is when a bot removed `lgtm` after that application (zero
	// when no bot consumed it, or when a person's take-back is the newest
	// removal).
	ConsumedAt time.Time
	// ConsumedBy is the bot account that removed the label.
	ConsumedBy string
	// Consumptions counts how often a bot removed `lgtm` on this head.
	Consumptions int
	// PersonTakenBack is true when the newest removal was by a person (or
	// the App): final for the head, never restored.
	PersonTakenBack bool
}

// lgtmConsumedOnHead reads the PR's label events and reports what happened
// to `lgtm` on the current head. "On this head" means at or after
// headObservedAt — the PR's updated_at pinned at the sweep's first
// observation of the head, which is server-side and never earlier than the
// push that produced the head. It deliberately does not follow
// selfSatisfyLabelsRemovedSince in taking headPushedAt: that value lets
// the head commit's pusher-written committer date win while the head is
// younger than min_head_age (automerge_head_age.go), and this pass has no
// author gate, so an untrusted author must not be able to re-attribute a
// reviewer's label to a backdated force-push. The App's own login is
// machinery the hive controls, so its removals are treated as deliberate.
func (c *Engine) lgtmConsumedOnHead(ctx context.Context, owner, repo string, number int, headObservedAt time.Time) (lgtmRestoreConsumption, error) {
	var out lgtmRestoreConsumption
	app := strings.TrimSpace(c.transport.AppBotLogin())
	opts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := c.gh.Issues.ListIssueEvents(ctx, owner, repo, number, opts)
		if err != nil {
			return out, err
		}
		for _, event := range page {
			if event == nil || !strings.EqualFold(event.GetLabel().GetName(), selfSatisfyLGTMLabel) {
				continue
			}
			at := event.GetCreatedAt().Time
			actor := hgithub.SafeGetLogin(event.GetActor())
			switch event.GetEvent() {
			case "labeled":
				// A fresh application on the head re-arms the head: it
				// clears an earlier take-back and any consumption before
				// it, the same way a new push re-arms the
				// self-satisfaction pass.
				if !at.Before(headObservedAt) && at.After(out.AppliedAt) {
					out.AppliedAt = at
					out.ConsumedAt = time.Time{}
					out.ConsumedBy = ""
					out.PersonTakenBack = false
				}
			case "unlabeled":
				if out.AppliedAt.IsZero() || at.Before(out.AppliedAt) {
					continue
				}
				if strings.EqualFold(actor, app) {
					out.PersonTakenBack = true
					continue
				}
				if !lgtmRestoreBotLogin(actor) {
					out.PersonTakenBack = true
					continue
				}
				out.Consumptions++
				out.ConsumedAt = at
				out.ConsumedBy = actor
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}

// lgtmRestoreHumanCancel reports whether a person withdrew `lgtm` with a
// `/lgtm cancel` command at or after appliedAt. The label events alone
// cannot show this withdrawal: Prow's lgtm plugin removes the label on the
// person's behalf, so the `unlabeled` event's actor is the bot and the
// removal reads exactly like a pool consumption. The command the repo
// already honours as a withdrawal (pr_feedback_stale_approval.go) decides:
// a comment or review body from a human account (not a bot, not the App)
// carrying `/lgtm cancel` at or after the application the pass would
// restore makes the head untouchable.
func (c *Engine) lgtmRestoreHumanCancel(ctx context.Context, owner, repo string, number int, appliedAt time.Time) (bool, error) {
	app := strings.TrimSpace(c.transport.AppBotLogin())
	isHuman := func(author string) bool {
		login := strings.TrimSpace(author)
		return login != "" && !strings.EqualFold(login, app) && !lgtmRestoreBotLogin(login)
	}
	commentOpts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := c.gh.Issues.ListComments(ctx, owner, repo, number, commentOpts)
		if err != nil {
			return false, err
		}
		for _, comment := range comments {
			if comment == nil || !isHuman(hgithub.SafeGetLogin(comment.GetUser())) {
				continue
			}
			if !comment.GetCreatedAt().Before(appliedAt) && hgithub.LGTMCancelCommandIn(comment.GetBody()) {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		commentOpts.Page = resp.NextPage
	}
	reviewOpts := &gh.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := c.gh.PullRequests.ListReviews(ctx, owner, repo, number, reviewOpts)
		if err != nil {
			return false, err
		}
		for _, review := range reviews {
			if review == nil || !isHuman(hgithub.SafeGetLogin(review.GetUser())) {
				continue
			}
			if !review.GetSubmittedAt().Before(appliedAt) && hgithub.LGTMCancelCommandIn(review.GetBody()) {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		reviewOpts.Page = resp.NextPage
	}
	return false, nil
}

// lgtmRestoreExcludedLabel returns the first label that forbids a restore,
// or "" when none does. It is the self-satisfaction pass's exclusion set
// without the oversize rule: a person already put `lgtm` on an XXL change
// and machinery consumed it — restoring returns the PR to the person's
// decided state, it does not self-approve an oversize change
// (hivecommons/hive#27770).
func lgtmRestoreExcludedLabel(labels []string) string {
	for _, label := range labels {
		name := strings.ToLower(strings.TrimSpace(label))
		switch {
		case name == "":
			continue
		case strings.HasPrefix(name, selfSatisfyDoNotMergePref):
			return label
		case name == "hold", name == "needs-human",
			name == strings.ToLower(hgithub.HumanMergePathLabel),
			name == strings.ToLower(stagelabels.NeedsDecision.Label()),
			name == strings.ToLower(stagelabels.IssueNeedsDecision.Label()),
			name == "wip", name == "work-in-progress", name == "work in progress",
			strings.HasPrefix(name, "wip:"), strings.HasPrefix(name, "wip "):
			return label
		}
	}
	return ""
}

// lgtmRestoreFacts is everything the pure eligibility check needs.
type lgtmRestoreFacts struct {
	State            string
	Draft            bool
	BaseRef          string
	DefaultBranch    string
	Labels           []string
	CreatedAt        time.Time
	Now              time.Time
	Soak             time.Duration
	Mergeable        *bool
	MergeableState   string
	RequireMergeable bool
	// Consumption is what the label events say about `lgtm` on this head.
	Consumption lgtmRestoreConsumption
}

// lgtmRestoreSkipReason returns why the PR must not be restored this pass,
// or "" when it is eligible. CI, the change-request gate, the train hold
// and the write-back gate are evaluated by the caller only after this
// cheap check.
func lgtmRestoreSkipReason(f lgtmRestoreFacts) string {
	if !strings.EqualFold(strings.TrimSpace(f.State), "open") {
		return "not-open"
	}
	if f.Draft {
		return "draft"
	}
	base := strings.TrimSpace(f.BaseRef)
	if base == "" {
		return "missing-base"
	}
	if d := strings.TrimSpace(f.DefaultBranch); d != "" && !strings.EqualFold(base, d) {
		return "not-default-branch"
	}
	if hasLabel(f.Labels, selfSatisfyLGTMLabel) {
		return "lgtm-present"
	}
	if !hasLabel(f.Labels, selfSatisfyApprovedLabel) {
		return "approved-missing"
	}
	if label := lgtmRestoreExcludedLabel(f.Labels); label != "" {
		return "label:" + strings.ToLower(label)
	}
	// A stage that records a non-review refusal (060 gated, 070-074 sent
	// back, 085 parked, 090 a person's merge) keeps blocking the restore:
	// the person's label does not answer the gate, the hold or the owed
	// decision. No stage at all (a person's PR the stage engine never
	// labelled), 050, 080, 095 and 100 are admitted.
	if reason := selfSatisfyStageRefusesVerdict(f.Labels); reason != "" {
		return reason
	}
	if f.Consumption.PersonTakenBack {
		return "lgtm-taken-back"
	}
	if f.Consumption.AppliedAt.IsZero() || f.Consumption.ConsumedAt.IsZero() {
		return "lgtm-not-consumed"
	}
	if f.Consumption.Consumptions > lgtmRestoreMaxConsumptions {
		return "restore-exhausted"
	}
	soak := f.Soak
	if soak <= 0 {
		soak = DefaultSelfSatisfySoak
	}
	if f.Now.Sub(f.Consumption.ConsumedAt) < soak {
		return "consumed-recently"
	}
	// The conflict test is the mergeable boolean plus the states GitHub
	// uses for "cannot merge as-is", exactly as the self-satisfaction pass
	// reads them: a green PR waiting only on Tide reads `unstable`.
	if f.Mergeable != nil && !*f.Mergeable {
		return "not-mergeable"
	}
	switch state := strings.ToLower(strings.TrimSpace(f.MergeableState)); state {
	case "dirty", "behind", "unknown":
		return "not-mergeable"
	}
	if f.RequireMergeable {
		if f.Mergeable == nil || !*f.Mergeable {
			return "not-mergeable"
		}
		switch strings.ToLower(strings.TrimSpace(f.MergeableState)) {
		case "clean", "unstable", "blocked":
		default:
			return "not-mergeable"
		}
	}
	return ""
}

// lgtmRestoreSkipReasonRecordable separates "not a candidate" (a PR that is
// closed, a draft, on a side branch, already labelled, or whose `lgtm` was
// never bot-consumed — parked for reasons an operator already understands,
// DEBUG only) from "a candidate the pass declined" (the soak, an exhausted
// head, a take-back, CI, a change request, Tide, a train, a write-back
// refusal), which an operator who enabled the pass needs to see
// (hivecommons/hive#27770: the stall was silent precisely because nothing
// reported it).
func lgtmRestoreSkipReasonRecordable(reason string) bool {
	switch reason {
	case "not-open", "draft", "missing-base", "not-default-branch",
		"lgtm-present", "approved-missing", "lgtm-not-consumed":
		return false
	}
	return true
}

// noteLGTMRestoreSkip logs at INFO, once per PR head and reason, why the
// pass declined a PR it otherwise would have restored.
func (c *Engine) noteLGTMRestoreSkip(displayRepo, owner, repo string, number int, head, reason string) {
	if !lgtmRestoreSkipReasonRecordable(reason) {
		return
	}
	key := "lgtm-restore:" + selfSatisfyKey(owner, repo, number) + "@" + strings.ToLower(strings.TrimSpace(head)) + ":" + reason
	if !c.memory().markHoldLogged(key, c.clock()) {
		return
	}
	c.info("lgtm restore skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", reason)
}

// SweepLGTMRestore is the reconciler pass for
// hivecommons/hive#27770: for every watched repo it finds open, green,
// conflict-free PRs whose `approved` survives while a bot consumed their
// `lgtm` on the current head, and re-applies `lgtm` through the normal
// label-write path. It never merges and never writes any other label. It
// runs under the same policy as the self-satisfaction pass
// (governor.merge_gate_self_satisfy_*), so that pass's kill switch,
// soak and per-pass cap govern this one too.
func (c *Engine) SweepLGTMRestore(ctx context.Context, opts AutoMergeSweepOptions) (*SelfSatisfyResult, error) {
	result := &SelfSatisfyResult{}
	if !c.ready() {
		return result, hgithub.ErrNoGitHubClient
	}
	policy := c.selfSatisfyPolicy()
	if !policy.Enabled || policy.Soak <= 0 {
		return result, nil
	}
	maxPerPass := policy.effectiveMaxPerPass()
	var swept []string
	for _, displayRepo := range c.activeRepos() {
		if result.Applied >= maxPerPass {
			break
		}
		owner, repo := c.transport.SplitRepo(displayRepo)
		if protectedSelfSatisfyRepo(owner) {
			c.debug("lgtm restore skipped repo", "repo", displayRepo, "reason", "protected-repo")
			continue
		}
		if !c.repoAutoMergeAllowed(displayRepo) {
			c.debug("lgtm restore skipped repo", "repo", displayRepo, "reason", "auto-merge-off")
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, repo, opts.Targets)
		if err != nil {
			c.warn("lgtm restore could not list PRs", "repo", displayRepo, "error", err)
			continue
		}
		if skipReason != "" {
			c.debug("lgtm restore skipped repo", "repo", displayRepo, "reason", skipReason)
			continue
		}
		swept = append(swept, displayRepo)
		for _, listed := range prs {
			if result.Applied >= maxPerPass {
				break
			}
			if listed == nil {
				continue
			}
			// Only PRs whose label set already says "approved but not
			// lgtm" are candidates; the consumption evidence itself needs
			// the fresh read, so the cheap pre-filter stops at the labels.
			result.Seen++
			number := listed.GetNumber()
			listLabels := labelNames(listed.Labels)
			if hasLabel(listLabels, selfSatisfyLGTMLabel) || !hasLabel(listLabels, selfSatisfyApprovedLabel) {
				result.Skipped++
				continue
			}
			if listed.GetDraft() || !strings.EqualFold(strings.TrimSpace(listed.GetState()), "open") {
				result.Skipped++
				continue
			}
			pr, _, err := c.gh.PullRequests.Get(ctx, owner, repo, number)
			if err != nil {
				c.warn("lgtm restore could not read PR", "repo", displayRepo, "pr", number, "error", err)
				result.Skipped++
				continue
			}
			head := strings.TrimSpace(pr.GetHead().GetSHA())
			if head == "" || !strings.EqualFold(head, strings.TrimSpace(listed.GetHead().GetSHA())) {
				// The head moved between the list and the read: re-evaluate
				// on the next pass, never label a head this pass did not
				// inspect.
				result.Skipped++
				continue
			}
			headPushedAt := c.headPushedAt(ctx, owner, repo, number, head, pr)
			// The label-event floor is the head's first server-side
			// observation, not headPushedAt: this pass has no author gate,
			// so an untrusted author is in scope, and headPushedAt lets the
			// pusher-written commit date win while the head is younger than
			// min_head_age — a backdated force-push must not inherit a
			// reviewer's label from the head it replaced
			// (automerge_head_age.go).
			consumption, err := c.lgtmConsumedOnHead(ctx, owner, repo, number, c.headObservedAt(owner, repo, number, head, pr))
			if err != nil {
				c.warn("lgtm restore could not read label events", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			facts := lgtmRestoreFacts{
				State:            pr.GetState(),
				Draft:            pr.GetDraft(),
				BaseRef:          pr.GetBase().GetRef(),
				DefaultBranch:    pr.GetBase().GetRepo().GetDefaultBranch(),
				Labels:           labelNames(pr.Labels),
				CreatedAt:        pr.GetCreatedAt().Time,
				Now:              c.now(),
				Soak:             policy.Soak,
				MergeableState:   pr.GetMergeableState(),
				Mergeable:        pr.Mergeable,
				RequireMergeable: true,
				Consumption:      consumption,
			}
			if facts.DefaultBranch == "" {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, "missing-default-branch")
				continue
			}
			if reason := lgtmRestoreSkipReason(facts); reason != "" {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, reason)
				continue
			}
			// A person's `/lgtm cancel` is the one withdrawal the label
			// events cannot show: Prow removes the label for them, so the
			// bot's removal reads like a consumption. The comments and
			// review bodies decide before anything is written.
			cancelled, err := c.lgtmRestoreHumanCancel(ctx, owner, repo, number, consumption.AppliedAt)
			if err != nil {
				c.warn("lgtm restore could not read comments", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			if cancelled {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, "lgtm-taken-back")
				continue
			}
			// An open train pull request is being tested on this base: a
			// merge by Tide would void the train, so the pass waits like
			// the merge lanes do (hivecommons/hive#27654).
			if hold := c.trainPRBaseHoldReason(owner, repo, facts.BaseRef); hold != "" {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, hold)
				continue
			}
			if c.sentinelLabelPresent(facts.Labels) {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, "sentinel-alert-label")
				continue
			}
			st, _, err := c.commitCIForPRSkipping(ctx, owner, repo, facts.BaseRef, head, number, headPushedAt, nil, nil)
			if err != nil {
				c.warn("lgtm restore could not read CI", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			if !st.Green || st.Evidence == 0 || len(st.MissingRequired) > 0 {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, "ci-not-green")
				continue
			}
			tide, err := c.selfSatisfyTideGates(ctx, owner, repo, head)
			if err != nil {
				c.warn("lgtm restore could not read commit statuses", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			if !tide {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, "no-tide-status")
				continue
			}
			// lgtm hands the merge to Tide, so the same CI-awareness gate
			// every Hive lane applies at its merge step runs first.
			if reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, pr, head); reason != "" || err != nil {
				result.Skipped++
				if reason != "" {
					c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, reason)
				}
				continue
			}
			// A reviewer's open change request is the one human signal that
			// can hide behind a bot's label removal (Prow's lgtm plugin
			// drops `lgtm` when a reviewer requests changes), so the same
			// review gate every approving path runs decides here.
			if err := c.gateChangesRequested(ctx, owner, repo, number, "lgtm-restore"); err != nil {
				if reason, ok := changesRequestedSkipReason(err); ok {
					result.Skipped++
					c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, reason)
					continue
				}
				c.warn("lgtm restore could not read reviews", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			item := writeback.Item{Number: number, IsPR: true, Author: hgithub.SafeGetLogin(pr.GetUser()), Labels: facts.Labels, CreatedAt: facts.CreatedAt, HiveAuthored: hasLabel(facts.Labels, selfSatisfyAuthorHive)}
			if d := c.writebackAllowed(displayRepo, item, writeback.KindSelfSatisfyApproval, "restore lgtm"); !d.Allowed {
				result.Skipped++
				c.noteLGTMRestoreSkip(displayRepo, owner, repo, number, head, "writeback:"+d.Reason)
				continue
			}
			if err := c.selfSatisfyWriteLabels(ctx, owner, repo, number, []string{selfSatisfyLGTMLabel}); err != nil {
				if errors.Is(err, hgithub.ErrSentinelAlertBlocksApproval) {
					// An expected refusal (#21964), not a runtime error.
					c.debug("lgtm restore skipped: sentinel alert label blocks approval", "repo", displayRepo, "pr", number, "head", head, "error", err)
					result.Skipped++
					continue
				}
				// Not recorded: a failed write is retried on the next pass.
				c.warn("lgtm restore could not apply label", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			event := SelfSatisfyEvent{
				Repo: displayRepo, Number: number, HeadSHA: head, Author: item.Author,
				Labels: []string{selfSatisfyLGTMLabel}, Soak: policy.Soak,
				Stage: stagelabels.Current(facts.Labels).Label(), Evidence: "restore",
			}
			result.Applied++
			result.AppliedPRs = append(result.AppliedPRs, event)
			c.info("lgtm restore applied",
				"repo", displayRepo, "pr", number, "head", head, "author", item.Author,
				"consumed_by", consumption.ConsumedBy, "consumed_at", consumption.ConsumedAt.Format(time.RFC3339),
				"consumptions_on_head", consumption.Consumptions,
				"applied_at", consumption.AppliedAt.Format(time.RFC3339),
				"stage", event.Stage, "soak", policy.Soak)
			if c.selfSatisfyAudit != nil {
				c.selfSatisfyAudit(event)
			}
		}
	}
	c.info("lgtm restore pass complete",
		"seen", result.Seen,
		"skipped", result.Skipped,
		"applied", result.Applied,
		"repos", strings.Join(swept, " "))
	return result, nil
}
