package github

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/prosefilter"
)

// The audited write surface (hivecommons/hive#9587, phase 1).
//
// Every GitHub write an agent asks the hive to perform arrives through one of
// the request relays (pr-, issue-, review-, merge- and push-branch-request
// watchers). Each
// relay operation has a fixed name below. Those names are:
//
//   - the vocabulary of the per-lane allowlist (config write_surface.allowlist),
//     enforced here at the watcher layer, after the file-UID authorizer has
//     proved which agent is speaking;
//   - the "op=" value on the refusal audit entry, so a refused call is
//     findable by operation.
//
// See src/docs/github-write-surface.md for the full inventory.
const (
	// WriteOpOpenPR opens a pull request (pr-request watcher).
	WriteOpOpenPR = "open_pr"
	// WriteOpCreateIssue files an issue (issue-request watcher, kind "issue").
	WriteOpCreateIssue = "create_issue"
	// WriteOpComment comments on an issue or PR (issue-request watcher, kind
	// "comment").
	WriteOpComment = "comment"
	// WriteOpClaim labels an issue as claimed by the agent (issue-request
	// watcher, kind "claim").
	WriteOpClaim = "claim"
	// WriteOpCloseIssue closes an issue, or a PR without merging it
	// (issue-request watcher, kind "close").
	WriteOpCloseIssue = "close_issue"
	// WriteOpLabel adds or removes plain labels on an existing issue or PR
	// (issue-request watcher, kind "label"). Hive-controlled labels (the
	// merge-queue label, hold labels, the hive/ namespace, human-decision
	// labels) are refused by the relay whatever the allowlist says.
	WriteOpLabel = "label"
	// WriteOpRequestReview asks users and/or teams to review an existing PR
	// (issue-request watcher, kind "request_review").
	WriteOpRequestReview = "request_review"
	// WriteOpEditPR replaces the title and/or body of a PR one of this hive's
	// accounts opened (issue-request watcher, kind "edit_pr", #19399).
	WriteOpEditPR = "edit_pr"
	// WriteOpReview submits a PR review, replies in a review thread, or
	// records a verdict (review-request watcher).
	WriteOpReview = "review"
	// WriteOpResolveThread resolves a bot-opened review thread
	// (review-request watcher, event "resolve_thread").
	WriteOpResolveThread = "resolve_thread"
	// WriteOpMergePR merges a pull request (merge-request watcher).
	WriteOpMergePR = "merge_pr"
	// WriteOpPushBranch pushes an agent's local branch to GitHub
	// (push-branch-request watcher).
	WriteOpPushBranch = "push_branch"
)

// WriteOps returns every relay operation name, in a stable order. Config
// validation and the docs inventory are checked against it.
func WriteOps() []string {
	return []string{
		WriteOpOpenPR,
		WriteOpCreateIssue,
		WriteOpComment,
		WriteOpClaim,
		WriteOpCloseIssue,
		WriteOpLabel,
		WriteOpRequestReview,
		WriteOpEditPR,
		WriteOpReview,
		WriteOpResolveThread,
		WriteOpMergePR,
		WriteOpPushBranch,
	}
}

// IsWriteOp reports whether op names a relay operation.
func IsWriteOp(op string) bool {
	op = strings.ToLower(strings.TrimSpace(op))
	for _, known := range WriteOps() {
		if op == known {
			return true
		}
	}
	return false
}

// AuditActionAgentWriteRefused is recorded when a relay refuses a request
// because the agent's lane allowlist does not include the operation, and when
// the GitHub proxy refuses a direct write from a lane under
// write_surface.enforce (DirectWriteRefusedAuditRecord). It is
// deliberately NOT in the activity collector's output set: a refused write
// produced nothing on GitHub.
const AuditActionAgentWriteRefused = "agent_write_refused"

// SetWriteAllowlistFunc installs the per-lane write allowlist predicate
// (#9587). The hive passes config's AgentMayWrite, so an allowlist edited in
// config is in force on the very next relay request; nil clears it, which is
// the unrestricted behaviour every hive had before.
func (c *Client) SetWriteAllowlistFunc(fn func(agent, op string) bool) {
	if c == nil {
		return
	}
	c.reposMu.Lock()
	defer c.reposMu.Unlock()
	c.agentMayWrite = fn
}

// AgentMayWrite reports whether agent's lane may perform op through the relays.
//
// Fails OPEN when no predicate is configured or the agent is unnamed, the same
// contract as AgentServesRepo: the allowlist can only NARROW what an agent may
// already do, and an unnamed request is refused by the authorizer long before
// it gets here.
func (c *Client) AgentMayWrite(agent, op string) bool {
	if c == nil {
		return true
	}
	c.reposMu.RLock()
	may := c.agentMayWrite
	c.reposMu.RUnlock()
	if may == nil || agent == "" {
		return true
	}
	return may(agent, op)
}

// SetMentionNeutralizeFunc installs the per-lane mention-sanitizing predicate
// (#9587). The hive passes config's WriteSurfaceNeutralizesMentions, so a lane
// listed in config is covered on the very next relay request; nil clears it,
// which posts every body as the agent wrote it.
func (c *Client) SetMentionNeutralizeFunc(fn func(agent string) bool) {
	if c == nil {
		return
	}
	c.reposMu.Lock()
	defer c.reposMu.Unlock()
	c.neutralizeMentions = fn
}

// relayBody returns the body a relay posts for agent: with command-shaped
// lines escaped (NeutralizeSlashCommands, always), and with every GitHub
// @mention rewritten by advisory.NeutralizeMentions when the agent's lane is
// listed under write_surface.neutralize_mentions. The relays call it
// on the agent-supplied text only, before the attribution trailer is
// appended, so hive-generated additions are never rewritten.
func (c *Client) relayBody(agent, body string) string {
	body = NeutralizeSlashCommands(prosefilter.StripAgentAttribution(prosefilter.Sanitize(body)))
	if c == nil || body == "" || strings.TrimSpace(agent) == "" {
		return body
	}
	c.reposMu.RLock()
	neutralize := c.neutralizeMentions
	c.reposMu.RUnlock()
	if neutralize == nil || !neutralize(agent) {
		return body
	}
	return advisory.NeutralizeMentions(body)
}

// WriteAllowlistReason is the agent- and operator-facing explanation written
// into a relay request's result file when the lane allowlist refuses it.
func WriteAllowlistReason(agent, op string) string {
	return "agent " + agent + " may not perform " + op + " - its lane's write allowlist (write_surface.allowlist) does not include it. Add " + op + " to the agent's allowlist entry to allow this."
}

// refuseWrite applies the lane allowlist to one relay request. It returns the
// refusal reason and true when the request must be refused, and in that case
// has already written the refusal audit entry. Callers write the result file
// and quarantine the request through their own deny path, so a refusal looks
// exactly like every other policy denial to the agent.
//
// Call it only AFTER the file-UID authorizer: the allowlist is keyed on the
// agent name, and that name is only trustworthy once the authorizer has
// matched it to the file's owner.
func (c *Client) refuseWrite(agent, op, repo string, target int) (string, bool) {
	if c.AgentMayWrite(agent, op) {
		return "", false
	}
	reason := WriteAllowlistReason(agent, op)
	c.recordWriteAudit(AuditActionAgentWriteRefused, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: target}, "op", op, "outcome", "refused")
	return reason, true
}

// DirectWriteRefusedAuditRecord builds the agent_write_refused entry for a
// DIRECT GitHub write the proxy refused because the agent's lane is under
// write_surface.enforce (#9772). It goes through the same builder as the relay
// refusals, so the typed repo field is set and the detail - which carries the
// agent-supplied request path - is redacted. via=proxy tells it apart from a
// relay's allowlist refusal (op=...); kind is rest, graphql or git_push.
func DirectWriteRefusedAuditRecord(agent, kind, method, path, repo string) AuditRecord {
	return writeAuditRecord(AuditActionAgentWriteRefused, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo}, "via", "proxy", "kind", kind, "method", method, "path", path, "outcome", "refused")
}

// AgentBranchPushedAuditRecord builds the agent_branch_pushed entry a push
// relay records once it has published branch at sha to repo. The GitHub push
// watcher and the forge push relay (hivecommons/hive#19960) both record it, so
// a forge push is audited the same way as a GitHub one.
func AgentBranchPushedAuditRecord(m InvocationMeta, repo, branch, sha string, forceWithLease bool) AuditRecord {
	return writeAuditRecord(AuditActionAgentBranchPushed, m,
		WriteTarget{Repo: repo},
		"branch", branch,
		"sha", sha,
		"force_with_lease", strconv.FormatBool(forceWithLease))
}

// The audit entries the forge request relay records for the request kinds it
// serves on a forge-only hive (hivecommons/hive#22074). They go through the
// same builder as the GitHub relays' entries, so a forge write is audited
// exactly as the GitHub write it stands in for, and the verdict relay's
// authorship lookup (auditAuthorAgentForPR) can find the agent_pr_created
// entry of a pull request opened through the forge relay.

// AgentPRCreatedAuditRecord builds the agent_pr_created entry the forge
// request relay records for a pull request it opened (hivecommons/hive#22074),
// with the agent attribution the review author rule reads.
func AgentPRCreatedAuditRecord(m InvocationMeta, repo string, number int, url string, alreadyExisted bool) AuditRecord {
	return writeAuditRecord(AuditActionAgentPRCreated, m,
		WriteTarget{Repo: repo, Number: number},
		"url", url,
		"reused", strconv.FormatBool(alreadyExisted))
}

// IssueClaimedAuditRecord builds the agent_issue_claimed entry the forge
// request relay records for a claim it applied (hivecommons/hive#22074).
func IssueClaimedAuditRecord(agent, repo string, number int) AuditRecord {
	return writeAuditRecord(AuditActionIssueClaimed, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: number})
}

// IssueClosedAuditRecord builds the agent_issue_closed (or pr_closed) entry
// the forge request relay records for a close it performed
// (hivecommons/hive#22074). wasPR tells the two apart, as the GitHub issue
// relay does.
func IssueClosedAuditRecord(agent, repo string, number int, wasPR bool) AuditRecord {
	if wasPR {
		return writeAuditRecord(AuditActionPRClosed, InvocationMeta{Agent: agent},
			WriteTarget{Repo: repo, Number: number}, "path", PRAuditPathRelay)
	}
	return writeAuditRecord(AuditActionIssueClosed, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: number})
}

// AgentPREditedAuditRecord builds the agent_pr_edited entry the forge request
// relay records for an edit_pr it applied (hivecommons/hive#22074).
func AgentPREditedAuditRecord(agent, repo string, number int, edited []string, bodySHA string) AuditRecord {
	extra := []string{"edited", strings.Join(edited, " ")}
	if bodySHA != "" {
		extra = append(extra, "body_sha256", bodySHA)
	}
	return writeAuditRecord(AuditActionAgentPREdited, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: number}, extra...)
}

// AgentPRReviewedAuditRecord builds the agent_pr_reviewed entry the forge
// request relay records for a review it posted (hivecommons/hive#22074).
func AgentPRReviewedAuditRecord(agent, repo string, number int, state string) AuditRecord {
	return writeAuditRecord(AuditActionPRReviewed, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: number}, "state", state)
}

// PRMergedByRelayAuditRecord builds the pr_merged entry the forge request
// relay records for a merge it landed (hivecommons/hive#22074).
func PRMergedByRelayAuditRecord(agent, repo string, number int, method, sha string) AuditRecord {
	return writeAuditRecord(AuditActionPRMerged, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: number},
		"method", method, "sha", sha, "path", PRAuditPathRelay)
}

// WriteTarget names what one hive-mediated GitHub write touched. Write sites
// pass it explicitly (#9587 phase 2) so the audit entry's typed repo and target
// come from the value the write actually used, never from re-parsing a string.
type WriteTarget struct {
	// Repo is the repository written to (bare or "owner/repo").
	Repo string
	// Number is the issue or PR number written to; zero when the write has no
	// numbered target (a label created on a repo, a refused open_pr).
	Number int
}

// recordWriteAudit writes the audit entry for one hive-mediated GitHub write,
// with the typed repo/target taken from target. The legacy "repo=" and
// "number=" detail pairs are still written first, in the same order as
// before, so every reader of the detail string keeps working.
//
// Any "repo" or "number" pair in extra is dropped: target is the one source
// of both, so the typed field and the detail pair can never disagree.
func (c *Client) recordWriteAudit(action string, m InvocationMeta, target WriteTarget, extra ...string) {
	if c == nil {
		return
	}
	c.deliverAuditRecord(writeAuditRecord(action, m, target, extra...))
}

// writeAuditRecord builds the redacted record recordWriteAudit delivers.
func writeAuditRecord(action string, m InvocationMeta, target WriteTarget, extra ...string) AuditRecord {
	repo := strings.TrimSpace(target.Repo)
	pairs := make([]string, 0, len(extra)+auditTargetPairLen)
	pairs = append(pairs, auditPairRepo, repo)
	if target.Number > 0 {
		pairs = append(pairs, auditPairNumber, strconv.Itoa(target.Number))
	}
	for i := 0; i+1 < len(extra); i += 2 {
		if extra[i] == auditPairRepo || extra[i] == auditPairNumber {
			continue
		}
		pairs = append(pairs, extra[i], extra[i+1])
	}
	rec := AuditRecord{
		Action: action,
		Detail: redactAuditText(m.AuditDetail(pairs...)),
		Agent:  m.Agent,
		Repo:   redactAuditText(repo),
	}
	if target.Number > 0 {
		rec.Target = target.Number
	}
	return rec
}

// Detail pair keys that carry the typed repo/target in the legacy format.
const (
	auditPairRepo   = "repo"
	auditPairNumber = "number"
	// auditTargetPairLen is the room the repo and number pairs take.
	auditTargetPairLen = 4
)

// AuditRecord is one typed audit entry for a hive-mediated GitHub write. Repo
// and Target are first-class so consumers (the activity collector, per-repo
// cost attribution #4836) read them directly instead of parsing Detail. Detail
// keeps the "k=v, k=v" string, including the repo= and number= pairs, for every
// existing reader of that format.
type AuditRecord struct {
	Action string
	Detail string
	Agent  string
	// Repo is the repository written to, as the request named it (bare or
	// "owner/repo"). Empty when the write has no repository.
	Repo string
	// Target is the issue or PR number written to. Zero when the write has no
	// numbered target (e.g. a refused open_pr, which never got a number).
	Target int
}

// authorizationValuePattern matches an HTTP Authorization header (or a
// JSON/k=v rendering of one) and captures everything up to its value, so the
// value itself can be masked. logscrub already masks "Bearer <token>" and
// GitHub-prefixed tokens; this closes the "Authorization: token <x>" and
// "Authorization: Basic <x>" forms, whose values carry no recognisable prefix.
var authorizationValuePattern = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)(?:(?:bearer|token|basic)\s+)?[^\s,"']+`)

// auditRedactedValue replaces a masked Authorization header value. It matches
// logscrub's default replacement so every scrubbed span reads the same.
const auditRedactedValue = "[REDACTED]"

// redactAuditText masks credential material in text bound for the audit log.
// Audit details carry agent-supplied values (repo names, override reasons,
// URLs), so they are scrubbed on the way in rather than trusted.
func redactAuditText(s string) string {
	if s == "" {
		return s
	}
	s = logscrub.ScrubString(s)
	return authorizationValuePattern.ReplaceAllString(s, "${1}"+auditRedactedValue)
}

// auditRecordFor builds the typed record for one audit call. Repo and Target
// are taken from the call's own structured "repo" and "number" pairs, the
// arguments every write site already passes, so the typed fields and the
// legacy detail pairs can never disagree.
func auditRecordFor(action string, m InvocationMeta, extra ...string) AuditRecord {
	rec := AuditRecord{
		Action: action,
		Detail: redactAuditText(m.AuditDetail(extra...)),
		Agent:  m.Agent,
	}
	for i := 0; i+1 < len(extra); i += 2 {
		switch extra[i] {
		case auditPairRepo:
			if rec.Repo == "" {
				rec.Repo = redactAuditText(strings.TrimSpace(extra[i+1]))
			}
		case auditPairNumber:
			if rec.Target == 0 {
				if n, err := strconv.Atoi(strings.TrimSpace(extra[i+1])); err == nil && n > 0 {
					rec.Target = n
				}
			}
		}
	}
	return rec
}

// ReviewLabelGateRefusedAuditRecord builds the review_label_gate_refused
// entry a relay records when review.require_labels refuses a review
// (hivecommons/hive#22074), with the event and the configured label list the
// GitHub review watcher's entry carries.
func ReviewLabelGateRefusedAuditRecord(agent, repo string, number int, event string, requireLabels []string) AuditRecord {
	return writeAuditRecord(AuditActionReviewLabelGateRefused, InvocationMeta{Agent: agent},
		WriteTarget{Repo: repo, Number: number},
		"event", event,
		"require_labels", strings.Join(requireLabels, ","))
}

// SetIssueRepoGate installs the per-repository gate the issue relay applies
// after the agent authorizer. nil removes it.
func (c *Client) SetIssueRepoGate(fn func(agent, repo, kind string) error) {
	if c == nil {
		return
	}
	c.issueRepoGateMu.Lock()
	defer c.issueRepoGateMu.Unlock()
	c.issueRepoGate = fn
}

func (c *Client) issueRepoRefusal(agent, repo, kind string) error {
	c.issueRepoGateMu.Lock()
	fn := c.issueRepoGate
	c.issueRepoGateMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(agent, repo, kind)
}
