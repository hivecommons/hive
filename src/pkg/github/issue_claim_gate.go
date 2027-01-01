package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/writeback"
)

// ClaimBlockReasonPullRequest is the IssueClaimBlockReason for a number that
// names a pull request. Issue claims (the ledger, the `claim` relay request,
// the contributor lane) stage an item in the issue family — stage/020,
// stage/030 — and a pull request must never carry one (ADR-0025: the
// families are disjoint). A PR's stage is the PR sweep's alone.
const ClaimBlockReasonPullRequest = "pull request"

// ClaimBlockReasonIssueClosed is the IssueDispatchBlockReason for an issue
// the forge already reports closed (hivecommons/hive#14814): a closing
// keyword on a merged PR, or a person, closed it after the snapshot the
// producer is dispatching from was listed. There is nothing to start.
const ClaimBlockReasonIssueClosed = "issue closed"

// Prefixes of the IssueClaimBlockReason values that name the label at fault:
// "never-claim label: Epic" for an umbrella issue
// (governor.claims.never_claim_labels), "parked: stage/045-needs-decision"
// for an issue a person holds a decision on.
const (
	ClaimBlockReasonNeverClaimPrefix = "never-claim label: "
	ClaimBlockReasonParkedPrefix     = "parked: "
)

// ClaimBlockReasonFiledForHelpPrefix is the IssueStartBlockReason for an
// issue the requesting agent itself filed WITHOUT --claim
// (hivecommons/hive#17299): filing it unclaimed asked for outside help, so
// the filer does not start it later and race a contributor who took it up.
// The prefix is followed by the filing agent's name.
const ClaimBlockReasonFiledForHelpPrefix = "filed for outside help by "

const filedForHelpMarkerPrefix = "<!-- hive:filed-for-help "

// FiledForHelpMarker is the hidden body marker the issue-request watcher puts
// on an issue an agent files without --claim, naming that agent.
func FiledForHelpMarker(agent string) string {
	return filedForHelpMarkerPrefix + agent + " -->"
}

// filedForHelpAgentPattern is the agent-name alphabet the marker can carry.
const filedForHelpAgentPattern = `[A-Za-z0-9_.-]+`

var (
	filedForHelpMarkerRe = regexp.MustCompile(`<!--\s*hive:filed-for-help\s+(` + filedForHelpAgentPattern + `)\s*-->`)
	filedForHelpAgentRe  = regexp.MustCompile(`^` + filedForHelpAgentPattern + `$`)
	filedForHelpBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// ParseFiledForHelpMarker returns the agent named by body's filed-for-help
// marker, or "" when it has none.
func ParseFiledForHelpMarker(body string) string {
	m := filedForHelpMarkerRe.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

// stripFiledForHelpMarker drops any filed-for-help marker from body. The
// marker is read only from an issue's own body (ParseFiledForHelpMarker), so
// a finding folded into another issue as a comment carries none: there it
// would be noise that binds nobody.
func stripFiledForHelpMarker(body string) string {
	if filedForHelpMarkerRe.MatchString(body) {
		body = filedForHelpMarkerRe.ReplaceAllString(body, "")
		body = filedForHelpBlankRe.ReplaceAllString(body, "\n\n")
	}
	return strings.TrimRight(body, "\n")
}

// withFiledForHelpMarker appends the filed-for-help marker for agent to
// body. Any marker already in body is dropped first: the body is the
// filer's own text, so a pre-seeded marker naming someone else would
// otherwise let the filer dodge the binding its unclaimed create makes.
func withFiledForHelpMarker(body, agent string) string {
	agent = strings.TrimSpace(agent)
	if agent == "" || !filedForHelpAgentRe.MatchString(agent) {
		return body
	}
	body = stripFiledForHelpMarker(body)
	if body == "" {
		return FiledForHelpMarker(agent)
	}
	return body + "\n\n" + FiledForHelpMarker(agent)
}

// SetFiledForHelpRelease installs project.filed_for_help_release_after
// (hivecommons/hive#23105). off stops the issue-request watcher writing the
// filed-for-help marker and lets a filer claim an issue that still carries
// one; otherwise after > 0 admits the filer's own claim once the issue is
// that old, and after <= 0 keeps the binding until a maintainer removes the
// marker (#17299).
func (c *Client) SetFiledForHelpRelease(off bool, after time.Duration) {
	if c == nil {
		return
	}
	switch {
	case off:
		c.filedForHelpReleaseNanos.Store(-1)
	case after > 0:
		c.filedForHelpReleaseNanos.Store(int64(after))
	default:
		c.filedForHelpReleaseNanos.Store(0)
	}
}

// FiledForHelpRelease is filedForHelpRelease for the auto-merge engine's
// filed-for-help park, which reads it through its transport.
func (c *Client) FiledForHelpRelease() (off bool, after time.Duration) {
	return c.filedForHelpRelease()
}

// filedForHelpReleased is FiledForHelpReleased under the installed setting,
// for PRFiledForHelpTarget.
func (c *Client) filedForHelpReleased(now time.Time) func(createdAt time.Time) bool {
	off, after := c.filedForHelpRelease()
	return func(createdAt time.Time) bool { return FiledForHelpReleased(off, after, createdAt, now) }
}

// filedForHelpRelease returns what SetFiledForHelpRelease installed.
func (c *Client) filedForHelpRelease() (off bool, after time.Duration) {
	if c == nil {
		return false, 0
	}
	n := c.filedForHelpReleaseNanos.Load()
	if n < 0 {
		return true, 0
	}
	return false, time.Duration(n)
}

// FiledForHelpReleased reports whether project.filed_for_help_release_after
// (off, after) hands a filed-for-help issue filed at createdAt back to its
// filer at now (hivecommons/hive#23105). The age counts from the filing,
// which is when the marker was written; a claim another holder still has on
// the issue is refused by the claim ledger on its own, so the filer only
// gets an issue nobody else is working. A zero createdAt (unknown) never
// releases.
func FiledForHelpReleased(off bool, after time.Duration, createdAt, now time.Time) bool {
	if off {
		return true
	}
	if after <= 0 || createdAt.IsZero() {
		return false
	}
	return now.Sub(createdAt) >= after
}

// FiledForHelpRefusal is the refusal for agent's claim of an issue whose
// filed-for-help marker names filedBy, or "" when the claim may go ahead:
// no marker, the marker names someone else (compared by replica base), or
// the release setting has handed the issue back (FiledForHelpReleased).
// When a release duration is set and the filing time is known, the refusal
// names the release time and asks the agent to wait rather than ask a
// maintainer to remove the marker.
func FiledForHelpRefusal(filedBy, agent string, off bool, after time.Duration, createdAt, now time.Time) string {
	filedBy, agent = strings.TrimSpace(filedBy), strings.TrimSpace(agent)
	if filedBy == "" || agent == "" || !strings.EqualFold(claims.ReplicaBase(filedBy), claims.ReplicaBase(agent)) {
		return ""
	}
	if FiledForHelpReleased(off, after, createdAt, now) {
		return ""
	}
	if after > 0 && !createdAt.IsZero() {
		// The hive hands the issue back on its own, so the refusal says when
		// and tells the agent not to ask a maintainer to remove the marker:
		// that owner-ask is the toil the setting exists to end
		// (hivecommons/hive#23105).
		return fmt.Sprintf("%s%s; it was filed without --claim, so it is open for others until %s, when project.filed_for_help_release_after (%s) hands it back to you if nobody else has claimed it. Wait for that; do not ask a maintainer to remove the filed-for-help marker",
			ClaimBlockReasonFiledForHelpPrefix, filedBy, createdAt.Add(after).UTC().Format(time.RFC3339), after)
	}
	reason := ClaimBlockReasonFiledForHelpPrefix + filedBy + "; it was filed without --claim, so it is open for others — leave it to them unless a maintainer removes the filed-for-help marker"
	if after > 0 {
		reason += fmt.Sprintf(" or it is %s old with no other taker (project.filed_for_help_release_after)", after)
	}
	return reason
}

// umbrellaLabels is the never-claim set the pure derivation (IssueStageFor)
// reads, kept in step with the client by SetNeverClaimLabels. nil → the
// package default.
var umbrellaLabels atomic.Pointer[[]string]

// SetNeverClaimLabels installs governor.claims.never_claim_labels: the labels
// that mark an issue as not a unit of agent work (default
// claims.DefaultNeverClaimLabels, i.e. `epic`). IssueClaimBlockReason refuses
// a claim on an issue wearing one and IssueStageFor never stages a claim on
// one. nil restores the default; an empty list turns the gate off.
func (c *Client) SetNeverClaimLabels(labels []string) {
	var copied []string
	if labels != nil {
		copied = append([]string{}, labels...)
	}
	if copied == nil {
		umbrellaLabels.Store(nil)
	} else {
		umbrellaLabels.Store(&copied)
	}
	if c == nil {
		return
	}
	c.neverClaimMu.Lock()
	defer c.neverClaimMu.Unlock()
	c.neverClaimLabels = copied
}

// neverClaimLabelSet returns the configured never-claim set (nil = default).
func (c *Client) neverClaimLabelSet() []string {
	if c == nil {
		return nil
	}
	c.neverClaimMu.RLock()
	defer c.neverClaimMu.RUnlock()
	return c.neverClaimLabels
}

// issueUmbrellaLabel returns the never-claim label labels carry under the
// set SetNeverClaimLabels last installed (package default until then),
// claims.SpekUmbrellaMarker when spekUmbrella says the body marks a
// Spek-published RFC, or "".
func issueUmbrellaLabel(labels []string, spekUmbrella bool) string {
	var never []string
	if p := umbrellaLabels.Load(); p != nil {
		never = *p
	}
	if label := claims.NeverClaimLabel(labels, never); label != "" {
		return label
	}
	if spekUmbrella {
		return claims.SpekUmbrellaMarker
	}
	return ""
}

// IssueClaimBlockReason checks current forge labels before an automated claim.
// It is the admission gate for EVERY automated claim producer — the ledger
// (start signals, kick listings, forced takeovers, renewals), the `claim`
// relay request and the contributor lane. It refuses:
//
//   - a pull request (ClaimBlockReasonPullRequest);
//   - needs-human and the hold family, like a hold, even when forced;
//   - an issue blocked on an unmerged PR (`blocked` label, hivecommons/hive#13093):
//     the work it names is not on any branch yet;
//   - an issue parked on a person's decision (stage/045-needs-decision, the
//     agent escalation labels, the retired decision labels): a maintainer
//     holds it, so nobody starts on it until the un-park;
//   - an issue wearing a never-claim label (governor.claims.never_claim_labels,
//     default `epic`), or whose body carries the Spek publish marker with no
//     `task=` (a Spek-published RFC, spektacular#114): an umbrella issue is
//     the list of work, not the work.
//
// Lookup errors are returned so callers cannot mistake unknown labels for
// permission to claim. Human claims do not use this gate. A producer about
// to start fresh work uses IssueDispatchBlockReason, which adds the open-PR
// guard (hivecommons/hive#14799).
func (c *Client) IssueClaimBlockReason(ctx context.Context, repo string, number int) (string, error) {
	return c.IssueAgentClaimBlockReason(ctx, repo, number, "")
}

// IssueAgentClaimBlockReason checks a PR-backed start without asking whether
// an open PR covers the issue: that PR can be the agent's own.
func (c *Client) IssueAgentClaimBlockReason(ctx context.Context, repo string, number int, agent string) (string, error) {
	gate, err := c.issueClaimGate(ctx, repo, number)
	if err != nil || gate.reason != "" {
		return gate.reason, err
	}
	off, after := c.filedForHelpRelease()
	return FiledForHelpRefusal(gate.filedForHelpBy, agent, off, after, gate.createdAt, time.Now()), nil
}

// issueClaimGateResult is what one issue read told the claim gate: the
// label-based refusal, the labels for the dispatch gate's open-PR step, and
// whether the forge reports the issue closed.
type issueClaimGateResult struct {
	reason string
	labels []string
	closed bool
	// filedForHelpBy is the agent named by the issue body's filed-for-help
	// marker, "" when there is none.
	filedForHelpBy string
	// body is the issue body as read, for the release's marker strip.
	body string
	// author, association and createdAt describe who filed the issue and
	// when, for the contributor grace window (hivecommons/hive#18898).
	author      string
	association string
	createdAt   time.Time
	// authorHuman is isHumanAuthor for the reporter: the reporter-trust
	// triage gate judges only human-filed issues, as enumeration does.
	authorHuman bool
	// authorTrusted is issueAuthorTrusted for the reporter, the verdict the
	// enumeration stamps on Issue.AuthorTrusted.
	authorTrusted bool
	// held is true when the refusal is needs-human or the hold family, the
	// refusals a maintainer applies to say "nobody works this".
	held bool
}

// issueClaimGate reads the issue once and applies every label-based refusal.
func (c *Client) issueClaimGate(ctx context.Context, repo string, number int) (issueClaimGateResult, error) {
	if c == nil || c.client == nil {
		return issueClaimGateResult{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return issueClaimGateResult{}, fmt.Errorf("checking issue claim labels: %w", err)
	}
	if issue.IsPullRequest() {
		return issueClaimGateResult{reason: ClaimBlockReasonPullRequest}, nil
	}
	res := issueClaimGateResult{
		labels:         extractLabels(issue.Labels),
		closed:         strings.EqualFold(issue.GetState(), "closed"),
		filedForHelpBy: ParseFiledForHelpMarker(issue.GetBody()),
		body:           issue.GetBody(),
		author:         safeGetLogin(issue.GetUser()),
		association:    strings.TrimSpace(issue.GetAuthorAssociation()),
		createdAt:      issue.GetCreatedAt().Time,
		authorHuman:    c.isHumanAuthor(issue.GetUser()),
		authorTrusted:  c.issueAuthorTrusted(issue),
	}
	// A configured needs-human spelling (the operator's parking bucket) parks
	// the issue the same as the canonical label, ahead of every other gate.
	if c.hasNeedsHumanLabel(res.labels) {
		res.reason, res.held = "needs-human", true
		return res, nil
	}
	if hasBlockedLabel(res.labels) && c.blockedNow(ctx, repo, issue, -1) == "" {
		res.labels = withoutLabels(res.labels, []string{BlockedLabel})
	}
	c.holdLabelsMu.RLock()
	holdLabels := append([]string(nil), c.holdLabels...)
	c.holdLabelsMu.RUnlock()
	labelGate := IssueAssignLabelGate(res.labels, issue.GetBody(), holdLabels, c.neverClaimLabelSet(), c.needsDecisionLabel())
	res.reason, res.held = labelGate.Reason, labelGate.Held
	return res, nil
}

// IssueDispatchBlockReason is IssueClaimBlockReason for a producer about to
// START work on an issue — a fresh claim with no PR behind it — plus the
// open-PR guard (hivecommons/hive#14799): an OPEN pull request already
// linking the issue with a closing keyword refuses the dispatch
// (ClaimBlockReasonOpenPRPrefix), labels the issue `has-open-pr` and logs
// the skip. Renewals, PR-backed start signals and the release tick keep
// using IssueClaimBlockReason: the agent whose own PR links the issue holds
// its claim legitimately, and a guard that released it would un-stage the
// very PR it exists to protect. Off with scanner.skip_issues_with_open_pr:
// false; a failed listing fails open with a warning.
func (c *Client) IssueDispatchBlockReason(ctx context.Context, repo string, number int) (string, error) {
	return c.issueDispatchBlockReason(ctx, repo, number, "")
}

// IssueStartBlockReason is IssueDispatchBlockReason for a named agent's own
// start (the `claim` relay request, the hub's dispatch of a KindAgent claim):
// it also refuses an issue that same agent
// filed for outside help (ClaimBlockReasonFiledForHelpPrefix,
// hivecommons/hive#17299). A maintainer lets the filer take it after all by
// removing the marker from the issue body, and project.filed_for_help_release_after
// hands it back on its own (hivecommons/hive#23105).
func (c *Client) IssueStartBlockReason(ctx context.Context, repo string, number int, agent string) (string, error) {
	return c.issueDispatchBlockReason(ctx, repo, number, agent)
}

func (c *Client) issueDispatchBlockReason(ctx context.Context, repo string, number int, agent string) (string, error) {
	return c.dispatchBlockReason(ctx, repo, number, agent, false, time.Now())
}

// IssueContributorDispatchBlockReason is IssueDispatchBlockReason for the
// contributor lane's fresh claim: it also refuses an issue an owner,
// maintainer or this hive's own App filed less than
// governor.claims.contributor_grace ago (ClaimBlockReasonOwnerGracePrefix,
// hivecommons/hive#18898), so the owner or the owner's dispatcher can claim
// it first.
func (c *Client) IssueContributorDispatchBlockReason(ctx context.Context, repo string, number int) (string, error) {
	return c.dispatchBlockReason(ctx, repo, number, "", true, time.Now())
}

func (c *Client) dispatchBlockReason(ctx context.Context, repo string, number int, agent string, contributor bool, now time.Time) (string, error) {
	gate, err := c.issueClaimGate(ctx, repo, number)
	if err != nil || gate.reason != "" {
		return gate.reason, err
	}
	// A stranger's issue that has not been triaged is not work to start,
	// whatever the snapshot it was listed in says: the enumerator parks it,
	// and a label removed since that listing must not slip through
	// (hivecommons/hive#9665).
	if reason := c.reporterTriageBlockReason(gate); reason != "" {
		return reason, nil
	}
	if contributor {
		if reason := c.ownerGraceReason(ctx, repo, number, gate, now); reason != "" {
			return reason, nil
		}
	}
	off, after := c.filedForHelpRelease()
	if reason := FiledForHelpRefusal(gate.filedForHelpBy, agent, off, after, gate.createdAt, now); reason != "" {
		return reason, nil
	}
	// The same read says whether the issue is still open: a closing keyword
	// on a PR that merged since the snapshot was listed closes it, and a
	// closed issue is not work to start (hivecommons/hive#14814).
	if gate.closed {
		return ClaimBlockReasonIssueClosed, nil
	}
	// Last because it is the only step that costs a listing. The eval
	// cycle's claim ledger learns of a hand-opened PR one scan late; this
	// reads the forge now.
	return c.openPRLinkBlockReason(ctx, repo, number, gate.labels), nil
}

// filedForHelpReleaseNote is the one line posted when the release setting
// admits the filer's claim.
func filedForHelpReleaseNote(after time.Duration) string {
	if after > 0 {
		return fmt.Sprintf("The hive released this issue to its filer after the configured wait (%s), so it dropped the filed-for-help marker.", after)
	}
	return "The hive released this issue to its filer, so it dropped the filed-for-help marker."
}

// ReleaseFiledForHelpForClaim drops the filed-for-help marker and posts the
// release note once agent's claim of repo#number has actually landed (a new
// ledger claim, or the relay's own claim when no ledger is wired), never from
// the admission gate: a caller may still refuse the claim after the gate
// admits it (a person's claim, the verification cooldown, a held bundle root),
// and a refused claim must leave the marker and post nothing. It re-reads the
// issue so the strip edits the body as it is now. A no-op when no release is
// configured. Best effort: a failure is logged.
func (c *Client) ReleaseFiledForHelpForClaim(ctx context.Context, repo string, number int, agent string) {
	off, after := c.filedForHelpRelease()
	if !off && after <= 0 {
		return
	}
	gate, err := c.issueClaimGate(ctx, repo, number)
	if err != nil {
		c.logger.Warn("filed-for-help release: reading the issue failed", "repo", repo, "issue", number, "error", err)
		return
	}
	c.releaseFiledForHelp(ctx, repo, number, agent, gate, off, after, time.Now())
}

// releaseFiledForHelp strips the filed-for-help marker and posts a one-line
// note when agent's claim was admitted BECAUSE project.filed_for_help_release_after
// released the issue (the marker names agent's replica base), not because the
// marker names someone else (hivecommons/hive#23286). Best effort: a failed
// edit or comment is logged and never blocks the claim.
func (c *Client) releaseFiledForHelp(ctx context.Context, repo string, number int, agent string, gate issueClaimGateResult, off bool, after time.Duration, now time.Time) {
	filedBy, agent := strings.TrimSpace(gate.filedForHelpBy), strings.TrimSpace(agent)
	if filedBy == "" || agent == "" || !strings.EqualFold(claims.ReplicaBase(filedBy), claims.ReplicaBase(agent)) {
		return
	}
	if !FiledForHelpReleased(off, after, gate.createdAt, now) {
		return
	}
	owner, name := c.splitRepo(repo)
	item := c.WritebackItemForIssue(Issue{Number: number, Author: gate.author, Labels: gate.labels, CreatedAt: gate.createdAt})
	note := filedForHelpReleaseNote(after)
	if d := c.WritebackAllowed(owner+"/"+name, item, writeback.KindGateComment, note); !d.Allowed {
		return
	}
	body := stripFiledForHelpMarker(gate.body)
	if _, _, err := c.client.Issues.Edit(ctx, owner, name, number, &gh.IssueRequest{Body: gh.Ptr(body)}); err != nil { // writeback:gated
		c.logger.Warn("filed-for-help release: dropping the marker failed", "repo", repo, "issue", number, "error", err)
		return
	}
	if err := c.CreateIssueComment(ctx, owner+"/"+name, number, note); err != nil { // writeback:gated
		c.logger.Warn("filed-for-help release: posting the note failed", "repo", repo, "issue", number, "error", err)
	}
}

// issueIsPullRequest reports whether repo#number is a pull request. The
// comment relay's needs-decision park uses it to refuse PR targets (#12334):
// the needs-decision label is an issue-queue signal, and on a PR it would
// hard-suppress the PR instead. A lookup error is returned so the caller
// retries rather than parking an item it could not read.
func (c *Client) issueIsPullRequest(ctx context.Context, repo string, number int) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return false, fmt.Errorf("reading %s#%d before parking it: %w", repo, number, err)
	}
	return issue.IsPullRequest(), nil
}

// ClaimBlockReasonHold is the IssueClaimBlockReason for an issue wearing a
// hold label: the generic hold family (`hold`, `do-not-merge/hold`, ...) or
// one of the operator's configured hold labels (SetHoldLabels).
const ClaimBlockReasonHold = "hold"

// ClaimBlockReasonAwaitingTriagePrefix prefixes the dispatch refusal for a
// human-filed issue whose reporter is not trusted (reporter trust,
// hivecommons/hive#9665) and that carries none of the configured triage
// labels: "awaiting triage: needs one of triage/accepted".
const ClaimBlockReasonAwaitingTriagePrefix = "awaiting triage: needs one of "

// reporterTriageBlockReason applies the reporter-trust half of admission to
// one live issue read, with the same predicate the enumerator uses
// (ReporterAdmitter.AdmitsReporter over the configured trusted associations,
// trusted logins and untrusted-require labels). "" when the gate is off,
// the reporter is a bot or the hive itself, or the issue is admitted.
func (c *Client) reporterTriageBlockReason(gate issueClaimGateResult) string {
	if c == nil || !gate.authorHuman {
		return ""
	}
	ra, ok := c.getIssueFilter().(ReporterAdmitter)
	if !ok || !ra.ReporterTrustEnabled() {
		return ""
	}
	if ra.AdmitsReporter(gate.labels, gate.author, gate.association) {
		return ""
	}
	return ClaimBlockReasonAwaitingTriagePrefix + strings.Join(reporterTrustRequiredLabelsForNotice(ra), ", ")
}

// IssueAssignGate is what one live issue read tells the contributor relay
// right before it hands the issue to a contributor (hivecommons/hive#9665,
// the hold-on-assign incident): the refusal, if any, and the labels the
// forge reports now, so the caller can apply its own label policy (the
// contribute skip labels) to current labels rather than a cached copy.
type IssueAssignGate struct {
	// Reason is non-empty when the issue must not be assigned.
	Reason string
	// Labels are the issue's labels as the forge reports them now.
	Labels []string
	// Held is true for needs-human and the hold family.
	Held bool
	// AwaitingTriage is true for an untrusted reporter's untriaged issue.
	AwaitingTriage bool
	// Closed is true when the forge reports the issue closed.
	Closed bool
	// AuthorTrusted is the author's trust derived from this read exactly as
	// the enumeration derives Issue.AuthorTrusted (issueAuthorTrusted), so
	// the caller applies the contribute skip labels at assignment with the
	// same trusted exemption for the reporter-trust awaiting label as the
	// candidate scan (hivecommons/hive#20885). False when unknown, and on a
	// forge whose enumeration does not derive it.
	AuthorTrusted bool
}

// IssueAssignLabelGate applies the claim label policy to a forge issue read.
// Reporter trust, issue state and source-specific admission are checked by
// the caller, which knows the forge's available author metadata.
func IssueAssignLabelGate(labels []string, body string, holdLabels, neverClaimLabels []string, needsDecision string) IssueAssignGate {
	out := IssueAssignGate{Labels: labels}
	switch {
	case hasIssueNeedsHumanLabel(labels):
		out.Reason, out.Held = "needs-human", true
	case HasHoldLabelWith(labels, holdLabels):
		out.Reason, out.Held = ClaimBlockReasonHold, true
	case hasBlockedLabel(labels):
		out.Reason = blockedClaimReason(body)
	default:
		park := parkedOnPersonLabel(IssueStageInput{Labels: labels})
		if park == "" && needsDecision != "" {
			for _, label := range labels {
				if strings.EqualFold(strings.TrimSpace(label), needsDecision) {
					park = strings.TrimSpace(label)
					break
				}
			}
		}
		if park != "" {
			out.Reason = ClaimBlockReasonParkedPrefix + park
		} else if label := claims.NeverClaimReason(labels, neverClaimLabels, body); label != "" {
			out.Reason = ClaimBlockReasonNeverClaimPrefix + label
		}
	}
	return out
}

// IssueAssignBlockReason reads the issue once and applies every refusal
// that depends on the issue alone: the IssueClaimBlockReason label gates
// (needs-human, the hold family with the configured hold labels, blocked,
// parked, never-claim), the reporter-trust triage gate and the closed
// state. It does not repeat the open-PR listing or the owner grace window:
// the contribute queue's admission sweep applies both before it gets here.
// A lookup error is returned with a zero gate, so the caller can refuse to
// assign rather than read "unknown" as "free".
func (c *Client) IssueAssignBlockReason(ctx context.Context, repo string, number int) (IssueAssignGate, error) {
	gate, err := c.issueClaimGate(ctx, repo, number)
	if err != nil {
		return IssueAssignGate{}, err
	}
	out := IssueAssignGate{Reason: gate.reason, Labels: gate.labels, Held: gate.held, Closed: gate.closed, AuthorTrusted: gate.authorTrusted}
	if out.Reason != "" {
		return out, nil
	}
	if reason := c.reporterTriageBlockReason(gate); reason != "" {
		out.Reason = reason
		out.AwaitingTriage = true
		return out, nil
	}
	if gate.closed {
		out.Reason = ClaimBlockReasonIssueClosed
	}
	return out, nil
}
