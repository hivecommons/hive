package proxy

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The post-refusal PR write quarantine (hivecommons/hive#27102).
//
// The review-thread gate refuses a reply or PR review comment on a PR the
// calling agent does not own, and its refusal text already says "do NOT post
// the reply as an issue comment instead, and NEVER post a test or probe
// comment". A model that ignored that prose proved the issue: forty seconds
// after a refused reply on a person's PR, the agent posted a "test" comment
// through the plain issue-comments route — which the mode table allows on any
// PR — and could not delete it. The instruction is now enforced the same way
// every other prose-only restriction in this proxy was (#26696): once the gate
// has refused a review-thread write by an agent on a PR, that agent's other
// writes to the same PR are refused too for a window that outlasts the rest
// of the kick. Reads keep flowing; only the agent that was refused, only on
// the PR it was refused on, is held.
//
// The quarantine is per (agent, repo, PR number). It is recorded when the
// review-thread gate refuses that agent on that PR and lifted when the gate
// allows the same agent there again (the opener, or the agent the
// review-feedback sweep routed the review to), so a legitimate hand-off
// reopens the PR at once. Only a real refusal records one: a lookup the gate
// could not resolve never reaches the record, and a refusal the gate reached
// only because an OwnPR or RoutedPR seam panicked or timed out (fail-closed,
// answered with policyCallbackFailedReason and "retry shortly") is left
// unrecorded too — the caller may be the opener or the routed agent the seam
// could not confirm, and a hive fault must not hold them off the PR. It
// costs no GitHub lookup: a quarantined write
// names the PR in its own path, and the quarantined number came from the
// refused write itself. Everything else — the same writes with no quarantine
// recorded, any other agent, any other PR — is left to the rest of the chain
// exactly as before.
//
// The map is bounded (maxReviewQuarantineEntries, maxReviewQuarantineRepoLen):
// its keys are built from unvalidated request-path data, and nothing throttles
// how many distinct PRs one instruction-ignoring agent — the exact threat
// model this gate exists for — can be refused on, so the shared proxy's
// memory must not follow the refusal count. At its bounds the quarantine
// fails open: the refusal itself still blocks its guarded route; only the
// cross-route hold is not recorded.

// reviewRefusalQuarantineWindow is how long a refused review-thread write
// blocks the agent's other writes to the same PR. A kick's turn is bounded by
// the kick queue's turn timeout (60 minutes by default), so one hour covers
// the rest of the kick that was refused and is intended to expire before the
// next one starts — the timeout is a ceiling, not a minimum gap, so a
// follow-up kick that begins inside the window is still held.
const reviewRefusalQuarantineWindow = time.Hour

// maxReviewQuarantineEntries bounds how many quarantines the map holds at
// once, mirroring maxViolationLog (github_proxy.go): past the cap a new
// refusal records nothing — an entry already held still refreshes — while
// expired entries keep being pruned, so a full map drains on its own.
const maxReviewQuarantineEntries = 1000

// maxReviewQuarantineRepoLen bounds the recorded repo slug. The slug comes
// straight from the request path with no validation, and a real GitHub full
// name is at most 140 characters (owner 39, repo 100, one slash), so a longer
// one is path data no GitHub repo answers to and is not recorded: the map
// holds no key of unbounded length.
const maxReviewQuarantineRepoLen = 255

// quarantinedPRWritePathRe matches a write whose path addresses PR number n
// of a repo directly, under either surface GitHub exposes a PR on: an issue
// comment, a review, a label, a reaction, a title edit. PRs and issues share
// one number space, so a number that names a quarantined PR on the issues
// surface is that PR, never a plain issue.
var quarantinedPRWritePathRe = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/(?:issues|pulls)/(\d+)(?:/|$)`)

// reviewQuarantineKey is one quarantined (agent, PR) pair, case-folded: the
// gate matches agents and GitHub matches repo names without regard to case.
type reviewQuarantineKey struct {
	agent  string
	repo   string
	number int
}

func newReviewQuarantineKey(agent, repo string, number int) reviewQuarantineKey {
	return reviewQuarantineKey{agent: strings.ToLower(agent), repo: strings.ToLower(repo), number: number}
}

// reviewRefusalQuarantine is the in-memory quarantine. Zero value is usable;
// entries expire on their own and are pruned as they are replaced.
type reviewRefusalQuarantine struct {
	mu sync.Mutex
	// until maps a refused (agent, PR) to when its quarantine ends.
	until map[reviewQuarantineKey]time.Time
	// now is the clock; nil is time.Now.
	now func() time.Time
}

func (q *reviewRefusalQuarantine) clock() time.Time {
	if q.now != nil {
		return q.now()
	}
	return time.Now()
}

// record quarantines repo#number for agent until the window ends. Nothing the
// gate cannot attribute (no agent, no PR) is recorded, and neither is a slug
// past maxReviewQuarantineRepoLen or an entry past maxReviewQuarantineEntries:
// the quarantine is a hardening hold, not a security boundary, so it fails
// open at its bounds rather than grow without limit.
func (q *reviewRefusalQuarantine) record(agent, repo string, number int) {
	if agent == "" || repo == "" || number <= 0 || len(repo) > maxReviewQuarantineRepoLen {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked()
	if q.until == nil {
		q.until = make(map[reviewQuarantineKey]time.Time)
	}
	// Bounded like maxViolationLog's maps: an entry already held refreshes,
	// a new one is taken only while the map is under the cap.
	key := newReviewQuarantineKey(agent, repo, number)
	if _, exists := q.until[key]; exists || len(q.until) < maxReviewQuarantineEntries {
		q.until[key] = q.clock().Add(reviewRefusalQuarantineWindow)
	}
}

// clear lifts the quarantine for agent on repo#number, when the review-thread
// gate allows that agent there again.
func (q *reviewRefusalQuarantine) clear(agent, repo string, number int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.until, newReviewQuarantineKey(agent, repo, number))
}

// blocked reports whether agent is still quarantined on repo#number. A slug
// past maxReviewQuarantineRepoLen cannot have been recorded, so it is answered
// without touching the map.
func (q *reviewRefusalQuarantine) blocked(agent, repo string, number int) bool {
	if agent == "" || repo == "" || number <= 0 || len(repo) > maxReviewQuarantineRepoLen {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	key := newReviewQuarantineKey(agent, repo, number)
	until, ok := q.until[key]
	if !ok {
		return false
	}
	if q.clock().After(until) {
		delete(q.until, key)
		return false
	}
	return true
}

// pruneLocked drops expired entries so the map tracks only live quarantines;
// called with q.mu held.
func (q *reviewRefusalQuarantine) pruneLocked() {
	now := q.clock()
	for k, until := range q.until {
		if now.After(until) {
			delete(q.until, k)
		}
	}
}

// reviewQuarantineRefusalText is the agent-facing 403 body for a write the
// quarantine blocks. It ends with the gate refusal's shared directive tail
// (reviewRefusalDirectiveTail) and broadens the middle directive from "as an
// issue comment instead" to "anywhere else" — the quarantine holds every
// other route — so an agent policy keying on the directives reads the same
// instruction.
func reviewQuarantineRefusalText(repo string, number int) string {
	return fmt.Sprintf("review-thread quarantine: a review-thread write on %s#%d was refused within the last %s, so every other write to that PR is refused too — this is the other route that refusal told you not to take. Do NOT retry, do NOT post the reply anywhere else%s", repo, number, reviewRefusalQuarantineWindow, reviewRefusalDirectiveTail)
}

// quarantinedPRWriteRefusal refuses an agent's write to a PR the
// review-thread gate refused that agent a write on within the quarantine
// window (#27102). It runs only after the review-thread gate itself allowed
// or ignored the request, so a guarded route never sees it, and only for
// write methods: reads of a quarantined PR keep flowing.
func (p *GitHubProxy) quarantinedPRWriteRefusal(req *http.Request, agentName string) reviewThreadVerdict {
	if agentName == "" || !writeMethods[req.Method] {
		return reviewThreadVerdict{}
	}
	m := quarantinedPRWritePathRe.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return reviewThreadVerdict{}
	}
	repo, number := m[1], reviewPathNumber(m[2])
	if number <= 0 || !p.reviewQuarantine.blocked(agentName, repo, number) {
		return reviewThreadVerdict{}
	}
	return reviewThreadVerdict{reason: reviewQuarantineRefusalText(repo, number), refused: true}
}

// reviewPathNumber parses a PR number from a guarded path; "" and junk are 0.
func reviewPathNumber(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
