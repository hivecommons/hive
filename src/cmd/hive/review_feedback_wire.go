package main

import (
	"context"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/reviewfeedback"
	"github.com/hivecommons/hive/pkg/reviewrules"
)

// Review-feedback response sweep (hivecommons/hive#19027). A person's review
// on a PR the hive's own agent opened (an inline comment, a COMMENTED or
// CHANGES_REQUESTED review, a conversation comment addressed to the hive)
// kicks that agent to verify the claim and push a revision or reply with
// evidence. It does not depend on draft state, the ready-for-review hold, the
// repo lane, or a CHANGES_REQUESTED verdict, and it polls, so hives without
// webhooks see feedback too. Ownership comes from the audit trail's
// agent_pr_created entries, the same source the red-PR reaper uses, so it
// reaches remote-lane repos the governor does not enumerate.

const (
	// reviewFeedbackRefreshInterval is how often the sweep runs.
	reviewFeedbackRefreshInterval = 5 * time.Minute
	// reviewFeedbackMaxPRsPerPass bounds the PRs read per pass; the cursor
	// rotates so every PR is reached over successive passes.
	reviewFeedbackMaxPRsPerPass = 25
)

var (
	reviewFeedbackLastRun time.Time
	reviewFeedbackCursor  int
	// reviewFeedbackStore is shared by the sweep and the proxy's refused-reply
	// hook (#19096), which run on different goroutines; open it through
	// openReviewFeedbackStore.
	reviewFeedbackStore   *reviewfeedback.Store
	reviewRuleStore       *reviewrules.Store
	reviewFeedbackStoreMu sync.Mutex
)

// openReviewFeedbackStore opens the sweep's state once and returns it.
func openReviewFeedbackStore(logger *slog.Logger) *reviewfeedback.Store {
	reviewFeedbackStoreMu.Lock()
	defer reviewFeedbackStoreMu.Unlock()
	if reviewFeedbackStore == nil {
		st, err := reviewfeedback.Open(reviewfeedback.Dir())
		if err != nil {
			logger.Warn("review feedback: state unreadable or not writable; handled ids kept in memory only", "dir", reviewfeedback.Dir(), "error", err)
		}
		reviewFeedbackStore = st
	}
	return reviewFeedbackStore
}

// reviewThreadOwnersTTL bounds how long the audit-trail PR ownership map the
// proxy's review-thread gate reads is reused before it is read again.
const reviewThreadOwnersTTL = time.Minute

// reviewThreadOwners caches auditPRAgents for the proxy gate, which is asked
// per request: reading the audit log on every reply would be wasteful, and a
// PR opened a minute ago is not yet being reviewed.
type reviewThreadOwners struct {
	mu     sync.Mutex
	at     time.Time
	owners map[string]string
	org    func() string
	load   func(org string, since time.Time) map[string]string
	now    func() time.Time
	// record, when set, keeps every PR the window held so a relay-opened PR
	// stays the hive's after it ages out of the audit window (#20638).
	record *relayOpenedRecord
}

// owner returns the agent that opened repo#number, from the same audit-trail
// source the sweep uses (agent_pr_created within auditPRAttributionWindow),
// then from the durable record for a PR older than the window.
func (o *reviewThreadOwners) owner(repo string, number int) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	if o.owners == nil && o.record != nil {
		org := o.org()
		o.record.backfill(func(since time.Time) map[string]string { return o.load(org, since) })
	}
	if o.owners == nil || now.Sub(o.at) >= reviewThreadOwnersTTL {
		o.owners = o.load(o.org(), now.Add(-auditPRAttributionWindow))
		o.at = now
		o.record.remember(o.owners)
	}
	key := reviewfeedback.Key(repo, number)
	if agent, ok := o.owners[key]; ok && agent != "" {
		return agent, true
	}
	for k, agent := range o.owners {
		if agent != "" && strings.EqualFold(k, key) {
			return agent, true
		}
	}
	return o.record.owner(key)
}

// newRelayOpenedPRLookup is the relay's record of the PRs it opened for a
// lane (audit trail agent_pr_created, reused and duplicate rows excluded,
// kept past the audit window by the durable record), cached like the proxy's
// OwnPR seam. The person's-PR base gate (#20634) reads it.
func newRelayOpenedPRLookup(org func() string) github.RelayOpenedPRLookup {
	owners := &reviewThreadOwners{
		org: org,
		load: func(org string, since time.Time) map[string]string {
			return auditPRAgentsOpened(org, since, "")
		},
		now:    time.Now,
		record: sharedRelayOpenedRecord(),
	}
	return relayOpenedFromOwners(owners)
}

// relayOpenedFromOwners adapts the audit-trail owner cache to the relay's
// opened-PR lookup: any agent on record means the relay opened the PR.
func relayOpenedFromOwners(owners *reviewThreadOwners) github.RelayOpenedPRLookup {
	return func(repo string, number int) bool {
		_, ok := owners.owner(repo, number)
		return ok
	}
}

// newReviewThreadGuard builds the proxy's review-thread gate seams (#19096):
// PR ownership from the audit trail, the hive's App bot login, and the hook
// that keeps a refused reply for the sweep's needs-human note.
func newReviewThreadGuard(org func() string, botLogin func() string, logger *slog.Logger) proxy.ReviewThreadGuard {
	owners := &reviewThreadOwners{
		org: org,
		load: func(org string, since time.Time) map[string]string {
			return auditPRAgentsOpened(org, since, "")
		},
		now:    time.Now,
		record: sharedRelayOpenedRecord(),
	}
	return proxy.ReviewThreadGuard{
		OwnPR: owners.owner,
		HiveLogins: func() []string {
			if l := strings.TrimSpace(botLogin()); l != "" {
				return []string{l}
			}
			return nil
		},
		// The agent the review-feedback sweep handed this PR's review to may
		// answer its threads too, while the kick is current, even when another
		// agent opened the PR (hivecommons/hive#22880).
		RoutedPR: func(repo string, number int) (string, bool) {
			return openReviewFeedbackStore(logger).RoutedAgentFor(repo, number, time.Now(), reviewfeedback.RoutedReplyWindow)
		},
		OnRefused: func(r proxy.ReviewWriteRefusal) {
			recordRefusedReviewReply(openReviewFeedbackStore(logger), owners.owner, r, logger)
		},
	}
}

// recordRefusedReviewReply keeps a reply the proxy refused, or answered with
// a retryable 503 (Transient), for the sweep's needs-human note. A transient
// one names no PR: it is filed under the PR whose kick routed the comment it
// answers, when the replying agent opened that PR or that kick went to it,
// and dropped otherwise.
func recordRefusedReviewReply(store *reviewfeedback.Store, owner func(repo string, number int) (string, bool), r proxy.ReviewWriteRefusal, logger *slog.Logger) {
	if r.Number == 0 {
		n, ok := 0, false
		if r.InReplyTo != "" {
			n, ok = store.PRForComment(r.Repo, string(github.PRCommentInline)+":"+r.InReplyTo)
		}
		if ok {
			agent, owned := owner(r.Repo, n)
			routed, current := store.RoutedAgentFor(r.Repo, n, r.At, reviewfeedback.RoutedReplyWindow)
			ok = owned && (strings.EqualFold(agent, r.Agent) || (current && strings.EqualFold(routed, r.Agent)))
		}
		if !ok {
			logger.Warn("review feedback: reply not kept: no routed PR of the agent's holds the comment it answers", "repo", r.Repo, "agent", r.Agent, "in_reply_to", r.InReplyTo, "transient", r.Transient)
			return
		}
		r.Number = n
	}
	key := reviewfeedback.Key(r.Repo, r.Number)
	// The draft is quoted in a public needs-human note, so it is redacted
	// before it is stored: a credential-bearing draft never reaches the
	// store or the note (GHSA-5jfc-9x64-jv63).
	err := store.RecordBlockedReply(key, reviewfeedback.ReplyDraft{InReplyTo: r.InReplyTo, Body: reviewfeedback.RedactReplyBody(r.Body, r.Reason), Agent: r.Agent, At: r.At, Reason: r.Reason, Transient: r.Transient})
	if err != nil {
		logger.Warn("review feedback: refused reply not kept for the needs-human note", "repo", r.Repo, "pr", r.Number, "agent", r.Agent, "error", err)
		return
	}
	logger.Info("review feedback: reply refused by the proxy, kept for a person", "repo", r.Repo, "pr", r.Number, "agent", r.Agent, "in_reply_to", r.InReplyTo, "refusal_reason", reviewfeedback.RefusalReason(r.Reason), "transient", r.Transient)
}

// reviewFeedbackOwners maps each PR the sweep reads ("owner/repo#n") to the
// agent its feedback is routed to. The PR set is every agent_pr_created row
// in the window, reuses included, but where opener (the review-thread gate's
// own ownership lookup) credits an agent with opening the PR, that agent is
// the owner. The gate lets only the opener reply in a review thread, so
// routing to an agent whose relay request merely reused the PR got every
// drafted reply refused and handed to a person
// (Danathar/zfs-kinoite-complex#678).
func reviewFeedbackOwners(org string, since time.Time, auditPath string, opener func(repo string, number int) (string, bool)) map[string]string {
	owners := auditPRAgents(org, since, auditPath)
	if opener == nil {
		return owners
	}
	for key := range owners {
		repo, number, ok := parseReviewFeedbackKey(key)
		if !ok {
			continue
		}
		if agent, ok := opener(repo, number); ok && agent != "" {
			owners[key] = agent
		}
	}
	return owners
}

// reviewFeedbackSource is the GitHub surface the sweep needs.
type reviewFeedbackSource interface {
	FetchPRFeedback(ctx context.Context, repo string, number int) (github.PRFeedback, error)
	CreateIssueComment(ctx context.Context, repo string, number int, body string) error
	IssueCommentPosted(ctx context.Context, repo string, number int, body string) (bool, error)
}

// reviewFeedbackRoute says where a PR's feedback goes.
type reviewFeedbackRoute struct {
	// Agent is the agent to kick, "" when none can be.
	Agent string
	// Paused means the owner is paused and stays so: skip quietly.
	Paused bool
	// Reason is shown when Agent is empty and the owner is not paused.
	Reason string
}

type reviewFeedbackSweep struct {
	Source       reviewFeedbackSource
	Store        *reviewfeedback.Store
	Owners       map[string]string // "owner/repo#n" -> authoring agent
	Kicker       fixKicker
	Route        func(owner string) reviewFeedbackRoute
	WritingGuide string
	Limits       reviewfeedback.Limits
	// Retry re-routes feedback a kicked agent left stranded (#19320).
	Retry  reviewfeedback.RetryPolicy
	MaxPRs int
	Cursor int
	Now    time.Time
	Logger *slog.Logger
	// Rules captures reviewer-stated rules into the hive's knowledge
	// (hivecommons/hive#19046). Nil turns capture off; the sweep is
	// otherwise unchanged.
	Rules *reviewrules.Store
	// Lane maps the authoring agent to the base lane its rules apply to.
	Lane func(owner string) string
	// Managed says whether the hive manages a repo (owner/name).
	Managed func(repo string) bool
	// Rerequests remembers the (PR, reviewer, head) re-requests this
	// process already made, on top of the marker the note leaves on the PR
	// (hivecommons/hive#19538). Nil keeps only the marker.
	Rerequests *reviewRerequestMemory
	// ReReviews are the enumerated PRs that wait on a person's re-review
	// (hivecommons/hive#26470), by lower-cased "owner/repo#n".
	ReReviews map[string]reReviewWaiting
}

// reReviewWaiting is one enumerated PR whose standing change requests are all
// on older commits than its green head.
type reReviewWaiting struct {
	Head  string
	Waits []github.ReReviewWait
}

// reReviewsWaiting indexes the enumerated PRs that wait on a re-review. A
// request the hive recorded against the head (carried over a merge of the
// base, or given with /hive decision) still asks for a change, so that PR is
// left out, as is a reviewer whose review is already requested again.
func reReviewsWaiting(org string, actionable *github.ActionableResult, store review.HumanChangeRequestStore) map[string]reReviewWaiting {
	if actionable == nil {
		return nil
	}
	out := map[string]reReviewWaiting{}
	for _, pr := range actionable.PRs.Items {
		waits := pr.ReReviewWaits()
		if len(waits) == 0 {
			continue
		}
		repo := pr.Repo
		if !strings.Contains(repo, "/") {
			repo = org + "/" + repo
		}
		if review.HumanChangeRequestFor(store, repo, pr.Number, pr.HeadSHA) != nil {
			continue
		}
		waits = slices.DeleteFunc(waits, func(w github.ReReviewWait) bool {
			return slices.ContainsFunc(pr.RequestedReviewers, func(login string) bool { return strings.EqualFold(login, w.Reviewer) })
		})
		if len(waits) > 0 {
			out[strings.ToLower(reviewfeedback.Key(repo, pr.Number))] = reReviewWaiting{Head: pr.HeadSHA, Waits: waits}
		}
	}
	return out
}

// reviewRerequester is the write the sweep needs to re-request a reviewer
// whose change request the hive addressed. A source without it skips the
// step.
type reviewRerequester interface {
	RerequestReview(ctx context.Context, repo string, number int, reviewer, head string) error
}

// staleApprovalRerequester is the write the sweep needs to re-request a
// reviewer whose approval predates the head (hivecommons/hive#22901). A
// source without it skips the step.
type staleApprovalRerequester interface {
	RerequestStaleApproval(ctx context.Context, repo string, number int, reviewer, head string) error
}

// reviewRerequestMemory is the set of (PR, reviewer, head) keys the sweep
// already re-requested in this process.
type reviewRerequestMemory struct {
	mu   sync.Mutex
	seen map[string]bool
}

// reviewRerequestMemoryCap bounds the in-process memory; it is reset when
// full, after which the on-PR marker still prevents a repeat.
const reviewRerequestMemoryCap = 4096

func reviewRerequestKey(repo string, number int, reviewer, head string) string {
	return strings.ToLower(reviewfeedback.Key(repo, number) + "|" + strings.TrimSpace(reviewer) + "|" + strings.TrimSpace(head))
}

func (m *reviewRerequestMemory) has(key string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seen[key]
}

func (m *reviewRerequestMemory) add(key string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil || len(m.seen) >= reviewRerequestMemoryCap {
		m.seen = map[string]bool{}
	}
	m.seen[key] = true
}

// reviewRerequests is the process-wide memory the eval-tick sweep uses.
var reviewRerequests = &reviewRerequestMemory{}

// rerequestAddressedReviews re-requests the review of each person whose
// standing CHANGES_REQUESTED review the hive has fully addressed
// (github.AddressedChangeRequests), once per (reviewer, head), and posts one
// short note listing what changed. A failed re-request is retried on the
// next pass; the note's marker is what makes the step once per head across
// restarts. The human review is never dismissed.
func (s reviewFeedbackSweep) rerequestAddressedReviews(ctx context.Context, repo string, number int, fb github.PRFeedback, res *reviewFeedbackResult) {
	head := strings.TrimSpace(fb.HeadSHA)
	if head == "" || len(fb.AddressedChangeRequests) == 0 {
		return
	}
	rr, ok := s.Source.(reviewRerequester)
	if !ok {
		return
	}
	for _, acr := range fb.AddressedChangeRequests {
		key := reviewRerequestKey(repo, number, acr.Reviewer, head)
		if acr.Rerequested || s.Rerequests.has(key) {
			continue
		}
		if err := rr.RerequestReview(ctx, repo, number, acr.Reviewer, head); err != nil {
			res.Errors++
			s.Logger.Warn("review feedback: could not re-request an addressed reviewer, retrying next pass", "repo", repo, "pr", number, "reviewer", acr.Reviewer, "head", head, "error", err)
			continue
		}
		if err := s.Source.CreateIssueComment(ctx, repo, number, github.ReviewRerequestedNote(acr, head)); err != nil { // writeback:solicited the reviewer's own change request on this hive-authored PR, now addressed
			s.Logger.Warn("review feedback: re-requested an addressed reviewer but the note was not posted, retrying next pass", "repo", repo, "pr", number, "reviewer", acr.Reviewer, "head", head, "error", err)
			continue
		}
		s.Rerequests.add(key)
		res.Rerequested++
		s.Logger.Info("review feedback: change request addressed, reviewer re-requested", "repo", repo, "pr", number, "reviewer", acr.Reviewer, "head", head, "review", acr.ReviewID, "points", len(acr.Points))
	}
}

// rerequestStaleApprovals re-requests the review of each person whose
// approval predates the head (github.StaleApprovals: a review on an earlier
// commit, or an lgtm a later push took away), once per (reviewer, head), and
// posts one short note saying so (hivecommons/hive#22901). A push after
// approval otherwise could leave the PR stripped of Prow's lgtm and stalled
// with nobody told. The hive never approves or re-labels on a person's behalf.
func (s reviewFeedbackSweep) rerequestStaleApprovals(ctx context.Context, repo string, number int, fb github.PRFeedback, res *reviewFeedbackResult) {
	head := strings.TrimSpace(fb.HeadSHA)
	if head == "" || len(fb.StaleApprovals) == 0 {
		return
	}
	rr, ok := s.Source.(staleApprovalRerequester)
	if !ok {
		return
	}
	for _, sa := range fb.StaleApprovals {
		key := reviewRerequestKey(repo, number, sa.Reviewer, head)
		if sa.Rerequested || s.Rerequests.has(key) {
			continue
		}
		if err := rr.RerequestStaleApproval(ctx, repo, number, sa.Reviewer, head); err != nil {
			res.Errors++
			s.Logger.Warn("review feedback: could not re-request a stale approver, retrying next pass", "repo", repo, "pr", number, "reviewer", sa.Reviewer, "head", head, "error", err)
			continue
		}
		if err := s.Source.CreateIssueComment(ctx, repo, number, github.StaleApprovalNote(sa, head)); err != nil { // writeback:solicited the reviewer's own approval on this hive-authored PR, now stale on a new head
			s.Logger.Warn("review feedback: re-requested a stale approver but the note was not posted, retrying next pass", "repo", repo, "pr", number, "reviewer", sa.Reviewer, "head", head, "error", err)
			continue
		}
		s.Rerequests.add(key)
		res.Rerequested++
		s.Logger.Info("review feedback: approval predates the head, reviewer re-requested", "repo", repo, "pr", number, "reviewer", sa.Reviewer, "head", head, "via", sa.Via, "approved", sa.ApprovedSHA, "review", sa.ReviewID)
	}
}

// rerequestOutdatedRequests re-requests the review of each person whose change
// request is on an older commit than the green head (s.ReReviews), once per
// (reviewer, head), and posts one short note saying so
// (hivecommons/hive#26470). It runs after rerequestAddressedReviews, whose
// note says more when the hive answered every point. The enumeration behind
// s.ReReviews may be older than fb, so a head that moved since is left for a
// later pass.
func (s reviewFeedbackSweep) rerequestOutdatedRequests(ctx context.Context, repo string, number int, fb github.PRFeedback, res *reviewFeedbackResult) {
	head := strings.TrimSpace(fb.HeadSHA)
	waiting, ok := s.ReReviews[strings.ToLower(reviewfeedback.Key(repo, number))]
	if !ok || head == "" || !strings.EqualFold(head, waiting.Head) {
		return
	}
	rr, ok := s.Source.(reviewRerequester)
	if !ok {
		return
	}
	for _, w := range waiting.Waits {
		key := reviewRerequestKey(repo, number, w.Reviewer, head)
		addressed := slices.ContainsFunc(fb.AddressedChangeRequests, func(acr github.AddressedChangeRequest) bool { return strings.EqualFold(acr.Reviewer, w.Reviewer) })
		if addressed || fb.RerequestedMarkers[strings.ToLower(w.Reviewer+"@"+head)] || s.Rerequests.has(key) {
			continue
		}
		if err := rr.RerequestReview(ctx, repo, number, w.Reviewer, head); err != nil {
			res.Errors++
			s.Logger.Warn("review feedback: could not re-request the reviewer of an outdated change request, retrying next pass", "repo", repo, "pr", number, "reviewer", w.Reviewer, "head", head, "error", err)
			continue
		}
		if err := s.Source.CreateIssueComment(ctx, repo, number, github.ReReviewWaitNote(w, head)); err != nil { // writeback:solicited the reviewer's own change request on this hive-authored PR, now on an older commit
			s.Logger.Warn("review feedback: re-requested the reviewer of an outdated change request but the note was not posted", "repo", repo, "pr", number, "reviewer", w.Reviewer, "head", head, "error", err)
			continue
		}
		s.Rerequests.add(key)
		res.Rerequested++
		s.Logger.Info("review feedback: change request is on an older commit, reviewer re-requested", "repo", repo, "pr", number, "reviewer", w.Reviewer, "head", head, "requested_on", w.Commit)
	}
}

// reviewFeedbackResult counts one pass, for tests and the summary line.
type reviewFeedbackResult struct {
	Checked, Kicked, Debounced, CapReached, NeedsHuman, Errors int
	RulesCaptured, RulesQueued, RulesMerged                    int
	ReplyMissingRules                                          int
	Retried, Stranded                                          int
	Rerequested                                                int
	NextCursor                                                 int
}

func (s reviewFeedbackSweep) run(ctx context.Context, parse func(key string) (repo string, number int, ok bool)) reviewFeedbackResult {
	s.Limits = s.Limits.Normalized()
	keys := make([]string, 0, len(s.Owners))
	for k := range s.Owners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var res reviewFeedbackResult
	if len(keys) == 0 {
		return res
	}
	start := s.Cursor % len(keys)
	n := s.MaxPRs
	if n <= 0 || n > len(keys) {
		n = len(keys)
	}
	res.NextCursor = (start + n) % len(keys)
	busyAgents := map[string]error{}
	for i := 0; i < n; i++ {
		key := keys[(start+i)%len(keys)]
		repo, number, ok := parse(key)
		if !ok {
			continue
		}
		route := s.Route(redPRFixOwner(s.Owners[key]))
		if route.Paused {
			continue // paused agents stay paused
		}
		fb, err := s.Source.FetchPRFeedback(ctx, repo, number)
		res.Checked++
		if err != nil {
			res.Errors++
			s.Logger.Warn("review feedback: fetch failed, PR skipped this pass", "repo", repo, "pr", number, "error", err)
			continue
		}
		if !fb.Open() {
			continue
		}
		s.rerequestAddressedReviews(ctx, repo, number, fb, &res)
		s.rerequestOutdatedRequests(ctx, repo, number, fb, &res)
		s.rerequestStaleApprovals(ctx, repo, number, fb, &res)
		s.answerCommandRequests(ctx, repo, number, fb.CommandRequests)
		if s.Rules != nil {
			s.applyRuleReplies(repo, number, fb.HiveReplies)
			s.postRuleNotices(ctx, repo, number)
			s.checkRuleReply(ctx, key, repo, number, fb.AgentReplies, &res)
			s.captureRules(ctx, repo, number, redPRFixOwner(s.Owners[key]), fb.RuleCandidates, &res)
		}
		// Replies the agent drafted but the proxy refused (#19096): hand them
		// to a person instead of letting them vanish, saying why they were
		// refused.
		if drafts := s.Store.BlockedDraftsDue(key, s.Now, s.Limits.Window); len(drafts) > 0 {
			s.needsHuman(ctx, key, repo, number, reviewfeedback.RefusedReplyReason(drafts), nil, drafts, &res)
		}
		// A kick whose agent neither pushed nor replied is re-routed, then
		// handed to a person (#19320).
		sc, err := s.Store.CheckStranded(key, fb.HeadSHA, fb.HeadCommittedAt, fb.LastHiveReplyAt, fb.Items, s.Now, s.Retry)
		if err != nil {
			s.Logger.Warn("review feedback: could not persist the stranded-feedback check", "repo", repo, "pr", number, "error", err)
		}
		switch sc.Verdict {
		case reviewfeedback.StrandedRetry:
			res.Retried++
			s.Logger.Info("review feedback: last kick ended with no push and no reply, routing again", "repo", repo, "pr", number,
				"comments", len(sc.IDs), "retry", sc.Retries+1, "max_retries", s.Retry.MaxRetries)
		case reviewfeedback.StrandedExhausted:
			res.Stranded++
			if err != nil {
				continue
			}
		}
		d := s.Store.Plan(key, fb.Items, s.Now, s.Limits)
		handoffPending, err := s.retryStrandedHandoff(ctx, key, repo, number, fb, sc.Verdict == reviewfeedback.StrandedExhausted, &res)
		if err != nil {
			s.Logger.Warn("review feedback: could not persist stranded-feedback hand-off", "repo", repo, "pr", number, "error", err)
			continue
		}
		switch d.Verdict {
		case reviewfeedback.VerdictDebounce:
			res.Debounced++
			s.Logger.Debug("review feedback: burst still arriving, waiting to coalesce", "repo", repo, "pr", number, "comments", len(d.Items))
		case reviewfeedback.VerdictCapReached:
			res.CapReached++
			if !handoffPending {
				s.needsHuman(ctx, key, repo, number, "it has been routed to its agent "+strconv.Itoa(s.Limits.WindowCap)+" times in "+s.Limits.Window.String()+"; further feedback is waiting, and a new comment from a person resets this", d.Items, nil, &res)
			}
		case reviewfeedback.VerdictKick:
			recorded := s.recordedRules(repo, number, d.Items)
			if route.Agent == "" {
				if !handoffPending {
					s.needsHuman(ctx, key, repo, number, route.Reason, d.Items, nil, &res)
				}
				continue
			}
			if busyErr, busy := busyAgents[route.Agent]; busy {
				logSweepKickUndeliverable(ctx, s.Logger, "review feedback: kick undeliverable, retrying next pass", repo, number, route.Agent, busyErr)
				continue
			}
			prov := reviewfeedback.Authorship(route.Agent, fb.AuthorLogin, fb.Body)
			brief := reviewfeedback.BuildBriefWithRules(repo, number, fb.HeadRef, s.WritingGuide, prov, d.Items, recorded, s.Rules != nil)
			if err := s.Kicker.Kick(route.Agent, brief); err != nil {
				if isKickBackpressureErr(err) {
					busyAgents[route.Agent] = err
				}
				logSweepKickUndeliverable(ctx, s.Logger, "review feedback: kick undeliverable, retrying next pass", repo, number, route.Agent, err)
				continue
			}
			if err := s.Store.RecordKickRouted(key, d.Items, fb.HeadSHA, route.Agent, s.Now); err != nil {
				s.Logger.Warn("review feedback: could not persist handled ids; a later pass may re-kick", "repo", repo, "pr", number, "error", err)
			}
			if len(recorded) > 0 {
				ids := make([]string, 0, len(recorded))
				for _, r := range recorded {
					ids = append(ids, r.ID)
				}
				if err := s.Store.RecordPendingReply(key, ids, s.Now); err != nil {
					s.Logger.Warn("review feedback: could not persist the pending reply check", "repo", repo, "pr", number, "error", err)
				}
			}
			res.Kicked++
			for _, it := range d.Items {
				s.Logger.Info("review feedback: agent kicked to respond", "repo", repo, "pr", number, "agent", route.Agent,
					"comment", it.ID, "thread", it.ThreadID, "author", it.Author, "draft", fb.Draft, "source", fb.Source)
			}
		}
	}
	return res
}

// answerCommandRequests replies once to each plain-words request for a
// workflow command that the hive does not run itself, naming the exact
// command (hivecommons/hive#20978). The reply carries the handled marker, so
// the request is not answered again and never reaches an agent. A request
// from someone who may run the command is handed off by the dispatch pass.
func (s reviewFeedbackSweep) answerCommandRequests(ctx context.Context, repo string, number int, reqs []github.WorkflowCommandRequest) {
	for _, r := range reqs {
		body := r.HintReply()
		if body == "" {
			continue
		}
		if err := s.Source.CreateIssueComment(ctx, repo, number, body); err != nil { // writeback:solicited a person asked the hive for a workflow command in words
			s.Logger.Warn("review feedback: command hint not posted, retrying next pass", "repo", repo, "pr", number, "comment", r.Item.ID, "error", err)
			continue
		}
		s.Logger.Info("review feedback: answered a workflow command request with the exact command", "repo", repo, "pr", number, "comment", r.Item.ID, "author", r.Item.Author, "commands", len(r.Commands))
	}
}

// retryStrandedHandoff retries a persisted note independently of agent kicks.
// Its result also defers generic needs-human notes while a handoff is pending.
func (s reviewFeedbackSweep) retryStrandedHandoff(ctx context.Context, key, repo string, number int, fb github.PRFeedback, countedStranded bool, res *reviewFeedbackResult) (bool, error) {
	for {
		note, obsolete, err := s.Store.NextStrandedHandoff(key, fb, s.Now, s.Retry)
		if err != nil || note == nil {
			return false, err
		}
		if !obsolete {
			if note.Ready && fb.HeadSHA != "" {
				if !countedStranded {
					res.Stranded++
				}
				s.postNeedsHuman(ctx, key, repo, number, note.ReasonText(), len(note.IDs), nil, note.Body, res)
			}
			return true, nil
		}
		// The original POST may have succeeded despite returning an error.
		// Check before dropping its body and considering another note.
		if note.Ready {
			posted, err := s.Source.IssueCommentPosted(ctx, repo, number, note.Body)
			if err != nil {
				s.Logger.Warn("review feedback: could not check the obsolete hand-off", "repo", repo, "pr", number, "error", err)
				return true, nil
			}
			if posted {
				_, err := s.Store.MarkNeedsHuman(key, s.Now)
				return true, err
			}
		}
		if err := s.Store.DiscardStrandedHandoff(key, s.Now); err != nil {
			return true, err
		}
	}
}

// needsHuman posts the needs-human note: once per PR when feedback cannot be
// routed, or with drafts set, the replies the agent drafted but could not
// post (#19096), at most once per Limits.Window (BlockedDraftsDue).
func (s reviewFeedbackSweep) needsHuman(ctx context.Context, key, repo string, number int, reason string, items []github.FeedbackItem, drafts []reviewfeedback.ReplyDraft, res *reviewFeedbackResult) {
	s.postNeedsHuman(ctx, key, repo, number, reason, len(items), drafts, reviewfeedback.NeedsHumanNote(reason, items, drafts), res)
}

func (s reviewFeedbackSweep) postNeedsHuman(ctx context.Context, key, repo string, number int, reason string, numItems int, drafts []reviewfeedback.ReplyDraft, body string, res *reviewFeedbackResult) {
	if len(drafts) == 0 && s.Store.NeedsHumanNoted(key) {
		return
	}
	attrs := []any{"repo", repo, "pr", number, "reason", reason, "comments", numItems, "drafted_replies", len(drafts)}
	if refusals := reviewfeedback.RefusalReasons(drafts); len(refusals) > 0 {
		attrs = append(attrs, "refusal_reason", strings.Join(refusals, "; "))
	}
	s.Logger.Warn("review feedback: cannot route to an agent, asking a person", attrs...)
	if err := s.Source.CreateIssueComment(ctx, repo, number, body); err != nil { // writeback:solicited a person's review feedback on this hive-authored PR
		s.Logger.Warn("review feedback: needs-human note not posted", "repo", repo, "pr", number, "error", err)
		return
	}
	if len(drafts) > 0 {
		if err := s.Store.MarkBlockedNoted(key, drafts, s.Now); err != nil {
			s.Logger.Warn("review feedback: could not persist drafted-replies hand-off", "repo", repo, "pr", number, "error", err)
		}
	} else if _, err := s.Store.MarkNeedsHuman(key, s.Now); err != nil {
		s.Logger.Warn("review feedback: could not persist needs-human flag", "repo", repo, "pr", number, "error", err)
	}
	res.NeedsHuman++
}

// captureRules is the deterministic half of rule capture (#19046): every human
// comment on the PR that states a rule is written to the hive's knowledge store
// whether or not the agent later records it, idempotently per comment. It reads
// its own candidate set (#19136), not the routed burst, so a comment that was
// already handled, sits in a resolved thread, or does not address the hive is
// still classified. Each comment is classified once: the rule index keeps the
// evaluated ids, so the first pass over an index without them is a one-time
// backfill and later passes read only new comments. A comment newer than the
// debounce may still be edited and waits for a later pass.
func (s reviewFeedbackSweep) captureRules(ctx context.Context, repo string, number int, owner string, candidates []github.FeedbackItem, res *reviewFeedbackResult) {
	if s.Rules == nil {
		return
	}
	lane := owner
	if s.Lane != nil {
		lane = s.Lane(owner)
	}
	managed := s.Managed != nil && s.Managed(repo)
	var evaluated []string
	for _, it := range candidates {
		if s.Now.Sub(it.CreatedAt) < s.Limits.Debounce || s.Rules.Evaluated(repo, number, it.ID) {
			continue
		}
		c := reviewrules.Comment{Repo: repo, PR: number, CommentID: it.ID, URL: it.URL, Reviewer: it.Author,
			Association: it.AuthorAssociation, Body: it.Body, At: it.CreatedAt, Lane: lane, ManagedRepo: managed}
		if err := s.Rules.Remember(c, s.Now); err != nil {
			s.Logger.Warn("review feedback: could not remember the comment for rule evidence", "repo", repo, "pr", number, "comment", it.ID, "error", err)
		}
		r := s.Rules.CaptureComment(c, s.Now)
		if r.Outcome != reviewrules.OutcomeRefused {
			evaluated = append(evaluated, it.ID) // a refused rule is tried again on a later pass
		}
		switch r.Outcome {
		case reviewrules.OutcomeNotRule:
			continue
		case reviewrules.OutcomeRefused:
			s.Logger.Warn("review feedback: rule not recorded", "repo", repo, "pr", number, "comment", it.ID, "reviewer", it.Author, "signals", r.Signals, "error", r.Err)
			continue
		case reviewrules.OutcomeCaptured:
			res.RulesCaptured++
		case reviewrules.OutcomeQueued:
			res.RulesQueued++
		case reviewrules.OutcomeMerged:
			res.RulesMerged++
		}
		if r.Outcome != reviewrules.OutcomeDuplicate {
			s.Logger.Info("review feedback: reviewer-stated rule recorded in the hive's knowledge", "repo", repo, "pr", number, "comment", it.ID,
				"reviewer", it.Author, "association", it.AuthorAssociation, "outcome", string(r.Outcome), "rule", r.Rule.ID, "scope", string(r.Rule.Scope),
				"applies_to", r.Rule.AppliesTo, "signals", r.Signals)
		}
	}
	if err := s.Rules.MarkEvaluated(repo, number, evaluated, s.Now); err != nil {
		s.Logger.Warn("review feedback: could not persist the evaluated comment ids; a later pass reads them again", "repo", repo, "pr", number, "error", err)
	}
	s.postRuleNotices(ctx, repo, number)
}

// recordedRules returns the live rules the routed comments were captured as,
// for the agent's brief, whichever pass captured them.
func (s reviewFeedbackSweep) recordedRules(repo string, number int, items []github.FeedbackItem) []reviewfeedback.RecordedRule {
	if s.Rules == nil {
		return nil
	}
	var recorded []reviewfeedback.RecordedRule
	for _, it := range items {
		r := s.Rules.RuleForComment(repo, number, it.ID)
		if r == nil || (r.Status != reviewrules.StatusActive && r.Status != reviewrules.StatusPending) {
			continue
		}
		recorded = append(recorded, reviewfeedback.RecordedRule{ID: r.ID, Text: r.Text, Applies: r.Describe(),
			Queued: r.Status == reviewrules.StatusPending, SourceURL: it.URL})
	}
	return recorded
}

// checkRuleReply verifies the agent's reply after a kick that carried captured
// rules names each of them. When it does not, the miss is logged and one
// needs-human note is posted; the check is then cleared.
func (s reviewFeedbackSweep) checkRuleReply(ctx context.Context, key, repo string, number int, replies []github.FeedbackMessage, res *reviewFeedbackResult) {
	p, ok := s.Store.PendingReplyFor(key)
	if !ok {
		return
	}
	verdict, missing := reviewfeedback.CheckReply(p, replies, s.Now)
	if verdict == reviewfeedback.ReplyWaiting {
		return
	}
	if verdict == reviewfeedback.ReplyMissing {
		s.Logger.Warn("review feedback: agent reply does not name the captured rules, asking a person", "repo", repo, "pr", number, "rules", missing)
		if err := s.Source.CreateIssueComment(ctx, repo, number, reviewfeedback.ReplyCheckNote(missing)); err != nil { // writeback:solicited a person's review feedback on this hive-authored PR
			s.Logger.Warn("review feedback: reply-check note not posted, retrying next pass", "repo", repo, "pr", number, "error", err)
			return
		}
		res.ReplyMissingRules++
	}
	if err := s.Store.ClearPendingReply(key, s.Now); err != nil {
		s.Logger.Warn("review feedback: could not clear the pending reply check", "repo", repo, "pr", number, "error", err)
	}
}

// applyRuleReplies reads the structured block in the agent's own replies on the
// PR. Each reply is applied once; an entry that does not validate, or does not
// cite a comment the hive saw, is logged and dropped.
func (s reviewFeedbackSweep) applyRuleReplies(repo string, number int, replies []github.FeedbackMessage) {
	for _, rp := range replies {
		applied := s.Rules.ApplyReply(reviewfeedback.Key(repo, number)+":"+rp.ID, rp.Body, s.Managed, s.Now)
		for _, a := range applied {
			if a.Outcome == reviewrules.OutcomeRejected {
				s.Logger.Warn("review feedback: agent rule entry rejected", "repo", repo, "pr", number, "reply", rp.ID, "reason", a.Reason)
				continue
			}
			s.Logger.Info("review feedback: agent rule block applied", "repo", repo, "pr", number, "reply", rp.ID, "outcome", string(a.Outcome), "rule", a.Rule.ID)
		}
	}
}

// postRuleNotices tells reviewers what was captured and posts the one
// needs-human proposal for a rule whose home is another project's repo.
func (s reviewFeedbackSweep) postRuleNotices(ctx context.Context, repo string, number int) {
	if acks := s.Rules.UnackedFor(repo, number); len(acks) > 0 {
		if s.acknowledgeRules(ctx, repo, number, reviewrules.AckComment(acks)) {
			ids := make([]string, 0, len(acks))
			for _, a := range acks {
				ids = append(ids, a.CommentID)
			}
			if err := s.Rules.MarkAcked(repo, number, ids); err != nil {
				s.Logger.Warn("review feedback: could not persist rule acknowledgement", "repo", repo, "pr", number, "error", err)
			}
		}
	}
	for _, r := range s.Rules.HomeProposals() {
		if len(r.Provenance) == 0 || r.Provenance[0].Repo != repo || r.Provenance[0].PR != number {
			continue
		}
		if s.proposeRuleHome(ctx, repo, number, reviewrules.HomeProposalNote(r)) {
			if err := s.Rules.MarkHomeNoted(r.ID); err != nil {
				s.Logger.Warn("review feedback: could not persist rule proposal flag", "rule", r.ID, "error", err)
			}
		}
	}
}

// acknowledgeRules posts the reply that says which rules were recorded.
func (s reviewFeedbackSweep) acknowledgeRules(ctx context.Context, repo string, number int, body string) bool {
	if err := s.Source.CreateIssueComment(ctx, repo, number, body); err != nil { // writeback:solicited a person's review feedback on this hive-authored PR
		s.Logger.Warn("review feedback: rule acknowledgement not posted, retrying next pass", "repo", repo, "pr", number, "error", err)
		return false
	}
	return true
}

// proposeRuleHome posts the one needs-human note carrying the proposed text of
// a rule that belongs in a repo the hive does not manage.
func (s reviewFeedbackSweep) proposeRuleHome(ctx context.Context, repo string, number int, body string) bool {
	if err := s.Source.CreateIssueComment(ctx, repo, number, body); err != nil { // writeback:solicited a person's review feedback on this hive-authored PR
		s.Logger.Warn("review feedback: rule proposal note not posted, retrying next pass", "repo", repo, "pr", number, "error", err)
		return false
	}
	return true
}

// activeRuleStore is the store the sweep captures into: nil while capture is
// switched off, so the sweep runs exactly as without capture.
func activeRuleStore(st *reviewrules.Store, on bool) *reviewrules.Store {
	if !on {
		return nil
	}
	return st
}

// reviewRulesEnabled reports whether rule capture runs: the Settings value
// (review_feedback.rules.enabled) when the owner saved one, else
// HIVE_REVIEW_FEEDBACK_RULES (default on).
func reviewRulesEnabled(cfg *config.Config) bool {
	if set := cfg.ReviewRulesSettingsSnapshot(); set.Enabled != nil {
		return *set.Enabled
	}
	return reviewrules.Enabled()
}

// reviewRulesPolicy merges the owner's saved preferences over the env knobs
// (hivecommons/hive#19135): each preference saved in hive.yaml
// (review_feedback.rules.*) wins; an unsaved one keeps its env value or
// default. The limits (max rules, merge threshold) stay env-only.
func reviewRulesPolicy(cfg *config.Config) (reviewrules.Config, bool) {
	rc := reviewrules.ConfigFromEnv()
	set := cfg.ReviewRulesSettingsSnapshot()
	if len(set.TrustedAssociations) > 0 {
		rc.Trusted = reviewrules.ParseAssociations(strings.Join(set.TrustedAssociations, ","))
	}
	if len(set.ExtraPhrases) > 0 {
		rc.ExtraPhrases = append([]string(nil), set.ExtraPhrases...)
	}
	if len(set.DisabledSignals) > 0 {
		rc.DisabledSignals = map[string]bool{}
		for _, n := range set.DisabledSignals {
			rc.DisabledSignals[strings.ToLower(strings.TrimSpace(n))] = true
		}
	}
	return rc, reviewRulesEnabled(cfg)
}

// parseReviewFeedbackKey splits "owner/repo#n".
func parseReviewFeedbackKey(key string) (string, int, bool) {
	i := strings.LastIndex(key, "#")
	if i <= 0 {
		return "", 0, false
	}
	n := 0
	for _, r := range key[i+1:] {
		if r < '0' || r > '9' {
			return "", 0, false
		}
		n = n*10 + int(r-'0')
	}
	if n <= 0 || !strings.Contains(key[:i], "/") {
		return "", 0, false
	}
	return key[:i], n, true
}

// reviewRetryPolicy is the stranded-feedback retry policy: a value the owner
// saved in Settings (review_feedback.retry.*) wins; an unsaved one keeps its
// env value or the default. An unparsable saved backoff keeps the env/default
// value (the dashboard refuses one on save).
func reviewRetryPolicy(cfg *config.Config) reviewfeedback.RetryPolicy {
	p := reviewfeedback.RetryPolicyFromEnv()
	set := cfg.ReviewRetrySettingsSnapshot()
	if set.MaxRetries != nil {
		p.MaxRetries = *set.MaxRetries
	}
	if d, err := time.ParseDuration(strings.TrimSpace(set.Backoff)); err == nil && d > 0 {
		p.Backoff = d
	}
	return p.Normalized()
}

// sweepReviewFeedback is the eval-tick entry point.
func sweepReviewFeedback(ctx context.Context, cfg *config.Config, client *github.Client, actionable *github.ActionableResult, agentMgr crux.Runtime, logger *slog.Logger) {
	if cfg == nil || client == nil || !reviewfeedback.Enabled() {
		return
	}
	now := time.Now()
	if !reviewFeedbackLastRun.IsZero() && now.Sub(reviewFeedbackLastRun) < reviewFeedbackRefreshInterval {
		return
	}
	reviewFeedbackLastRun = now
	store := openReviewFeedbackStore(logger)
	rulesCfg, rulesOn := reviewRulesPolicy(cfg)
	if reviewRuleStore == nil && rulesOn {
		rs, err := reviewrules.Open(reviewrules.Dir(), reviewrules.VaultDir(), rulesCfg)
		if err != nil {
			logger.Warn("review feedback: rule index unreadable or not writable; rules kept in memory only", "dir", reviewrules.Dir(), "error", err)
		}
		reviewRuleStore = rs
	}
	if reviewRuleStore != nil {
		// Settings changes apply on the next pass, without a restart.
		reviewRuleStore.SetConfig(rulesCfg)
		for _, line := range reviewRuleStore.Reconcile(now) {
			logger.Info("review feedback: rule changed by an operator", "change", line)
		}
	}
	sweep := newReviewFeedbackSweep(cfg, client, agentMgr, store, activeRuleStore(reviewRuleStore, rulesOn), now, logger,
		reviewFeedbackAudit{record: sharedRelayOpenedRecord()})
	sweep.ReReviews = reReviewsWaiting(cfg.Project.Org, actionable, review.DefaultHumanChangeRequests())
	res := sweep.run(ctx, parseReviewFeedbackKey)
	reviewFeedbackCursor = res.NextCursor
	if res.Kicked+res.NeedsHuman+res.Debounced+res.CapReached+res.Errors+res.Retried+res.Rerequested > 0 {
		logger.Info("review feedback pass", "checked", res.Checked, "kicked", res.Kicked, "retried", res.Retried, "stranded", res.Stranded, "rerequested", res.Rerequested, "debounced", res.Debounced,
			"cap_reached", res.CapReached, "needs_human", res.NeedsHuman, "errors", res.Errors,
			"rules_captured", res.RulesCaptured, "rules_queued", res.RulesQueued, "rules_merged", res.RulesMerged)
	}
}

// reviewFeedbackAudit is where the sweep reads PR ownership.
type reviewFeedbackAudit struct {
	// path is the audit log; "" is the hive's own.
	path string
	// record is the durable relay-opened record the proxy's gate also reads.
	record *relayOpenedRecord
}

// newReviewFeedbackSweep builds one pass of the sweep from the hive's config.
func newReviewFeedbackSweep(cfg *config.Config, source reviewFeedbackSource, agentMgr crux.Runtime, store *reviewfeedback.Store, rules *reviewrules.Store, now time.Time, logger *slog.Logger, audit reviewFeedbackAudit) reviewFeedbackSweep {
	available := agentAvailability(cfg, agentMgr)
	// The same ownership the proxy's review-thread gate reads
	// (newReviewThreadGuard), so the kicked agent is the one allowed to reply.
	opener := &reviewThreadOwners{
		org: func() string { return cfg.Project.Org },
		load: func(org string, since time.Time) map[string]string {
			return auditPRAgentsOpened(org, since, audit.path)
		},
		now:    func() time.Time { return now },
		record: audit.record,
	}
	return reviewFeedbackSweep{
		Source:       source,
		Store:        store,
		Owners:       reviewFeedbackOwners(cfg.Project.Org, now.Add(-auditPRAttributionWindow), audit.path, opener.owner),
		Kicker:       agentKicker{mgr: agentMgr},
		WritingGuide: cfg.Project.WritingGuideSection(),
		Limits:       reviewfeedback.LimitsFromEnv(),
		Retry:        reviewRetryPolicy(cfg),
		MaxPRs:       reviewFeedbackMaxPRsPerPass,
		Cursor:       reviewFeedbackCursor,
		Now:          now,
		Logger:       logger,
		Rules:        rules,
		Lane:         cfg.BaseAgentName,
		Managed:      cfg.IsManagedRepo,
		Rerequests:   reviewRerequests,
		Route: func(owner string) reviewFeedbackRoute {
			if ac, ok := cfg.Agents[owner]; (agentMgr != nil && agentMgr.IsPaused(owner)) || (ok && ac.Paused) {
				return reviewFeedbackRoute{Paused: true}
			}
			if agentMgr == nil {
				return reviewFeedbackRoute{Reason: "no agent manager is running"}
			}
			// Review rework pushes to the PR branch: an owner whose mode
			// cannot push is never handed it (#20677).
			if ac, ok := cfg.Agents[owner]; ok && ac.Enabled && available(owner) && !cfg.AgentPushBlocked(owner) {
				return reviewFeedbackRoute{Agent: owner}
			}
			if fixer := resolveRedPRFixer(cfg, owner, available); fixer != "" {
				return reviewFeedbackRoute{Agent: fixer}
			}
			if cfg.AgentPushBlocked(owner) {
				return reviewFeedbackRoute{Reason: noPushCapableReworkReason}
			}
			return reviewFeedbackRoute{Reason: "the agent that opened it is not available and no fallback agent is configured"}
		},
	}
}
