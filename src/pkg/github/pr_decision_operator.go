package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	itemblocker "github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Operator decisions on a pull request parked at stage/085-needs-decision,
// made from the dashboard's activity monitor (hivecommons/hive#13479
// follow-up). Each mirrors what the hive honours when a maintainer does it
// on GitHub; none of them merges:
//
//   - approval posts the `/lgtm` and `/approve` commands as two comments —
//     the merge gate (Prow / tide, then the hive's own queue) decides from
//     there, exactly as when the maintainer types them. A person's approval
//     (PullRequestApprovalOptions) is also recorded against the head as the
//     answer to a requires_human verdict, lifts the `needs-human` park and
//     the sentinel alert, and is submitted to the stage engine — the
//     comments alone were read by no lane (#14821, #14822, crux#30 stayed
//     at stage/085 after the owner approved);
//   - a direction is the `/hive decision <text>` lane of
//     tryUnparkPullRequest: recorded against the head so the review
//     planner kicks the author agent, then acknowledged in a reply.

// ErrPullRequestNotFound is returned when the pull request does not exist.
var ErrPullRequestNotFound = errors.New("pull request not found")

// ErrApprovalTargetChanged is returned when the pull request is no longer the
// one the approval was given for (PullRequestApprovalOptions.Expected*).
var ErrApprovalTargetChanged = errors.New("approval target changed since the decision; gather and validate again")

// ErrPullRequestClosed is returned when a decision is pointed at a pull
// request that is no longer open.
var ErrPullRequestClosed = errors.New("pull request is closed")

// ErrPullRequestNotHiveAuthored is returned when a direction is pointed at
// a pull request the hive did not open: the hive does not push to it, so
// there is no author agent to carry the instruction.
var ErrPullRequestNotHiveAuthored = errors.New("pull request was not opened by the hive")

// ErrPullRequestHeadUnknown is returned when the PR's head SHA cannot be
// read, so a direction has nothing to be recorded against.
var ErrPullRequestHeadUnknown = errors.New("pull request head is unknown")

// PRApprovalCommands are the comment bodies an approval posts, in order.
var PRApprovalCommands = []string{"/lgtm", "/approve"}

// PullRequestApprovalEvent records one dashboard approval for the audit log.
type PullRequestApprovalEvent struct {
	Repo    string
	Number  int
	HeadSHA string
	Actor   string
	// Recorded is true when the approval was written to the human change
	// request store as the head-scoped answer the merge lanes and the stage
	// engine honour (PullRequestApprovalOptions.HumanChangeRequests).
	Recorded bool
	// LandsWithTrain is true when the approval put the pull request in line
	// for a merge train.
	LandsWithTrain bool
	// NeedsHumanLifted is true when the PR's `needs-human` label was taken
	// off by this approval.
	NeedsHumanLifted bool
	// SentinelLabelCleared is true when the sentinel alert label was taken
	// off by this approval; SentinelAcknowledged when the review evidence
	// bundle for the head now records the person's acknowledgment of its
	// sentinel findings.
	SentinelLabelCleared bool
	SentinelAcknowledged bool
	// SentinelLabelOpen is true when the PR wore the sentinel alert label
	// and this approval could not take it off: the alert is still open and
	// a person must clear it on GitHub before the merge lanes touch the PR.
	SentinelLabelOpen bool
	// ProwManaged is true when the PR wears Prow's plugin labels (`approved`,
	// `size/*`, `do-not-merge/*`, `ok-to-test`), so the relayed `/approve`
	// came from the hive's account, which is not in OWNERS: Prow ignores it
	// ("NOT APPROVED"), and an OWNERS reviewer still has to approve there.
	ProwManaged bool
	// Stage is the stage label the engine derived when the approval was
	// submitted to it, or "" when the stage write was deferred to the sweep.
	Stage string
	// CommandsSkipped is set when the `/lgtm` + `/approve` comments were
	// not posted: PRApprovalCommandsSkippedProw when Prow rejected the
	// hive's own earlier commands on this PR (the bot is not in OWNERS),
	// so posting again would only draw the same "NOT APPROVED" reply. The
	// hive's own approval record is unaffected.
	CommandsSkipped string
	// ProwRejected is true when the `/lgtm` + `/approve` comments were
	// posted and Prow answered them with a rejection ("restricted to
	// collaborators" / "NOT APPROVED") before the approval reported. Prow's
	// reply stays on the PR, so the next Approve takes the CommandsSkipped
	// path (hivecommons/hive#17475).
	ProwRejected bool
	// LGTMSkipped is true when only `/approve` was relayed: the PR is
	// Prow-managed and was opened by the hive's own account, so a `/lgtm`
	// posted from that account is the PR author's and Prow's lgtm plugin
	// answers every one with "you cannot LGTM your own PR"
	// (hivecommons/hive#17863). No hive lane reads the relayed `/lgtm`;
	// the `/approve` comment carries the attribution they use.
	LGTMSkipped bool
	// ApprovalLabels is true when this approval ended with both of Prow's
	// approval labels on the pull request (PullRequestApprovalOptions.
	// ApprovalLabels): they were written, or were already there, for an
	// approver the checks took.
	ApprovalLabels bool
	// ApprovalLabelsRefused is why Prow would not take the approver's
	// approval: the actor is not an OWNERS approver of the changed paths,
	// has no write access, or is the pull request's own author. The approval
	// stands in hive; it changes nothing on GitHub.
	ApprovalLabelsRefused string
	// ParkLabelsOpen lists the park labels (`needs-human`, the 085
	// needs-decision stage label) the approval could not remove after
	// retrying: the PR is still parked on GitHub and not merge-eligible.
	ParkLabelsOpen []string
	// ReportingError preserves partial progress: the native approval stands,
	// but comments, labels or stage reporting must be retried/reconciled.
	ReportingError string
}

// PRApprovalCommandsSkippedProw is the CommandsSkipped reason for a Prow
// repo where the hive bot is not an approver.
const PRApprovalCommandsSkippedProw = "prow-rejects-bot-commands"

// prowCommandRejections are the phrases Prow replies with when the hive
// bot's `/lgtm` or `/approve` carries no weight on the repo.
var prowCommandRejections = []string{"restricted to collaborators", "NOT APPROVED"}

// prowReplyWindow and prowReplyInterval bound how long an Approve on a
// Prow-managed PR waits for Prow to answer the commands it just relayed.
var (
	prowReplyWindow   = 6 * time.Second
	prowReplyInterval = 2 * time.Second
)

// awaitProwRejection reads the PR's comments for Prow's rejection of the
// hive commands just posted: once when wait is false, otherwise polling
// every prowReplyInterval with a final read at the end of prowReplyWindow,
// since Prow answers a few seconds after the post.
func (c *Client) awaitProwRejection(ctx context.Context, owner, name string, number int, wait bool) bool {
	deadline := time.Now().Add(prowReplyWindow)
	for {
		if rejected, err := c.prowRejectedHiveCommands(ctx, owner, name, number); err == nil && rejected {
			return true
		}
		if !wait {
			return false
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(prowReplyInterval, remaining)):
		}
	}
}

// prowRejectedHiveCommands reports whether the Prow bot has replied to one of the hive's earlier dashboard approval commands on the
// PR with a Prow rejection (dibs#510: `/lgtm` → "changing LGTM is
// restricted to collaborators", `/approve` → "[APPROVALNOTIFIER] This PR is
// NOT APPROVED"). Prow quotes the comment it answers as
// "In response to [this](…#issuecomment-<id>)", so only replies bound to a
// hive command comment count. Only the Prow instance hivecommons runs
// (config.DefaultLabelDrivenTrustedBots) is believed: any other installed
// bot could quote the phrase and suppress the commands
// (hivecommons/hive#15263).
func (c *Client) prowRejectedHiveCommands(ctx context.Context, owner, name string, number int) (bool, error) {
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	own := map[int64]bool{}
	for _, comment := range comments {
		if comment == nil || !c.markerAuthorTrusted(comment.GetUser()) {
			continue
		}
		if _, _, _, ok := ParsePRApprovalCommandComment(comment.GetBody()); ok {
			own[comment.GetID()] = true
		}
	}
	if len(own) == 0 {
		return false, nil
	}
	for _, comment := range comments {
		if comment == nil || c.isHiveAccount(comment.GetUser()) {
			continue
		}
		login := strings.TrimSpace(comment.GetUser().GetLogin())
		prow := false
		for _, bot := range config.DefaultLabelDrivenTrustedBots {
			if strings.EqualFold(bot, login) {
				prow = true
				break
			}
		}
		if !prow {
			continue
		}
		body := comment.GetBody()
		rejected := false
		for _, phrase := range prowCommandRejections {
			if strings.Contains(body, phrase) {
				rejected = true
				break
			}
		}
		if !rejected {
			continue
		}
		for id := range own {
			if strings.Contains(body, fmt.Sprintf("#issuecomment-%d)", id)) {
				return true, nil
			}
		}
	}
	return false, nil
}

// PullRequestApprovalOptions is what a person's Approve decision releases
// beyond posting the commands (hivecommons/hive: #14821, #14822, crux#30
// sat at stage/085 after the owner approved from the dashboard — the
// comments were read by nobody but the workflow-path fence). The zero value
// posts the commands only: a recommendation without release authority must
// not clear a person's gate.
type PullRequestApprovalOptions struct {
	// Expected identity binds an asynchronous decision to the facts it read.
	ExpectedHead       string
	ExpectedBodyDigest string
	ExpectedAuthor     string
	// Delegated decisions may not clear a newly arrived hold or sentinel.
	GuardSentinelLabel string
	VerifyActorWrite   bool
	// Delegated says the hive's delegate approved for actor ("Let hive
	// decide"); it is stored on the record (review.HumanChangeRequest.Delegated)
	// so the approval never stands in for a person's own, such as the answer
	// to a changes request the author replied to.
	Delegated bool
	// Recorded runs after the durable approval, before optional reporting.
	Recorded func(PullRequestApprovalEvent)
	// ReportingTimeout bounds lock admission and network reporting, not fsync.
	ReportingTimeout time.Duration
	// HumanChangeRequests, when set, records the approval against the head
	// as a bare `approve` decision — the fact withRecordedDecision and the
	// stage engine read as "the requires_human verdict on this head has
	// been answered", for every lane, whoever authored the PR.
	HumanChangeRequests review.HumanChangeRequestStore
	// LiftNeedsHuman takes `needs-human` off the PR. The hive's own park
	// (a supersession or adoption ask) is what the person just answered; a
	// person's label is lifted on the same reasoning as an issue decision
	// (stageengine.DecisionLiftsNeedsHuman).
	LiftNeedsHuman bool
	// SentinelLabel, when non-empty, is the alert label to take off: the
	// Decide dialog showed the sentinel reason and styled Approve as
	// dangerous, so the approval is the human review the alert asked for.
	// The acknowledgment is also recorded in the head's evidence bundle so
	// a bundle-only alert (no label) clears too.
	SentinelLabel string
	// CheckProwApprover checks a person's approval on a repository Prow
	// manages the way Prow's own plugins would (hivecommons/hive#27979):
	// the actor's write access, re-read at the check, and the OWNERS files
	// on the base branch naming them for an approval of every changed path
	// (pr_approval_owners.go). An approver Prow would not take is named in
	// ApprovalLabelsRefused, with nothing written on GitHub — the ruled
	// option B: the approval stands in hive, and the caller says plainly
	// that it changes nothing there.
	CheckProwApprover bool
	// ApprovalLabels also puts Prow's `lgtm` and `approved` on the pull
	// request for an approver the CheckProwApprover checks took. Prow takes
	// the relayed commands from collaborators and OWNERS only, so it answers
	// the hive's with a refusal and the approval changes nothing there
	// without this. Prow takes a label its own bot did not add as approval
	// without asking an OWNERS file again, so writing one is merge authority
	// under the hive's account: only an owner who has confirmed the
	// mechanism turns it on (review.operator_approval_labels.label_write,
	// off by default). The labels are that person's word — never for a
	// delegated decision — and a head pushed since the approval gets none.
	ApprovalLabels bool
	// Now stamps the acknowledgment; time.Now when nil.
	Now func() time.Time
}

// prApprovalCommentMarkerPrefix opens the hidden marker a dashboard approval
// comment carries so a later reader can bind the decision to the head it was
// made on (hivecommons/hive#14664).
const prApprovalCommentMarkerPrefix = "<!-- hive:pr-approval"

// prApprovalCommentSuffix is the attribution line of a dashboard approval.
const prApprovalCommentSuffix = " from the Hive dashboard; the merge gate decides from here."

func renderPRApprovalCommandComment(command, actor, head string) string {
	body := fmt.Sprintf("%s\n\nPosted by @%s%s", command, strings.TrimSpace(actor), prApprovalCommentSuffix)
	if head = strings.ToLower(strings.TrimSpace(head)); head != "" {
		body += "\n" + prApprovalCommentMarkerPrefix + " head=" + head + " by=" + strings.ToLower(strings.TrimSpace(actor)) + " -->"
	}
	return body
}

// ParsePRApprovalCommandComment reads a comment the dashboard posted on a
// maintainer's behalf (renderPRApprovalCommandComment). It returns the
// command (`/lgtm` or `/approve`), the actor the comment is attributed to,
// and the head SHA the marker bound it to ("" for comments posted before
// the marker existed). ok is false for any other comment.
func ParsePRApprovalCommandComment(body string) (command, actor, head string, ok bool) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var rest []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if command == "" {
			command = line
			continue
		}
		rest = append(rest, line)
	}
	if len(rest) == 0 {
		return "", "", "", false
	}
	known := false
	for _, want := range PRApprovalCommands {
		if command == want {
			known = true
		}
	}
	if !known {
		return "", "", "", false
	}
	attribution := rest[0]
	if !strings.HasPrefix(attribution, "Posted by @") || !strings.HasSuffix(attribution, prApprovalCommentSuffix) {
		return "", "", "", false
	}
	actor = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(attribution, "Posted by @"), prApprovalCommentSuffix))
	if actor == "" || strings.ContainsAny(actor, " \t") {
		return "", "", "", false
	}
	for _, line := range rest[1:] {
		if !strings.HasPrefix(line, prApprovalCommentMarkerPrefix) {
			continue
		}
		for _, field := range strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, prApprovalCommentMarkerPrefix), "-->")) {
			if v, found := strings.CutPrefix(field, "head="); found {
				head = strings.ToLower(strings.TrimSpace(v))
			}
		}
	}
	return command, actor, head, true
}

// prDecisionTarget is what one open-PR read tells a dashboard decision:
// the head, whether the hive opened the PR, and — when it did not —
// whether a contributor's hive did (author/clanker), so a direction has a
// hive to carry it to. adoptedInPlace marks a clanker PR the hive adopted
// in place and can still push (hiveOwnsAdoptedBranch): the direction is
// the hive's own fixer's, not the contributor's.
type prDecisionTarget struct {
	head           string
	selfAuthored   bool
	clanker        bool
	adoptedInPlace bool
	author         string
	labels         []string
	bodyDigest     string
}

// SetAuthorKindLabels installs the live governor.labels.author resolver.
// Nil uses the default names, matching the stage reconciler.
func (c *Client) SetAuthorKindLabels(fn func() authorkind.Names) {
	if c != nil {
		c.authorKindLabels = fn
	}
}

// prAuthorKind reads a PR's author/<kind> stamp under the live
// governor.labels.author names (default names when none are installed).
func (c *Client) prAuthorKind(labels []string) authorkind.Kind {
	names := authorkind.Names{}
	if c.authorKindLabels != nil {
		names = c.authorKindLabels()
	}
	return authorkind.FromLabels(labels, names)
}

// prOpenedByClanker reports a pull request whose author's own hive takes a
// direction: stamped author/clanker, or not stamped at all and opened by a
// login that runs a registered relay whose profile has proven it owns that
// login (GitHubVerifiedAt) — the same proof the clanker-requested tier
// approval demands, because registration alone is self-asserted and must
// not make a person's PR take a direction. An author/human stamp outranks
// the registry.
func (c *Client) prOpenedByClanker(labels []string, author string) bool {
	kind := c.prAuthorKind(labels)
	return kind == authorkind.Clanker || kind == authorkind.Unknown && c.IsVerifiedRelayContributorLogin(author)
}

func (c *Client) openPullRequestDecisionTarget(ctx context.Context, owner, name string, number int) (prDecisionTarget, error) {
	pr, resp, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return prDecisionTarget{}, fmt.Errorf("pull request %s/%s#%d: %w", owner, name, number, ErrPullRequestNotFound)
		}
		return prDecisionTarget{}, fmt.Errorf("fetching pull request %s/%s#%d: %w", owner, name, number, err)
	}
	if strings.EqualFold(pr.GetState(), "closed") {
		return prDecisionTarget{}, ErrPullRequestClosed
	}
	t := prDecisionTarget{author: strings.TrimSpace(safeGetLogin(pr.GetUser()))}
	t.bodyDigest = review.PullRequestBodyDigest(pr.GetTitle(), pr.GetBody())
	if pr.GetHead() != nil {
		t.head = strings.TrimSpace(pr.GetHead().GetSHA())
	}
	t.labels = issueLabelNames(pr.Labels)
	kind := c.prAuthorKind(t.labels)
	t.selfAuthored = c.isHiveAccount(pr.GetUser()) || kind == authorkind.Hive
	if !t.selfAuthored {
		// A repository classification stamp (author/clanker), or a registry
		// profile that proved it owns the author's login, makes the pull
		// request a clanker's, so a direction has a hive to carry it to.
		// PR-body markers are author-controlled hints for the sweep, not
		// sufficient evidence to accept a dashboard direction on a person's
		// PR.
		t.clanker = c.prOpenedByClanker(t.labels, t.author)
		t.adoptedInPlace = t.clanker && c.hiveOwnsAdoptedBranch(ctx, owner, name, number, t.head, pr)
	}
	return t, nil
}

// hiveOwnsAdoptedBranch reports whether the hive adopted repo#number in
// place and still owns and can push its branch at head, so a maintainer's
// direction is its own fixer's to carry rather than the contributor's
// (projectbluefin/utah-packages#1309 was decided "hive's fixer: ..." and
// then returned to the contributor at 072). It reads the stage store the
// sweep keeps and the blocker ledger the fixer reports to, and applies
// adoptedBranchOwned. Anything it cannot confirm keeps the contributor's
// routing.
func (c *Client) hiveOwnsAdoptedBranch(ctx context.Context, owner, name string, number int, head string, pr *gh.PullRequest) bool {
	if c == nil || pr == nil {
		return false
	}
	repo := owner + "/" + name
	rec, ok := stagelabels.Shared().Get(stagelabels.Key(repo, number))
	if !ok {
		return false
	}
	headRepo := strings.TrimSpace(pr.GetHead().GetRepo().GetFullName())
	// A deleted fork (no head repo) reads as a fork nobody can push.
	push := prstage.AdoptedPushFacts{Fork: headRepo == "" || !strings.EqualFold(headRepo, repo), MaintainerCanModify: pr.GetMaintainerCanModify()}
	if push.Fork && push.MaintainerCanModify {
		// The App cannot push a fork whose diff changes .github/workflows/
		// (projectbluefin/testsuite#1037), and nothing may be recorded about
		// it yet: list the files as the dashboard's delegate does. A list
		// that cannot be read or is incomplete is not confirmation.
		wf, ok := c.prChangesWorkflowPath(ctx, owner, name, number, pr.GetChangedFiles())
		if !ok {
			return false
		}
		push.WorkflowPath = wf
	}
	if e, ok := itemblocker.Shared().Get(repo, number); ok && e.Blocks() && e.Blocker.Kind.IsCapability() {
		push.Capability = e.Blocker.Kind.Short()
	}
	// The person's-PR push guard refuses every hive lane push to the head
	// branch of a PR a non-hive account opened unless the PR carries
	// merge-method/merge, and an in-place adoption is no exemption
	// (hivecommons/hive#23636, projectbluefin/website#1125).
	push.PersonPRGuard = !c.isHiveAccount(pr.GetUser()) && !stagelabels.HasMergeCommitLabel(issueLabelNames(pr.Labels))
	return adoptedBranchOwned(rec, head, push)
}

// prChangesWorkflowPath reports whether the PR's diff changes a file under
// .github/workflows/, and whether the whole file list was read (changed is
// GitHub's changed_files count; a shorter list is not the whole diff).
func (c *Client) prChangesWorkflowPath(ctx context.Context, owner, name string, number, changed int) (workflow, ok bool) {
	if c == nil || c.client == nil {
		return false, false
	}
	seen := 0
	opts := &gh.ListOptions{PerPage: listPerPage}
	for {
		page, resp, err := c.client.PullRequests.ListFiles(WithRESTCaller(ctx, "hive:pr_decision_adopted"), owner, name, number, opts)
		if err != nil {
			return false, false
		}
		for _, f := range page {
			seen++
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(f.GetFilename())), ".github/workflows/") {
				return true, true
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return false, seen >= changed
}

// adoptedBranchOwned is the rule the PR-decision relay routes by: whether
// the hive adopted a PR in place and still owns and can push its branch at
// head, so a direction on that head is its own fixer's. push carries the
// PR's shape (fork, maintainer edits, whether a fork's diff changes
// .github/workflows/)
// and any capability blocker; the record's half is filled here. It holds
// only for an in-place adoption (never a supersession, whose copy PR takes
// the fixes) at a head the adoption settled on or the hive recorded
// pushing, with no escalation on that head a decision would not release
// (prstage.AdoptionEscalationOutlastsDecision) and no push refusal
// (prstage.AdoptedPushFacts.Refusal, the same rule the dashboard's
// delegate reads). A head the contributor pushed since the last sweep is
// not owned. The yielded-head mark is not consulted: a yield clears the
// adoption itself, and the hive may adopt the same head again.
func adoptedBranchOwned(rec stagelabels.Record, head string, push prstage.AdoptedPushFacts) bool {
	head = strings.TrimSpace(head)
	if head == "" || !rec.AdoptedInPlace() || rec.AdoptedBy > 0 || rec.Superseded() {
		return false
	}
	if head != rec.AdoptedHead && !rec.HivePushedHead(head) {
		return false
	}
	if rec.AdoptionEscalated(head) && prstage.AdoptionEscalationOutlastsDecision(rec.AdoptEscalatedReason) {
		return false
	}
	push.FromRecord(rec, head)
	return push.Refusal() == ""
}

// PullRequestDirectionReachesHiveFixer reports whether a direction recorded
// on repo#number now would go to the hive's own fixer: the answer
// RecordOperatorPullRequestDecision routes by for a contributor's PR the
// hive adopted in place (hiveOwnsAdoptedBranch). The delegate reads it
// before posting, so its comment does not promise the fixer where the
// relay will route the direction elsewhere or refuse it. A read error is
// false.
func (c *Client) PullRequestDirectionReachesHiveFixer(ctx context.Context, repo string, number int) bool {
	if c == nil || c.client == nil || number <= 0 {
		return false
	}
	owner, name := c.splitRepo(repo)
	if validateRepoRef(owner, name) != nil {
		return false
	}
	t, err := c.openPullRequestDecisionTarget(ctx, owner, name, number)
	return err == nil && t.adoptedInPlace
}

func (c *Client) operatorPRTarget(repo string, number int, actor, what string) (owner, name string, err error) {
	if c == nil || c.client == nil {
		return "", "", ErrNoGitHubClient
	}
	if strings.TrimSpace(actor) == "" {
		return "", "", fmt.Errorf("%s: actor is required", what)
	}
	owner, name = c.splitRepo(repo)
	if err := validateRepoRef(owner, name); err != nil {
		return "", "", fmt.Errorf("%s: %w", what, err)
	}
	if number <= 0 {
		return "", "", fmt.Errorf("%s: pull request number is required", what)
	}
	return owner, name, nil
}

// RecordOperatorPullRequestApproval posts the `/lgtm` and `/approve`
// commands on an open pull request on behalf of actor, each attributed to
// them. It does not review, label or merge: whatever gates merging reads
// the commands exactly as it would had the maintainer typed them. The
// caller is responsible for having verified actor's write access.
func (c *Client) RecordOperatorPullRequestApproval(ctx context.Context, repo string, number int, actor string) (PullRequestApprovalEvent, error) {
	return c.RecordOperatorPullRequestApprovalWith(ctx, repo, number, actor, PullRequestApprovalOptions{})
}

// RecordOperatorPullRequestApprovalWith is RecordOperatorPullRequestApproval
// plus what opts asks the person's approval to release: the validated native
// approval is recorded against the head BEFORE optional external reporting.
// Park labels and sentinel acknowledgment are reconciled, then the stage
// engine is given the decision and the command comments are reported.
// Reporting is bounded; its failures do not undo a recorded approval.
// Failed label/stage writes remain logged and reflected in the event, and
// transport failures appear in ReportingError for the caller's audit/receipt.
func (c *Client) RecordOperatorPullRequestApprovalWith(ctx context.Context, repo string, number int, actor string, opts PullRequestApprovalOptions) (PullRequestApprovalEvent, error) {
	owner, name, err := c.operatorPRTarget(repo, number, actor, "RecordOperatorPullRequestApproval")
	if err != nil {
		return PullRequestApprovalEvent{}, err
	}
	actor = strings.TrimSpace(actor)
	target, err := c.openPullRequestDecisionTarget(ctx, owner, name, number)
	if err != nil {
		return PullRequestApprovalEvent{}, err
	}
	head, selfAuthored, labels := target.head, target.selfAuthored, target.labels
	if opts.ExpectedHead != "" && head != opts.ExpectedHead ||
		opts.ExpectedBodyDigest != "" && target.bodyDigest != opts.ExpectedBodyDigest ||
		opts.ExpectedAuthor != "" && !strings.EqualFold(target.author, opts.ExpectedAuthor) {
		return PullRequestApprovalEvent{}, ErrApprovalTargetChanged
	}
	if opts.VerifyActorWrite {
		if labelPresent(labels, LegacyHiveHoldLabel) || HasHiveGateLabel(labels) || opts.GuardSentinelLabel != "" && labelPresent(labels, opts.GuardSentinelLabel) {
			return PullRequestApprovalEvent{}, errors.New("approval target gained a hold or sentinel; delegate must not release it")
		}
		permission, _, err := c.client.Repositories.GetPermissionLevel(ctx, owner, name, actor)
		if err != nil {
			return PullRequestApprovalEvent{}, fmt.Errorf("revalidating approval actor: %w", err)
		}
		switch strings.ToLower(permission.GetPermission()) {
		case "admin", "maintain", "write":
		default:
			return PullRequestApprovalEvent{}, errors.New("approval actor no longer has write access")
		}
	}
	full := owner + "/" + name
	// The approval posts `/lgtm` and `/approve` and releases the PR to the
	// merge gate, so an open change request refuses it unless the operator
	// recorded an audited override first (#20067).
	if err := c.GateChangesRequested(ctx, full, number, ChangesRequestedGateActionApprove, PRAuditPathDashboard); err != nil {
		return PullRequestApprovalEvent{}, err
	}
	event := PullRequestApprovalEvent{Repo: full, Number: number, HeadSHA: head, Actor: actor, ProwManaged: ProwManagedLabels(labels)}
	if opts.HumanChangeRequests != nil {
		if head == "" {
			return event, ErrPullRequestHeadUnknown
		}
		req := review.HumanChangeRequest{
			Repo: full, Number: number, HeadSHA: head, BodyDigest: target.bodyDigest,
			Source: review.HumanChangeRequestSourceDecision, SourceID: operatorDecisionMarkerID,
			Actor: actor, Body: prDecisionApproveBody, Kind: review.HumanChangeRequestKindApprove,
			Delegated: opts.Delegated,
		}
		start := time.Now()
		if err := opts.HumanChangeRequests.Record(req); err != nil {
			return event, fmt.Errorf("recording dashboard approval on %s#%d: %w", full, number, err)
		}
		event.Recorded = true
		if c.logger != nil {
			c.logger.Info("native operator approval recorded; external reporting pending", "repo", full, "pr", number, "head", head, "actor", actor, "record_duration", time.Since(start))
		}
		if opts.Recorded != nil {
			opts.Recorded(event)
		}
	}
	timeout := opts.ReportingTimeout
	if timeout <= 0 {
		timeout = defaultApprovalReportingTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reportStarted := time.Now()
	reportErr := c.reportOperatorPullRequestApproval(ctx, owner, name, number, actor, head, selfAuthored, labels, opts, &event)
	if c.logger != nil {
		c.logger.Info("operator approval external reporting finished", "repo", full, "pr", number, "head", head, "approval_recorded", event.Recorded, "report_duration", time.Since(reportStarted), "error", reportErr)
	}
	if reportErr != nil {
		if !event.Recorded {
			return event, reportErr
		}
		event.ReportingError = reportErr.Error()
		c.warnOperatorApproval("native approval stands; external reporting incomplete", full, number, head, reportErr)
	}
	return event, nil
}

const defaultApprovalReportingTimeout = 15 * time.Second

func (c *Client) reportOperatorPullRequestApproval(ctx context.Context, owner, name string, number int, actor, head string, selfAuthored bool, labels []string, opts PullRequestApprovalOptions, event *PullRequestApprovalEvent) error {
	full := owner + "/" + name
	if opts.LiftNeedsHuman {
		lifted, failed, _ := c.liftPRDecisionParkLabels(ctx, full, number, head, labels)
		event.NeedsHumanLifted = slices.Contains(lifted, issueNeedsHumanLabel)
		event.ParkLabelsOpen = failed
	}
	if label := strings.TrimSpace(opts.SentinelLabel); label != "" {
		if labelPresent(labels, label) {
			if err := c.RemoveLabel(ctx, full, number, label); err != nil {
				c.warnOperatorApproval("sentinel label not cleared", full, number, head, err)
				event.SentinelLabelOpen = true
			} else {
				event.SentinelLabelCleared = true
			}
		}
		now := time.Now
		if opts.Now != nil {
			now = opts.Now
		}
		event.SentinelAcknowledged = c.RecordReviewEvidenceSentinelAck(full, number, head, actor, now())
	}
	if event.Recorded {
		event.Stage = c.applyPRDecisionStage(ctx, owner, name, number, head, actor, prDecisionApprove, selfAuthored, false)
		c.logPRDecision(full, number, head, actor, prDecisionApprove, event.Stage, false)
	}
	// Before the commands and the labels, which another merger acts on
	// (hivecommons/hive#28920).
	if event.Recorded {
		event.LandsWithTrain = c.AdmitToTrain(ctx, full, number)
	}
	prowRejected, err := c.prowRejectedHiveCommands(ctx, owner, name, number)
	if err != nil {
		return fmt.Errorf("reading comments of %s/%s#%d before posting approval commands: %w", owner, name, number, err)
	}
	if prowRejected {
		event.CommandsSkipped = PRApprovalCommandsSkippedProw
		if c.logger != nil {
			c.logger.Info("pull request approval commands not posted: Prow rejected the hive's earlier commands on this PR (bot is not an approver); the hive's own approval record stands", "repo", event.Repo, "pr", number, "actor", actor, "head", head)
		}
	} else {
		commands := PRApprovalCommands
		if event.ProwManaged && selfAuthored {
			commands = prApprovalCommandsWithoutLGTM(commands)
			event.LGTMSkipped = true
		}
		// Each relayed command carries the prApprovalCommentMarkerPrefix
		// marker bound to head, which is what prowRejectedHiveCommands and
		// the sentinel/workflow-approval readers key on; once posted for a
		// head it is not posted again (CommandsSkipped above).
		for _, command := range commands {
			body := renderPRApprovalCommandComment(command, actor, head)
			if err := retryApprovalWrite(ctx, func() error { return c.CreateIssueComment(ctx, full, number, body) }); err != nil {
				return fmt.Errorf("posting %s on %s/%s#%d: %w", command, owner, name, number, err)
			}
		}
		if c.logger != nil {
			c.logger.Info("pull request approval commands posted by dashboard decision", "repo", event.Repo, "pr", number, "actor", actor, "head", head, "lgtm_skipped_self_authored", event.LGTMSkipped)
		}
		event.ProwRejected = c.awaitProwRejection(ctx, owner, name, number, event.ProwManaged)
	}
	if (opts.CheckProwApprover || opts.ApprovalLabels) && !opts.Delegated && !event.SentinelLabelOpen && len(event.ParkLabelsOpen) == 0 &&
		!labelPresent(labels, TrainTideHoldLabel) && (event.ProwManaged || event.ProwRejected || event.CommandsSkipped != "") {
		labelled, refused, err := c.ensureApprovalLabels(ctx, owner, name, number, actor, head, opts.ApprovalLabels)
		if err != nil {
			return err
		}
		event.ApprovalLabels, event.ApprovalLabelsRefused = labelled, refused
	}
	if len(event.ParkLabelsOpen) > 0 {
		return errors.Join(ctx.Err(), fmt.Errorf("could not remove %s from %s/%s#%d", strings.Join(event.ParkLabelsOpen, ", "), owner, name, number))
	}
	return ctx.Err()
}

// prowApprovalLabels are the labels Prow's merge pool asks for.
var prowApprovalLabels = []string{"lgtm", "approved"}

// errApprovalHeadMoved is wrapped by the reads in readApprovalState when the
// pull request's head moved after the approval: labels pinned to the
// approved head must not stay on a head nobody approved.
var errApprovalHeadMoved = errors.New("the pull request has a new commit since the approval")

// errApprovalSelfAuthor is returned by readApprovalState when the actor is
// the pull request's own author: Prow's lgtm plugin refuses the author's own
// `/lgtm`, so their approval counts for nothing there.
var errApprovalSelfAuthor = errors.New("the pull request's author cannot approve it")

// approvalState is what the pull request says at the head actor approved:
// the base branch its OWNERS approvers are read from, and which of Prow's
// two approval labels it is not wearing yet.
type approvalState struct {
	base    string
	missing []string
}

// readApprovalState reads the pull request at the head actor approved. A
// head pushed since the approval is an error — what the approval covered is
// gone — and so is the pull request's own author, the way Prow's lgtm plugin
// refuses them.
func (c *Client) readApprovalState(ctx context.Context, owner, name string, number int, actor, head string) (approvalState, error) {
	full := fmt.Sprintf("%s/%s", owner, name)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return approvalState{}, fmt.Errorf("reading the approval labels of %s#%d: %w", full, number, err)
	}
	if !strings.EqualFold(pr.GetHead().GetSHA(), head) {
		return approvalState{}, fmt.Errorf("%s#%d has a new commit since the approval; approve that one: %w", full, number, errApprovalHeadMoved)
	}
	if author := strings.TrimSpace(safeGetLogin(pr.GetUser())); author != "" && strings.EqualFold(author, actor) {
		return approvalState{}, errApprovalSelfAuthor
	}
	out := approvalState{base: pr.GetBase().GetRef()}
	for _, want := range prowApprovalLabels {
		if !slices.ContainsFunc(pr.Labels, func(l *gh.Label) bool { return strings.EqualFold(l.GetName(), want) }) {
			out.missing = append(out.missing, want)
		}
	}
	return out, nil
}

// approvalActorQualifies reports whether Prow would take actor's approval of
// the pull request: they have write access, re-read here at the check, and
// the OWNERS files on base name them for every changed path
// (pr_approval_owners.go). It returns why not; a missing permission is a
// refusal like the others, so the dashboard answer keeps one convention.
func (c *Client) approvalActorQualifies(ctx context.Context, owner, name string, number int, actor, base string) (string, error) {
	full := fmt.Sprintf("%s/%s", owner, name)
	permission, _, err := c.client.Repositories.GetPermissionLevel(ctx, owner, name, actor)
	if err != nil {
		return "", fmt.Errorf("checking that %s may approve %s#%d: %w", actor, full, number, err)
	}
	switch strings.ToLower(permission.GetPermission()) {
	case "admin", "maintain", "write":
	default:
		return fmt.Sprintf("%s has no write access to %s", actor, full), nil
	}
	if strings.TrimSpace(base) == "" {
		return "", fmt.Errorf("the base branch of %s#%d is unknown, so its OWNERS approvers cannot be read", full, number)
	}
	return c.ownersApproverOfChangedPaths(ctx, owner, name, number, actor, base)
}

// undoApprovalLabels takes back the labels this same approval just added, for
// a head that moved under the write: they would say a person approved a head
// nobody did.
func (c *Client) undoApprovalLabels(ctx context.Context, full string, number int, labels []string) error {
	var undo error
	for _, label := range labels {
		if err := c.RemoveLabel(ctx, full, number, label); err != nil { // writeback:solicited takes back what this same approval just added
			undo = errors.Join(undo, fmt.Errorf("taking %s back off %s#%d: %w", label, full, number, err))
		}
	}
	return undo
}

// writeApprovalLabels puts Prow's two approval labels on the head actor
// approved — those it is not wearing yet — and reads them back. The caller's
// gates and checks make the write honest; AddLabelsFresh itself refuses
// nothing. A head that moves under the write takes the labels the write just
// added back off (Prow's lgtm plugin strips them on a push too).
func (c *Client) writeApprovalLabels(ctx context.Context, owner, name string, number int, actor, head string, missing []string) error {
	full := fmt.Sprintf("%s/%s", owner, name)
	if len(missing) == 0 {
		return nil // both labels are on the pull request already
	}
	write := func() error {
		return c.AddLabelsFresh(ctx, full, number, missing...) // writeback:solicited a person's approval of this pull request on the dashboard
	}
	if err := retryApprovalWrite(ctx, write); err != nil {
		return fmt.Errorf("adding %s to %s#%d: %w", strings.Join(missing, " and "), full, number, err)
	}
	left, err := c.readApprovalState(ctx, owner, name, number, actor, head)
	if err != nil {
		if errors.Is(err, errApprovalHeadMoved) {
			if undo := c.undoApprovalLabels(ctx, full, number, missing); undo != nil {
				return errors.Join(err, undo)
			}
		}
		return err
	}
	if len(left.missing) > 0 {
		return fmt.Errorf("%s did not stay on %s#%d", strings.Join(left.missing, " and "), full, number)
	}
	return nil
}

// ensureApprovalLabels settles what a person's approval means on a repository
// Prow manages (hivecommons/hive#27979). Actor is checked the way Prow's own
// plugins would — write access, re-read here; an OWNERS approver of every
// changed path; not the pull request's author — whether or not the labels are
// written, and it returns why they were refused when Prow would not take
// them, with nothing written: the approval stands in hive and the caller says
// plainly that it changes nothing on GitHub (the ruled option B). Write is
// the owner's confirmation that the hive may also put Prow's `lgtm` and
// `approved` on the pull request itself for an approver the checks took
// (review.operator_approval_labels.label_write): Prow takes such a label as
// approval without asking an OWNERS file again, so it is merge authority
// under the hive's account, which the ruling does not grant by default. A
// written label is pinned to the head actor approved: a head pushed since
// the approval gets none, and one that moves under the write takes the
// labels the write just added back off.
func (c *Client) ensureApprovalLabels(ctx context.Context, owner, name string, number int, actor, head string, write bool) (labelled bool, refused string, err error) {
	full := fmt.Sprintf("%s/%s", owner, name)
	if strings.TrimSpace(head) == "" {
		return false, "", fmt.Errorf("the head approved on %s#%d is unknown, so its approver cannot be checked", full, number)
	}
	state, err := c.readApprovalState(ctx, owner, name, number, actor, head)
	if errors.Is(err, errApprovalSelfAuthor) {
		return false, err.Error(), nil
	}
	if err != nil {
		return false, "", err
	}
	// The checks run even when both labels are on the pull request already:
	// an approver Prow would not take must not be reported as the one whose
	// approval they carry (a delegated decision or another person's approval
	// may have written them).
	if refused, err = c.approvalActorQualifies(ctx, owner, name, number, actor, state.base); err != nil || refused != "" {
		return false, refused, err
	}
	if !write {
		return false, "", nil
	}
	if err := c.writeApprovalLabels(ctx, owner, name, number, actor, head, state.missing); err != nil {
		return false, "", err
	}
	return true, "", nil
}

// prApprovalCommandsWithoutLGTM returns commands minus `/lgtm`, for a
// Prow-managed PR the posting account itself authored (#17863).
func prApprovalCommandsWithoutLGTM(commands []string) []string {
	out := make([]string, 0, len(commands))
	for _, command := range commands {
		if command != "/lgtm" {
			out = append(out, command)
		}
	}
	return out
}

// ProwManagedLabels reports whether labels carry Prow's plugin markers:
// the approve plugin's `approved`, size's `size/*`, the `do-not-merge/*`
// family and trigger's `ok-to-test` / `needs-ok-to-test`.
func ProwManagedLabels(labels []string) bool {
	for _, l := range labels {
		l = strings.ToLower(strings.TrimSpace(l))
		switch {
		case l == "approved", l == "ok-to-test", l == "needs-ok-to-test",
			strings.HasPrefix(l, "size/"), strings.HasPrefix(l, "do-not-merge/"), strings.HasPrefix(l, "tide/"):
			return true
		}
	}
	return false
}

// prDecisionApproveBody is the decision text a dashboard approval records,
// the bare form `/hive decision approve` carries.
const prDecisionApproveBody = "approve"

func (c *Client) warnOperatorApproval(what, repo string, number int, head string, err error) {
	if c.logger == nil {
		return
	}
	// A reporting budget that ran out is transient: the native approval
	// stands, ReportingError carries it and the reconcile retries. Warning
	// per timeout fed the repeated-error self-reporter (#21828).
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		c.logger.Info("dashboard approval: "+what+"; will retry", "repo", repo, "pr", number, "head", head, "error", err)
		return
	}
	c.logger.Warn("dashboard approval: "+what, "repo", repo, "pr", number, "head", head, "error", err)
}

// RecordOperatorPullRequestDecision records a maintainer's direction on an
// open pull request made through the dashboard — the same effect as that
// maintainer commenting `/hive decision <text>` and the un-park sweep
// answering it: the text is stored against the head as a human change
// request and one reply naming the actor is posted. On a PR the hive
// opened the review planner kicks the hive's own author agent with the
// text verbatim. On a contributor's clanker PR (author/clanker) the
// direction is carried to that contributor's hive
// instead: it stands as a changes-requested review on the head, the PR
// goes to 072 returned-to-contributor and the contributor nudge delivers
// the text (hivecommons/hive#15159), unless the hive adopted that PR in
// place and still owns its branch (hiveOwnsAdoptedBranch): then the hive's
// own fixer takes the text, the PR stays at 074 adopted-by-hive and the
// contributor is not addressed. A PR a person opened has no hive to
// carry it: ErrPullRequestNotHiveAuthored, leave a review instead. The
// caller is responsible for having verified actor's write access.
func (c *Client) RecordOperatorPullRequestDecision(ctx context.Context, repo string, number int, actor, decision string, store review.HumanChangeRequestStore) (PullRequestDecisionEvent, error) {
	return c.RecordOperatorPullRequestDecisionWith(ctx, repo, number, actor, decision, store, PullRequestDecisionOptions{})
}

// ErrUnattendedApproval is returned for a direction the hive recorded with
// nobody asking (PullRequestDecisionOptions.Unattended) whose text reads as an
// approval: an approval is always a person's.
var ErrUnattendedApproval = errors.New("an approval is never recorded without a person asking for it")

// PullRequestDecisionOptions are the optional facts a recorded direction
// carries.
type PullRequestDecisionOptions struct {
	// Delegated says the hive's delegate wrote the direction for actor
	// ("Let hive decide"); it is stored on the record
	// (review.HumanChangeRequest.Delegated).
	Delegated bool
	// Unattended says nobody asked for the direction: the hive took a step
	// it may take by itself, and actor is the hive's own ID, not a GitHub
	// login. The reply then names the hive and mentions nobody.
	Unattended bool
}

// RecordOperatorPullRequestDecisionWith is RecordOperatorPullRequestDecision
// plus opts.
func (c *Client) RecordOperatorPullRequestDecisionWith(ctx context.Context, repo string, number int, actor, decision string, store review.HumanChangeRequestStore, opts PullRequestDecisionOptions) (PullRequestDecisionEvent, error) {
	owner, name, err := c.operatorPRTarget(repo, number, actor, "RecordOperatorPullRequestDecision")
	if err != nil {
		return PullRequestDecisionEvent{}, err
	}
	actor = strings.TrimSpace(actor)
	decision = strings.TrimSpace(decision)
	if decision == "" {
		return PullRequestDecisionEvent{}, fmt.Errorf("RecordOperatorPullRequestDecision: decision text is required")
	}
	if store == nil {
		return PullRequestDecisionEvent{}, fmt.Errorf("RecordOperatorPullRequestDecision: no human change request store")
	}
	target, err := c.openPullRequestDecisionTarget(ctx, owner, name, number)
	if err != nil {
		return PullRequestDecisionEvent{}, err
	}
	head, selfAuthored, labels := target.head, target.selfAuthored, target.labels
	if !selfAuthored && !target.clanker {
		return PullRequestDecisionEvent{}, ErrPullRequestNotHiveAuthored
	}
	if head == "" {
		return PullRequestDecisionEvent{}, ErrPullRequestHeadUnknown
	}
	mode := prDecisionModeFor(unparkCommand{Kind: unparkCommandDecision, Decision: decision, Text: decision})
	if opts.Unattended && mode == prDecisionApprove {
		// The steps the hive takes with nobody asking are send-backs. A text
		// that would be read as an approval is never recorded on that path,
		// whoever opened the pull request.
		return PullRequestDecisionEvent{}, ErrUnattendedApproval
	}
	if !selfAuthored && mode == prDecisionApprove {
		// A bare "approve" is not a direction a contributor's hive can act
		// on; the dashboard's Approve action is the release for that.
		return PullRequestDecisionEvent{}, ErrPullRequestNotHiveAuthored
	}
	req := review.HumanChangeRequest{
		Repo:      owner + "/" + name,
		Number:    number,
		HeadSHA:   head,
		Source:    review.HumanChangeRequestSourceDecision,
		SourceID:  operatorDecisionMarkerID,
		Actor:     actor,
		Body:      decision,
		Kind:      mode.kind(),
		Delegated: opts.Delegated,
	}
	// Record before replying: a reply without a record would promise a fix
	// nothing is queued to make.
	if err := store.Record(req); err != nil {
		return PullRequestDecisionEvent{}, fmt.Errorf("recording dashboard decision on %s/%s#%d: %w", owner, name, number, err)
	}
	event := PullRequestDecisionEvent{Repo: owner + "/" + name, Number: number, HeadSHA: head, Actor: actor, Decision: decision, Mode: string(mode), ToContributor: target.author}
	if selfAuthored || target.adoptedInPlace {
		event.ToContributor = ""
	}
	event.AdoptedInPlace = target.adoptedInPlace
	// The decision answers the park: the labels that asked for it come off
	// in the same write, or the next label-derived pass re-parks the row
	// the person just un-parked.
	lifted, _, _ := c.liftPRDecisionParkLabels(ctx, event.Repo, number, head, labels)
	event.ParkLabelsLifted = len(lifted)
	stage := c.applyPRDecisionStage(ctx, owner, name, number, head, actor, mode, selfAuthored, target.adoptedInPlace)
	reply := renderPRDecisionReply(actor, head, mode)
	switch {
	case target.adoptedInPlace:
		reply = renderPRDecisionAdoptedReply(actor, head, decision)
	case !selfAuthored:
		reply = renderPRDecisionToContributorHiveReply(actor, head, target.author, decision)
	}
	body := reply + "\n\n_Recorded from the hive dashboard._"
	if opts.Unattended {
		body = renderPRDecisionUnattendedReply(head, target.author, decision, selfAuthored, target.adoptedInPlace)
	}
	if err := c.postUnparkReply(ctx, owner, name, number, operatorDecisionMarkerID, body); err != nil {
		return PullRequestDecisionEvent{}, err
	}
	c.logPRDecision(event.Repo, number, head, actor, mode, stage, false)
	return event, nil
}

// prDecisionParkLabels are the labels a recorded decision on a pull
// request answers: the needs-human ask and the 085 needs-decision stage
// label (current and legacy). `hold` is never among them.
var prDecisionParkLabels = []string{issueNeedsHumanLabel, stagelabels.NeedsDecision.Label(), NeedsDecisionStageLabel}

// liftPRDecisionParkLabels removes every prDecisionParkLabels entry present
// in labels from repo#number, retrying each removal a bounded number of
// times, and returns the ones it removed and the ones it could not. A failed
// removal is logged and joined into err, and the caller surfaces the
// still-worn labels instead of reporting the PR as released. When needs-human
// will not come off the PR is still parked, so the stage labels that say so
// are left on.
func (c *Client) liftPRDecisionParkLabels(ctx context.Context, repo string, number int, head string, labels []string) (lifted, failed []string, err error) {
	for _, label := range prDecisionParkLabels {
		if !labelPresent(labels, label) {
			continue
		}
		if liftErr := retryApprovalWrite(ctx, func() error { return c.RemoveLabel(ctx, repo, number, label) }); liftErr != nil {
			c.warnOperatorApproval(label+" not lifted", repo, number, head, liftErr)
			failed, err = append(failed, label), errors.Join(err, liftErr)
			if label == issueNeedsHumanLabel {
				break
			}
			continue
		}
		lifted = append(lifted, label)
	}
	return lifted, failed, err
}

// approvalWriteAttempts bounds how often one GitHub write of an approval
// (label removal, relayed command) is tried; approvalWriteRetryDelay is the
// pause before the first retry and grows linearly. Both are variables so
// tests do not sleep.
var (
	approvalWriteAttempts   = 3
	approvalWriteRetryDelay = 750 * time.Millisecond
)

// retryApprovalWrite runs write until it succeeds, the attempts are used up
// or ctx ends. Pacing sheds a write for a short window, so a brief retry
// recovers the common failure without leaving the approval half-applied.
func retryApprovalWrite(ctx context.Context, write func() error) error {
	var err error
	for attempt := 1; attempt <= approvalWriteAttempts; attempt++ {
		if err = write(); err == nil {
			return nil
		}
		if attempt == approvalWriteAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt) * approvalWriteRetryDelay):
		}
	}
	return err
}
