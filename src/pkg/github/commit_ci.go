package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/cistatus"
)

const (
	requiredChecksForbiddenTTLEnv     = "HIVE_REQUIRED_CHECKS_FORBIDDEN_TTL"
	defaultRequiredChecksForbiddenTTL = time.Hour
)

type requiredChecksForbiddenCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
	now     func() time.Time
	ttl     time.Duration
}

var sharedRequiredChecksForbiddenCache = newRequiredChecksForbiddenCache()

func newRequiredChecksForbiddenCache() *requiredChecksForbiddenCache {
	return &requiredChecksForbiddenCache{
		entries: map[string]time.Time{},
		now:     time.Now,
		ttl:     durationFromEnv(requiredChecksForbiddenTTLEnv, defaultRequiredChecksForbiddenTTL),
	}
}

func (c *requiredChecksForbiddenCache) get(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	until, ok := c.entries[key]
	if !ok {
		return false
	}
	if c.now().After(until) {
		delete(c.entries, key)
		return false
	}
	return true
}

func (c *requiredChecksForbiddenCache) put(key string) {
	if c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.entries[key] = c.now().Add(c.ttl)
	c.mu.Unlock()
}

// CommitCIState is the shared CI-evaluation result behind the self-merge
// sweep's commitGreen (pkg/github/automerge) and the merge-request watcher's
// positive-confirmation gate (merge_ci_gate.go, #6173). It walks the commit
// statuses and check runs on a SHA exactly as commitGreen always has, and
// additionally reports HOW MUCH evidence it saw and which required checks
// never reported at all, so a caller that must fail closed on "no CI" can do
// so without a second round of API calls.
//
// It lives in this package rather than in automerge because automerge imports
// this package (the transport, the ignore lists) and the watcher lives here;
// a core both can call has to sit below both.
type CommitCIState struct {
	// Reporting is a read-only consistency observation, not CI success.
	Reporting []CIReportingObservation
	// Green is true when every gating status/check run has succeeded (or is
	// ignorable). Reason names the first blocker when false: "status-pending",
	// "check-pending", "status-<state>" or "check-<conclusion>". Zero statuses
	// and zero check runs is Green HERE (the sweep runs behind GitHub's own
	// mergeable gate); only the watcher treats that as unverified.
	Green  bool
	Reason string
	// Evidence counts every commit status and check run observed on the SHA,
	// gating or not, in any state. Zero means GitHub has NOTHING to say about
	// this commit: no workflow ever produced a job for it.
	Evidence int
	// SuccessfulCIEvidence counts completed successful, non-meta check runs on
	// the SHA. Status contexts and merge/deploy metadata do not count toward
	// the positive evidence gate for unprotected or unknown required-check sets.
	SuccessfulCIEvidence int
	// IgnoredMetaContexts names pending/failing metadata contexts ignored while
	// the required-check set is unknown or empty and server-side enforcement is
	// authoritative.
	IgnoredMetaContexts []string
	// RequiredFromConfig is true when the required set the walk gated on came
	// from auto_merge.required_checks rather than the branch's protection
	// (CommitCIOptions.RequiredKnownFromConfig), so a MissingRequired name
	// may simply not exist on this repo.
	RequiredFromConfig bool
	// MissingRequired lists the config/protection-declared required check
	// names (when that set is known) for which NO status and NO check run
	// exists on the SHA. A required check that has not been created yet is
	// "expected" in GitHub's vocabulary: not failed, not passed, not present.
	MissingRequired []string
	// SkippedByDesign lists required names that no check run reported but that
	// CommitCIOptions.SkippedByDesign vouched for; they do not block.
	SkippedByDesign []string
	// Observed names every status context/check-run name seen on the SHA.
	Observed map[string]bool
	// SkippedCheckRuns names every completed check run on the SHA that
	// concluded `skipped`, gating or not. A job whose `if:` skipped it
	// reports under its own name, so a required context the job would
	// have produced through a reusable workflow ("<job> / <inner job>")
	// never appears (hivecommons/hive#22898); SkippedProducer reads it.
	SkippedCheckRuns map[string]bool
	// NotGreen names every status context and check run on the SHA that is
	// red or still running, gating or not (for a check run, the run the walk
	// judged). A caller asking about one named check reads it here: Reason
	// names only the first blocker.
	NotGreen map[string]bool
	// FailingNonRequired names the completed-red statuses/check runs on the
	// SHA that the required-only gate skipped (RequiredKnown and not in the
	// required set; meta contexts excepted), sorted. They never block the
	// merge, but a PR carrying one is not "all green" to a reader of the
	// check rollup, so the stage engine keeps it out of the merge-queue
	// stage (hivecommons/hive#12457).
	FailingNonRequired []string
	// InFlight counts every pending commit status and every not-yet-completed
	// check run on the SHA, gating or not. Unlike Reason it includes the
	// non-required checks skipped when RequiredKnown, so a caller can tell
	// "a required check is missing while CI is still running" from "a
	// required check is missing and nothing on the head will ever report".
	InFlight int
	// InFlightMeta is the part of InFlight that is a merge gate or a mirror
	// (isMetaCheck: Prow's tide among them) and not a test. Tide stays pending
	// on a pull request that never gets its labels, so a caller asking "are
	// the tests over" leaves these out (hivecommons/hive#28351).
	InFlightMeta int
	// WallTime is how long CI took on a green head, first check run to last,
	// re-runs left out (ciWallTime); zero when it is not green or not known.
	WallTime time.Duration
	// EarliestActivity is the earliest status created_at / check-run
	// started_at observed on the SHA (zero when none carries a timestamp).
	// Every one of them postdates the push, so it is a safe lower bound on
	// how long the head has existed.
	EarliestActivity time.Time
	// HeadTimeAheadBy is how far CommitCIOptions.HeadPushedAt was ahead of
	// the host clock when min_head_age was evaluated (#16143). Non-zero means
	// the head's age was not evaluable from GitHub's timestamp and the hold
	// was measured from HeadFirstSeenAt instead; callers log it so a
	// skew-handled head is distinguishable from a normally aged one.
	HeadTimeAheadBy time.Duration
}

// SkippedProducer returns the name of the skipped job that would have
// produced the required context missing on this head, or "" when none did.
// A job that calls a reusable workflow reports its inner jobs as
// "<job> / <inner job>"; when the caller job is skipped GitHub creates one
// check run named "<job>" with conclusion skipped and never creates the
// inner context, so no push, re-run or label brings it back while the
// job's condition stays false (a fork head a workflow refuses, for one).
// A skipped check run with the missing name itself also counts, though
// the walk reads that one as present. The longest match wins.
func (st CommitCIState) SkippedProducer(missing string) string {
	missing = strings.TrimSpace(missing)
	if missing == "" {
		return ""
	}
	best := ""
	for name := range st.SkippedCheckRuns {
		if name == "" {
			continue
		}
		if name == missing || strings.HasPrefix(missing, name+" / ") {
			if len(name) > len(best) {
				best = name
			}
		}
	}
	return best
}

// OnlyMetaChecksInFlight reports whether every check still running on the
// head is a merge gate or a mirror (the InFlightMeta part of InFlight) and
// no test is. A caller asking "are the tests over" gets its answer here:
// Prow's tide stays pending on a pull request that never gets its labels,
// so it is not waited for (hivecommons/hive#28351).
func (st CommitCIState) OnlyMetaChecksInFlight() bool {
	return st.InFlight == st.InFlightMeta
}

// CommitCIOptions carries policy facts that are known to callers before the
// commit-status/check-run walk starts.
type CommitCIOptions struct {
	// PRNumber enables bounded, exact-current-head reporting reconciliation.
	// Commit-only/base observations retain their existing behavior.
	PRNumber                int
	Required                map[string]bool
	RequiredKnown           bool
	RequiredKnownFromConfig bool
	ExpectedChecks          map[string]bool
	// UnknownRequiredChecksServerEnforced means the caller will attempt the
	// merge and rely on GitHub's merge endpoint to reject unsatisfied required
	// checks when the required set cannot be discovered. In that mode,
	// completed failures do not block locally; pending checks still do.
	UnknownRequiredChecksServerEnforced bool
	// FailOnAnyFailedCheck makes a completed failure or timed_out check run
	// block even when it is not in the known required set (ignorable and meta
	// checks excepted), so a red non-required check cannot be merged past (#12101).
	FailOnAnyFailedCheck bool
	// SkippedByDesign names required contexts the caller verified are skipped
	// by their workflow on this head; when one has no check run it is treated
	// as satisfied rather than missing (#12004).
	SkippedByDesign map[string]bool
	MinHeadAge      time.Duration
	HeadPushedAt    time.Time
	// HeadFirstSeenAt is the host-clock time the caller first observed this
	// head. It is consulted only when HeadPushedAt is ahead of the host clock
	// (GitHub's server-generated timestamps running ahead of this host,
	// #16143): the hold is then measured from it instead of being skipped. A
	// zero value is the first observation, so the head is held for one
	// min_head_age window from now.
	HeadFirstSeenAt time.Time
	Now             func() time.Time
	// RequireEvidence fails closed when no real successful CI check-run evidence
	// exists. It is used when GitHub reports a known empty required-check set or
	// the set is unknown, so Hive still requires positive CI evidence instead of
	// treating absent CI or metadata-only statuses as green.
	RequireEvidence bool
	// RequiredKnownEmpty means GitHub reported a known-empty required-check
	// set (unprotected base, or protection without required checks). The
	// server then enforces nothing, so completed non-ignorable CI failures
	// must block locally even when UnknownRequiredChecksServerEnforced is set
	// for metadata handling.
	RequiredKnownEmpty bool
	// NoServerBackstop says the local gate is the only gate for this head: the
	// required set is known to be empty, so the merge endpoint enforces nothing.
	// A cancelled non-ignorable check-run then blocks as check-cancelled instead
	// of carrying no verdict. RequiredKnownEmpty implies it; callers that collapse
	// a known-empty set into requiredKnown=false without RequiredKnownEmpty (to
	// keep metadata contexts in play) set this one instead.
	NoServerBackstop bool
}

func RequiredStatusCheckContexts(ctx context.Context, client *gh.Client, owner, repo, branch string, configSet map[string]bool, configKnown bool) (map[string]bool, bool) {
	required, known, _, _ := RequiredStatusCheckContextsDetailed(ctx, client, owner, repo, branch, configSet, configKnown)
	return required, known
}

// RequiredStatusCheckContextsDetailed returns the branch-protection-required
// status/check contexts. GitHub branch protection is authoritative when it
// lists required checks; the non-admin branch and rules endpoints are
// fallbacks when protection cannot be read, and the config set is the final
// operator-declared fallback. A classic "nothing required" answer defers to
// the branch's rulesets when they list required checks
// (rulesetRequiredWhenClassicEmpty).
func RequiredStatusCheckContextsDetailed(ctx context.Context, client *gh.Client, owner, repo, branch string, configSet map[string]bool, configKnown bool) (required map[string]bool, known bool, fromConfig bool, fallback bool) {
	required, known, fromConfig, fallback, _ = RequiredStatusCheckContextsDetailedWithSource(ctx, client, owner, repo, branch, configSet, configKnown)
	return required, known, fromConfig, fallback
}

func RequiredStatusCheckContextsDetailedWithSource(ctx context.Context, client *gh.Client, owner, repo, branch string, configSet map[string]bool, configKnown bool) (required map[string]bool, known bool, fromConfig bool, fallback bool, source string) {
	required, known, fromConfig, fallback, source, _ = RequiredStatusCheckPolicy(ctx, client, owner, repo, branch, configSet, configKnown)
	return
}

// RequiredStatusCheckPolicy preserves producer bindings from the very same
// authoritative read as the compatibility name-set APIs. Config fallback is
// deliberately distinguished from observed forge policy.
func RequiredStatusCheckPolicy(ctx context.Context, client *gh.Client, owner, repo, branch string, configSet map[string]bool, configKnown bool) (required map[string]bool, known bool, fromConfig bool, fallback bool, source string, bindings []PRRequiredCheck) {
	fallbackConfig := func() (map[string]bool, bool, bool, bool, string, []PRRequiredCheck) {
		if configKnown {
			return configSet, true, true, true, "config", nil
		}
		return nil, false, false, false, "none", nil
	}
	if client == nil || strings.TrimSpace(branch) == "" {
		return fallbackConfig()
	}
	cacheKey := requiredChecksForbiddenCacheKey(client, owner, repo, branch)
	if !sharedRequiredChecksForbiddenCache.get(cacheKey) {
		names, checks, err := requiredStatusChecksFromProtectionEndpoint(ctx, client, owner, repo, branch)
		if err == nil {
			if len(names) == 0 {
				rules, ok, bindings, rulesErr := rulesetRequiredWhenClassicEmpty(ctx, client, owner, repo, branch)
				if ok {
					return rules, true, false, false, "rules", bindings
				}
				if rulesErr != nil {
					return fallbackConfig()
				}
			}
			return names, true, false, false, "protection", checks
		}
		if errors.Is(err, gh.ErrBranchNotProtected) {
			rules, ok, bindings, rulesErr := rulesetRequiredWhenClassicEmpty(ctx, client, owner, repo, branch)
			if ok {
				return rules, true, false, false, "rules", bindings
			}
			if rulesErr != nil {
				return fallbackConfig()
			}
			return map[string]bool{}, true, false, false, "protection-unprotected", nil
		}
		if isRequiredChecksForbiddenCacheable(err) {
			sharedRequiredChecksForbiddenCache.put(cacheKey)
		}
	}

	if branchRequired, branchKnown, err, checks := requiredStatusChecksFromBranchEndpointWithBindings(ctx, client, owner, repo, branch); err == nil && branchKnown {
		if len(branchRequired) == 0 {
			rules, ok, bindings, rulesErr := rulesetRequiredWhenClassicEmpty(ctx, client, owner, repo, branch)
			if ok {
				return rules, true, false, false, "rules", bindings
			}
			if rulesErr != nil {
				return fallbackConfig()
			}
		}
		return branchRequired, true, false, false, "branch", checks
	}
	if rulesRequired, rulesKnown, err, checks := requiredStatusChecksFromRulesEndpointWithBindings(ctx, client, owner, repo, branch); err == nil && rulesKnown {
		return rulesRequired, true, false, false, "rules", checks
	}
	return fallbackConfig()
}

// isRulesEndpointNotFound reports a plain 404 from GET rules/branches/{branch},
// returned by older GitHub Enterprise instances without the rulesets REST API
// (and minimal classic-only test fixtures). Any other error — 5xx, 403, rate
// limit, timeout, transport or decode failure — means rulesets could not be
// read and must never be mistaken for "nothing required".
func isRulesEndpointNotFound(err error) bool {
	var er *gh.ErrorResponse
	return errors.As(err, &er) && er.Response != nil && er.Response.StatusCode == http.StatusNotFound
}

// rulesetRequiredWhenClassicEmpty reads the ruleset required checks for a
// branch whose classic answer was "nothing required": an unprotected branch,
// or protection (or the branch payload's protection, `enabled:false`) without
// required checks. Classic protection never lists ruleset rules, so on a
// rulesets-only repository that answer is not authoritative; GitHub still
// enforces the ruleset's checks at merge time (projectbluefin/testsuite and
// bluefin-bling read as known-empty and their held fork runs were never
// approved).
//
// It returns ok=true when rulesets list at least one required check, ok=false
// with err=nil when rulesets answered cleanly with no required checks (or 404
// where the rulesets endpoint is absent), and ok=false with err!=nil when
// reading rulesets failed so callers fall back to config or unknown instead of
// treating a rules-read error as "nothing required".
func rulesetRequiredWhenClassicEmpty(ctx context.Context, client *gh.Client, owner, repo, branch string) (map[string]bool, bool, []PRRequiredCheck, error) {
	rules, known, err, bindings := requiredStatusChecksFromRulesEndpointWithBindings(ctx, client, owner, repo, branch)
	if err != nil {
		if isRulesEndpointNotFound(err) {
			return nil, false, nil, nil
		}
		return nil, false, nil, err
	}
	if !known || len(rules) == 0 {
		return nil, false, nil, nil
	}
	return rules, true, bindings, nil
}

func requiredContextsFromRequiredStatusChecks(contexts *[]string, checks *[]*gh.RequiredStatusCheck) map[string]bool {
	required := make(map[string]bool)
	if contexts != nil {
		for _, name := range *contexts {
			if strings.TrimSpace(name) != "" {
				required[name] = true
			}
		}
	}
	if checks != nil {
		for _, check := range *checks {
			if check == nil || strings.TrimSpace(check.Context) == "" {
				continue
			}
			required[check.Context] = true
		}
	}
	return required
}

func requiredStatusChecksFromBranchEndpointWithBindings(ctx context.Context, client *gh.Client, owner, repo, branch string) (map[string]bool, bool, error, []PRRequiredCheck) {
	if client == nil || strings.TrimSpace(branch) == "" {
		return nil, false, nil, nil
	}
	path := fmt.Sprintf("repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch))
	req, err := client.NewRequest("GET", path, nil)
	if err != nil {
		return nil, false, err, nil
	}
	var resp struct {
		Protected  bool `json:"protected"`
		Protection *struct {
			RequiredStatusChecks *struct {
				Contexts []string            `json:"contexts"`
				Checks   []requiredCheckWire `json:"checks"`
			} `json:"required_status_checks"`
		} `json:"protection"`
	}
	if _, err := client.Do(ctx, req, &resp); err != nil {
		return nil, false, err, nil
	}
	if !resp.Protected {
		return map[string]bool{}, true, nil, nil
	}
	if resp.Protection == nil || resp.Protection.RequiredStatusChecks == nil {
		return nil, false, nil, nil
	}
	required := make(map[string]bool)
	for _, name := range resp.Protection.RequiredStatusChecks.Contexts {
		if strings.TrimSpace(name) != "" {
			required[name] = true
		}
	}
	for _, check := range resp.Protection.RequiredStatusChecks.Checks {
		if strings.TrimSpace(check.Context) != "" {
			required[check.Context] = true
		}
	}
	contexts := resp.Protection.RequiredStatusChecks.Contexts
	return required, true, nil, bindingsFromWire(contexts, resp.Protection.RequiredStatusChecks.Checks)
}

func requiredStatusChecksFromRulesEndpointWithBindings(ctx context.Context, client *gh.Client, owner, repo, branch string) (map[string]bool, bool, error, []PRRequiredCheck) {
	if client == nil || strings.TrimSpace(branch) == "" {
		return nil, false, nil, nil
	}
	path := fmt.Sprintf("repos/%s/%s/rules/branches/%s", owner, repo, url.PathEscape(branch))
	req, err := client.NewRequest("GET", path, nil)
	if err != nil {
		return nil, false, err, nil
	}
	var payload any
	if _, err := client.Do(ctx, req, &payload); err != nil {
		return nil, false, err, nil
	}
	required := make(map[string]bool)
	known := collectRequiredStatusCheckRules(payload, required)
	if !known {
		return nil, false, nil, nil
	}
	return required, true, nil, requiredBindingsFromRules(payload)
}

func collectRequiredStatusCheckRules(v any, required map[string]bool) bool {
	switch x := v.(type) {
	case []any:
		known := false
		for _, item := range x {
			if collectRequiredStatusCheckRules(item, required) {
				known = true
			}
		}
		return known
	case map[string]any:
		if typ, _ := x["type"].(string); typ == "required_status_checks" {
			known := true
			addRequiredStatusCheckContexts(x["parameters"], required)
			addRequiredStatusCheckContexts(x["required_status_checks"], required)
			return known
		}
		if rules, ok := x["rules"]; ok {
			return collectRequiredStatusCheckRules(rules, required)
		}
		return false
	default:
		return false
	}
}

func addRequiredStatusCheckContexts(v any, required map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		addRequiredStatusCheckContexts(x["required_status_checks"], required)
		addRequiredStatusCheckContexts(x["required_status_check_contexts"], required)
		if context, _ := x["context"].(string); strings.TrimSpace(context) != "" {
			required[context] = true
		}
	case []any:
		for _, item := range x {
			addRequiredStatusCheckContexts(item, required)
		}
	case []string:
		for _, context := range x {
			if strings.TrimSpace(context) != "" {
				required[context] = true
			}
		}
	case string:
		if strings.TrimSpace(x) != "" {
			required[x] = true
		}
	}
}

func requiredChecksForbiddenCacheKey(client *gh.Client, owner, repo, branch string) string {
	host := ""
	if client != nil && client.BaseURL != nil {
		host = strings.ToLower(client.BaseURL.Host)
	}
	clientID := fmt.Sprintf("%p", client)
	return clientID + ":" + host + ":" +
		strings.ToLower(strings.TrimSpace(owner)) + "/" +
		strings.ToLower(strings.TrimSpace(repo)) + "#" +
		strings.TrimSpace(branch)
}

func isRequiredChecksForbiddenCacheable(err error) bool {
	var er *gh.ErrorResponse
	if !errors.As(err, &er) || er.Response == nil {
		return false
	}
	switch er.Response.StatusCode {
	case http.StatusForbidden, http.StatusNotFound:
		return true
	default:
		return false
	}
}

func resetRequiredChecksForbiddenCacheForTest(now func() time.Time, ttl time.Duration) func() {
	old := sharedRequiredChecksForbiddenCache
	sharedRequiredChecksForbiddenCache = &requiredChecksForbiddenCache{entries: map[string]time.Time{}, now: now, ttl: ttl}
	return func() { sharedRequiredChecksForbiddenCache = old }
}

// HeadCommitPushedAt is the CommitCIOptions.HeadPushedAt source for the
// min_head_age gate (hivecommons/hive#12557): the committer date of the head
// commit sha, never the PR's updated_at. updated_at bumps on every label,
// comment and review — including the hive's own stage-regressed comments — so
// measuring head age from it let the gate reset its own clock forever.
//
// A committer date can predate the push (an old branch opened as a PR), so
// the result is clamped to no earlier than the PR's created_at. A lookup
// failure or a commit without a committer date returns an error and the zero
// time; callers choose their own fallback.
func HeadCommitPushedAt(ctx context.Context, client *gh.Client, owner, repo, sha string, pr *gh.PullRequest) (time.Time, error) {
	if client == nil {
		return time.Time{}, ErrNoGitHubClient
	}
	if strings.TrimSpace(sha) == "" {
		return time.Time{}, errors.New("head commit time: empty head SHA")
	}
	commit, _, err := client.Git.GetCommit(ctx, owner, repo, sha)
	if err != nil {
		return time.Time{}, fmt.Errorf("head commit time for %s/%s@%s: %w", owner, repo, shortSHA(sha), err)
	}
	at := commit.GetCommitter().GetDate().Time
	if at.IsZero() {
		return time.Time{}, fmt.Errorf("head commit time for %s/%s@%s: commit has no committer date", owner, repo, shortSHA(sha))
	}
	if created := pr.GetCreatedAt().Time; at.Before(created) {
		at = created
	}
	return at, nil
}

// EvaluateCommitCI walks every commit status and check run on sha and reports
// the CommitCIState. required/requiredKnown come from
// RequiredStatusCheckContexts. When requiredKnown is false and
// UnknownRequiredChecksServerEnforced is set, completed failing checks do not
// block: the merge call is the source of truth for required checks. Pending
// real CI statuses/check-runs still block so the sweep does not race in-flight
// CI, while known metadata contexts are ignored. Without that option, or when
// RequiredKnownEmpty says the server enforces nothing, completed failures
// still block locally (the older fail-closed positive-evidence policy),
// except a cancelled check run, which carries no verdict when the required
// set is unknown and the server enforces it; with no server backstop
// (RequiredKnownEmpty or NoServerBackstop) a cancelled non-ignorable check
// still blocks as check-cancelled.
// Later blockers are still walked after the first so that Evidence and
// MissingRequired are complete for the caller. A non-nil error means the
// evidence could not be gathered; Reason then names the failing API
// ("status-check" or "check-runs").
func EvaluateCommitCI(ctx context.Context, client *gh.Client, owner, repo, sha string, opts CommitCIOptions) (CommitCIState, error) {
	var st CommitCIState
	st.RequiredFromConfig = opts.RequiredKnownFromConfig
	if client == nil {
		st.Reason = "status-check"
		return st, ErrNoGitHubClient
	}
	required := opts.Required
	requiredKnown := opts.RequiredKnown
	serverEnforcedUnknown := opts.UnknownRequiredChecksServerEnforced
	// Metadata contexts are skipped whenever the required set is not a concrete
	// list: either the server will enforce it, or it is known to be empty.
	ignoreMetaContexts := serverEnforcedUnknown || opts.RequiredKnownEmpty
	blockCompletedFailures := !serverEnforcedUnknown || opts.RequiredKnownEmpty
	// A cancelled run only carries no verdict when the merge endpoint still
	// enforces the real required checks; with a known-empty set nothing does.
	blockCancelled := opts.RequiredKnownEmpty || opts.NoServerBackstop
	seen := make(map[string]bool)
	notGreen := make(map[string]bool)
	st.NotGreen = notGreen
	requiredSuccess := make(map[string]bool)
	ignoredMeta := make(map[string]bool)
	st.Observed = seen
	failingNonRequired := make(map[string]bool)
	rememberFailingNonRequired := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || failingNonRequired[name] || isMetaCheck(name) {
			return
		}
		failingNonRequired[name] = true
		st.FailingNonRequired = append(st.FailingNonRequired, name)
	}
	rememberIgnoredMeta := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || ignoredMeta[name] {
			return
		}
		ignoredMeta[name] = true
		st.IgnoredMetaContexts = append(st.IgnoredMetaContexts, name)
	}
	// block records the first blocker; later ones are still walked so that
	// Evidence/seen are complete for the caller.
	block := func(reason string) {
		if st.Reason == "" {
			st.Reason = reason
		}
	}

	statusOpts := &gh.ListOptions{PerPage: 100}
	var allStatuses []*gh.RepoStatus
	for {
		status, resp, err := client.Repositories.GetCombinedStatus(ctx, owner, repo, sha, statusOpts)
		if err != nil {
			st.Reason = "status-check"
			return st, err
		}
		allStatuses = append(allStatuses, status.Statuses...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		statusOpts.Page = resp.NextPage
	}

	checkOpts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var allCheckRuns []*gh.CheckRun
	for {
		checkRuns, resp, err := client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, checkOpts)
		if err != nil {
			st.Reason = "check-runs"
			return st, err
		}
		allCheckRuns = append(allCheckRuns, checkRuns.CheckRuns...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		checkOpts.Page = resp.NextPage
	}

	allCheckRuns = checkRunsOnHead(allCheckRuns, sha)
	if opts.PRNumber > 0 {
		var requiredNames map[string]bool
		if requiredKnown {
			requiredNames = required
		}
		allCheckRuns = checkRunsForPR(ctx, client, owner, repo, allCheckRuns, opts.PRNumber, requiredNames)
	}
	dcoSatisfied := dcoContextSucceeded(allStatuses, allCheckRuns)

	noteActivity := func(at time.Time) {
		if !at.IsZero() && (st.EarliestActivity.IsZero() || at.Before(st.EarliestActivity)) {
			st.EarliestActivity = at
		}
	}

	for _, s := range allStatuses {
		ctxName := s.GetContext()
		st.Evidence++
		seen[ctxName] = true
		if s.GetState() != "success" {
			notGreen[ctxName] = true
		}
		noteActivity(s.GetCreatedAt().Time)
		if s.GetState() == "pending" {
			st.InFlight++
			if isMetaCheck(ctxName) {
				st.InFlightMeta++
			}
		}
		if requiredKnown {
			// Required-checks-only gating: skip anything not on the
			// branch's actual required list, no matter its state.
			if !required[ctxName] {
				if state := s.GetState(); state == "failure" || state == "error" {
					rememberFailingNonRequired(ctxName)
				}
				continue
			}
		} else if shouldIgnoreMetaContextForServerEnforcement(ctxName, ignoreMetaContexts, dcoSatisfied) {
			if s.GetState() != "success" {
				rememberIgnoredMeta(ctxName)
			}
			continue
		} else if !serverEnforcedUnknown && isMetaCheck(ctxName) {
			continue
		}
		switch s.GetState() {
		case "success":
			if requiredKnown && required[ctxName] {
				requiredSuccess[ctxName] = true
			}
		case "pending":
			if requiredKnown {
				block("required-check-pending:" + ctxName)
			} else {
				block("status-pending")
			}
		default: // "failure", "error"
			if requiredKnown {
				block("required-check-failing:" + ctxName)
			} else if blockCompletedFailures && !isIgnorableCICheck(ctxName) {
				block("status-" + s.GetState())
			}
		}
	}

	var pendingReporting []*gh.CheckRun
	// checkRunsForPR above already dropped the foreign runs that must not hide
	// a required red; a non-required check keeps the newest run of any suite.
	for _, cr := range latestCheckRunsByNameAndApp(allCheckRuns) {
		name := cr.GetName()
		st.Evidence++
		seen[name] = true
		if cr.GetStatus() != "completed" || checkConclusionIsRed(cr.GetConclusion()) {
			notGreen[name] = true
		}
		noteActivity(cr.GetStartedAt().Time)
		if cr.GetStatus() != "completed" {
			st.InFlight++
			if isMetaCheck(name) {
				st.InFlightMeta++
			}
		} else if strings.EqualFold(cr.GetConclusion(), CheckConclusionSkipped) {
			if st.SkippedCheckRuns == nil {
				st.SkippedCheckRuns = make(map[string]bool)
			}
			st.SkippedCheckRuns[name] = true
		}
		if requiredKnown {
			if !required[name] {
				if cr.GetStatus() == "completed" && checkConclusionIsRed(cr.GetConclusion()) {
					rememberFailingNonRequired(name)
				}
				if opts.FailOnAnyFailedCheck && cr.GetStatus() == "completed" && !isIgnorableCICheck(name) {
					if c := cr.GetConclusion(); c == "failure" || c == "timed_out" {
						block("check-failing:" + name)
					}
				}
				continue
			}
		} else if shouldIgnoreMetaContextForServerEnforcement(name, ignoreMetaContexts, dcoSatisfied) {
			if cr.GetStatus() != "completed" || (cr.GetConclusion() != "success" && cr.GetConclusion() != "neutral" && cr.GetConclusion() != "skipped") {
				rememberIgnoredMeta(name)
			}
			continue
		} else if !serverEnforcedUnknown && isMetaCheck(name) {
			continue
		}
		if cr.GetStatus() != "completed" {
			if !requiredKnown && !serverEnforcedUnknown && isIgnorableCICheck(name) {
				continue
			}
			if requiredKnown {
				block("required-check-pending:" + name)
			} else {
				block("check-pending")
			}
			if opts.PRNumber > 0 && (st.Reason == "check-pending" || strings.HasPrefix(st.Reason, "required-check-pending:")) {
				pendingReporting = append(pendingReporting, cr)
			}
			continue
		}
		switch cr.GetConclusion() {
		case "success":
			if !isMetaCheck(name) && !isIgnorableCICheck(name) && !isDCOContext(name) {
				st.SuccessfulCIEvidence++
			}
			if requiredKnown && required[name] {
				requiredSuccess[name] = true
			}
		case CheckConclusionNeutral, CheckConclusionSkipped: // non-blocking; the CI track reads CheckConclusionNonBlocking
		case "cancelled":
			// A cancelled run (e.g. an advisory job that hit its timeout)
			// carries no verdict of its own, like opaqueWorkflowRuns. With the
			// required set known it is still a required failure, and with no
			// server backstop it blocks locally like any other failure.
			if requiredKnown {
				block("required-check-failing:" + name)
			} else if blockCancelled && !isIgnorableCICheck(name) {
				block("check-cancelled")
			}
		default:
			if requiredKnown {
				block("required-check-failing:" + name)
			} else if blockCompletedFailures && !isIgnorableCICheck(name) {
				block("check-" + cr.GetConclusion())
			}
		}
	}

	if requiredKnown {
		for name := range required {
			if seen[name] {
				continue
			}
			if opts.SkippedByDesign[name] {
				st.SkippedByDesign = append(st.SkippedByDesign, name)
				continue
			}
			st.MissingRequired = append(st.MissingRequired, name)
		}
		sort.Strings(st.MissingRequired)
		sort.Strings(st.SkippedByDesign)
		if len(st.MissingRequired) > 0 {
			// A context the drift guard proved no workflow publishes is not
			// CI still running; say so, so the board stops reading it as a
			// flake (hivecommons/pluk: protection required `test (22)` but
			// the workflow only ever published `test (ubuntu-latest, 22)`).
			// cistatus.RequiredCheckMissingReason applies the refinement.
			block(cistatus.RequiredCheckMissingReason(owner+"/"+repo, st.MissingRequired[0]))
		}
	}

	if !requiredKnown && !serverEnforcedUnknown && st.Reason == "" {
		missingExpected := make([]string, 0)
		for name := range opts.ExpectedChecks {
			if !seen[name] {
				missingExpected = append(missingExpected, name)
			}
		}
		sort.Strings(missingExpected)
		if len(missingExpected) > 0 {
			block("pending: " + missingExpected[0] + " has not started")
		}
	}

	if st.Reason == "" && opts.RequireEvidence && st.SuccessfulCIEvidence == 0 {
		block("ci-unverified")
	}
	sort.Strings(st.IgnoredMetaContexts)
	sort.Strings(st.FailingNonRequired)

	if st.Reason == "" && opts.MinHeadAge > 0 && !opts.HeadPushedAt.IsZero() {
		now := opts.Now
		if now == nil {
			now = time.Now
		}
		age := now().Sub(opts.HeadPushedAt)
		// A head time ahead of the host clock is skew between GitHub's
		// server-generated timestamps and this host (#16143), not a fresh
		// push, and the host cannot measure age from it. The hold is not
		// skipped: when the required set is unknown it is the only cover for
		// slow check-runs that have not registered yet. Age is measured from
		// the host-clock first observation instead, which can over-hold by at
		// most one min_head_age window and never clamps to "pushed 0s ago"
		// for the whole skew.
		skewed := age < 0
		if skewed {
			st.HeadTimeAheadBy = -age
			age = 0
			if !opts.HeadFirstSeenAt.IsZero() {
				age = max(now().Sub(opts.HeadFirstSeenAt), 0)
			}
		}
		configRequiredAllGreen := opts.RequiredKnownFromConfig && len(required) > 0 && len(requiredSuccess) == len(required) && len(st.MissingRequired) == 0
		if age < opts.MinHeadAge && !configRequiredAllGreen {
			if skewed {
				block(fmt.Sprintf("pending: head time ahead of host clock; head first seen %s ago (< min_head_age)", age.Round(time.Second)))
			} else {
				block(fmt.Sprintf("pending: head pushed %s ago (< min_head_age)", age.Round(time.Second)))
			}
		}
	}
	if st.Green = st.Reason == ""; st.Green {
		st.WallTime = ciWallTime(allCheckRuns)
	}
	if len(pendingReporting) > 0 {
		st.Reporting = sharedCIReportingCache.observe(ctx, client, owner, repo, sha, opts, pendingReporting)
		if reason := ciReportingReason(st.Reporting); reason != "" {
			st.Reason = reason
		}
	}
	if opts.PRNumber > 0 {
		// The structured stall a merge verdict carries (CIReportingStallFor);
		// display only, it changes no verdict here.
		recordedAt := time.Now()
		if opts.Now != nil {
			recordedAt = opts.Now()
		}
		sharedCIReportingStalls.record(owner, repo, opts.PRNumber, sha, st.Reason, st.Reporting, recordedAt)
	}
	return st, nil
}

// checkConclusionIsRed reports whether a completed check-run conclusion
// renders as a red ✗ in GitHub's check rollup.
func checkConclusionIsRed(conclusion string) bool {
	switch conclusion {
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure", "stale":
		return true
	}
	return false
}

func dcoContextSucceeded(statuses []*gh.RepoStatus, checkRuns []*gh.CheckRun) bool {
	for _, s := range statuses {
		if isDCOContext(s.GetContext()) && s.GetState() == "success" {
			return true
		}
	}
	for _, cr := range latestCheckRunsByNameAndApp(checkRuns) {
		if isDCOContext(cr.GetName()) && cr.GetStatus() == "completed" && cr.GetConclusion() == "success" {
			return true
		}
	}
	return false
}

func shouldIgnoreMetaContextForServerEnforcement(name string, serverEnforcedUnknown, dcoSatisfied bool) bool {
	if !serverEnforcedUnknown {
		return false
	}
	if isMetaCheck(name) || isIgnorableCICheck(name) {
		return true
	}
	return isDCOContext(name) && dcoSatisfied
}

func isDCOContext(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "dco")
}

// IsDCOContext reports whether a status context / check-run name is a DCO
// gate (`dco` from Prow's plugin, `DCO` from the DCO GitHub App).
func IsDCOContext(name string) bool { return isDCOContext(name) }

// isProwMergeGateContext reports the commit statuses Prow posts as merge
// gates rather than tests: `tide` stays pending until the PR carries
// lgtm/approved and every presubmit is green; `enforce-guardrails` mirrors
// repository policy.
func isProwMergeGateContext(name string) bool {
	switch strings.TrimSpace(name) {
	case "tide", "enforce-guardrails":
		return true
	}
	return false
}

// IsMergeGateContext reports whether a status context / check-run name is a
// merge gate rather than a test: Prow's `tide` and `enforce-guardrails`
// statuses plus the DCO sign-off gate (`dco` / `DCO`). The dashboard's CI
// tally leaves these out of its count, its pending names and its lane state
// (hivecommons/hive: "CI 18/19 · 'tide' running" on a PR whose tests were
// all green); merge eligibility still enforces them separately.
func IsMergeGateContext(name string) bool {
	return isProwMergeGateContext(name) || isDCOContext(name)
}

// CommitCIReasonIsPending reports whether a commit-CI skip reason means the
// checks are still running or not yet reported, as opposed to failing.
func CommitCIReasonIsPending(reason string) bool { return commitCIReasonIsPending(reason) }

func commitCIReasonIsPending(reason string) bool { return cistatus.ReasonIsPending(reason) }

// ExpectedCommitChecksFromRef returns the check-run names that should appear on
// a candidate commit when the required-checks set is not known. It intentionally
// ignores meta/allowed-noise checks and reference check-runs that completed as
// skipped/neutral, because those do not establish work that must start on every
// candidate head.
func ExpectedCommitChecksFromRef(ctx context.Context, client *gh.Client, owner, repo, ref string) (map[string]bool, error) {
	if client == nil {
		return nil, ErrNoGitHubClient
	}
	if strings.TrimSpace(ref) == "" {
		return nil, nil
	}
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var allCheckRuns []*gh.CheckRun
	for {
		checkRuns, resp, err := client.Checks.ListCheckRunsForRef(ctx, owner, repo, ref, opts)
		if err != nil {
			return nil, err
		}
		if checkRuns != nil {
			allCheckRuns = append(allCheckRuns, checkRuns.CheckRuns...)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	expected := make(map[string]bool)
	for _, cr := range latestCheckRunsByNameAndApp(allCheckRuns) {
		name := cr.GetName()
		if name == "" || len(cr.PullRequests) == 0 || isMetaCheck(name) || isIgnorableCICheck(name) {
			continue
		}
		if cr.GetStatus() == "completed" {
			switch cr.GetConclusion() {
			case "neutral", "skipped":
				continue
			}
		}
		expected[name] = true
	}
	return filterPostMergeOnlyWorkflowChecks(ctx, client, owner, repo, ref, expected), nil
}

// postMergeOnlyPullRequestTypes are pull_request activity types that can only
// ever fire after a PR has already been merged or closed (#9794). A workflow
// whose sole trigger is pull_request restricted to these types can never
// produce a check run on a PR's pre-merge head, so treating one of its checks
// as "expected" deadlocks the merge CI gate waiting for something that can
// never start (hivecommons/hotshot's close-linked-issues.yml, triggered only
// by `pull_request: types: [closed]`, is the case that surfaced this).
var postMergeOnlyPullRequestTypes = map[string]bool{
	"closed": true,
}

// filterPostMergeOnlyWorkflowChecks removes any check name from expected whose
// originating workflow's only trigger is a pull_request event restricted to
// postMergeOnlyPullRequestTypes. Discovering the originating workflow and
// parsing it both call the GitHub API; any failure along that path (listing
// workflow runs/jobs, fetching the workflow file, or parsing its YAML) leaves
// the affected name(s) in expected untouched. Fail-safe here means "keep
// waiting", never "stop waiting", since a wrongly-dropped check would let the
// merge gate pass CI that never actually ran.
func filterPostMergeOnlyWorkflowChecks(ctx context.Context, client *gh.Client, owner, repo, ref string, expected map[string]bool) map[string]bool {
	if len(expected) == 0 || client == nil {
		return expected
	}
	jobPaths, err := workflowPathsForJobNames(ctx, client, owner, repo, ref, expected)
	if err != nil || len(jobPaths) == 0 {
		return expected
	}
	postMergeOnlyPath := make(map[string]bool, len(jobPaths))
	for _, path := range jobPaths {
		if _, done := postMergeOnlyPath[path]; done {
			continue
		}
		fc, _, _, cerr := client.Repositories.GetContents(ctx, owner, repo, path, &gh.RepositoryContentGetOptions{Ref: ref})
		if cerr != nil || fc == nil {
			postMergeOnlyPath[path] = false
			continue
		}
		doc, derr := fc.GetContent()
		if derr != nil {
			postMergeOnlyPath[path] = false
			continue
		}
		only, perr := workflowIsPostMergeOnly([]byte(doc))
		postMergeOnlyPath[path] = perr == nil && only
	}
	filtered := make(map[string]bool, len(expected))
	for name := range expected {
		if path, ok := jobPaths[name]; ok && postMergeOnlyPath[path] {
			continue
		}
		filtered[name] = true
	}
	return filtered
}

// workflowPathsForJobNames maps each check name in names to the repository
// path of the workflow file that produced it, by cross-referencing the
// workflow runs and jobs on ref. Names with no matching job (e.g. checks
// reported by something other than an Actions workflow) are simply absent
// from the result, which filterPostMergeOnlyWorkflowChecks treats as
// "leave unchanged".
func workflowPathsForJobNames(ctx context.Context, client *gh.Client, owner, repo, ref string, names map[string]bool) (map[string]string, error) {
	runs, _, err := client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:     ref,
		ListOptions: gh.ListOptions{PerPage: workflowRunsPerPage},
	})
	if err != nil {
		return nil, err
	}
	if runs == nil || len(runs.WorkflowRuns) == 0 {
		return nil, nil
	}
	paths := make(map[string]string)
	for _, run := range runs.WorkflowRuns {
		if run == nil || run.GetPath() == "" {
			continue
		}
		remaining := false
		for name := range names {
			if _, have := paths[name]; !have {
				remaining = true
				break
			}
		}
		if !remaining {
			break
		}
		jobsOpts := &gh.ListWorkflowJobsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
		for {
			jobs, resp, jerr := client.Actions.ListWorkflowJobs(ctx, owner, repo, run.GetID(), jobsOpts)
			if jerr != nil {
				// Leave this run's jobs unmapped rather than failing the whole
				// lookup; any of its names simply stay in the expected set.
				break
			}
			if jobs != nil {
				for _, job := range jobs.Jobs {
					if job == nil {
						continue
					}
					if name := job.GetName(); names[name] {
						paths[name] = run.GetPath()
					}
				}
			}
			if resp == nil || resp.NextPage == 0 {
				break
			}
			jobsOpts.Page = resp.NextPage
		}
	}
	return paths, nil
}

// workflowTriggerEvent is one entry of a workflow file's top-level `on:`
// block: the event name, plus its `types:` list when present (only
// pull_request's types are consulted today).
type workflowTriggerEvent struct {
	name  string
	types []string
}

// parseWorkflowTriggerEvents extracts the top-level `on:` trigger events (and,
// for pull_request, its `types:` list) from a workflow file's raw YAML. It
// supports all three shapes GitHub accepts: a bare scalar (`on: push`), a
// sequence (`on: [push, pull_request]`), and a mapping with per-event config
// (`on: {pull_request: {types: [closed]}}`).
func parseWorkflowTriggerEvents(doc []byte) ([]workflowTriggerEvent, error) {
	var root struct {
		On yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(doc, &root); err != nil {
		return nil, err
	}
	node := root.On
	switch node.Kind {
	case 0:
		return nil, nil
	case yaml.ScalarNode:
		return []workflowTriggerEvent{{name: node.Value}}, nil
	case yaml.SequenceNode:
		events := make([]workflowTriggerEvent, 0, len(node.Content))
		for _, item := range node.Content {
			events = append(events, workflowTriggerEvent{name: item.Value})
		}
		return events, nil
	case yaml.MappingNode:
		events := make([]workflowTriggerEvent, 0, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			ev := workflowTriggerEvent{name: node.Content[i].Value}
			if val := node.Content[i+1]; val.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(val.Content); j += 2 {
					if val.Content[j].Value == "types" && val.Content[j+1].Kind == yaml.SequenceNode {
						for _, t := range val.Content[j+1].Content {
							ev.types = append(ev.types, t.Value)
						}
					}
				}
			}
			events = append(events, ev)
		}
		return events, nil
	default:
		return nil, fmt.Errorf("unsupported \"on:\" node kind %v", node.Kind)
	}
}

// workflowIsPostMergeOnly reports whether the workflow described by doc has
// exactly one trigger, pull_request, restricted to activity types that only
// fire after a PR is already merged/closed (postMergeOnlyPullRequestTypes).
// `on: pull_request` with no explicit types (GitHub's default of opened/
// synchronize/reopened) and any workflow with an additional trigger both
// return false: this must be conservative, since a false positive here would
// silence a real, currently-waitable check.
func workflowIsPostMergeOnly(doc []byte) (bool, error) {
	events, err := parseWorkflowTriggerEvents(doc)
	if err != nil {
		return false, err
	}
	if len(events) != 1 || events[0].name != "pull_request" || len(events[0].types) == 0 {
		return false, nil
	}
	for _, t := range events[0].types {
		if !postMergeOnlyPullRequestTypes[strings.TrimSpace(t)] {
			return false, nil
		}
	}
	return true, nil
}

func ExpectedCommitChecksFromLatestMergedPR(ctx context.Context, client *gh.Client, owner, repo, base string) (map[string]bool, error) {
	ref, err := LatestMergedPRHead(ctx, client, owner, repo, base)
	if err != nil || ref == "" {
		return nil, err
	}
	return ExpectedCommitChecksFromRef(ctx, client, owner, repo, ref)
}

func LatestMergedPRHead(ctx context.Context, client *gh.Client, owner, repo, base string) (string, error) {
	if client == nil {
		return "", ErrNoGitHubClient
	}
	if strings.TrimSpace(base) == "" {
		return "", nil
	}
	opts := &gh.PullRequestListOptions{
		State:     "closed",
		Base:      base,
		Sort:      "updated",
		Direction: "desc",
		ListOptions: gh.ListOptions{
			PerPage: 30,
		},
	}
	for {
		prs, resp, err := client.PullRequests.List(ctx, owner, repo, opts)
		if err != nil {
			return "", err
		}
		for _, pr := range prs {
			if pr == nil || pr.GetMergedAt().IsZero() {
				continue
			}
			if pr.GetHead() != nil && strings.TrimSpace(pr.GetHead().GetSHA()) != "" {
				return pr.GetHead().GetSHA(), nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return "", nil
		}
		opts.Page = resp.NextPage
	}
}

type checkRunIdentity struct {
	name  string
	appID int64
	head  string
}

func latestCheckRunsByNameAndApp(checks []*gh.CheckRun) []*gh.CheckRun {
	return latestCheckRunsForPR(checks, 0)
}

// latestCheckRunsForPR is latestCheckRunsByNameAndApp with GitHub's required-
// check semantics for a known PR: a newer run of the same name and app from a
// different check suite (another event or branch, e.g. a workflow_dispatch on a
// canary branch) must not hide a red run unless GitHub links that run to the
// PR. A re-run inside the same suite still supersedes (#21002). A cancelled
// unexpanded matrix placeholder with expanded siblings is dropped first
// (dropSupersededMatrixPlaceholders, #23645).
func latestCheckRunsForPR(checks []*gh.CheckRun, prNumber int) []*gh.CheckRun {
	groups := groupedCheckRuns(dropSupersededMatrixPlaceholders(checks))
	var out []*gh.CheckRun
	for _, group := range groups {
		// Fold oldest first: the foreign-suite rule only stops a newer run
		// replacing a red one, so a newer foreign green listed before the
		// PR's red run would otherwise win, and the answer would follow the
		// order GitHub listed the runs in (hivecommons/hive#21753).
		sort.SliceStable(group, func(i, j int) bool { return checkRunIsNewer(group[j], group[i]) })
		knownIDs := true
		for _, check := range group {
			knownIDs = knownIDs && check.GetID() > 0
		}
		best := group[0]
		for _, candidate := range group[1:] {
			// Without real IDs, do not let an unordered success erase an
			// observed blocker. Display ambiguity is handled separately.
			if !knownIDs && checkRunBlockerRank(candidate) != checkRunBlockerRank(best) {
				if checkRunBlockerRank(candidate) > checkRunBlockerRank(best) {
					best = candidate
				}
				continue
			}
			if checkRunIsNewer(candidate, best) && !foreignSuiteHidesRed(candidate, best, prNumber) {
				best = candidate
			}
		}
		out = append(out, best)
	}
	return sortedCheckRuns(out)
}

// foreignSuiteHidesRed reports whether candidate, a newer run, would replace a
// red best run although it comes from a different check suite that GitHub does
// not associate with prNumber. Unknown suites or PR number keep the old rule.
func foreignSuiteHidesRed(candidate, best *gh.CheckRun, prNumber int) bool {
	if prNumber <= 0 || !checkRunIsRed(best) {
		return false
	}
	cs, bs := candidate.GetCheckSuite().GetID(), best.GetCheckSuite().GetID()
	if cs == 0 || bs == 0 || cs == bs {
		return false
	}
	for _, pr := range candidate.PullRequests {
		if pr.GetNumber() == prNumber {
			return false
		}
	}
	return true
}

func checkRunIsRed(cr *gh.CheckRun) bool {
	return cr.GetStatus() == "completed" && checkConclusionIsRed(cr.GetConclusion())
}

func groupedCheckRuns(checks []*gh.CheckRun) map[checkRunIdentity][]*gh.CheckRun {
	groups := map[checkRunIdentity][]*gh.CheckRun{}
	for _, check := range checks {
		if check != nil {
			key := checkRunIdentity{name: check.GetName(), appID: check.GetApp().GetID(), head: check.GetHeadSHA()}
			groups[key] = append(groups[key], check)
		}
	}
	return groups
}

// checkRunsForPR drops the red check runs another pull request produced on
// this head. GitHub lists check runs per commit, and two PRs can share a
// head: projectbluefin/utah-packages#890 (an in-repo branch) was returned to
// its author for "Failing checks: Canary" 41 seconds after it opened, on the
// Canary run of the fork PR #878 at the same SHA, while #890's own Canary had
// not started. A run naming pull requests counts only when it names this one.
// A red run naming none (GitHub omits fork PRs there) counts only when it ran
// for this PR's head: the Actions workflow run behind its check suite names
// the head repository and branch (the check-suite API names no head
// repository, and an in-repo copy pushed under the fork's branch name shares
// the branch); a suite with no workflow run (another app) is judged on its
// head branch alone. Lookups that fail keep the run, so a doubt can only
// over-block. Green and running runs are kept as they are: only a red one can
// return a PR to its author.
//
// One exception, for a check the base requires (required, the known
// required set; nil when it is not known): once a run of it is known to be
// this PR's own (it names the PR, or its suite ran for the PR's head), a run
// of the same check, app and commit from a suite that ran for another branch
// is dropped, whatever its state. latestCheckRunsByNameAndApp keeps the
// newest run of a check, and GitHub judges a required check on the PR's own
// run: a fork PR whose required check failed was retried hourly at stage 100
// for 13 hours, because a later passing run of that check, dispatched on
// another branch at the same commit, read as the head's result while GitHub
// refused every enqueue for the failure. A check the base does not require
// keeps every run: GitHub merges past it, and a maintainer's run of a
// fork-guarded check on another branch still clears the guard. Only a group
// that holds such a run costs a lookup more, and a run whose suite cannot be
// read is kept, as before.
func checkRunsForPR(ctx context.Context, client *gh.Client, owner, repo string, checks []*gh.CheckRun, number int, required map[string]bool) []*gh.CheckRun {
	type head = suiteHead
	var (
		prHead     head
		prHeadRead bool
		suiteHeads = map[int64]head{}
		out        = make([]*gh.CheckRun, 0, len(checks))
		// own holds the runs known to be this PR's: a red run naming it,
		// or one whose suite ran for its head.
		own = map[*gh.CheckRun]bool{}
	)
	prHeadOf := func() head {
		if !prHeadRead {
			prHeadRead = true
			if pr, _, err := client.PullRequests.Get(ctx, owner, repo, number); err == nil {
				prHead = head{repo: pr.GetHead().GetRepo().GetFullName(), branch: pr.GetHead().GetRef()}
			}
		}
		return prHead
	}
	suiteHeadOf := func(id int64) head {
		if h, ok := suiteHeads[id]; ok {
			return h
		}
		h := readSuiteHead(ctx, client, owner, repo, id)
		suiteHeads[id] = h
		return h
	}
	for _, cr := range checks {
		if cr == nil || cr.GetStatus() != "completed" || !checkConclusionIsRed(cr.GetConclusion()) {
			out = append(out, cr)
			continue
		}
		if len(cr.PullRequests) > 0 {
			if checkRunNamesPR(cr, owner, repo, number) {
				own[cr] = true
				out = append(out, cr)
			}
			continue
		}
		suiteID := cr.GetCheckSuite().GetID()
		if suiteID == 0 {
			out = append(out, cr)
			continue
		}
		if foreignHead(suiteHeadOf(suiteID), prHeadOf()) {
			continue
		}
		if sameHead(suiteHeadOf(suiteID), prHeadOf()) {
			own[cr] = true
		}
		out = append(out, cr)
	}
	if len(own) == 0 {
		return out
	}
	drop := map[*gh.CheckRun]bool{}
	for key, group := range groupedCheckRuns(out) {
		if !required[key.name] {
			continue
		}
		ownSuites := map[int64]bool{}
		for _, cr := range group {
			if own[cr] {
				ownSuites[cr.GetCheckSuite().GetID()] = true
			}
		}
		if len(ownSuites) == 0 {
			continue
		}
		for _, cr := range group {
			if own[cr] {
				continue
			}
			if len(cr.PullRequests) > 0 {
				drop[cr] = !checkRunNamesPR(cr, owner, repo, number)
				continue
			}
			suiteID := cr.GetCheckSuite().GetID()
			if suiteID == 0 || ownSuites[suiteID] {
				continue
			}
			drop[cr] = foreignHead(suiteHeadOf(suiteID), prHeadOf())
		}
	}
	kept := out[:0]
	for _, cr := range out {
		if !drop[cr] {
			kept = append(kept, cr)
		}
	}
	return kept
}

// suiteHead is the head repository and branch a check suite or PR is for.
// An empty field is unknown.
type suiteHead struct{ repo, branch string }

// readSuiteHead reads the head of a check suite from its Actions workflow
// run, falling back to the suite itself (branch only) when it has none.
func readSuiteHead(ctx context.Context, client *gh.Client, owner, repo string, id int64) suiteHead {
	var h suiteHead
	runs, _, err := client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, &gh.ListWorkflowRunsOptions{CheckSuiteID: id, ListOptions: gh.ListOptions{PerPage: 1}})
	if err == nil && len(runs.WorkflowRuns) > 0 {
		run := runs.WorkflowRuns[0]
		h = suiteHead{repo: run.GetHeadRepository().GetFullName(), branch: run.GetHeadBranch()}
	} else if err == nil {
		if suite, _, err := client.Checks.GetCheckSuite(ctx, owner, repo, id); err == nil {
			h.branch = suite.GetHeadBranch()
		}
	}
	return h
}

// linkOwnSuiteRuns adds prNumber to the pull_requests of a newer non-red run
// that could supersede a red one from another check suite, when its workflow
// run is for the PR's own head repository and branch, and no other open PR
// has that head: a workflow run's head does not say which base it ran for.
// GitHub omits pull_requests on fork runs, so without this
// foreignSuiteHidesRed reads the PR's own later run in a new suite as foreign
// (#21753). Anything that cannot
// be read stays unlinked, so the red run is kept. Lookups happen only for such
// runs. The input runs are not modified.
func linkOwnSuiteRuns(ctx context.Context, client *gh.Client, owner, repo string, number int, checks []*gh.CheckRun) []*gh.CheckRun {
	var (
		prHead     suiteHead
		prHeadRead bool
		headShared *bool
		suiteHeads = map[int64]suiteHead{}
		linked     = map[*gh.CheckRun]*gh.CheckRun{}
	)
	for _, group := range groupedCheckRuns(checks) {
		for _, cr := range group {
			suiteID := cr.GetCheckSuite().GetID()
			if suiteID == 0 || checkRunIsRed(cr) || checkRunNamesPR(cr, owner, repo, number) {
				continue
			}
			if !slices.ContainsFunc(group, func(red *gh.CheckRun) bool {
				return checkRunIsNewer(cr, red) && foreignSuiteHidesRed(cr, red, number)
			}) {
				continue
			}
			if !prHeadRead {
				prHeadRead = true
				if pr, _, err := client.PullRequests.Get(ctx, owner, repo, number); err == nil {
					prHead = suiteHead{repo: pr.GetHead().GetRepo().GetFullName(), branch: pr.GetHead().GetRef()}
				}
			}
			if prHead.repo == "" || prHead.branch == "" {
				return checks
			}
			h, ok := suiteHeads[suiteID]
			if !ok {
				h = readSuiteHead(ctx, client, owner, repo, suiteID)
				suiteHeads[suiteID] = h
			}
			// The head repository must be known: a branch name alone can
			// match another repository's.
			if h.repo == "" || !sameHead(h, prHead) {
				continue
			}
			if headShared == nil {
				shared := headMayBeShared(ctx, client, owner, repo, number, prHead)
				headShared = &shared
			}
			if *headShared {
				return checks
			}
			own := *cr
			own.PullRequests = append(slices.Clone(cr.PullRequests), &gh.PullRequest{Number: gh.Ptr(number)})
			linked[cr] = &own
		}
	}
	if len(linked) == 0 {
		return checks
	}
	out := slices.Clone(checks)
	for i, cr := range out {
		if own := linked[cr]; own != nil {
			out[i] = own
		}
	}
	return out
}

// headMayBeShared reports whether an open PR other than number has head as its
// head repository and branch, e.g. one into another base. A failed lookup
// counts as shared.
func headMayBeShared(ctx context.Context, client *gh.Client, owner, repo string, number int, head suiteHead) bool {
	headOwner, _, _ := strings.Cut(head.repo, "/")
	opts := &gh.PullRequestListOptions{State: "open", Head: headOwner + ":" + head.branch, ListOptions: gh.ListOptions{PerPage: 100}}
	prs, resp, err := client.PullRequests.List(ctx, owner, repo, opts)
	if err != nil || resp.NextPage != 0 {
		return true
	}
	return slices.ContainsFunc(prs, func(pr *gh.PullRequest) bool {
		other := suiteHead{repo: pr.GetHead().GetRepo().GetFullName(), branch: pr.GetHead().GetRef()}
		return pr.GetNumber() != number && sameHead(other, head)
	})
}

// foreignHead reports whether a check suite's head is known to differ from
// the PR's: a different head repository when both are known, else a
// different head branch when both are known. Unknown is not foreign.
func foreignHead(suite, pr suiteHead) bool {
	if suite.repo != "" && pr.repo != "" && !strings.EqualFold(suite.repo, pr.repo) {
		return true
	}
	return suite.branch != "" && pr.branch != "" && suite.branch != pr.branch
}

// sameHead reports whether a check suite's head is known to be the PR's:
// both head branches are known and match, and the head repositories match
// where both are known.
func sameHead(suite, pr suiteHead) bool {
	return suite.branch != "" && pr.branch != "" && !foreignHead(suite, pr)
}

// checkRunNamesPR reports whether the check run's pull_requests list names
// owner/repo#number. An entry without a base repository counts on its number.
func checkRunNamesPR(cr *gh.CheckRun, owner, repo string, number int) bool {
	for _, pr := range cr.PullRequests {
		if pr.GetNumber() != number {
			continue
		}
		base := pr.GetBase().GetRepo()
		if base == nil || base.GetName() == "" || strings.EqualFold(base.GetName(), repo) && (base.GetOwner().GetLogin() == "" || strings.EqualFold(base.GetOwner().GetLogin(), owner)) {
			return true
		}
	}
	return false
}

func checkRunsOnHead(checks []*gh.CheckRun, head string) []*gh.CheckRun {
	var out []*gh.CheckRun
	for _, check := range checks {
		if check != nil && (check.GetHeadSHA() == "" || strings.EqualFold(check.GetHeadSHA(), head)) {
			out = append(out, check)
		}
	}
	return out
}

// Activity keeps ambiguous producer/run observations; it must not change the
// canonical merge/DCO selector's one-observation-per-identity contract.
func activityCheckRunsByNameAndApp(checks []*gh.CheckRun) []*gh.CheckRun {
	return activityCheckRunsForPR(checks, 0)
}

// activityCheckRunsForPR applies the same foreign-suite rule as
// latestCheckRunsForPR so ci_activity agrees with the enforced run (#21002).
func activityCheckRunsForPR(checks []*gh.CheckRun, prNumber int) []*gh.CheckRun {
	var out []*gh.CheckRun
	for key, group := range groupedCheckRuns(dropSupersededMatrixPlaceholders(checks)) {
		ambiguous := key.appID == 0
		for _, check := range group {
			ambiguous = ambiguous || check.GetID() <= 0
		}
		if ambiguous {
			out = append(out, group...)
			continue
		}
		best := latestCheckRunsForPR(group, prNumber)[0]
		out = append(out, best)
		for _, check := range group {
			if check.GetID() == best.GetID() && check.GetStartedAt().Time.Equal(best.GetStartedAt().Time) &&
				(check.GetStatus() != best.GetStatus() || check.GetConclusion() != best.GetConclusion()) {
				out = append(out, check)
			}
		}
	}
	return sortedCheckRuns(out)
}

func sortedCheckRuns(out []*gh.CheckRun) []*gh.CheckRun {
	// Map iteration order is randomized, so callers that build a failure
	// excerpt from the first few entries (fetchFailureExcerpt) would see a
	// different, arbitrary subset of failing checks on every call. Sort by
	// name (with app ID as a tie-break for same-named checks from different
	// apps) so the same PR head always yields the same ordering.
	sort.Slice(out, func(i, j int) bool {
		ni, nj := out[i].GetName(), out[j].GetName()
		if ni != nj {
			return ni < nj
		}
		var ai, aj int64
		if app := out[i].GetApp(); app != nil {
			ai = app.GetID()
		}
		if app := out[j].GetApp(); app != nil {
			aj = app.GetID()
		}
		if ai != aj {
			return ai < aj
		}
		if out[i].GetHeadSHA() != out[j].GetHeadSHA() {
			return out[i].GetHeadSHA() < out[j].GetHeadSHA()
		}
		if !out[i].GetStartedAt().Time.Equal(out[j].GetStartedAt().Time) {
			return out[i].GetStartedAt().Before(out[j].GetStartedAt().Time)
		}
		if out[i].GetID() != out[j].GetID() {
			return out[i].GetID() < out[j].GetID()
		}
		if out[i].GetConclusion() != out[j].GetConclusion() {
			return out[i].GetConclusion() < out[j].GetConclusion()
		}
		if out[i].GetStatus() != out[j].GetStatus() {
			return out[i].GetStatus() < out[j].GetStatus()
		}
		if out[i].GetNodeID() != out[j].GetNodeID() {
			return out[i].GetNodeID() < out[j].GetNodeID()
		}
		return out[i].GetDetailsURL() < out[j].GetDetailsURL()
	})
	return out
}

func checkRunIsNewer(candidate, current *gh.CheckRun) bool {
	// A single lexicographic ordering is essential: switching between IDs and
	// start times depending on the pair makes selection nontransitive.
	if candidate.GetID() != current.GetID() {
		return candidate.GetID() > current.GetID()
	}
	candidateStarted := candidate.GetStartedAt().Time
	currentStarted := current.GetStartedAt().Time
	switch {
	case candidateStarted.After(currentStarted):
		return true
	case currentStarted.After(candidateStarted):
		return false
	default:
		if checkRunBlockerRank(candidate) != checkRunBlockerRank(current) {
			return checkRunBlockerRank(candidate) > checkRunBlockerRank(current)
		}
		if candidate.GetStatus() != current.GetStatus() {
			return candidate.GetStatus() > current.GetStatus()
		}
		if candidate.GetConclusion() != current.GetConclusion() {
			return candidate.GetConclusion() > current.GetConclusion()
		}
		if candidate.GetNodeID() != current.GetNodeID() {
			return candidate.GetNodeID() > current.GetNodeID()
		}
		return candidate.GetDetailsURL() > current.GetDetailsURL()
	}
}

func checkRunBlockerRank(check *gh.CheckRun) int {
	const (
		success = iota
		pending
		failing
	)
	if check.GetStatus() != "completed" {
		return pending
	}
	switch check.GetConclusion() {
	case "success", "neutral", "skipped":
		return success
	default:
		return failing
	}
}
