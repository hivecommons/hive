package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/agent"
)

// Review-thread replies on the hive's own PRs (hivecommons/hive#19096).
//
// The review-feedback sweep (#19027) kicks the agent that opened a PR when a
// person leaves review comments on it. Answering those comments in place
// needs two REST routes the rule table never had, so both fell through to
// deny-by-default while the issue-comment route passed:
//
//   - POST /repos/{o}/{r}/pulls/[{n}/]comments/{id}/replies  (reply in a thread)
//   - POST /repos/{o}/{r}/pulls/{n}/comments           (PR review comment)
//
// They are allowed here, and only here, when the PR is one the hive's own
// agent opened (the audit trail's agent_pr_created entries, the same
// ownership source the sweep uses) and the caller is the agent that opened
// it, or the agent the sweep handed that PR's review to while the hand-off is
// current (RoutedPR, hivecommons/hive#22880). Any other PR, any other agent,
// and any PR the hive cannot attribute is refused.
//
// An agent may also retract its own mistake: DELETE of an issue comment or a
// review comment is allowed only when GitHub says the comment was written by
// the hive's own identity, it is younger than OwnCommentDeleteWindow, and it
// sits on a PR the calling agent opened. Every agent posts as the same App
// bot, so the author check alone cannot tell one agent's comment from
// another's; the PR-owner check is what keeps an agent from deleting another
// agent's or a reviewer's comment elsewhere (maintainer decision on #19102).
// The PR is read from the comment's own pull_request_url (review comment) or
// issue_url (issue comment) via the API, never from the request path, and is
// checked against OwnPR exactly as the reply path does. Anyone else's
// comment, any older one, one on a PR another agent opened, and one whose PR
// cannot be resolved stays refused. A lookup that fails refuses (fail
// closed) and says so; one GitHub refused for a rate limit or failed with an
// outage is answered with a retryable 503 instead (review_thread_transient.go).
//
// A refusal is also enforced, not just stated: the agent it names may not
// write to that same PR again for a window that outlasts the rest of the kick
// (review_thread_quarantine.go, #27102). The refusal text always told the
// agent not to take the PR's other routes; a model that ignored it left a
// "test" comment on a person's PR that nothing could remove.

// DenyReasonReviewThread is the 403 reason code for a refused review-thread
// reply, PR review comment or comment delete (see denial_message.go).
const DenyReasonReviewThread = "review_thread"

// OwnCommentDeleteWindow is how long after creation the hive's own comment may
// be deleted by an agent. Long enough to notice and retract a mistake within
// one run, short enough that it never becomes a way to rewrite history.
const OwnCommentDeleteWindow = 15 * time.Minute

// ownCommentClockSkew tolerates a comment timestamp slightly ahead of this
// host's clock; anything further in the future is treated as unknown.
const ownCommentClockSkew = time.Minute

// reviewDraftBodyLimit bounds the body read from a refused reply so the
// drafted text can be handed to the sweep's needs-human note.
const reviewDraftBodyLimit = 16 * 1024

// Kinds of guarded review-thread write.
const (
	reviewWriteReply     = "reply"
	reviewWritePRComment = "pr_comment"
	reviewWriteDelete    = "delete"
)

var (
	reviewReplyPathRe      = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/pulls/(?:\d+/)?comments/(\d+)/replies$`)
	reviewPRCommentPathRe  = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/pulls/(\d+)/comments$`)
	ownCommentDeletePathRe = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/(issues|pulls)/comments/(\d+)$`)
)

// The mode-table rules for the guarded routes. They only say WHICH modes may:
// the review-thread gate runs first and refuses the reply routes unless the PR
// is the hive's own and the caller opened it, and a delete unless the comment
// is the hive's own, recent and on the caller's own PR. Replies and PR review comments sit at the tier
// of a review (ISSUES_AND_PRS or converse); a delete at ISSUES_ONLY. No other
// rule matches these (method, path) pairs, so appending keeps first-match-wins
// order intact; they live here so rules.go stays inside its size ratchet.
func init() {
	rules = append(rules,
		ProxyRule{PathPattern: regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/(?:\d+/)?comments/\d+/replies$`), Method: http.MethodPost, MinMode: agent.ModeIssuesAndPRs, Capability: agent.AgentCapabilities.CanConverse},
		ProxyRule{PathPattern: regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/comments$`), Method: http.MethodPost, MinMode: agent.ModeIssuesAndPRs, Capability: agent.AgentCapabilities.CanConverse},
		ProxyRule{PathPattern: regexp.MustCompile(`^/repos/[^/]+/[^/]+/(?:issues|pulls)/comments/\d+$`), Method: http.MethodDelete, MinMode: agent.ModeIssuesOnly},
	)
}

// reviewThreadWrite is one classified guarded request.
type reviewThreadWrite struct {
	kind string
	repo string
	// number is the PR for reviewWritePRComment (from the path).
	number int
	// commentID is the target comment for reviewWriteReply / reviewWriteDelete.
	commentID string
	// commentSurface is "issues" or "pulls" for reviewWriteDelete.
	commentSurface string
}

// classifyReviewThreadWrite reports whether (method, path) is one of the
// guarded routes. Every other request is untouched by this gate.
func classifyReviewThreadWrite(method, path string) (reviewThreadWrite, bool) {
	switch method {
	case http.MethodPost:
		if m := reviewReplyPathRe.FindStringSubmatch(path); m != nil {
			return reviewThreadWrite{kind: reviewWriteReply, repo: m[1], commentID: m[2]}, true
		}
		if m := reviewPRCommentPathRe.FindStringSubmatch(path); m != nil {
			n, err := strconv.Atoi(m[2])
			if err != nil || n <= 0 {
				return reviewThreadWrite{}, false
			}
			return reviewThreadWrite{kind: reviewWritePRComment, repo: m[1], number: n}, true
		}
	case http.MethodDelete:
		if m := ownCommentDeletePathRe.FindStringSubmatch(path); m != nil {
			return reviewThreadWrite{kind: reviewWriteDelete, repo: m[1], commentSurface: m[2], commentID: m[3]}, true
		}
	}
	return reviewThreadWrite{}, false
}

// ReviewWriteRefusal describes a refused reply on a PR the hive's own agent
// opened, so the review-feedback sweep can hand the drafted text to a person.
type ReviewWriteRefusal struct {
	Agent string
	Repo  string
	// Number is 0 when Transient: the gate's own lookup of the comment the
	// reply answers failed, so neither the PR nor its owner is known and the
	// hive must place the draft by InReplyTo and check the owner itself.
	Number int
	// InReplyTo is the review comment the reply answered, "" for a PR comment.
	InReplyTo string
	// Body is the drafted reply text (bounded), "" when unreadable.
	Body   string
	Reason string
	At     time.Time
	// Transient marks a reply answered with a retryable 503 rather than
	// refused: the agent was told to retry and may still post it.
	Transient bool
}

// ReviewThreadGuard is what the hive supplies for the gate.
type ReviewThreadGuard struct {
	// OwnPR returns the agent that opened repo#number, from the audit trail
	// (and, for a PR older than its window, the hive's durable record of
	// relay-opened PRs), and whether the hive's own agent opened it at all.
	OwnPR func(repo string, number int) (agent string, ok bool)
	// RoutedPR, when set, returns the agent the review-feedback sweep last
	// handed repo#number's review to, while that hand-off is current
	// (hivecommons/hive#22880). That one agent may reply and post PR review
	// comments on that one PR as well as the agent that opened it; it may
	// not delete comments there. nil allows only the opener.
	RoutedPR func(repo string, number int) (agent string, ok bool)
	// HiveLogins returns the GitHub logins that are the hive's own identity
	// (the App bot). A reference repo's write Login is added by the proxy.
	HiveLogins func() []string
	// OnRefused, when set, receives each refused reply on a hive-owned PR,
	// and each reply answered with a transient 503 (Transient, Number 0).
	OnRefused func(ReviewWriteRefusal)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// reviewGuardState is the guarded copy the proxy holds.
type reviewGuardState struct {
	mu    sync.RWMutex
	guard ReviewThreadGuard
}

// SetReviewThreadGuard installs the ownership seams for review-thread replies
// and own-comment deletes (#19096). With no guard (or no OwnPR) every guarded
// route is refused, which is exactly the behaviour before this gate existed.
func (p *GitHubProxy) SetReviewThreadGuard(g ReviewThreadGuard) {
	p.reviewGuard.mu.Lock()
	p.reviewGuard.guard = g
	p.reviewGuard.mu.Unlock()
}

func (p *GitHubProxy) reviewThreadGuard() ReviewThreadGuard {
	p.reviewGuard.mu.RLock()
	defer p.reviewGuard.mu.RUnlock()
	return p.reviewGuard.guard
}

// reviewOwnershipGate names the review-thread seams in a fail-closed refusal.
const reviewOwnershipGate = "review-thread ownership"

// guardedReviewThreadGuard is the installed guard with OwnPR and HiveLogins
// routed through the policy-seam guard (#19224). A call that panics or times
// out sets *failed and answers the deny value: not owned, no hive logins.
// Nil seams stay nil so the "no guard installed" refusals are unchanged.
func (p *GitHubProxy) guardedReviewThreadGuard(failed *bool) ReviewThreadGuard {
	g := p.reviewThreadGuard()
	if own := g.OwnPR; own != nil {
		g.OwnPR = func(repo string, number int) (string, bool) {
			type answer struct {
				agent string
				ok    bool
			}
			a, ok := callPolicySeam(p, reviewOwnershipGate, policyCallbackTimeout, func() answer {
				owner, owned := own(repo, number)
				return answer{owner, owned}
			})
			if !ok {
				*failed = true
				return "", false
			}
			return a.agent, a.ok
		}
	}
	if routed := g.RoutedPR; routed != nil {
		g.RoutedPR = func(repo string, number int) (string, bool) {
			type answer struct {
				agent string
				ok    bool
			}
			a, ok := callPolicySeam(p, reviewOwnershipGate, policyCallbackTimeout, func() answer {
				agent, current := routed(repo, number)
				return answer{agent, current}
			})
			if !ok {
				*failed = true
				return "", false
			}
			return a.agent, a.ok
		}
	}
	if logins := g.HiveLogins; logins != nil {
		g.HiveLogins = func() []string {
			out, ok := callPolicySeam(p, reviewOwnershipGate, policyCallbackTimeout, logins)
			if !ok {
				*failed = true
				return nil
			}
			return out
		}
	}
	return g
}

func (g ReviewThreadGuard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// reviewRefusalDirectiveTail is the directive prose every review-thread
// refusal ends with — the gate's own (below) and the post-refusal
// quarantine's (review_thread_quarantine.go) — as one constant so an agent
// policy keying on the directives reads the same instruction from either
// refusal without the two builders hand-syncing the prose.
const reviewRefusalDirectiveTail = ", and NEVER post a test or probe comment. Stop here: the hive's review-feedback sweep hands your drafted reply to a person."

// reviewThreadRefusalText is the agent-facing 403 body. It tells the agent to
// stop instead of probing other routes: a probe comment on a person's review
// is worse than an unanswered thread.
func reviewThreadRefusalText(why string) string {
	return "review-thread write refused: " + why + ". Replies inside review threads and PR review comments are allowed only on a PR the hive's own agent opened, and only for the agent that opened it; deleting a comment is allowed only for the hive's own comment within " + OwnCommentDeleteWindow.String() + " of posting, and only on a PR the calling agent opened. Do NOT retry, do NOT post the reply as an issue comment instead" + reviewRefusalDirectiveTail
}

// reviewThreadVerdict is the gate's answer for one request.
type reviewThreadVerdict struct {
	reason  string
	refused bool
	// retryAfter, when > 0, marks a block caused by a transient failure of
	// the gate's own GitHub lookup: the agent may retry after it. The draft
	// is still kept for a person, marked transient, but no violation is
	// recorded.
	retryAfter time.Duration
}

// reviewThreadRefusal is reviewThreadGate's reason and block flag.
func (p *GitHubProxy) reviewThreadRefusal(req *http.Request, agentName string) (string, bool) {
	v := p.reviewThreadGate(req, agentName)
	return v.reason, v.refused
}

// reviewThreadGate is the per-request gate the MITM loop calls for
// non-internal callers. refused is true when the request must be blocked; a
// request that is not a guarded route is not refused and is left to the rest
// of the chain (mode table, repo filter) — unless the post-refusal quarantine
// holds for this agent on this PR (#27102), in which case its writes to that
// PR are refused here too.
func (p *GitHubProxy) reviewThreadGate(req *http.Request, agentName string) reviewThreadVerdict {
	var failed bool
	var retry time.Duration
	reason, refused := p.reviewThreadDecision(req, agentName, &failed, &retry)
	if failed {
		return reviewThreadVerdict{reason: policyCallbackFailedReason(reviewOwnershipGate), refused: true}
	}
	if refused {
		return reviewThreadVerdict{reason: reason, refused: refused, retryAfter: retry}
	}
	if v := p.quarantinedPRWriteRefusal(req, agentName); v.refused {
		return v
	}
	return reviewThreadVerdict{reason: reason, refused: refused, retryAfter: retry}
}

func (p *GitHubProxy) reviewThreadDecision(req *http.Request, agentName string, failed *bool, retry *time.Duration) (string, bool) {
	w, ok := classifyReviewThreadWrite(req.Method, req.URL.Path)
	if !ok {
		return "", false
	}
	g := p.guardedReviewThreadGuard(failed)
	if agentName == "" {
		return reviewThreadRefusalText("the calling agent could not be identified"), true
	}
	if g.OwnPR == nil {
		return reviewThreadRefusalText("this hive has no record of which PRs its agents opened"), true
	}
	if w.kind == reviewWriteDelete {
		return p.ownCommentDeleteRefusal(req, agentName, w, g, retry)
	}
	number := w.number
	if w.kind == reviewWriteReply {
		n, err := p.reviewCommentPR(req, agentName, w)
		if err != nil {
			return reviewLookupFailure(g, retry, fmt.Sprintf("could not resolve which PR review comment %s belongs to (%v)", w.commentID, err), err)
		}
		number = n
	}
	reason, refused := reviewCallerRefusal(g, w.repo, number, agentName, true)
	if *failed {
		// An OwnPR or RoutedPR seam that panicked or timed out fail-closed
		// inside reviewCallerRefusal: this refusal asserts no ownership fact
		// — the caller may be the opener, or the agent the sweep routed the
		// review to, and the seam could not say — and reviewThreadGate
		// answers it with policyCallbackFailedReason, which tells the agent
		// to retry. Recording it would hold the real opener off its own PR
		// for the window, and clearing on it would let a hive fault lift a
		// real refusal, so the quarantine is left exactly as it was.
		return reason, refused
	}
	if refused {
		// The refusal must hold on the PR's other write routes too, or a
		// model that ignores the text posts its probe through them (#27102).
		// A lookup the gate could not resolve returns above, before this, so
		// only a real refusal is recorded.
		p.reviewQuarantine.record(agentName, w.repo, number)
	} else {
		// The gate's latest verdict wins: the opener or the routed agent is
		// allowed again, so the PR reopens for them at once.
		p.reviewQuarantine.clear(agentName, w.repo, number)
	}
	return reason, refused
}

// ownPRCallerRefusal refuses unless repo#number is a PR the hive's own agent
// opened and agentName is that agent. Deletes use it as is.
func ownPRCallerRefusal(g ReviewThreadGuard, repo string, number int, agentName string) (string, bool) {
	return reviewCallerRefusal(g, repo, number, agentName, false)
}

// reviewCallerRefusal is ownPRCallerRefusal; with allowRouted, which replies
// and PR review comments set, the agent the review-feedback sweep handed the
// PR's review to (RoutedPR) is allowed too, on a PR the hive opened only
// (hivecommons/hive#22880). The sweep falls back from an unavailable opener
// to the review fixer; without this every reply that fixer drafted was
// refused and handed to a person.
func reviewCallerRefusal(g ReviewThreadGuard, repo string, number int, agentName string, allowRouted bool) (string, bool) {
	owner, owned := g.OwnPR(repo, number)
	if !owned {
		return reviewThreadRefusalText(fmt.Sprintf("%s#%d was not opened by the hive's own agent", repo, number)), true
	}
	if strings.EqualFold(owner, agentName) {
		return "", false
	}
	if allowRouted && g.RoutedPR != nil {
		if routed, current := g.RoutedPR(repo, number); current && routed != "" && strings.EqualFold(routed, agentName) {
			return "", false
		}
	}
	return reviewThreadRefusalText(fmt.Sprintf("%s#%d was opened by agent %s, not by %s", repo, number, owner, agentName)), true
}

// noteRefusedReviewReply is called for every blocked request, whichever gate
// refused it (this one, a reference-repo rule, the mode table, write-surface
// enforcement). When the request was a reply or PR review comment on a PR the
// hive's own agent opened, the drafted text is handed to the review-feedback
// sweep so it can post its needs-human note with the reply a person should
// place. The request body is left readable for the caller's drain.
func (p *GitHubProxy) noteRefusedReviewReply(req *http.Request, agentName, reason string) {
	p.noteReviewDraft(req, agentName, reason, false)
}

// noteReviewDraft is noteRefusedReviewReply; transient is a reply the gate
// answered with a retryable 503 because its own lookup failed, handed on
// anyway (fail-safe) with no PR, since repeating the lookup would fail too.
func (p *GitHubProxy) noteReviewDraft(req *http.Request, agentName, reason string, transient bool) {
	w, ok := classifyReviewThreadWrite(req.Method, req.URL.Path)
	if !ok || w.kind == reviewWriteDelete {
		return
	}
	var failed bool
	g := p.guardedReviewThreadGuard(&failed)
	if g.OnRefused == nil || g.OwnPR == nil {
		return
	}
	number := w.number
	if transient {
		number = 0
	} else {
		if w.kind == reviewWriteReply {
			n, err := p.reviewCommentPR(req, agentName, w)
			if err != nil {
				return
			}
			number = n
		}
		if _, owned := g.OwnPR(w.repo, number); !owned || failed {
			return
		}
	}
	body, inReplyTo := peekReviewDraft(req)
	if w.kind == reviewWriteReply {
		inReplyTo = w.commentID
	}
	g.OnRefused(ReviewWriteRefusal{Agent: agentName, Repo: w.repo, Number: number, InReplyTo: inReplyTo, Body: body, Reason: reason, At: g.now(), Transient: transient})
}

// peekReviewDraft reads the JSON body of a reply ({"body": ..., "in_reply_to":
// ...}) without consuming it.
func peekReviewDraft(req *http.Request) (body, inReplyTo string) {
	if req.Body == nil {
		return "", ""
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, reviewDraftBodyLimit))
	req.Body = bodyReadCloser{Reader: io.MultiReader(bytes.NewReader(raw), req.Body), Closer: req.Body}
	if err != nil {
		return "", ""
	}
	var payload struct {
		Body      string          `json:"body"`
		InReplyTo json.RawMessage `json:"in_reply_to"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return "", ""
	}
	return payload.Body, strings.Trim(string(payload.InReplyTo), `"`)
}

// ownCommentDeleteRefusal allows DELETE only of the hive's own recent comment
// on a PR the calling agent opened.
func (p *GitHubProxy) ownCommentDeleteRefusal(req *http.Request, agentName string, w reviewThreadWrite, g ReviewThreadGuard, retry *time.Duration) (string, bool) {
	meta, err := p.reviewCommentMeta(req, agentName, w.repo, w.commentSurface, w.commentID)
	if err != nil {
		return reviewLookupFailure(g, retry, fmt.Sprintf("could not confirm comment %s is the hive's own (%v)", w.commentID, err), err)
	}
	logins := p.hiveLoginsFor(w.repo, g)
	own := false
	for _, l := range logins {
		if l != "" && strings.EqualFold(l, meta.User.Login) {
			own = true
			break
		}
	}
	if !own {
		return reviewThreadRefusalText(fmt.Sprintf("comment %s was written by %s, not by the hive", w.commentID, meta.User.Login)), true
	}
	age := g.now().Sub(meta.CreatedAt)
	if meta.CreatedAt.IsZero() || age < -ownCommentClockSkew {
		return reviewThreadRefusalText(fmt.Sprintf("comment %s has no usable creation time", w.commentID)), true
	}
	if age > OwnCommentDeleteWindow {
		return reviewThreadRefusalText(fmt.Sprintf("comment %s is %s old, past the %s retract window", w.commentID, age.Round(time.Second), OwnCommentDeleteWindow)), true
	}
	number, err := commentPRNumber(meta, w.commentSurface)
	if err != nil {
		return reviewThreadRefusalText(fmt.Sprintf("could not resolve which PR comment %s belongs to (%v)", w.commentID, err)), true
	}
	return ownPRCallerRefusal(g, w.repo, number, agentName)
}

// hiveLoginsFor is the hive's identity on repo: the guard's logins plus the
// reference repo's write Login when repo is one.
func (p *GitHubProxy) hiveLoginsFor(repo string, g ReviewThreadGuard) []string {
	var out []string
	if g.HiveLogins != nil {
		out = append(out, g.HiveLogins()...)
	}
	if pol, ok := p.ReferenceRepoPolicyFor(repo); ok && pol.Login != "" {
		out = append(out, pol.Login)
	}
	return out
}

// reviewCommentMetadata is the slice of a GitHub comment the gate reads.
type reviewCommentMetadata struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	CreatedAt      time.Time `json:"created_at"`
	PullRequestURL string    `json:"pull_request_url"`
	// IssueURL is set on an issue comment; on a PR conversation comment it
	// points at the PR's issue number.
	IssueURL string `json:"issue_url"`
}

// reviewCommentMeta GETs /repos/{repo}/{issues|pulls}/comments/{id}.
func (p *GitHubProxy) reviewCommentMeta(req *http.Request, agentName, repo, surface, id string) (reviewCommentMetadata, error) {
	var meta reviewCommentMetadata
	body, err := p.referenceLookupOrDefault()(referenceAPIBase(req)+"/repos/"+repo+"/"+surface+"/comments/"+id, p.reviewLookupToken(req, agentName, repo))
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return meta, err
	}
	if meta.User.Login == "" {
		return meta, fmt.Errorf("comment has no author")
	}
	return meta, nil
}

// reviewCommentPR resolves a review comment to its PR number.
func (p *GitHubProxy) reviewCommentPR(req *http.Request, agentName string, w reviewThreadWrite) (int, error) {
	meta, err := p.reviewCommentMeta(req, agentName, w.repo, "pulls", w.commentID)
	if err != nil {
		return 0, err
	}
	return commentPRNumber(meta, "pulls")
}

// commentPRNumber reads the PR (or issue) number a comment belongs to from
// the comment GitHub returned: pull_request_url for a review comment
// ("pulls"), issue_url for an issue comment ("issues"). Never the request
// path.
func commentPRNumber(meta reviewCommentMetadata, surface string) (int, error) {
	field, url, seg := "pull_request_url", meta.PullRequestURL, "/pulls/"
	if surface == "issues" {
		field, url, seg = "issue_url", meta.IssueURL, "/issues/"
	}
	i := strings.LastIndex(url, seg)
	if i < 0 {
		return 0, fmt.Errorf("comment carries no %s", field)
	}
	n, err := strconv.Atoi(url[i+len(seg):])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("unreadable %s %q", field, url)
	}
	return n, nil
}

// reviewLookupToken picks the credential for the gate's own GET: a reference
// repo's write token, else the agent's hub-held token, else the credential the
// request itself carries. All three are already on this request's path; none
// is borrowed from another agent. "" sends the GET unauthenticated.
func (p *GitHubProxy) reviewLookupToken(req *http.Request, agentName, repo string) string {
	// A validated enterprise host uses the caller's own enterprise credential,
	// never a token for the hive's public GitHub installation.
	if p.gheRootForHost(referenceRequestHost(req)) != nil {
		return requestLookupToken(req)
	}
	if pol, ok := p.ReferenceRepoPolicyFor(repo); ok {
		if tok := p.referenceToken(pol); tok != "" {
			return tok
		}
	}
	// An unidentified caller ("") never borrows a hub-held lane token for
	// the lookup (#20837); outside reference repos its own credential below
	// is used.
	if p.agentTokenSource != nil && agentName != "" {
		if tok, ok := p.agentTokenSource(agentName); ok && tok != "" {
			return tok
		}
	}
	return requestLookupToken(req)
}

func requestLookupToken(req *http.Request) string {
	auth := strings.TrimSpace(req.Header.Get("Authorization"))
	for _, scheme := range []string{"token ", "bearer "} {
		if len(auth) > len(scheme) && strings.EqualFold(auth[:len(scheme)], scheme) {
			return strings.TrimSpace(auth[len(scheme):])
		}
	}
	// git over HTTPS sends the token as the Basic password
	// (x-access-token:<token>).
	if _, pass, ok := req.BasicAuth(); ok {
		return strings.TrimSpace(pass)
	}
	return ""
}
