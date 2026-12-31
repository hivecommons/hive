package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The "Let hive decide" preview (hivecommons/hive#15126). The owner pressed
// the button expecting an approval and got three superseding PRs: "I was
// not asked to supersede them". The SPA now asks for the plan first and
// shows a confirm popover — Hive would: …; Why: … — with [Let hive do
// that] [Approve and let hive merge] [Cancel]; nothing is written until a
// button is pressed, and the ledger records which one.

// delegatedDecisionPlan is the wire shape of POST …/decide-delegated/plan:
// the decision the hive WOULD record, in plain words, and the operator's
// alternatives. It never writes to GitHub or the ledger.
type delegatedDecisionPlan struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Type   string `json:"type"`
	// Title is the item's title, for the dialog's subject line.
	Title string `json:"title,omitempty"`
	// Would is the verdict the hive would record (adopt-supersede, approve,
	// recommend-only, …); Rule the policy rule behind it; Word the pill /
	// progress vocabulary for it ("Adopting · opening hive copy…").
	Would  string `json:"would"`
	Rule   string `json:"rule,omitempty"`
	Acting string `json:"acting,omitempty"`
	// Summary is the one decision sentence, verb first and without a
	// "Hive would:" prefix (the dialog's eyebrow says that): "Send #15332
	// back to its author with one instruction: make CI green, nothing else."
	Summary string `json:"summary"`
	// Why is the one plain reason: "Author @Karibhou is untrusted and
	// their clanker is offline."
	Why string `json:"why,omitempty"`
	// Question is what the item asks, whole; Choices is every way to answer
	// it, the one the hive recommends marked, with its evidence
	// (delegated_plan_choices.go).
	Question string                `json:"question,omitempty"`
	Choices  []delegatedPlanChoice `json:"choices,omitempty"`
	// Cannot: the hive cannot take this step, so Summary is what the owner
	// must do and OwnerAction is the button that does it. The dialog then
	// offers no "Let hive do that", which would change nothing.
	Cannot      bool                        `json:"cannot,omitempty"`
	OwnerAction *StageTrackerDecisionOption `json:"owner_action,omitempty"`
	// Primary labels the dialog's main button when "Let hive do that" would
	// say more than the press does; empty keeps that label.
	Primary string `json:"primary,omitempty"`
	// Consequences lists what follows — at most two short items.
	Consequences []string `json:"consequences"`
	// Ladder is the contributor-PR rung the decision landed on, its reason
	// and the rungs ruled out above it (hivecommons/hive#15289); the
	// dialog shows it under Details.
	Ladder *delegatedecision.Ladder `json:"ladder,omitempty"`
	// MergeableAsIs is true when "Approve and let hive merge" (and the
	// secondary merge-now) is an honest alternative: the ladder said
	// mergeable-as-is, or (no ladder) the head is green, conflict-free and
	// signed off. When false both merge alternatives are left out so the
	// dialog cannot contradict itself.
	MergeableAsIs bool `json:"mergeable_as_is"`
	// Alternatives are the other buttons, in the popover's option shape;
	// the SPA adds Cancel itself.
	Alternatives []StageTrackerDecisionOption `json:"alternatives"`
	// Writes is false: the plan has no side effects. Present so a reader
	// of the payload can tell it from a decision.
	Writes bool `json:"writes"`
	// Prior is set when the hive already recorded this decision: the plan
	// then says so and the primary button re-runs it.
	Prior *time.Time `json:"prior,omitempty"`
	Notes []string   `json:"notes,omitempty"`
	// Saw is every fact the decision rules read, for the dialog's "What
	// hive saw"; RulePlain and Rationale are the rule that decided and its
	// whole reason; WhyNot is the ladder's ruled-out options with the fact
	// that ruled each out. All four sit under Details.
	Saw       []delegatedecision.Fact   `json:"saw,omitempty"`
	RulePlain string                    `json:"rule_plain,omitempty"`
	Rationale string                    `json:"rationale,omitempty"`
	WhyNot    []delegatedecision.WhyNot `json:"why_not,omitempty"`
	// SentinelAlert is true when the PR wears the sentinel label;
	// SentinelFinding is what the sentinel flagged. The plan then names the
	// finding, asks for a person's Confirm safe (POST …/sentinel-confirm)
	// first, and offers neither merge button.
	SentinelAlert   bool   `json:"sentinel_alert,omitempty"`
	SentinelFinding string `json:"sentinel_finding,omitempty"`
	// Unchecked names what the plan did not read before it proposed an
	// approval or a merge, so "as it is" is not read as a clean bill.
	Unchecked string `json:"unchecked,omitempty"`
	// Source is "board" when GitHub could not be read in time and the plan
	// was built from the hive's own board instead; empty for a plan read
	// live. Unchecked then says why and what was not read.
	Source string `json:"source,omitempty"`
	// itemProvenance is who opened the item and who has been on it, attached
	// per request and never part of the cached plan. The activity monitor's
	// provenance icon is filled by the same function (itemProvenanceFor).
	itemProvenance
	// unread names the optional signals the gather gave up on inside its
	// per-read bound (delegatedPlanOptionalReadTimeout). Unchecked says so
	// to the reader; a plan with any is never cached.
	unread []string
}

// delegatedPlanAlternativeLabel is the preview's merge button: the
// operator approves and the hive merges on its next tick once CI is green.
const delegatedPlanAlternativeLabel = decisionQueueMergeLabel

func (s *Server) handleRepoItemDecideDelegatedPlan(w http.ResponseWriter, r *http.Request) {
	owner, repoName, number, ok := s.parseRepoItemPath(w, r)
	if !ok {
		return
	}
	repoFull := owner + "/" + repoName
	if !s.delegateDecisionEnabled(repoFull) {
		jsonError(w, "delegated decisions are disabled (decisions.delegate.enabled, or decisions.delegate.repos.<repo>.enabled for this repository)", http.StatusForbidden)
		return
	}
	if allowed, status, msg := s.canToggleRepoHold(r, owner, repoName); !allowed {
		jsonError(w, msg, status)
		return
	}
	if s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		writeDelegatedPlanFailure(w, delegatedPlanFailureFor(errDelegatedPlanNoGitHub, repoFull, number, 0, 0, s.publicHiveName()))
		return
	}
	var body delegatedDecisionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, delegatedDecisionMaxBody)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		jsonError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	itemType := strings.ToLower(strings.TrimSpace(body.Type))
	if itemType != "pr" {
		itemType = "issue"
	}
	mergerRole := config.RoleAtLeast(r.Header.Get("X-Hive-Role"), config.RoleMerger) &&
		(!isOwnerRole(r.Header.Get("X-Hive-Role")) || r.Header.Get(ownerRoleVerifiedHeader) == "true")
	// The row and this dialog are built from one answer (hivecommons/hive#27736):
	// where the one rule says nobody is asked about the item, there is
	// nothing for the hive to decide, and the dialog says what the hive is
	// doing instead of proposing a decision of its own.
	if plan := s.delegatedPlanFromOutcome(repoFull, number, itemType); plan != nil {
		out := plan.plain()
		out.itemProvenance = s.itemProvenanceFor(repoFull, number, time.Now())
		jsonResponse(w, &out)
		return
	}
	// The gather must outlive a request whose budget runs out, so it never
	// hangs off the request's own context.
	ctx := context.WithoutCancel(r.Context())
	if s.deps.Ctx != nil {
		ctx = s.deps.Ctx
	}
	// The plan gathers the item live from GitHub. A prefetch fired when the
	// row's decision options are revealed and the click that follows share
	// one answer (hivecommons/hive#15773), and that answer stays good while
	// the board still shows the row as it was read, so a row whose state is
	// already on the board is answered without a forge call
	// (api_repo_item_decide_delegated_plan_cache.go).
	start := time.Now()
	key := delegatedPlanCacheKey(repoFull, number, itemType, mergerRole, body)
	board := s.delegatedPlanBoardState(repoFull, number)
	cache := delegatedPlanCacheHit
	plan, ok := s.delegatedJobs.plans.getFor(key, board, start)
	if !ok {
		cache = delegatedPlanCacheMiss
		// The item's last gather failed after the request that started it
		// had already been answered "still reading": its reason reaches
		// this ask here, instead of a fresh gather silently repeating the
		// same failed reads (hivecommons/hive#27823).
		if rec, standing := s.delegatedJobs.plans.failure(repoFull, number, time.Now()); standing {
			failure := delegatedPlanFailureFor(rec.err, repoFull, number, rec.attempts, time.Since(rec.at), s.publicHiveName())
			if delegatedPlanBoardStandsIn(rec.err) && s.serveDelegatedPlanFromBoard(ctx, w, r, repoFull, number, itemType, mergerRole, body, delegatedPlanBoardCause(rec.err, failure), start) {
				return
			}
			w.Header().Add("Server-Timing", delegatedPlanServerTiming(delegatedPlanCacheRemembered, time.Since(start)))
			writeDelegatedPlanFailure(w, failure)
			return
		}
		epoch := s.delegatedJobs.plans.epoch(repoFull, number)
		flight, joined := s.delegatedJobs.plans.flight(key, func() (*delegatedDecisionPlan, int, error) {
			gctx, cancel := context.WithTimeout(ctx, delegatedPlanGatherTimeout)
			defer cancel()
			gatherStart := time.Now()
			plan, attempts, err := s.planDelegatedDecisionWithRetry(gctx, repoFull, number, itemType, mergerRole, body)
			// A plan that left a signal unread is good for this answer only:
			// the next request reads it again. So is one a decision
			// overtook while it was being read, and one of a head still
			// being checked: the board fingerprint does not see a review end.
			if err == nil && len(plan.unread) == 0 && plan.Rule != delegatedecision.RuleMidFlight {
				s.delegatedJobs.plans.keep(repoFull, number, epoch, key, board, plan, time.Now())
			}
			if err != nil {
				s.recordDelegatedPlanGatherFailure(repoFull, number, itemType, err, attempts, time.Since(gatherStart))
			}
			return plan, attempts, err
		})
		if joined {
			cache = delegatedPlanCacheJoin
		}
		budget := s.delegatedPlanBudget()
		timer := time.NewTimer(budget)
		defer timer.Stop()
		delegatedPlanWaitNote(joined)
		select {
		case <-flight.done:
		case <-timer.C:
			// The forge is slow or the pacer is holding the reads back: say
			// so inside the budget instead of holding the dialog on a
			// spinner. The gather goes on and fills the cache; a click is
			// answered from the board meanwhile, and a prefetch (or a click
			// on an item the board cannot preview) asks again and joins it.
			if s.logger != nil {
				s.logger.Info("decide-delegated plan: still reading past the preview budget", "repo", repoFull, "number", number, "type", itemType, "budget_ms", budget.Milliseconds(), "joined", joined)
			}
			if s.serveDelegatedPlanFromBoard(ctx, w, r, repoFull, number, itemType, mergerRole, body, fmt.Sprintf("the live read had not finished within %s", budget), start) {
				return
			}
			w.Header().Add("Server-Timing", delegatedPlanServerTiming(delegatedPlanCacheSlow, time.Since(start)))
			writeDelegatedPlanFailure(w, delegatedPlanSlowFailure(repoFull, number, budget, time.Since(start), s.publicHiveName(), flight.started))
			return
		case <-r.Context().Done():
			return
		}
		if err := flight.err; err != nil {
			// The gather already recorded and logged this failure
			// (recordDelegatedPlanGatherFailure) before flight.done closed.
			failure := delegatedPlanFailureFor(err, repoFull, number, flight.attempts, time.Since(start), s.publicHiveName())
			if delegatedPlanBoardStandsIn(err) && s.serveDelegatedPlanFromBoard(ctx, w, r, repoFull, number, itemType, mergerRole, body, delegatedPlanBoardCause(err, failure), start) {
				return
			}
			writeDelegatedPlanFailure(w, failure)
			return
		}
		plan = flight.plan
	}
	dur := time.Since(start)
	w.Header().Add("Server-Timing", delegatedPlanServerTiming(cache, dur))
	if s.logger != nil {
		s.logger.Debug("decide-delegated plan", "repo", repoFull, "number", number, "type", itemType, "cache", cache, "prefetch", r.Header.Get(delegatedPlanPrefetchHeader) == "1", "duration_ms", dur.Milliseconds())
	}
	// Who has already been on this item rides the answer but not the cached
	// plan, which is shared by every request that hits the same key: the
	// response is a copy, so attaching the actors never writes to the cached
	// pointer. The projection has its own, much shorter cache
	// (delegatedActorsCacheTTL) because it must reflect a review that landed
	// seconds ago, yet the prefetch and the click that follows share it.
	out := plan.plain()
	out.itemProvenance = s.itemProvenanceFor(repoFull, number, time.Now())
	jsonResponse(w, &out)
}

const (
	// delegatedPlanCacheTTL bounds how stale a served preview can be; the
	// key carries the PR head, and recording a decision drops the entry.
	delegatedPlanCacheTTL = 45 * time.Second
	// delegatedPlanCacheMax caps the entries kept; the oldest goes first.
	delegatedPlanCacheMax = 256
	// The Server-Timing descriptions: the cache answered, this request ran
	// the gather, it joined one already running, its budget ran out, or the
	// item's last gather failed and the failure answered.
	delegatedPlanCacheHit        = "hit"
	delegatedPlanCacheMiss       = "miss"
	delegatedPlanCacheJoin       = "join"
	delegatedPlanCacheSlow       = "slow"
	delegatedPlanCacheRemembered = "remembered"
	// delegatedPlanCacheBoard: the live read was refused or too slow and the
	// board answered (serveDelegatedPlanFromBoard).
	delegatedPlanCacheBoard = "board"
	// delegatedPlanPrefetchHeader marks the SPA's prefetch (log only).
	delegatedPlanPrefetchHeader = "X-Hive-Prefetch"
	// delegatedPlanRetries is how many more times the plan re-reads the
	// item after a transient GitHub failure (5xx, rate limit, timeout)
	// before the preview gives up; delegatedPlanRetryBackoff is the pause
	// before the first retry, doubled for the next. The plan is a handful
	// of sequential GitHub reads and api.github.com answers one of them
	// with an intermittent 500 often enough (check-runs on a 70-check head,
	// observed live 2026-11-05) that a single attempt failed the preview
	// for the owner several times a day.
	delegatedPlanRetries      = 2
	delegatedPlanRetryBackoff = 750 * time.Millisecond
)

// delegatedPlanWaitNote is called with joined just before the handler waits
// on a gather inside its budget. A request that joins a gather in flight
// writes nothing its caller can observe, so this note is the one place a
// test can learn the join happened before the gather answers; nothing else
// assigns it.
var delegatedPlanWaitNote = func(joined bool) {}

// delegatedPlanRetrySleep is the retry pause; tests replace it.
var delegatedPlanRetrySleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// planDelegatedDecisionWithRetry is planDelegatedDecision retried on a
// transient GitHub failure. It returns the plan, how many attempts ran and
// the last error.
func (s *Server) planDelegatedDecisionWithRetry(ctx context.Context, repoFull string, number int, itemType string, mergerRole bool, req delegatedDecisionRequest) (*delegatedDecisionPlan, int, error) {
	backoff := delegatedPlanRetryBackoff
	for attempt := 1; ; attempt++ {
		plan, err := s.planDelegatedDecision(ctx, repoFull, number, itemType, mergerRole, req)
		if err == nil {
			return plan, attempt, nil
		}
		if attempt > delegatedPlanRetries || !ghpkg.IsRetryableError(err) || delegatedPlanRateLimited(err) {
			// A quota refusal lifts in minutes, not in the retry's seconds:
			// answer 429 with the wait instead of burning attempts.
			return nil, attempt, err
		}
		if s.logger != nil {
			s.logger.Debug("decide-delegated plan: transient GitHub failure, retrying", "repo", repoFull, "number", number, "attempt", attempt, "error", err)
		}
		if serr := delegatedPlanRetrySleep(ctx, backoff); serr != nil {
			return nil, attempt, err
		}
		backoff *= 2
	}
}

// recordDelegatedPlanGatherFailure keeps and logs the terminal failure of a
// preview gather. The gather runs detached from the request that started it,
// so when it fails after that request's preview budget ran out nobody sees
// the failure: the request was already answered "still reading", nothing
// logs the outcome, and the next ask silently repeats the same failed reads
// — the item then reads as eternally slow while its reads in fact fail
// (hivecommons/hive#27823). The record answers later asks with the reason
// while it stands: for the quota refusal's own named wait when GitHub
// refused for quota, else delegatedPlanFailureMemory.
func (s *Server) recordDelegatedPlanGatherFailure(repoFull string, number int, itemType string, err error, attempts int, gathered time.Duration) {
	failure := delegatedPlanFailureFor(err, repoFull, number, attempts, 0, s.publicHiveName())
	stands := delegatedPlanFailureMemory
	if failure.retryAfter > stands {
		// A quota refusal lifts in minutes, not in the record's window: the
		// asks that arrive before it lifts are answered with the wait
		// instead of a gather that cannot read anything either.
		stands = failure.retryAfter
	}
	s.delegatedJobs.plans.recordFailure(repoFull, number, err, attempts, stands, time.Now())
	if s.logger == nil {
		return
	}
	attrs := []any{"repo", repoFull, "number", number, "type", itemType, "reason", failure.Reason,
		"attempts", attempts, "retryable", failure.Retryable, "status", failure.status,
		"gather_ms", gathered.Milliseconds(), "error", err}
	if failure.Reason == delegatedPlanReasonNotOpen {
		// A row older than its merge is an expected answer, not a fault:
		// Info keeps it out of the runtime self-report.
		s.logger.Info("decide-delegated plan: item is not open", attrs...)
		return
	}
	s.logger.Warn("decide-delegated plan failed", attrs...)
}

// delegatedItemNotOpenError is gatherDelegatedInput's answer for an item
// GitHub reports closed or merged: there is nothing to decide, and the
// row the operator clicked is simply older than the merge.
type delegatedItemNotOpenError struct {
	Ref   string
	State string
}

func (e *delegatedItemNotOpenError) Error() string { return e.Ref + " is not open" }

// errDelegatedPlanNoGitHub is the plan's answer on a hive with no GitHub
// client: it can neither preview nor decide.
var errDelegatedPlanNoGitHub = errors.New("GitHub client not configured")

// The plan's failure reasons, keyed off by the SPA's inline error
// (tracker-actions.js stageTrackerDelegatePlanFailureLines).
const (
	delegatedPlanReasonNotOpen = "not-open"
	delegatedPlanReasonGitHub  = "github"
	delegatedPlanReasonConfig  = "config"
	delegatedPlanReasonPlan    = "plan"
	// delegatedPlanReasonSlow: the preview budget ran out with the gather
	// still reading. The SPA asks again on its own and joins that gather.
	delegatedPlanReasonSlow = "slow"
)

// delegatedPlanFailure is the wire shape of a failed POST
// …/decide-delegated/plan: ok:false and error as every dashboard error
// carries, plus what the SPA needs to say something actionable — which
// hive answered, why it could not preview, whether Retry is worth
// pressing, and how many GitHub attempts over how long it already made.
//
// Its status is never 502 or 503: the Ingress in front of a hosted hive
// intercepts both (custom-http-errors "401,502,503", saas_provision.go)
// and replaces this body with the generic "hive unavailable" page, which
// is how a merged PR and an intermittent GitHub 500 both read as "the hive
// is down" for weeks (the same trap as #16652's SSO 503). A failure the
// operator can act on is a 4xx: 409 when the item is no longer open, 424
// when a read the plan depends on (GitHub) failed or is not configured.
type delegatedPlanFailure struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error"`
	Reason    string `json:"reason"`
	Retryable bool   `json:"retryable"`
	Attempts  int    `json:"attempts,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms,omitempty"`
	Hive      string `json:"hive,omitempty"`
	Hint      string `json:"hint"`
	status    int
	// retryAfter is the Retry-After the answer carries when GitHub refused
	// for quota (429): how long until the refusal lifts.
	retryAfter time.Duration
}

// delegatedPlanRateLimited reports whether err is GitHub refusing for
// quota (primary or secondary limit) or the hive's own pacer shedding the
// request while one is in force.
func delegatedPlanRateLimited(err error) bool {
	_, limited := ghpkg.RateLimitRetryDelay(err, time.Now())
	return limited || errors.Is(err, ghpkg.ErrPacingShed)
}

// writeDelegatedPlanFailure answers with the failure's status and body,
// naming the wait on a quota refusal.
func writeDelegatedPlanFailure(w http.ResponseWriter, failure delegatedPlanFailure) {
	if failure.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(failure.retryAfter.Seconds()))))
	}
	jsonStatusResponse(w, failure.status, failure)
}

// delegatedPlanFailureFor classifies a plan error into the response the
// SPA renders. hive is the display name of the hive that answered.
func delegatedPlanFailureFor(err error, repoFull string, number int, attempts int, elapsed time.Duration, hive string) delegatedPlanFailure {
	ref := fmt.Sprintf("%s#%d", repoFull, number)
	f := delegatedPlanFailure{Error: err.Error(), Reason: delegatedPlanReasonPlan, Attempts: attempts, ElapsedMS: elapsed.Milliseconds(), Hive: hive, status: http.StatusFailedDependency}
	var notOpen *delegatedItemNotOpenError
	switch {
	case delegatedPlanRateLimited(err):
		// Out of quota: 429 with when it lifts (delegatedGatherErrorStatus),
		// never the 502 the hosted Ingress swaps for "hive unavailable"
		// (projectbluefin, 2026-11-06: half an hour of unreadable previews).
		f.status, f.Error, f.retryAfter = delegatedGatherErrorStatus(err, time.Now())
		f.Reason = delegatedPlanReasonGitHub
		f.Retryable = true
		f.Hint = "GitHub is refusing this hive's requests for quota; the preview works again once the limit resets — Retry then."
	case errors.As(err, &notOpen):
		f.Reason = delegatedPlanReasonNotOpen
		f.status = http.StatusConflict
		state := notOpen.State
		if state == "" {
			state = "closed"
		}
		f.Hint = fmt.Sprintf("%s is %s on GitHub — it was merged or closed after this row loaded, so there is nothing left to decide. Refresh the activity monitor.", ref, state)
	case errors.Is(err, errDelegatedPlanNoGitHub):
		f.Reason = delegatedPlanReasonConfig
		f.Hint = "This hive has no GitHub client configured, so it can neither preview nor record a decision. The hive operator needs to finish the GitHub App setup."
	case ghpkg.IsRetryableError(err):
		f.Reason = delegatedPlanReasonGitHub
		f.Retryable = true
		f.Hint = fmt.Sprintf("GitHub's API failed a read the preview needs on each of %d attempts over %.0fs; this is usually transient on GitHub's side — Retry.", attempts, elapsed.Seconds())
	case isGitHubAPIError(err):
		f.Reason = delegatedPlanReasonGitHub
		f.Hint = fmt.Sprintf("GitHub refused a read the preview of %s needs. Check the hive's GitHub App access to %s.", ref, repoFull)
	default:
		f.Hint = "The hive could not build the preview from what GitHub returned; Retry once, then report it if it persists."
		f.Retryable = true
	}
	return f
}

// isGitHubAPIError reports whether err wraps a GitHub API error response
// of any status (the retryable 5xx/429 are classified first).
func isGitHubAPIError(err error) bool {
	var ghErr *gh.ErrorResponse
	return errors.As(err, &ghErr)
}

// delegatedPlanServerTiming is the plan's Server-Timing metric: its
// duration in milliseconds and whether the cache answered.
func delegatedPlanServerTiming(cache string, d time.Duration) string {
	return fmt.Sprintf("decide_plan;desc=%q;dur=%.1f", cache, float64(d.Microseconds())/1000)
}

// delegatedDecideFn decides on a gathered input; the notes say how.
type delegatedDecideFn func(ctx context.Context, in delegatedecision.Input) (delegatedecision.Decision, []string)

// planDelegatedDecision runs the same gather + decide as
// decideDelegatedOne and stops there: nothing is executed, commented,
// audited or recorded.
func (s *Server) planDelegatedDecision(ctx context.Context, repoFull string, number int, itemType string, mergerRole bool, req delegatedDecisionRequest) (*delegatedDecisionPlan, error) {
	in, report, err := s.gatherDelegatedInputWith(ctx, repoFull, number, itemType, req, delegatedGatherOpts{readTimeout: delegatedPlanReadTimeout, optionalTimeout: delegatedPlanOptionalReadTimeout, trackerMaxAge: delegatedPlanBoardTTL})
	if err != nil {
		return nil, err
	}
	// The blocker ledger, the orphaned-adoption check and the prior
	// decision each read the item's comments: one listing serves all three.
	return s.delegatedPlanFromInput(ctx, in, report.Unread, s.delegatedCommentsOnce(ctx, repoFull, number), s.decideDelegated, itemType, mergerRole, req), nil
}

// delegatedPlanFromInput is the preview of the decision decide makes on in.
// comments lists the item's comments; a lister that fails reads as an item
// with none. It writes nothing.
func (s *Server) delegatedPlanFromInput(ctx context.Context, in delegatedecision.Input, unread []string, comments delegatedCommentsFn, decide delegatedDecideFn, itemType string, mergerRole bool, req delegatedDecisionRequest) *delegatedDecisionPlan {
	repoFull, number := in.Repo, in.Number
	// The dialog's button is the confirmation: preview what it will do.
	in.OwnerConfirmed = true
	plan := &delegatedDecisionPlan{Repo: repoFull, Number: number, Type: itemType, Title: strings.TrimSpace(in.Title), Saw: in.Facts(), unread: unread}
	// The guard decideDelegatedOne applies first: the preview must not
	// promise an approval the decision will refuse (hivecommons/hive#28091).
	if mf := s.delegatedMidFlight(repoFull, number, in); mf != nil {
		delegatedPlanMidFlight(plan, mf)
		return plan
	}
	if s.nextStepPlan(ctx, plan, in, comments) {
		s.delegatedPlanChoose(plan, in, delegatedecision.Decision{})
		return plan
	}
	if in.Kind == delegatedecision.KindIssue {
		if b := s.delegatedBlocker(ctx, repoFull, number, delegatedCommentTextsFrom(comments())); b != nil && blocker.Kind(b.Kind) == blocker.CapabilityWorkflowsPermission {
			held := len(holdLabels(in.Labels, s.delegateHiveID())) > 0
			if !held {
				if lane, _ := s.workflowsHandoffState(ctx, repoFull, in.Labels); lane != "" {
					plan.Would = string(delegatedecision.VerdictDirection)
					plan.Rule = "workflows-handoff"
					plan.Summary = "Hand the workflow change to `" + lane + "`."
					plan.Why = "That lane can push workflow files in this repository."
					plan.Consequences = []string{"Record the decision and unpark the issue.", "Route it to `" + lane + "` on the next scheduler pass."}
					return plan
				}
			}
		}
	}
	var d delegatedecision.Decision
	if out, ok := s.delegatedHumanMergeOutcome(repoFull, number, itemType, "", mergerRole, in, req); ok {
		// The 090 shortcut: the plan is the shortcut's own answer, with
		// its options as the alternatives (hivecommons/hive#15078).
		d = *out.Decision
		plan.Notes = out.Notes
		if out.Result != nil {
			plan.Alternatives = out.Result.Options
		}
	} else {
		var notes []string
		d, notes = decide(ctx, in)
		plan.Notes = notes
		if o, ok := s.delegatedOrphanedAdoptionFrom(ctx, repoFull, number, in, time.Now(), comments); ok {
			d = o.decision("#" + strconv.Itoa(number))
			plan.Notes = append(plan.Notes, "adoption orphaned: hive's copy #"+strconv.Itoa(o.Dead)+" is closed without merging")
		}
		if prior := delegatedPriorStateFrom(comments, d.Rule); prior.Found {
			at := prior.At
			plan.Prior = &at
		}
	}
	plan.Would, plan.Rule = string(d.Verdict), d.Rule
	if verb, ok := decidedVerbs[plan.Would]; ok {
		plan.Acting = verb.Acting
	}
	plan.Summary, plan.Consequences = delegatedPlanWordingWith(in, d, s.delegatedHumanMerges(in))
	plan.Why = delegatedPlanWhy(in, d)
	plan.RulePlain, plan.Rationale = delegatedPlanRule(in, d, plan.Why)
	plan.Ladder, plan.WhyNot = d.Ladder, d.Ladder.WhyNot()
	plan.MergeableAsIs = delegatedPlanMergeableAsIs(in, d)
	if plan.Alternatives == nil {
		var authorLabels config.AuthorLabelsConfig
		if s.deps.Config != nil {
			authorLabels = s.deps.Config.Governor.Labels.Author
		}
		plan.Alternatives = delegatedPlanAlternatives(in, d, mergerRole, authorLabels)
	}
	delegatedPlanGateSentinel(plan, in, d)
	s.delegatedPlanOwnerStep(plan, in, d)
	plan.Unchecked = delegatedPlanUncheckedWith(delegatedPlanUnchecked(in, d, plan.MergeableAsIs), plan.unread)
	kept := plan.Alternatives[:0]
	for _, alt := range plan.Alternatives {
		if alt.Action == decisionActionMergeNow || alt.Action == decisionActionQueueMerge {
			if !plan.MergeableAsIs {
				continue
			}
			if alt.Action == decisionActionQueueMerge {
				alt.Label = delegatedPlanAlternativeLabel
			}
		}
		kept = append(kept, alt)
	}
	plan.Alternatives = kept
	s.delegatedPlanChoose(plan, in, d)
	return plan
}

// delegatedPlanOptionName names the chosen option for the plan sentence.
// A reporter-authored option (Option.Untrusted) names itself by label alone
// in the recorded decision, but the owner still needs to see what they are
// approving: its summary is shown as a quoted, one-line preview of the
// issue's own words, never as hive's description of the option.
func delegatedPlanOptionName(o delegatedecision.Option) string {
	name := strings.TrimSuffix(o.Name(), ".")
	if !o.Untrusted {
		return name
	}
	s := strings.TrimSuffix(strings.Join(strings.Fields(o.Summary), " "), ".")
	if s == "" {
		return name
	}
	return name + " (the issue's words: “" + s + "”)"
}

// delegatedPlanWording is the one decision sentence and the (at most
// two) "then" items for the decision the hive would record. Operator
// feedback on the preview (hivecommons/hive#15332's dialog: "this needs
// to be exceedingly simple to understand and act on"): verb first, plain
// words, no "Hive would:" prefix — the dialog's eyebrow says that once —
// and nothing a reader has to know hive's vocabulary for.
func delegatedPlanWording(in delegatedecision.Input, d delegatedecision.Decision) (string, []string) {
	return delegatedPlanWordingWith(in, d, false)
}

// delegatedPlanWordingWith is delegatedPlanWording with whether a person
// merges the PR (Server.delegatedHumanMerges): a PR approval on a repo
// whose auto-merge is off then names the person's merge instead of the
// merge queue.
func delegatedPlanWordingWith(in delegatedecision.Input, d delegatedecision.Decision, humanMerges bool) (string, []string) {
	ref := "#" + strconv.Itoa(in.Number)
	target := 0
	for _, a := range d.Actions {
		if a.Target > 0 {
			target = a.Target
		}
	}
	switch {
	case d.Rule == delegatedecision.RuleSameIssueClaimConflict && in.ClaimConflictWith > 0:
		other := "#" + strconv.Itoa(in.ClaimConflictWith)
		issue := "the same issue"
		if in.ClaimConflictIssue > 0 {
			issue = "issue #" + strconv.Itoa(in.ClaimConflictIssue)
		}
		return "Hold both: " + ref + " and " + other + " claim " + issue + ". Keep " + other + ", close " + ref + " — or keep " + ref + ", close " + other + "; the hive will not pick.",
			[]string{
				"Neither PR merges until one of them is closed or approved.",
				"Approve on a row admits that PR to the merge queue; Close as superseded on the other closes it with credit.",
			}
	case d.Verdict == delegatedecision.VerdictAdoptSupersede:
		return "Re-open " + ref + " as hive's own PR with the same commits and merge that; close " + ref + " as superseded.",
			[]string{
				"Hive opens its copy of " + ref + ", lets it soak, and merges it.",
				ref + " is closed as superseded; the author keeps the credit.",
			}
	case d.Verdict == delegatedecision.VerdictApprove && in.Kind == delegatedecision.KindIssue && d.Option != nil:
		// The issue offered a choice: the plan names the option, so
		// approving never leaves the pick to the claiming agent
		// (projectbluefin/utah#920).
		return "Go with " + delegatedPlanOptionName(*d.Option) + " — the option " + ref + " recommends — and let the hive build it.",
			[]string{"Hive records option " + d.Option.Label + " as the decision and removes the needs-decision hold.", "An agent claims " + ref + " on the next cycle and builds option " + d.Option.Label + "."}
	case d.Verdict == delegatedecision.VerdictApprove && in.Kind == delegatedecision.KindIssue:
		// An issue has no commit to approve and nothing to merge
		// (hivecommons/hive#15754): approval is the direction, and an
		// agent picks the issue up.
		return "Approve the direction of " + ref + " and let the hive pick it up.",
			[]string{"Hive records approval and removes the needs-decision hold.", "An agent claims " + ref + " on the next cycle."}
	case d.Verdict == delegatedecision.VerdictApprove && humanMerges:
		return "Approve " + ref + " as it is; a person merges it — auto-merge is off for this repo.",
			[]string{"Hive approves the current commit.", "Auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6), so a person merges " + ref + " once CI is green; the hive does not."}
	case d.Verdict == delegatedecision.VerdictApprove:
		return "Approve " + ref + " as it is and let the merge queue merge it.",
			[]string{"Hive approves the current commit.", ref + " merges once CI is green and it has soaked."}
	case d.Rule == delegatedecision.RuleVerifiedDone:
		return "Close " + ref + " as completed; the hive verified it is done.",
			[]string{ref + " is closed as completed with a note saying why. Reopen it if work remains."}
	case d.Verdict == delegatedecision.VerdictClose:
		return "Close the advisory — its items are tracked by the hive.",
			[]string{ref + " is closed as completed with a note that its items are resolved."}
	case d.Rule == delegatedecision.RuleAdvisoryInProgress && in.Advisory != nil:
		return fmt.Sprintf("Keep open; hive is working %d/%d items.", in.Advisory.Resolved, in.Advisory.Total),
			[]string{"Nothing is written; the sweep ticks items as they close or merge.", "The advisory closes itself once every item is resolved."}
	case d.Verdict == delegatedecision.VerdictCloseDuplicate && target > 0:
		return "Close " + ref + " as a duplicate of #" + strconv.Itoa(target) + ".", []string{ref + " is closed with a comment pointing at #" + strconv.Itoa(target) + "."}
	case d.Verdict == delegatedecision.VerdictCloseSuperseded && target > 0:
		return "Close " + ref + " as superseded by #" + strconv.Itoa(target) + ".", []string{ref + " is closed with a comment pointing at #" + strconv.Itoa(target) + "."}
	case d.Verdict == delegatedecision.VerdictCloseDuplicate, d.Verdict == delegatedecision.VerdictCloseSuperseded:
		return "Close " + ref + ".", []string{ref + " is closed with a comment saying why."}
	case d.Verdict == delegatedecision.VerdictDirection && in.AdoptedByHive && d.Rule == delegatedecision.RuleAdoptedFixer:
		// The hive adopted the PR in place: it is the author now, so the
		// instruction is its own fixer's, not the contributor's
		// (hivecommons/hive#15722).
		return "Have hive's fixer " + delegatedPlanInstruction(in, delegatedecision.Decision{}) + " on " + ref + "; no action needed from you.",
			[]string{"Hive records that instruction on " + ref + " for its fixer — the hive owns this branch now, not the contributor.", "The fixer pushes; the row updates when the swarm re-reviews."}
	case d.Verdict == delegatedecision.VerdictDirection && d.Rule == delegatedecision.RuleTrustedAuthorChangeRequest:
		// Rule 3 (hivecommons/hive#27736): the asker and the person a note
		// would go to are never the same person. A change request on a
		// trusted author's own pull request is posted by the hive itself,
		// never addressed to its author — the owner reading this dialog.
		return "Post the change request itself on " + ref + " — " + delegatedPlanPlain(d.Text) + ".",
			[]string{
				"Hive posts the change request on " + ref + " and records the direction for the author's own agent to carry; nobody is asked to approve a note to themselves.",
				"If nothing carries it, the takeover clock takes the work over.",
			}
	case d.Verdict == delegatedecision.VerdictDirection:
		return "Send " + ref + " back to its author with one instruction: " + delegatedPlanInstruction(in, d) + ".",
			[]string{"Hive posts that instruction on " + ref + ".", "The author pushes a fix; the row updates when it lands."}
	case d.Verdict == delegatedecision.VerdictRefused && d.Rule == delegatedecision.RuleCompetingOptions:
		labels := make([]string, 0, len(in.Options))
		for _, o := range in.Options {
			labels = append(labels, o.Label)
		}
		if conflict := strings.TrimSpace(in.ConflictingRecommendation); conflict != "" {
			// A person with write access recommended differently after the
			// text the recommendation came from (hivecommons/hive#26502):
			// the preview says so instead of following the older text.
			return fmt.Sprintf("Leave the choice to you: %s.", delegatedPlanPlain(conflict)),
				[]string{"Nothing changes; " + ref + " stays waiting for you.", "Read the comment named above before choosing; it differs from the recommendation the hive would have followed.", "Use Give direction to name the option the hive should build."}
		}
		if len(delegatedecision.UnreadOptions(in.Options)) > 0 {
			return "Leave the choice to you: " + delegatedPlanPlain(d.Rationale) + ".",
				[]string{"Nothing changes; " + ref + " stays waiting for you.", "Read what each option proposes, then use Give direction to name the one the hive should build."}
		}
		return fmt.Sprintf("Leave the choice to you: %s asks a person to choose between %d options (%s) and recommends none.", ref, len(in.Options), strings.Join(labels, ", ")),
			[]string{"Nothing changes; " + ref + " stays waiting for you.", "Use Give direction to name the option the hive should build."}
	case d.Verdict == delegatedecision.VerdictRefused:
		return "Do nothing: " + delegatedPlanPlain(d.Rationale) + ".", []string{"Nothing changes; " + ref + " stays waiting for you."}
	case d.Verdict == delegatedecision.VerdictOwnerOnly:
		return "Leave this to the owner.", []string{"Hive labels " + ref + " needs-owner and holds it.", "Only the owner can grant this."}
	case d.Verdict == delegatedecision.VerdictOperatorAction:
		return "Tell the spoke owner what to do: " + delegatedPlanPlain(strings.TrimPrefix(strings.TrimSpace(d.Text), "operator action — ")) + ".",
			[]string{"Hive posts that to the spoke owner and labels " + ref + " needs-owner; no agent is sent.", ref + " stays where it is and clears once the report stops recurring."}
	case d.Verdict == delegatedecision.VerdictNotNow:
		return "Decline " + ref + " for now and close it as not planned.",
			[]string{"Hive posts why: no incident or recurrence justifies the cost yet.", ref + " is closed as not planned; re-propose it with evidence."}
	default:
		text := delegatedPlanPlain(d.Text)
		if text == "" {
			text = delegatedecision.VerdictPlain(d.Verdict)
		}
		return "Recommend only: " + text + ".", []string{"Hive posts a comment and nothing else.", ref + " waits for you to decide."}
	}
}

// delegatedPlanInstruction is the direction in the author's terms: the
// fix list from the head's facts ("make CI green, nothing else"), the
// reviewer's finding when that is what parked it, or the decision's own
// text when the direction is a reviewer's question. "make CI green" is
// said only of a head with a failing check: pending checks are not red
// (hivecommons/hive#15722).
func delegatedPlanInstruction(in delegatedecision.Input, d delegatedecision.Decision) string {
	var fix []string
	if in.ReviewerRequiresHuman {
		item := "address the reviewer's finding"
		if f := strings.TrimSpace(in.ReviewerFinding); f != "" {
			item += " (" + f + ")"
		}
		fix = append(fix, item)
	}
	if in.Conflicting {
		fix = append(fix, "rebase onto the base branch")
	}
	if in.DCOMissing {
		fix = append(fix, "add the sign-off")
	}
	// A fork-guarded check is a maintainer's step, never the author's
	// (hivecommons/hive#14273).
	if in.CIRedOwed() {
		fix = append(fix, "make CI green")
	}
	if len(fix) == 0 || strings.TrimSpace(in.Question) != "" {
		if text := delegatedPlanPlain(d.Text); text != "" {
			return text
		}
	}
	if len(fix) == 0 {
		return "address the review"
	}
	if in.ReviewerRequiresHuman {
		return strings.Join(fix, ", ")
	}
	return strings.Join(fix, ", ") + ", nothing else"
}

// delegatedPlanWhy is the one plain reason behind the decision, kept
// short enough to read at a glance: the author's standing when that is
// what decided it, otherwise the head's blockers, otherwise the first
// clause of the rule's rationale with its issue references removed.
func delegatedPlanWhy(in delegatedecision.Input, d delegatedecision.Decision) string {
	if why := delegatedPlanLandedWhy(in, d); why != "" {
		return why
	}
	var parts []string
	if in.Kind == delegatedecision.KindPR && !in.TrustedAuthor && !in.HiveAuthored && d.Verdict != delegatedecision.VerdictDirection {
		who := "the author"
		if a := strings.TrimSpace(in.Author); a != "" {
			who = "author @" + a
		}
		parts = append(parts, who+" is untrusted")
	}
	if !in.ContributorOnline && d.Verdict != delegatedecision.VerdictDirection && in.Kind == delegatedecision.KindPR {
		parts = append(parts, "their clanker is offline")
	}
	why := strings.Join(parts, " and ")
	if why == "" && d.Verdict == delegatedecision.VerdictDirection {
		why = delegatedPlanParkReason(in)
	}
	if why == "" {
		why = delegatedPlanPlain(d.Rationale)
	}
	if why == "" && d.Rule != "" {
		why = delegatedecision.RulePlain(d.Rule)
	}
	if why == "" {
		return ""
	}
	return strings.ToUpper(why[:1]) + why[1:] + "."
}

// delegatedPlanLandedWhy is the reason when a merged PR already carries
// the change (hivecommons/hive#15732): the preview for #15544 said "Close
// #15544 as superseded by #15545" and then "Author @Karibhou is untrusted
// and their clanker is offline" — the right action for the wrong reason.
// The evidence is the empty diff and the merged landing; the author's
// standing never enters it. Empty for any other decision.
func delegatedPlanLandedWhy(in delegatedecision.Input, d delegatedecision.Decision) string {
	if d.Rule != delegatedecision.RuleAlreadyFixed || in.SupersededBy == nil || in.SupersededBy.PR <= 0 {
		return ""
	}
	landed := "the change already landed via #" + strconv.Itoa(in.SupersededBy.PR) + " (merged)"
	if in.DiffEmpty {
		return "Diff is empty — " + landed + "."
	}
	return strings.ToUpper(landed[:1]) + landed[1:] + "."
}

// delegatedPlanParkReason is WHY a direction is owed, from the same facts
// the stage engine recorded when it parked the PR: the reviewer's verdict
// first — "the reviewer returned requires_human: the reviewer marked this
// change high-risk" — then the head's blockers. hivecommons/hive#15722's
// preview said "CI is red" of a PR parked on requires_human with every
// check green.
func delegatedPlanParkReason(in delegatedecision.Input) string {
	var parts []string
	if in.ReviewerRequiresHuman {
		why := "the reviewer returned requires_human"
		if f := strings.TrimSpace(in.ReviewerFinding); f != "" {
			why += ": " + f
		}
		parts = append(parts, why)
	}
	if b := delegatedPlanBlockers(in); b != "" {
		parts = append(parts, b)
	}
	return strings.Join(parts, "; ")
}

// delegatedPlanBlockers names what keeps a head from merging, in plain
// words: "CI is red", "it conflicts with the base branch", "the sign-off
// is missing". A head whose checks are still running is not red and is
// not a blocker a direction can name.
func delegatedPlanBlockers(in delegatedecision.Input) string {
	var b []string
	if in.CIRed() {
		b = append(b, "CI is red")
	}
	if in.Conflicting {
		b = append(b, "it conflicts with the base branch")
	}
	if in.DCOMissing {
		b = append(b, "the sign-off is missing")
	}
	return strings.Join(b, " and ")
}

// delegatedPlanIssueRef strips the "(hivecommons/hive#NNNN)" provenance
// a rule's rationale carries for the log; the preview reads better
// without it.
var delegatedPlanIssueRef = regexp.MustCompile(`\s*\([^()]*#\d+\)`)

// delegatedPlanPlain is a rationale or decision text reduced to its
// first clause, without issue references or a trailing full stop.
func delegatedPlanPlain(text string) string {
	text = delegatedPlanIssueRef.ReplaceAllString(strings.TrimSpace(text), "")
	if i := strings.Index(text, "; "); i > 0 {
		text = text[:i]
	}
	return strings.TrimSuffix(strings.TrimSpace(text), ".")
}

// delegatedPlanMergeableAsIs says whether "Approve and let hive merge" is an
// honest alternative: the ladder's own verdict when it ran, otherwise the
// head's facts. A preview that says the head is not mergeable must not
// offer to merge it (hivecommons/hive#15332's dialog).
func delegatedPlanMergeableAsIs(in delegatedecision.Input, d delegatedecision.Decision) bool {
	if in.Kind != delegatedecision.KindPR {
		return false
	}
	if d.Ladder != nil {
		return d.Ladder.Decision == delegatedecision.RuleMergeableAsIs
	}
	return !in.Conflicting && in.CIGreen && !in.DCOMissing
}

// delegatedPlanAlternatives are the other buttons: approve and let hive
// merge (queue-merge, the lead, for a merger), merge now as maintainer,
// send back, close as superseded.
func delegatedPlanAlternatives(in delegatedecision.Input, d delegatedecision.Decision, mergerRole bool, authorLabels config.AuthorLabelsConfig) []StageTrackerDecisionOption {
	if in.Kind != delegatedecision.KindPR {
		return []StageTrackerDecisionOption{
			decisionOption(decisionActionDirection, "Give direction", true, ""),
		}
	}
	opts := delegatedHumanMergeOptions(in, in.Number, mergerRole, authorLabels)
	if d.Verdict == delegatedecision.VerdictApprove {
		// The hive would approve anyway, so "Approve and let hive merge" is
		// the primary button under another name; merge-now is the one
		// alternative left that does something different.
		for i := range opts {
			if opts[i].Action == decisionActionQueueMerge {
				opts = append(opts[:i], opts[i+1:]...)
				break
			}
		}
	}
	return opts
}

// The sentinel in "Let hive decide" (#20376's dialog): the plan said
// "Approve #20376 as it is and let the merge queue merge it" and offered
// "Merge PR…" while the PR wore the sentinel label, and only
// the dialog's chip hinted at it. The sentinel stays a person's gate: the
// plan names the finding, asks for Confirm safe first, and offers no merge.
const (
	// delegatedPlanSentinelFallback names an alert the hive holds no
	// reason for.
	delegatedPlanSentinelFallback = "security-relevant changes"
	// delegatedPlanConfirmVerb is the row's sentinel verb
	// (POST …/sentinel-confirm), the dedicated way a person clears it.
	delegatedPlanConfirmVerb = "Confirm safe"
)

// delegatedPlanApproves reports whether d approves the PR (or queues it):
// the decisions a sentinel alert must stop until a person confirms it.
func delegatedPlanApproves(d delegatedecision.Decision) bool {
	if d.Verdict == delegatedecision.VerdictApprove {
		return true
	}
	for _, a := range d.Actions {
		if a.Kind == delegatedecision.ActionApproveReview {
			return true
		}
	}
	return false
}

// delegatedPlanGateSentinel rewrites a plan for a PR wearing the sentinel
// label: the finding leads WHY; an approval reads as "confirm the finding
// first" and both merge buttons are withdrawn (MergeableAsIs false), so
// the preview never offers an unconfirmed approve or merge. The recorded
// decision itself is unchanged: executeDelegatedDecision already defers the
// approval while the label is on, and the merge paths refuse it
// (sentinelMergeRefusal).
func delegatedPlanGateSentinel(plan *delegatedDecisionPlan, in delegatedecision.Input, d delegatedecision.Decision) {
	if plan == nil || in.Kind != delegatedecision.KindPR || !in.SentinelAlert {
		return
	}
	finding := strings.TrimSpace(in.SentinelReason)
	if finding == "" {
		finding = delegatedPlanSentinelFallback
	}
	plan.SentinelAlert, plan.SentinelFinding = true, finding
	plan.MergeableAsIs = false
	ref := "#" + strconv.Itoa(in.Number)
	why := "Sentinel alert: " + delegatedPlanPlain(finding) + "."
	if delegatedPlanApproves(d) {
		plan.Summary = "Confirm the sentinel finding on " + ref + " first (" + delegatedPlanConfirmVerb + "); hive will not approve or merge it while the alert is open."
		plan.Consequences = []string{
			"Let hive do that records the hive's view only; the sentinel label stays until a person presses " + delegatedPlanConfirmVerb + ".",
			"After " + delegatedPlanConfirmVerb + ", decide again to approve " + ref + ".",
		}
		plan.Why = why
		return
	}
	if plan.Why == "" {
		plan.Why = why
		return
	}
	plan.Why = why + " " + plan.Why
}

// delegatedPlanUncheckedComments is what an approve or merge plan says it
// did not read: the decider sees formal GitHub reviews (the #20074 gate)
// but not the PR conversation, where a maintainer's change request left
// as a plain comment sits unread (#20376).
const delegatedPlanUncheckedComments = "Open maintainer comments not checked: change requests left as PR comments, not GitHub reviews, are not read by this plan. Read the conversation before approving."

// delegatedPlanUnchecked is the caveat for a PR plan that approves or
// offers a merge; "" otherwise.
func delegatedPlanUnchecked(in delegatedecision.Input, d delegatedecision.Decision, mergeable bool) string {
	if in.Kind != delegatedecision.KindPR || (!delegatedPlanApproves(d) && !mergeable) {
		return ""
	}
	return delegatedPlanUncheckedComments
}
