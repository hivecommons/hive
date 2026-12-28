package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueclaim"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Issue claims (hivecommons/hive#8380) — composition root.
//
// The ledger itself lives in pkg/claims; the dashboard owns the relay seam
// (auto-claim on lease, exclusion in selectTask, takeover → yank). This file
// wires the two remaining producers and consumers that only cmd/hive can see:
//   - the scheduler: withhold claimed and kick-listed issues from kicks, list
//     every issue a kick hands one of the hive's own agents, and record the
//     agent claim on its first start signal (#10527); and
//   - GitHub: post the claim / takeover / release comments and labels so a
//     human, a clanker polling the issue, or another hive can see the hold.

// claimsLedgerPath is the ledger's on-disk location (same /data volume as the
// PR-claim ledger and the relay leases; overridable in tests).
var claimsLedgerPath = "/data/issue-claims.json"

// claimsGitHubTimeout bounds each attempt of a best-effort GitHub side
// effect. A multi-step effect (stageWithClaimLabel) budgets each of its
// GitHub steps with it separately, so the budget scales with the number of
// writes the unit makes instead of being shared across them.
const claimsGitHubTimeout = 15 * time.Second

// claimEffectStep budgets one GitHub step of a side effect. The parent's own
// deadline, when it has one, still bounds the step.
func claimEffectStep(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, claimsGitHubTimeout)
}

// Retry policy for the label and stage side effects (hivecommons/hive#14766).
// One 15s attempt was the whole budget: on the hosted hive a startup burst
// serialised behind the per-repo label writer (DefaultMaxWritersPerRepo = 1)
// and the "claimed stage" write of a scanner claim timed out, so the issue
// an agent was already working stayed stage/010-actionable (#14633, #14674)
// until something else touched it. A transient failure — timeout, network,
// rate limit, 5xx, or a journaled attempt whose outcome is uncertain — is
// now retried a bounded number of times with a growing pause. The retries
// run inside the issue's effect queue, so a release scheduled after the
// claim still waits for the claim's labels to land (or give up) first.
var (
	// claimsEffectMu guards the three knobs below: a hook goroutine can
	// outlive the test that started it while a later test swaps them.
	claimsEffectMu sync.RWMutex
	// claimsEffectAttempts is the total number of tries per side effect.
	claimsEffectAttempts = 4
	// claimsEffectBackoff is the pause before the second attempt; each
	// further pause doubles it (2s, 4s, 8s).
	claimsEffectBackoff = 2 * time.Second
	// claimsEffectWait pauses between attempts, returning false when ctx
	// ends first. Tests swap it for an instant no-op.
	claimsEffectWait = func(ctx context.Context, d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
)

// retryClaimEffect runs attempt until it succeeds, fails for a reason that
// is not transient, exhausts claimsEffectAttempts, or ctx ends during a
// pause. It returns the number of attempts made (for the log and tests).
func retryClaimEffect(ctx context.Context, logger *slog.Logger, what, key string, attempt func() error) int {
	claimsEffectMu.RLock()
	attempts, backoff, wait := claimsEffectAttempts, claimsEffectBackoff, claimsEffectWait
	claimsEffectMu.RUnlock()
	for n := 1; ; n++ {
		err := attempt()
		if err == nil {
			return n
		}
		if n >= attempts || !claimEffectRetryable(err) {
			if logger != nil {
				logger.Warn("issue-claims: GitHub side effect failed", "what", what, "issue", key, "attempts", n, "error", err)
			}
			return n
		}
		if logger != nil {
			logger.Info("issue-claims: retrying GitHub side effect", "what", what, "issue", key, "attempt", n, "retry_in", backoff.String(), "error", err)
		}
		if !wait(ctx, backoff) {
			if logger != nil {
				logger.Warn("issue-claims: GitHub side effect abandoned, hub stopping", "what", what, "issue", key, "attempts", n, "error", err)
			}
			return n
		}
		backoff *= 2
	}
}

// claimEffectRetryable reports whether a failed side effect is worth another
// attempt: transient transport failures, or a journaled label mutation whose
// first attempt timed out before GitHub answered (the next attempt reconciles
// against the live issue first, so it is safe to repeat).
func claimEffectRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	return github.IsRetryableError(err) || errors.Is(err, mutation.ErrNeedsReconciliation)
}

// claimEffectQueue runs the GitHub side effects of one issue's ledger
// transitions in the order the ledger fired them, one transition at a time
// per issue; different issues still run concurrently. The hooks used to
// spawn a free goroutine per transition, so a claim's side effects and the
// release of that same claim raced: on hivecommons/hive#14065 the release
// (26s after the claim) re-read the issue, found no `hive/claimed-by-human`
// yet, posted its release marker — and the claim's goroutine, slowed by the
// stage write ahead of it, then applied the label at 12:23:55Z, four
// seconds after the release had finished. The orphaned label kept the
// issue out of every lane until a person noticed (hivecommons/hive#14201).
type claimEffectQueue struct {
	mu      sync.Mutex
	pending map[string][]func()
}

// run schedules fn for key after every fn previously scheduled for key has
// returned. It never waits for GitHub (the ledger fires hooks on the
// claimant's path). One worker drains each active key; a slow GitHub call
// must not turn claim/release churn into a chain of waiting goroutines.
// Pending effects are retained, not dropped: losing a release could leave
// the preceding claim's labels behind. This bounds goroutines per key, not
// pending work or the number of distinct active keys.
func (q *claimEffectQueue) run(key string, fn func()) {
	q.mu.Lock()
	if q.pending == nil {
		q.pending = map[string][]func(){}
	}
	_, running := q.pending[key]
	q.pending[key] = append(q.pending[key], fn)
	q.mu.Unlock()
	if !running {
		go q.drain(key)
	}
}

func (q *claimEffectQueue) drain(key string) {
	for {
		q.mu.Lock()
		pending := q.pending[key]
		if len(pending) == 0 {
			delete(q.pending, key)
			q.mu.Unlock()
			return
		}
		fn := pending[0]
		pending[0] = nil // Do not retain completed claims in the backing array.
		q.pending[key] = pending[1:]
		q.mu.Unlock()
		fn()
	}
}

// buildClaimsLedger constructs the ledger from config, or returns nil when
// `claims.enabled: false`. A corrupt ledger file is logged and the ledger
// starts empty rather than failing boot — losing claims is recoverable (they
// expire and re-form); a hive that will not start is not.
func buildClaimsLedger(cfg *config.Config, logger *slog.Logger) *claims.Ledger {
	if cfg == nil || !cfg.Governor.Claims.IsEnabled() {
		if logger != nil {
			logger.Info("issue-claims: disabled by config")
		}
		return nil
	}
	human, agent, contributor, max := cfg.Governor.Claims.TTLs()
	path := claimsLedgerPath
	ledger, err := claims.New(path, claims.PolicyWith(human, agent, contributor, max), claims.Hooks{})
	if err != nil && logger != nil {
		logger.Warn("issue-claims: could not load persisted ledger, starting empty", "path", path, "error", err)
	}
	if ledger != nil {
		ledger.SetHive(cfg.HiveID)
	}
	return ledger
}

// installClaimAdmissionCheck gates every automated ledger producer on current
// labels, including renewals and forced takeovers. Resolve the client per call
// because App setup can finish after boot.
func installClaimAdmissionCheck(ctx context.Context, ledger *claims.Ledger, client func() *github.Client, cfg *config.Config, gate func(context.Context, string, int) (github.IssueAssignGate, error), claimGate func(context.Context, string, int, string, bool, bool) (string, error), integrationCheck ...func(string, int) string) {
	if ledger == nil || client == nil {
		return
	}
	ledger.SetAdmissionCheck(func(req claims.Request) (string, error) {
		if _, held := ledger.Lookup(req.Repo, req.Issue); !held && !req.PRStarted && !req.Readmit {
			for _, check := range integrationCheck {
				if check != nil {
					if reason := check(req.Repo, req.Issue); reason != "" {
						return reason, nil
					}
				}
			}
		}
		ctx, cancel := context.WithTimeout(ctx, claimsGitHubTimeout)
		defer cancel()
		if cfg != nil && cfg.ForgeKindForRepo(req.Repo) == config.ForgeForgejo {
			if gate == nil {
				return "", fmt.Errorf("live issue gate unavailable for %s", req.Repo)
			}
			result, err := gate(ctx, req.Repo, req.Issue)
			if err != nil || result.Reason != "" {
				return result.Reason, err
			}
			if req.Kind == claims.KindContributor {
				// The same skip decision as the relay's live gate, with the
				// author trust the forge read derived (hivecommons/hive#20885).
				if label, ok := cfg.HubView().MatchContributeSkipLabelFor(result.Labels, result.AuthorTrusted); ok {
					return "contribute skip label: " + label, nil
				}
			}
			if claimGate == nil {
				return "", fmt.Errorf("forge claim safety gate unavailable for %s", req.Repo)
			}
			_, held := ledger.Lookup(req.Repo, req.Issue)
			return claimGate(ctx, req.Repo, req.Issue, req.Holder, !held && !req.PRStarted && !req.Readmit, req.Kind == claims.KindContributor)
		}
		gh := client()
		if gh == nil {
			return "", github.ErrNoGitHubClient
		}
		// A fresh claim with no PR behind it is a dispatch: it also asks
		// whether an open PR already fixes the issue (#14799). A renewal,
		// a PR-backed start signal and the release tick's recheck of live
		// claims do not — the holder's own PR is the open PR. A hive
		// agent's own dispatch and its PR-backed start both refuse an
		// issue that agent filed for outside help.
		prev, held := ledger.Lookup(req.Repo, req.Issue)
		if held {
			// A hive owner's `/unclaim` comment releases the claim whoever
			// holds it, as an owner override with the commenter as the actor
			// (hivecommons/hive#24823). The holder's own renewal and the
			// release tick's recheck are refused with that reason; another
			// claimant goes on as if the issue were free. A lookup failure
			// keeps the claim.
			if owner, oerr := gh.IssueOwnerUnclaimedSince(ctx, req.Repo, req.Issue, prev.ClaimedAt, hiveOwnerCheck(cfg)); oerr == nil && owner != "" && !strings.EqualFold(owner, prev.Holder) {
				reason := claims.OwnerUnclaimReason(owner)
				if ledger.ForceReleaseClaim(prev, owner, reason) {
					slog.Info("[claims] owner /unclaim comment released the claim", "repo", req.Repo, "issue", req.Issue, "holder", prev.Holder, "kind", prev.Kind, "by", owner)
				}
				if strings.EqualFold(req.Holder, prev.Holder) && req.Kind == prev.Kind {
					return reason, nil
				}
				prev, held = ledger.Lookup(req.Repo, req.Issue)
			}
		}
		if held && req.Kind == claims.KindAgent && prev.Kind == claims.KindHuman && !strings.EqualFold(prev.Holder, req.Holder) {
			// The person withdrew their claim with `/unclaim` after the
			// ledger recorded it: release it now rather than refusing
			// agents until its TTL runs out (hivecommons/hive#22182). A
			// lookup failure keeps the claim: unknown is not a verdict.
			if unclaimed, uerr := gh.IssueHumanUnclaimedSince(ctx, req.Repo, req.Issue, prev.Holder, prev.ClaimedAt); uerr == nil && unclaimed {
				if _, _, rerr := ledger.Release(req.Repo, req.Issue, prev.Holder, claims.KindHuman, "/unclaim comment by "+prev.Holder); rerr != nil {
					slog.Warn("[claims] owner /unclaim comment not applied to the ledger", "repo", req.Repo, "issue", req.Issue, "by", prev.Holder, "error", rerr)
				}
				prev, held = ledger.Lookup(req.Repo, req.Issue)
			}
		}
		// A re-record of a lapsed claim under a live lease (Readmit,
		// hivecommons/hive#22701) is a renewal too: the relay may already
		// have opened its own PR for the issue.
		fresh := !held && !req.PRStarted && !req.Readmit
		var reason string
		var err error
		switch {
		case fresh && req.Kind == claims.KindAgent:
			reason, err = gh.IssueStartBlockReason(ctx, req.Repo, req.Issue, req.Holder)
		case fresh && req.Kind == claims.KindContributor:
			// A contributor's fresh claim also waits out the owner grace on
			// an issue an owner, maintainer or this hive filed moments ago
			// (hivecommons/hive#18898).
			reason, err = gh.IssueContributorDispatchBlockReason(ctx, req.Repo, req.Issue)
		case fresh:
			reason, err = gh.IssueDispatchBlockReason(ctx, req.Repo, req.Issue)
		case req.PRStarted && req.Kind == claims.KindAgent:
			reason, err = gh.IssueAgentClaimBlockReason(ctx, req.Repo, req.Issue, req.Holder)
		default:
			reason, err = gh.IssueClaimBlockReason(ctx, req.Repo, req.Issue)
		}
		if err != nil || reason != "" {
			return reason, err
		}
		if req.Kind == claims.KindAgent {
			// An agent never supersedes a person: an owner or maintainer
			// claim made outside the ledger (assignee, `/claim` comment,
			// hand-applied hive/claimed-by-human) refuses an agent's new
			// claim exactly as a KindHuman ledger entry would, whatever
			// order the scanner pass and the person's claim arrived in
			// (hivecommons/hive#22153). A renewal is left alone: the agent
			// already holds the issue. A lookup failure admits, as for a
			// contributor: unknown is not a verdict.
			if held {
				// A person's ledger claim refuses the agent with a reason
				// that names them, not the ledger's bare rank refusal
				// (hivecommons/hive#22182).
				if prev.Kind == claims.KindHuman && !strings.EqualFold(prev.Holder, req.Holder) {
					return claims.HumanClaimReason("claimed in the ledger", prev.Holder), nil
				}
				return "", nil
			}
			human, herr := gh.IssueAgentSessionHumanClaim(ctx, req.Repo, req.Issue, req.Holder)
			if herr != nil {
				return "", nil
			}
			if _, ok := claims.ParseHumanClaimReason(human.Reason); !ok {
				return "", nil
			}
			if handedBackForgeClaim(ledger, cfg, req.Repo, req.Issue, human) || ownerUnclaimedForgeClaim(ctx, gh, cfg, req.Repo, req.Issue, human) || handLabelClaimLapsed(cfg, human, time.Now()) {
				return "", nil
			}
			recordForgeHumanClaim(ledger, cfg, req.Repo, req.Issue, human)
			return human.Reason, nil
		}
		if req.Kind != claims.KindContributor {
			return "", nil
		}
		// A person's claim outside the ledger (assignee, `/claim` comment,
		// hand-applied hive/claimed-by-human) outranks a contributor: it
		// refuses a fresh claim and a renewal, and the release tick then
		// drops the live lease and yanks the task (hivecommons/hive#18899).
		// A lookup failure keeps the claim held: unknown is not a verdict.
		//
		// A contributor claim is an agent SESSION's claim, and on a hive whose
		// Clanker agents run under the owner's login that login is also a
		// person's. The explicit human-claim marker (hive/claimed-by-human
		// applied by hand, or a person's claim in the ledger) therefore
		// refuses the session even when the person is the session's own
		// login (hivecommons/hive#25982).
		human, herr := gh.IssueAgentSessionHumanClaim(ctx, req.Repo, req.Issue, req.Holder)
		if herr != nil {
			return "", nil
		}
		if handedBackForgeClaim(ledger, cfg, req.Repo, req.Issue, human) || ownerUnclaimedForgeClaim(ctx, gh, cfg, req.Repo, req.Issue, human) || handLabelClaimLapsed(cfg, human, time.Now()) {
			return "", nil
		}
		if !held {
			// A refused fresh claim releases nothing, so no release hook
			// records the person's claim: record it here. A held issue's
			// claim is recorded when the release drops the contributor
			// (dashboard contributorReleasedForHumanClaim).
			recordForgeHumanClaim(ledger, cfg, req.Repo, req.Issue, human)
		}
		return human.Reason, nil
	})
}

// hiveOwnerCheck reports whether a GitHub login is one of this hive's owners
// (dashboard.authorized_users entries with the owner role), read from the
// live config on every call so an edit applies without a restart. nil when
// the hive names no owner, so no comments are read for an owner `/unclaim`.
func hiveOwnerCheck(cfg *config.Config) func(string) bool {
	if cfg == nil {
		return nil
	}
	owners := fleetreport.NormalizeLogins(cfg.Dashboard.OwnerLogins())
	if len(owners) == 0 {
		return nil
	}
	return func(login string) bool {
		login = fleetreport.NormalizeLogin(login)
		for _, o := range owners {
			if login != "" && o == login {
				return true
			}
		}
		return false
	}
}

// ownerUnclaimedForgeClaim reports whether a hive owner's standing `/unclaim`
// comment, posted after the person made the forge claim human (an assignment,
// a `/claim` comment, a hand-applied hive/claimed-by-human), ended that claim
// (hivecommons/hive#24823). Only the claimant's own `/unclaim` withdraws a
// `/claim` comment in IssueHumanClaim, and an assignment stands until it is
// removed, so without this the owner's `/unclaim` released the person's
// ledger claim and the same gate read the forge signal again, re-recorded it
// dated before the owner's comment and refused the agent: every later attempt
// released and re-recorded it once more. A claim read from the ledger, an
// undated signal and a lookup failure all keep the claim.
func ownerUnclaimedForgeClaim(ctx context.Context, gh *github.Client, cfg *config.Config, repo string, issue int, human github.HumanClaim) bool {
	if !human.Forge || human.At.IsZero() {
		return false
	}
	owner, err := gh.IssueOwnerUnclaimedSince(ctx, repo, issue, human.At, hiveOwnerCheck(cfg))
	if err != nil || owner == "" {
		return false
	}
	slog.Debug("[claims] owner /unclaim comment ended a forge claim", "repo", repo, "issue", issue, "reason", human.Reason, "by", owner)
	return true
}

// handedBackForgeClaim reports a person's forge claim that was already released
// by hand from the dashboard: the assignment it is read from is still there, and
// must not claim the issue again (hivecommons/hive#26654).
func handedBackForgeClaim(ledger *claims.Ledger, cfg *config.Config, repo string, issue int, human github.HumanClaim) bool {
	login, ok := claims.ParseHumanClaimReason(human.Reason)
	return ok && human.Forge && slices.ContainsFunc(claimRepoSpellings(cfg, repo), func(r string) bool {
		return ledger.HandedBackSince(r, issue, login, human.At)
	})
}

// humanClaimWithdrawn is the claim ledger's side of
// github.Client.SetHumanClaimWithdrawn: a person's forge claim signal (a
// `/claim` comment, an assignment, a hand-applied hive/claimed-by-human) made
// before the hive ended that person's claim on the issue is no claim any more,
// for every reader of the forge signals and not only for the claim gate
// (handedBackForgeClaim). The ledger is resolved per call because it is built
// after the client is first configured.
func humanClaimWithdrawn(ledger func() *claims.Ledger, cfg *config.Config) func(string, int, string, time.Time) bool {
	return func(repo string, issue int, login string, at time.Time) bool {
		l := ledger()
		return l != nil && slices.ContainsFunc(claimRepoSpellings(cfg, repo), func(r string) bool {
			return l.HandedBackSince(r, issue, login, at)
		})
	}
}

// claimRepoSpellings are the names the ledger's writers key one repository by:
// repo as given, then its bare and its owner-qualified name.
func claimRepoSpellings(cfg *config.Config, repo string) []string {
	org := ""
	if cfg != nil {
		org = cfg.Project.Org
	}
	names := []string{repo}
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		names = append(names, repo[i+1:])
	}
	return append(names, qualifyClaimRepo(org, repo))
}

// handLabelClaimLapsed reports whether a hand-applied hive/claimed-by-human
// has outlived the human claim TTL (governor.claims.human_ttl_s) counted from
// when it was applied (hivecommons/hive#25982). The label holds every agent
// lane, the labeler's own sessions included, so it must not hold forever: one
// application is one claim of one TTL, like the dashboard's. A lapsed label
// is no claim; the stage sweep removes it. Every other signal, and an undated
// label, is not judged here.
func handLabelClaimLapsed(cfg *config.Config, human github.HumanClaim, now time.Time) bool {
	if !human.Label || human.At.IsZero() || cfg == nil {
		return false
	}
	ttl, _, _, _ := cfg.Governor.Claims.EffectiveTTLs()
	return ttl > 0 && !now.Before(human.At.Add(ttl))
}

// handLabelClaimTTL is what remains of a hand-applied label's one human claim
// TTL, so the ledger claim recorded from it expires when the label lapses
// (handLabelClaimLapsed) and not a full TTL after it was recorded. 0, the
// ledger's default for the kind, for every other signal.
func handLabelClaimTTL(cfg *config.Config, human github.HumanClaim, now time.Time) time.Duration {
	if !human.Label || human.At.IsZero() || cfg == nil {
		return 0
	}
	ttl, _, _, _ := cfg.Governor.Claims.EffectiveTTLs()
	return max(human.At.Add(ttl).Sub(now), 0)
}

// lookupHumanLabelClaim reads the ledger for the issue a hand-applied
// hive/claimed-by-human was seen on, under both repo spellings the ledger's
// writers use (hivecommons/hive#25982). The label reconciler finds a
// person's claim under either spelling (HasLiveIssueClaim tries both, as
// ledgerClaim does), so the hooks it hands that claim to must read the same
// claim back: a claim keyed by the bare repo name that the hook missed by
// its single spelling would run to its TTL although the person took the
// label off. The claim returned carries the spelling it is keyed by, so a
// release targets that key.
func lookupHumanLabelClaim(l *claims.Ledger, cfg *config.Config, repo string, issue int) (claims.Claim, bool) {
	for _, name := range claimRepoSpellings(cfg, repo) {
		if name == "" {
			continue
		}
		if c, ok := l.Lookup(name, issue); ok {
			return c, true
		}
	}
	return claims.Claim{}, false
}

// humanClaimLabelHooks returns the claim ledger's side of a hand-applied
// hive/claimed-by-human for github.Client.SetHumanClaimLabelHooks
// (hivecommons/hive#25982). The ledger is resolved per call because it is
// built after the client is first configured.
//
// record registers the labeler as the issue's claim holder, dated by the
// label, so the board names who holds the issue and every lane reads the
// hold from the ledger. It answers false, so the sweep removes the label,
// when the label's claim has lapsed (handLabelClaimLapsed), was already released
// by hand (handedBackForgeClaim) or names no person; an issue someone already holds keeps its label — under either repo
// spelling, so a claim the ledger holds under the other one is not recorded
// a second time — and so does one whose ledger write failed: the label is
// then the only record of the claim, and the next sweep tries again.
//
// release ends the person's claim when the label was taken off by hand by the
// holder or by a hive owner (an owner override, audited through the ledger's
// OnOwnerOverride hook). Anyone else's removal releases nothing, as with
// `/unclaim`.
func humanClaimLabelHooks(ledger func() *claims.Ledger, cfg *config.Config) (record func(string, int, github.HumanClaim) bool, release func(string, int, string, time.Time) bool) {
	record = func(repo string, issue int, human github.HumanClaim) bool {
		l := ledger()
		login, ok := claims.ParseHumanClaimReason(human.Reason)
		if l == nil || !ok || !human.Forge || handLabelClaimLapsed(cfg, human, time.Now()) || handedBackForgeClaim(l, cfg, repo, issue, human) {
			return false
		}
		if _, held := lookupHumanLabelClaim(l, cfg, repo, issue); held {
			return true
		}
		res, err := l.Claim(claims.Request{Repo: repo, Issue: issue, Holder: login, Kind: claims.KindHuman, ClaimedAt: human.At, TTL: handLabelClaimTTL(cfg, human, time.Now())})
		if err != nil {
			slog.Warn("[claims] hand-applied human claim label not recorded in the ledger; keeping the label", "repo", repo, "issue", issue, "holder", login, "error", err)
			return true
		}
		return res.Outcome.Changed()
	}
	release = func(repo string, issue int, by string, at time.Time) bool {
		l := ledger()
		by = strings.TrimSpace(by)
		if l == nil || by == "" {
			return false
		}
		prev, held := lookupHumanLabelClaim(l, cfg, repo, issue)
		if !held || prev.Kind != claims.KindHuman || !at.After(prev.ClaimedAt) {
			return false
		}
		reason := claims.HumanClaimLabelRemovedReason(by)
		if strings.EqualFold(by, prev.Holder) {
			_, released, err := l.Release(prev.Repo, issue, prev.Holder, claims.KindHuman, reason)
			if released {
				l.NoteHandedBack(prev)
			}
			if err != nil {
				slog.Warn("[claims] human claim not released after its label was removed", "repo", repo, "issue", issue, "by", by, "error", err)
			}
			return released
		}
		if owner := hiveOwnerCheck(cfg); owner != nil && owner(by) {
			released := l.ForceReleaseClaim(prev, by, reason)
			if released {
				l.NoteHandedBack(prev)
			}
			return released
		}
		return false
	}
	return record, release
}

// recordForgeHumanClaim registers a person's forge claim signal the claim gate
// detected (an assignment, a `/claim` comment, a hand-applied
// hive/claimed-by-human) as a KindHuman ledger claim held by that person and
// dated by the signal, the same claim the dashboard or `hivectl claim`
// records: the tracker row, the activity monitor and the claim history then
// name who holds the issue rather than showing a bare "claimed"
// (hivecommons/hive#22182, hivecommons/hive#22377). A claim read from the
// ledger is not recorded again, so a refusal never renews it. A KindHuman
// request skips the admission check, so this does not recurse.
func recordForgeHumanClaim(ledger *claims.Ledger, cfg *config.Config, repo string, issue int, human github.HumanClaim) {
	login, ok := claims.ParseHumanClaimReason(human.Reason)
	if !ok || !human.Forge {
		return
	}
	if _, err := ledger.Claim(claims.Request{Repo: repo, Issue: issue, Holder: login, Kind: claims.KindHuman, ClaimedAt: human.At, TTL: handLabelClaimTTL(cfg, human, time.Now())}); err != nil {
		slog.Warn("[claims] forge human claim not recorded in the ledger", "repo", repo, "issue", issue, "holder", login, "reason", human.Reason, "error", err)
	}
}

// githubClaimHooks returns the hooks that mirror ledger transitions onto the
// GitHub issue. Every call is best-effort: a failed comment or label never
// affects the ledger, which is authoritative for the hub's own decisions.
// Per issue, the side effects run in ledger order (claimEffectQueue): a
// release only reads the issue once the claim it ends has finished writing.
//
// client is resolved per call because the GitHub client is (re)built after
// boot when App auth completes (see the ghClient swap in main); capturing the
// boot-time pointer would leave the hooks silently inert on App-auth hives.
func githubClaimHooks(ctx context.Context, cfg *config.Config, client func() *github.Client, logger *slog.Logger) claims.Hooks {
	return githubClaimHooksOn(&claimEffectQueue{}, ctx, cfg, client, logger)
}

// githubClaimHooksOn is githubClaimHooks over a caller-owned effect queue, so
// a test can observe when every scheduled side effect has returned.
func githubClaimHooksOn(queue *claimEffectQueue, ctx context.Context, cfg *config.Config, client func() *github.Client, logger *slog.Logger) claims.Hooks {
	if client == nil || cfg == nil {
		return claims.Hooks{}
	}
	comment := cfg.Governor.Claims.CommentEnabled()
	label := cfg.Governor.Claims.LabelEnabled()
	// The ledger folds every transition into one edited comment per issue
	// (hivecommons/hive#16433); off, each transition is its own comment.
	ledgerMode := cfg.GitHub.Notifications.ClaimLedgerEnabled()
	attempt := func(fn func(ctx context.Context, gh *github.Client) error, gh *github.Client) error {
		cctx, cancel := context.WithTimeout(ctx, claimsGitHubTimeout)
		defer cancel()
		return fn(cctx, gh)
	}
	// run retries a transient failure (claimEffectRetryable) up to
	// claimsEffectAttempts times. Comments go through runOnce: a timed-out
	// POST may have landed, and a second copy is worse than a missing one.
	run := func(what string, c claims.Claim, fn func(ctx context.Context, gh *github.Client) error) {
		gh := client()
		if gh == nil {
			return
		}
		retryClaimEffect(ctx, logger, what, c.Key(), func() error { return attempt(fn, gh) })
	}
	runOnce := func(what string, c claims.Claim, fn func(ctx context.Context, gh *github.Client) error) {
		gh := client()
		if gh == nil {
			return
		}
		if err := attempt(fn, gh); err != nil && logger != nil {
			logger.Warn("issue-claims: GitHub side effect failed", "what", what, "issue", c.Key(), "attempts", 1, "error", err)
		}
	}
	// runSteps is run for an effect that budgets its own GitHub steps
	// (stageWithClaimLabel): fn gets the hub context, not one attempt's
	// 15s budget, so its label write and its stage write each get a full
	// claimsGitHubTimeout. Sharing one budget across both starved the stage
	// write under paced GitHub traffic and every retry timed out the same
	// way (hivecommons/hive#25226).
	runSteps := func(what string, c claims.Claim, fn func(ctx context.Context, gh *github.Client) error) {
		gh := client()
		if gh == nil {
			return
		}
		retryClaimEffect(ctx, logger, what, c.Key(), func() error { return fn(ctx, gh) })
	}
	// ledger edits the issue's claim ledger comment for event, posting the
	// one notifying comment a human owed one gets. The edit is retried: a
	// PATCH that lands twice is the same body, unlike a POST.
	ledger := func(what string, event claims.LedgerEvent, notice func(previous string) string) {
		run(what, event.Claim, func(ctx context.Context, gh *github.Client) error {
			res, err := gh.EditIssueMarkerComment(ctx, event.Claim.Repo, event.Claim.Issue, claims.LedgerMarker, func(previous string) string {
				return claims.LedgerComment(previous, event)
			})
			if err != nil {
				return err
			}
			if notice == nil || !res.Found {
				// A freshly created ledger already notified: it carries the
				// same @-mention the standalone comment did.
				return nil
			}
			if body := notice(res.Previous); body != "" {
				return gh.CreateIssueCommentBudgeted(ctx, event.Claim.Repo, event.Claim.Issue, body)
			}
			return nil
		})
	}
	return claims.Hooks{
		OnClaimed: func(c claims.Claim, outcome claims.Outcome) {
			if cfg.ForgeKindForRepo(c.Repo) == config.ForgeForgejo {
				return
			}
			queue.run(c.Key(), func() {
				if outcome == claims.OutcomeClaimed && c.Kind == claims.KindAgent {
					// The claim is final now, so the release of a
					// filed-for-help issue to its filer drops the marker
					// here rather than at admission (hivecommons/hive#23286).
					if gh := client(); gh != nil {
						cctx, cancel := context.WithTimeout(ctx, claimsGitHubTimeout)
						gh.ReleaseFiledForHelpForClaim(cctx, c.Repo, c.Issue, c.Holder)
						cancel()
					}
				}
				if comment && outcome == claims.OutcomeClaimed {
					if ledgerMode {
						ledger("claim ledger", claims.LedgerEvent{Claim: c, At: c.ClaimedAt}, func(previous string) string {
							if claims.LedgerNotifiesHuman(previous, c) {
								return claims.LedgerNoticeComment(c)
							}
							return ""
						})
					} else {
						runOnce("claim comment", c, func(ctx context.Context, gh *github.Client) error {
							return gh.CreateIssueCommentBudgeted(ctx, c.Repo, c.Issue, claims.ClaimComment(c))
						})
					}
				}
				if label {
					// The claim's stage and its "who" label are ONE write
					// (hivecommons/hive#24247): stage/010-actionable must never
					// sit next to a live claim, so the label is applied first
					// and removed again if the stage write fails, rather than
					// leaving the issue mislabelled. The stage is a fact for
					// the engine (ADR-0025): a live claim derives to
					// stage/020-claimed, or stage/030 when it carries PR
					// evidence, replacing whatever stage the issue wears
					// (#12512).
					runSteps("claimed stage and label", c, func(ctx context.Context, gh *github.Client) error {
						return stageWithClaimLabel(ctx, gh, c, nil, logger)
					})
				}
			})
		},
		OnTakenOver: func(now, previous claims.Claim) {
			if cfg.ForgeKindForRepo(now.Repo) == config.ForgeForgejo {
				return
			}
			queue.run(now.Key(), func() {
				if comment {
					if ledgerMode {
						ledger("takeover ledger", claims.LedgerEvent{Claim: now, Previous: previous, At: now.ClaimedAt}, func(string) string {
							// The displaced person must hear it; an edit
							// tells them nothing.
							return claims.LedgerDisplacedNotice(now, previous)
						})
					} else {
						runOnce("takeover comment", now, func(ctx context.Context, gh *github.Client) error {
							return gh.CreateIssueComment(ctx, now.Repo, now.Issue, claims.TakeoverComment(now, previous))
						})
					}
				}
				if label {
					run("preempted label", now, func(ctx context.Context, gh *github.Client) error {
						return gh.AddLabels(ctx, now.Repo, now.Issue, []string{claims.PreemptedLabel(previous.Holder)})
					})
					// As on a fresh claim, the stage and the claimed-by label
					// move together; the displaced holder's label comes off in
					// the same unit (hivecommons/hive#24247).
					runSteps("takeover stage and label", now, func(ctx context.Context, gh *github.Client) error {
						return stageWithClaimLabel(ctx, gh, now, &previous, logger)
					})
				}
			})
		},
		OnReleased: func(c claims.Claim, reason string) {
			if cfg.ForgeKindForRepo(c.Repo) == config.ForgeForgejo {
				return
			}
			queue.run(c.Key(), func() {
				expiredContributor := reason == claims.ReasonExpired && c.Kind == claims.KindContributor
				if expiredContributor && client().ContributorTaskActive(c.Repo, c.Issue, time.Now()) {
					return
				}
				labelsRemoved := !label
				if label {
					// One fresh read, then only the "who" labels still present
					// come off, journaled against that read: the plain remove
					// replayed as "already applied" the second time a claim on
					// the same issue lapsed (hivecommons/hive#12512). The
					// preempted label names the holder this claim DISPLACED,
					// not the holder being released. The claimed-by labels are
					// this claim's own (generic human label plus the retired
					// per-login spelling); another holder's survives. The
					// stage is the engine's: the release is a fact and the
					// engine re-derives the issue (010 while it is open,
					// nothing once it closed).
					run("remove claim labels", c, func(ctx context.Context, gh *github.Client) error {
						remove := gh.ClaimedByLabels(c)
						if c.TakenFrom != "" {
							remove = append(remove, claims.PreemptedLabel(c.TakenFrom))
						}
						if len(remove) == 0 {
							labelsRemoved = true
							return nil
						}
						err := gh.RemoveLabelsFresh(ctx, c.Repo, c.Issue, remove...)
						labelsRemoved = err == nil
						return err
					})
					run("released stage", c, func(ctx context.Context, gh *github.Client) error {
						return gh.StageFacts().ClaimReleased(ctx, gh.IssueStageRef(c.Repo, c.Issue), c.Holder)
					})
				}
				// Every early release needs a marker: the 🔒 comment is
				// never edited (the ledger rewrites it to carry the release
				// marker instead), and issueclaim.Latest otherwise reads
				// the hold as live until until=. This includes relay disconnect,
				// revoke and lease-expiry releases: omitting them starved
				// hive agents while relays flapped (hivecommons/hive#13579).
				// An expired contributor's ledger comment is edited in place so
				// the visible hold ends along with its claimed-by label (#24803).
				// Relay task completions also revoke leases, so share the
				// claim comment budget instead of posting without a cap
				// (hivecommons/hive#13766). If a marker is suppressed,
				// SetIssueClaimLedgerHive still prevents this hive from
				// believing its own stale hold.
				if comment && ledgerMode && expiredContributor && labelsRemoved {
					run("expire contributor ledger", c, func(ctx context.Context, gh *github.Client) error {
						_, err := gh.EditIssueMarkerComment(ctx, c.Repo, c.Issue, claims.LedgerMarker, func(previous string) string {
							marker, ok := issueclaim.ParseMarker(previous)
							if !ok || marker.Kind != string(c.Kind) || marker.Identity != c.Holder ||
								(!marker.StartedAt.IsZero() && !marker.StartedAt.Equal(c.ClaimedAt.Truncate(time.Second))) ||
								(marker.Hive != "" && marker.Hive != c.Hive) ||
								!marker.ExpiresAt.After(c.ClaimedAt) || marker.ExpiresAt.After(c.ExpiresAt) {
								return ""
							}
							return claims.LedgerComment(previous, claims.LedgerEvent{Claim: c, Released: true, Reason: reason, At: c.ExpiresAt})
						})
						return err
					})
				}
				if comment && reason != claims.ReasonExpired {
					if ledgerMode {
						ledger("release ledger", claims.LedgerEvent{Claim: c, Released: true, Reason: reason, At: time.Now()}, nil)
					} else {
						runOnce("release comment", c, func(ctx context.Context, gh *github.Client) error {
							return gh.CreateIssueCommentBudgeted(ctx, c.Repo, c.Issue, claims.ReleaseComment(c, reason))
						})
					}
				}
			})
		},
	}
}

// claimFactFor renders a ledger claim as the fact the stage engine derives a
// stage from (hivecommons/hive#12436): a live claim is stage/020-claimed
// whatever its kind; it is stage/030-pr-in-progress only when the claim
// carries PR evidence (Claim.PRStarted: a PR request naming the issue or a
// start marker naming a branch / PR) — the label promises a PR, so a bare
// agent claim must not wear it (hivecommons/hive#13069). The ledger, not
// the label, is what claim detection reads.
func claimFactFor(c claims.Claim) stageengine.ClaimFact {
	return stageengine.ClaimFact{Holder: c.Holder, Kind: c.Kind, Until: c.ExpiresAt, PRStarted: c.PRStarted}
}

// stageWithClaimLabel writes a claim's claimed-by label and its stage as one
// unit (hivecommons/hive#24247). The label goes on first; if the stage write
// then fails the label is taken off again, so the issue can never wear a live
// claim's label at stage/010-actionable. previous, on a takeover, has its own
// claimed-by label removed in the same unit. Every call is best-effort from the
// caller's point of view: the ledger stays authoritative either way, and
// Activity Detail now renders a live claim from the ledger even when the label
// write failed.
//
// Each GitHub step (the label writes, the stage write, the rollback) gets a
// claimsGitHubTimeout of its own. One budget shared across the label and
// stage writes left the stage write only what the label writes had not
// spent: under paced GitHub traffic it ran out on every one of the four
// attempts, the label was rolled back each time, and the claimed issue stayed
// stage/010-actionable (hivecommons/hive#25226, after the same coupling bit
// the rollback in #24534). ctx is the caller's unbudgeted context; a deadline
// it carries still bounds every step.
func stageWithClaimLabel(ctx context.Context, gh *github.Client, c claims.Claim, previous *claims.Claim, logger *slog.Logger) error {
	if gh == nil {
		return nil
	}
	labelErr := func() error {
		lctx, cancel := claimEffectStep(ctx)
		defer cancel()
		if previous != nil && previous.Holder != "" {
			if err := gh.RemoveClaimedByLabel(lctx, previous.Repo, previous.Issue, *previous); err != nil {
				return err
			}
		}
		_, _, err := gh.ApplyClaimedByLabel(lctx, c.Repo, c.Issue, c)
		return err
	}()
	// The stage is written even when the label write failed: the claim record
	// is what Activity Detail renders, and a stage without its modifier is
	// the safe half of the pair (hivecommons/hive#24247).
	sctx, cancelStage := claimEffectStep(ctx)
	stageErr := gh.StageFacts().Claimed(sctx, gh.IssueStageRef(c.Repo, c.Issue), claimFactFor(c))
	cancelStage()
	if stageErr != nil {
		// The stage could not be written, so the claim's label must not stay:
		// that is exactly stage/010-actionable sitting next to a live claim.
		// The rollback gets a budget of its own (hivecommons/hive#24534): a
		// stage write that failed by timing out, or a caller whose own
		// deadline has passed, would otherwise hand the rollback an
		// already-expired context, and it failed every time with "context
		// deadline exceeded".
		if labels := gh.ClaimedByLabels(c); len(labels) > 0 {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimsGitHubTimeout)
			rerr := gh.RemoveLabelsFresh(rctx, c.Repo, c.Issue, labels...) // writeback:solicited rollback of the label this claim hook just wrote
			cancel()
			if rerr != nil && logger != nil {
				logger.Warn("issue-claims: claim label rollback after stage write failure failed",
					"issue", c.Key(), "labels", labels, "error", rerr)
			}
		}
		return stageErr
	}
	return labelErr
}

// claimsInflightLookup makes the ledger a scheduler in-flight source: an
// issue with a live claim held by anyone, or a live kick listing (#10527), is
// withheld from kicks. Agent claims and listings are included on purpose — the
// agent that holds it already has the kick, and a second agent must not be
// handed the same issue.
func claimsInflightLookup(ledger *claims.Ledger, org string) scheduler.InflightLookup {
	if ledger == nil {
		return nil
	}
	return func(issue github.Issue) (string, bool) {
		if issue.Number <= 0 {
			return "", false
		}
		c, ok := ledger.Lookup(issue.Repo, issue.Number)
		if !ok && org != "" && !strings.Contains(issue.Repo, "/") {
			c, ok = ledger.Lookup(org+"/"+issue.Repo, issue.Number)
		}
		if ok {
			return fmt.Sprintf("claimed by %s (%s) until %s", c.Holder, c.Kind, c.ExpiresAt.UTC().Format(time.RFC3339)), true
		}
		li, ok := ledger.Listed(issue.Repo, issue.Number)
		if !ok && org != "" && !strings.Contains(issue.Repo, "/") {
			li, ok = ledger.Listed(org+"/"+issue.Repo, issue.Number)
		}
		if ok {
			return fmt.Sprintf("listed in a live kick to %s until %s", li.Holder, li.ExpiresAt.UTC().Format(time.RFC3339)), true
		}
		return "", false
	}
}

// claimsPRLeaseLookup adapts the worker-claim ledger to the scheduler's
// busy-branch guard (hivecommons/hive#18488): a live claim on a PR or its
// linked issue means a worker is on that branch. Only real claims count —
// a kick listing is not a worker — and the holding agent is reported so the
// guard can ignore the kicked agent's own claim.
func claimsPRLeaseLookup(ledger *claims.Ledger, org string) scheduler.PRLeaseLookup {
	if ledger == nil {
		return nil
	}
	return func(repo string, number int) (string, string, bool) {
		if number <= 0 {
			return "", "", false
		}
		c, ok := ledger.Lookup(repo, number)
		if !ok && org != "" && !strings.Contains(repo, "/") {
			c, ok = ledger.Lookup(org+"/"+repo, number)
		}
		if !ok {
			return "", "", false
		}
		holderAgent := ""
		if c.Kind == claims.KindAgent {
			holderAgent = c.HolderID
			if holderAgent == "" {
				holderAgent = c.Holder
			}
		}
		return fmt.Sprintf("%s (%s) until %s", c.Holder, c.Kind, c.ExpiresAt.UTC().Format(time.RFC3339)), holderAgent, true
	}
}

// composeInflight ORs several in-flight lookups; nil entries are skipped.
func composeInflight(lookups ...scheduler.InflightLookup) scheduler.InflightLookup {
	var live []scheduler.InflightLookup
	for _, fn := range lookups {
		if fn != nil {
			live = append(live, fn)
		}
	}
	if len(live) == 0 {
		return nil
	}
	return func(issue github.Issue) (string, bool) {
		for _, fn := range live {
			if holder, ok := fn(issue); ok {
				return holder, true
			}
		}
		return "", false
	}
}

// recordAgentKickListings records a kick listing for every issue a delivered
// kick named (#10527). A listing posts nothing on GitHub and is not a claim
// attempt: a kick names up to governor.kick_limits.max_issues issues and the
// agent starts on few of them, so claiming the whole list put a 🔒 comment on
// every listed issue every agent TTL and made the escalation gate count
// issues nobody started. The listing keeps the issue out of other agents'
// kicks while this one is live, but on offer to workers; the agent's first start
// signal on it (recordAgentStart) records the real claim.
//
// Kick refs carry github.Issue.Repo, which is the bare project.repos entry on
// a default config; the relay keys claims on owner/repo, so the repo is
// qualified with org here or the two sides would never see each other.
func recordAgentKickListings(dashSrv *dashboard.Server, org, agentName string, issueRefs []string, deliveredAt time.Time, logger *slog.Logger) {
	ledger := dashSrv.IssueClaims()
	if ledger == nil || agentName == "" {
		return
	}
	for _, raw := range issueRefs {
		ref, ok := worksource.ParseKey(raw)
		if !ok || !ref.IsGitHubIssue() {
			continue
		}
		if _, listed := ledger.MarkKickListed(qualifyClaimRepo(org, ref.Repo), ref.Number, agentName, deliveredAt); !listed && logger != nil {
			logger.Debug("issue-claims: kick named an issue someone else holds; not listed", "agent", agentName, "issue", raw)
		}
	}
}

// recordAgentStart is the start-signal seam (#10527): the agent's own request
// shows it STARTING the issue — a claim request, a comment with an explicit
// start statement, or a pull-request request naming it (never a report-only
// comment or a label request; see pkg/github/agent_start_hook.go). The first such signal on an issue a kick
// listed to the agent records the agent claim (comment and label included)
// that the escalation gate counts; a later one renews it. A signal on an
// issue no kick listed to the agent records nothing — except the filed-claim
// signal (hivecommons/hive#17299): the agent filed that issue itself as its
// own next step and claimed it in the same request, so no kick could have
// listed it; the filing is its listing, and the claim is recorded like a
// kicked issue's first start (admission check included).
func recordAgentStart(ledger *claims.Ledger, org, agentName, repo string, issue int, signal string, logger *slog.Logger) {
	if ledger == nil || agentName == "" || issue <= 0 {
		return
	}
	qualified := qualifyClaimRepo(org, repo)
	if signal == github.AgentStartSignalClaim {
		// The pre-write atomic gate (issueClaimCommit) already recorded this
		// exact claim: renewing it again would repeat the admission read for
		// no state change and re-fire the label hook.
		if c, held := ledger.Lookup(qualified, issue); held && c.Kind == claims.KindAgent && c.Holder == agentName {
			return
		}
	}
	if signal == github.AgentStartSignalFiledClaim {
		if _, listed := ledger.MarkListed(qualified, issue, agentName); !listed && logger != nil {
			logger.Debug("issue-claims: self-filed issue someone else holds; not listed", "agent", agentName, "repo", repo, "issue", issue)
		}
	}
	res, started, err := ledger.ClaimOnStart(qualified, issue, agentName, github.StartSignalIsPREvidence(signal))
	if logger == nil || !started {
		return
	}
	if err != nil {
		logger.Warn("issue-claims: agent claim not recorded", "agent", agentName, "repo", repo, "issue", issue, "signal", signal, "error", err)
		return
	}
	switch res.Outcome {
	case claims.OutcomeRefused, claims.OutcomeHeld:
		// Refused by admission (res.Reason set: hold, needs-human, a park
		// label, a never-claim label such as `epic`, or the number is a
		// pull request) or by another holder's live claim.
		logger.Warn("issue-claims: agent start signal did not record a claim",
			"agent", agentName, "repo", repo, "issue", issue, "signal", signal, "reason", res.Reason, "holder", res.Claim.Holder, "kind", res.Claim.Kind)
	case claims.OutcomeClaimed, claims.OutcomeTakenOver:
		logger.Info("issue-claims: agent claim recorded on start signal", "agent", agentName, "issue", res.Claim.Key(), "signal", signal)
	}
}

// recordPRBlocked marks agentName's live claims on issues as waiting for the
// open pull request blockingPR, so the escalation gate does not count them as
// claims that moved nothing.
func recordPRBlocked(ledger *claims.Ledger, org, agentName, repo string, blockingPR int, issues []int, logger *slog.Logger) {
	if ledger == nil {
		return
	}
	qualified := qualifyClaimRepo(org, repo)
	for _, n := range issues {
		if ledger.NotePRBlocked(qualified, n, agentName, blockingPR) && logger != nil {
			logger.Info("issue-claims: claim not counted for escalation, its pull request waits for an open one that edits the same files",
				"agent", agentName, "issue", claims.Key(qualified, n), "blocking_pr", blockingPR)
		}
	}
}

// qualifyClaimRepo qualifies a bare repo name with org.
func qualifyClaimRepo(org, repo string) string {
	repo = strings.TrimSpace(repo)
	if org != "" && repo != "" && !strings.Contains(repo, "/") {
		return org + "/" + repo
	}
	return repo
}

// churnSinceDirection is churn without the pull requests a standing owner
// direction on the issue already answered, the rule the contributor queue
// applies (dashboard issueNeedsHumanTriage). fullRepo is owner/repo.
func churnSinceDirection(store *stagelabels.Store, fullRepo string, number int, churn github.IssueChurn) github.IssueChurn {
	rec, _ := store.Get(stagelabels.Key(fullRepo, number))
	return churn.Since(rec.StandingDirectionAt())
}

// issueClaimCommit adapts the ledger to the GitHub client's pre-write atomic
// claim guard (github.Client.SetIssueClaimCommit). A `claim` request calls it
// BEFORE writing an ownership label or stage fact, so two autoscaled replicas
// that both saw the issue as unclaimed cannot both proceed. The gate is
// serialised by the ledger: it admits the agent a kick already listed, or
// lists an unheld issue to the first claimant. The loser gets won=false and
// the winner's name, and its request is denied. With no ledger installed the
// legacy label-first path is preserved.
func issueClaimCommit(ledger func() *claims.Ledger, org string) github.IssueClaimCommit {
	if ledger == nil {
		return nil
	}
	return func(_ context.Context, repo string, number int, agent string) (bool, string, error) {
		l := ledger()
		if l == nil {
			// Claims disabled: admit, and tell the relay no ledger hook
			// will follow (hivecommons/hive#23286).
			return true, github.IssueClaimUnrecorded, nil
		}
		qualified := qualifyClaimRepo(org, repo)
		res, started, err := l.ClaimOnStartOrList(qualified, number, agent, false)
		if err != nil {
			return false, "", err
		}
		if started && res.Outcome.Changed() {
			return true, "", nil
		}
		if res.Reason != "" {
			return false, "", &github.IssueClaimRefusalError{Reason: res.Reason}
		}
		return false, res.Claim.Holder, nil
	}
}

// issueClaimRelease adapts the ledger to the GitHub client's `/unclaim` hook
// (github.Client.SetIssueClaimRelease). It releases only a live agent claim
// held by exactly the agent that asked, so no agent can drop the claim of a
// person, a contributor or another agent (hivecommons/hive#25645).
func issueClaimRelease(ledger func() *claims.Ledger, org string) github.IssueClaimRelease {
	return func(repo string, number int, agent string) bool {
		l := ledger()
		if l == nil {
			return false
		}
		held, ok := l.Lookup(qualifyClaimRepo(org, repo), number)
		if !ok || held.Kind != claims.KindAgent || held.Holder != agent {
			return false
		}
		return l.ReleaseClaimRevision(held, claims.ReasonHolderReleased)
	}
}

// issueClaimLane resolves an agent to the lane that owns its claim label: a
// materialized replica ("scanner-2") to its base ("scanner"), an ordinary
// agent to itself, and a replica already scaled out of the config to its
// derived base (claims.ReplicaBase). Every replica of a lane therefore writes
// and recognises ONE `hive/claimed-by-<lane>` label.
func issueClaimLane(cfg *config.Config) func(string) string {
	return func(agent string) string {
		agent = strings.TrimSpace(agent)
		if cfg == nil || agent == "" {
			return agent
		}
		if ac, ok := cfg.Agents[agent]; ok {
			if ac.ReplicaOf != "" {
				return ac.ReplicaOf
			}
			return agent
		}
		return claims.ReplicaBase(agent)
	}
}

// ledgerClaimLookup adapts the ledger to the GitHub client's fallback claim
// source (github.Client.SetIssueClaimLedger): the enumeration-time claim
// read and the in-progress sweep see a ledger claim whose 🔒 marker comment
// was never posted (per-issue comment budget, forge write failure) instead
// of reading "no claim" and flipping stage/020-claimed back to actionable.
// The ledger is resolved per call because it is built after the client can
// first be configured.
func ledgerClaimLookup(ledger func() *claims.Ledger) func(repo string, number int) (issueclaim.Claim, bool) {
	if ledger == nil {
		return nil
	}
	return func(repo string, number int) (issueclaim.Claim, bool) {
		l := ledger()
		if l == nil || number <= 0 {
			return issueclaim.Claim{}, false
		}
		c, ok := l.Lookup(repo, number)
		if !ok {
			return issueclaim.Claim{}, false
		}
		return issueclaim.Claim{
			Identity:  c.Holder,
			StartedAt: c.ClaimedAt,
			ExpiresAt: c.ExpiresAt,
			Source:    issueclaim.SourceLease,
			Kind:      string(c.Kind),
			Hive:      c.Hive,
			Tier:      c.Tier,
			Verified:  c.Verified,
			PRRepo:    c.PRRepo,
			PRNumber:  c.PRNumber,
		}, true
	}
}

// releaseClaimsOnAgentRelaunch wires the agent manager's relaunch notice to
// the ledger: a fresh CLI process means the context that claimed an issue is
// gone, so its KindAgent claims are released at once instead of parking the
// issue at stage/020-claimed until the agent TTL lapses. Live case
// (hivecommons/hive, 2026-10-20): the scanner claimed #13083 at 14:21Z, two
// image rollouts relaunched every agent by 15:35Z, and the issue sat
// claimed-by-scanner with nothing working it until the 16:21Z until=.
func releaseClaimsOnAgentRelaunch(mgr crux.Host, ledger func() *claims.Ledger, logger *slog.Logger) {
	if mgr == nil || ledger == nil {
		return
	}
	mgr.SetRelaunchObserver(agentRelaunchReleaser(ledger, logger))
}

// agentRelaunchReleaser is the relaunch observer body: release the agent's
// KindAgent claims (nothing else) and log which issues went back.
func agentRelaunchReleaser(ledger func() *claims.Ledger, logger *slog.Logger) func(agentName string) {
	return func(agentName string) {
		l := ledger()
		if l == nil {
			return
		}
		released := l.ReleaseAgentClaims(agentName, claims.ReasonHolderRelaunched)
		if len(released) == 0 || logger == nil {
			return
		}
		keys := make([]string, 0, len(released))
		for _, c := range released {
			keys = append(keys, c.Key())
		}
		logger.Info("issue-claims: released agent claims on relaunch", "agent", agentName, "issues", keys)
	}
}

// laneGuardedClaimCommit refuses an agent's claim on an issue a lane worker
// holds, before the ledger records it: one issue, one worker, whichever way it
// was taken. laneHolder names the holder of owner/repo#number.
func laneGuardedClaimCommit(next github.IssueClaimCommit, org string, laneHolder func(repo string, number int) (string, bool)) github.IssueClaimCommit {
	if next == nil || laneHolder == nil {
		return next
	}
	return func(ctx context.Context, repo string, number int, agent string) (bool, string, error) {
		if holder, held := laneHolder(qualifyClaimRepo(org, repo), number); held {
			return false, "", &github.IssueClaimRefusalError{Reason: "issue is already being worked: " + holder}
		}
		return next(ctx, repo, number, agent)
	}
}
