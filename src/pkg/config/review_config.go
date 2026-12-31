package config

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/hivecommons/hive/pkg/modelfamily"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

func repoListSet(repos []string) map[string]bool {
	if len(repos) == 0 {
		return nil
	}
	set := make(map[string]bool, len(repos))
	for _, repo := range repos {
		repo = strings.TrimSpace(repo)
		if repo != "" {
			set[strings.ToLower(repo)] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// ReviewModelSelection is the outcome of ReviewModelsConfig.Select: the
// backend/model a review should run with, and whether that came from the
// configured fallback rather than the pool. Skip is the "skip" fallback with
// no eligible pool entry: no model, and the review is not dispatched.
// RequiresHuman is the "requires_human" fallback in the same situation: the
// pinned model is returned so the caller can still name it, but the review
// should be marked for a person instead of dispatched as independent.
type ReviewModelSelection struct {
	Backend string
	Model   string
	// Effort is the chosen pool entry's reasoning effort; empty under a
	// fallback, which runs the reviewer's own model as launched.
	Effort        string
	Fallback      bool
	Skip          bool
	RequiresHuman bool
}

// SelectReviewModel picks the first pool entry of r that is not excluded
// against the PR's author model, exactly as the cadence kick's `review_with=`
// annotation does. pinnedBackend/pinnedModel are the reviewer agent's own
// launch backend and model, returned under the "pinned" (default) fallback.
// Author and candidate models are compared normalized (modelfamily.Normalize),
// and family independence uses modelfamily.SameFamily so an unknown author or
// candidate family (such as "auto" or an agy Orchestrator id) fails closed to
// the configured fallback when ExcludeAuthorFamily is enabled. An empty pool
// with no exclusions configured still returns the pinned model as a fallback,
// so a caller that wants "no instruction" must check Configured() first.
//
// A package function rather than a method because ReviewModelsConfig is
// defined in the stdlib-only pkg/crux/config leaf and the model-family
// normalizer lives on the Hive side (hivecommons/hive#13536).
func SelectReviewModel(r ReviewModelsConfig, authorModel, pinnedBackend, pinnedModel string) ReviewModelSelection {
	return SelectReviewModelForRun(r, authorModel, "", "", pinnedBackend, pinnedModel)
}

// SelectReviewModelForRun is SelectReviewModel with the author run's
// recorded agy Orchestrator pair (hivecommons/hive#23577): authorPlanner
// and authorExecutor are the trailer's orchestrator_* models, empty or
// "unknown" when the run recorded none. Family exclusion then compares
// the candidate against the run's family set (modelfamily.RunFamilies):
// a Claude candidate is excluded when either member of the pair is
// Claude, a Gemini candidate only when both members are Gemini, and an
// unknown pair fails closed exactly like an unknown author family.
func SelectReviewModelForRun(r ReviewModelsConfig, authorModel, authorPlanner, authorExecutor, pinnedBackend, pinnedModel string) ReviewModelSelection {
	author := modelfamily.Normalize(authorModel)
	authorFamilies := modelfamily.RunFamilies(authorModel, authorPlanner, authorExecutor)
	for _, entry := range r.Pool {
		candidate := modelfamily.Normalize(entry.Model)
		if r.ExcludeAuthorModelEnabled() && candidate == author {
			continue
		}
		if r.ExcludeAuthorFamily {
			candidateFamily := modelfamily.Family(candidate)
			same := false
			for _, f := range authorFamilies {
				if f == candidateFamily {
					same = true
					break
				}
			}
			if candidateFamily == modelfamily.Unknown || len(authorFamilies) == 0 || same {
				continue
			}
		}
		return ReviewModelSelection{Backend: strings.TrimSpace(entry.Backend), Model: strings.TrimSpace(entry.Model), Effort: strings.TrimSpace(entry.Effort)}
	}
	switch r.EffectiveFallback() {
	case ReviewModelsFallbackSkip:
		return ReviewModelSelection{Fallback: true, Skip: true}
	case ReviewModelsFallbackRequiresHuman:
		return ReviewModelSelection{Backend: strings.TrimSpace(pinnedBackend), Model: strings.TrimSpace(pinnedModel), Fallback: true, RequiresHuman: true}
	default:
		return ReviewModelSelection{Backend: strings.TrimSpace(pinnedBackend), Model: strings.TrimSpace(pinnedModel), Fallback: true}
	}
}

func ValidateReviewModelsFallback(v string) bool {
	switch strings.TrimSpace(v) {
	case "", ReviewModelsFallbackPinned, ReviewModelsFallbackSkip, ReviewModelsFallbackRequiresHuman:
		return true
	default:
		return false
	}
}

// FinalReviewConfig is review.final_review, the opt-in last pass before merge
// (hivecommons/hive#21582). Backend/Model/Effort pin the model the final pass
// runs with, the same way a review.perspective_models entry does (and they
// take precedence over a perspective_models entry for final_review). Model
// empty runs it on the reviewer's own pool or model; the focus text is the
// built-in one unless review.perspective_prompts.final_review overrides it.
type FinalReviewConfig struct {
	Enabled bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Backend string `yaml:"backend,omitempty" json:"backend,omitempty"`
	Model   string `yaml:"model,omitempty" json:"model,omitempty"`
	Effort  string `yaml:"effort,omitempty" json:"effort,omitempty"`
}

// FinalReviewPerspective is the perspective name review.final_review adds.
// pkg/review defines the same constant (PerspectiveFinalReview); pkg/config
// cannot import it.
const FinalReviewPerspective = "final_review"

// EffectivePerspectiveModels is review.perspective_models with the
// review.final_review pin applied: when final review is on and names a
// model, its entry replaces any perspective_models entry for final_review.
// The result is a copy; the configured map is never modified.
func (r ReviewConfig) EffectivePerspectiveModels() map[string]ReviewModelPoolEntry {
	f := r.FinalReview
	if !f.Enabled || strings.TrimSpace(f.Model) == "" {
		return r.PerspectiveModels
	}
	out := make(map[string]ReviewModelPoolEntry, len(r.PerspectiveModels)+1)
	for k, v := range r.PerspectiveModels {
		out[k] = v
	}
	out[FinalReviewPerspective] = ReviewModelPoolEntry{
		Backend: strings.TrimSpace(f.Backend),
		Model:   strings.TrimSpace(f.Model),
		Effort:  strings.TrimSpace(f.Effort),
	}
	return out
}

// ReviewConfig gates the optional structured review-swarm merge gate. The zero
// value preserves existing behavior: merge eligibility does not require a
// review-verdicts.json aggregate approval unless an operator opts in.
type ReviewConfig struct {
	RequireApproval bool `yaml:"require_approval,omitempty" json:"require_approval,omitempty"`
	// Shadow evaluates the approval gate without enforcing it, recording
	// shadow.review_gate.would_have_held on the evidence bundle. It never
	// blocks a merge and never weakens an enabled require_approval.
	Shadow bool `yaml:"shadow,omitempty" json:"shadow,omitempty"`
	// TrustedApprovalSatisfies lets a trusted merger's APPROVED review on a
	// PR's current head stand in for the swarm verdict when the swarm has
	// none for that head yet, or only an incomplete one
	// (hivecommons/hive#24888). It covers the self-merge classifier and the
	// contributor lane; every other merge gate still applies. The author's
	// own approval never counts, a swarm changes_requested, reject or
	// requires_human on the head still wins, and a new push needs a new
	// approval. The review planner stops asking the swarm about such a head.
	// Off by default.
	TrustedApprovalSatisfies bool `yaml:"trusted_approval_satisfies,omitempty" json:"trusted_approval_satisfies,omitempty"`
	FanOut                   bool `yaml:"fan_out,omitempty" json:"fan_out,omitempty"`
	// fanOutImplied records that applyDefaults turned fan-out on because
	// require_approval was on. It is process-local and never serialised: the
	// resolved config carries FanOut=true, so every consumer agrees without
	// changing the operator's saved YAML.
	fanOutImplied bool
	// dispatchImplied records that applyDefaults turned the review swarm on
	// because governor.review_gate.mode is enforce and a reviewer is
	// configured. Process-local and never serialised, like fanOutImplied.
	dispatchImplied bool
	// EventDriven lets pull_request webhooks trigger review dispatches when
	// the review swarm is otherwise enabled. Nil keeps the safe derived default.
	EventDriven *bool `yaml:"event_driven,omitempty" json:"event_driven,omitempty"`
	// EventDebounceS is the per-PR quiet period before webhook-triggered
	// dispatch. Zero uses DefaultReviewEventDebounceS.
	EventDebounceS int `yaml:"event_debounce_s,omitempty" json:"event_debounce_s,omitempty"`
	// SpareCIPending decides whether an otherwise idle review slot may go to
	// a PR head whose CI is still running (hivecommons/hive#21829): never
	// (unset), always, or when_headroom_above:<pct>; see
	// review_spare_ci_pending.go.
	SpareCIPending SpareCIPending `yaml:"spare_ci_pending,omitempty" json:"spare_ci_pending,omitempty"`
	// ChecksMaxWait is how long a review waits for checks that are running,
	// missing or unreadable before the head is reviewed anyway, and
	// NoChecksWait how long a head with no check at all waits for one to
	// appear (hivecommons/hive#27819). Go durations; see
	// review_spare_ci_pending.go.
	ChecksMaxWait string `yaml:"checks_max_wait,omitempty" json:"checks_max_wait,omitempty"`
	NoChecksWait  string `yaml:"no_checks_wait,omitempty" json:"no_checks_wait,omitempty"`
	// AnalysisFactCheck is the independent fact-check pass for analysis and
	// report PRs (hivecommons/hive#19074); see review_factcheck.go. Off by
	// default.
	AnalysisFactCheck AnalysisFactCheckConfig `yaml:"analysis_factcheck,omitempty" json:"analysis_factcheck,omitempty"`
	// FinalReview is the opt-in last pass before merge (review.final_review,
	// hivecommons/hive#21582). The swarm holds it back until every other
	// perspective has approved the head, and an aggregate is approve only
	// once final_review has approved too.
	FinalReview        FinalReviewConfig `yaml:"final_review,omitempty" json:"final_review,omitzero"`
	MaxParallelReviews int               `yaml:"max_parallel_reviews,omitempty" json:"max_parallel_reviews,omitempty"`
	ReviewerAgents     []string          `yaml:"reviewer_agents,omitempty" json:"reviewer_agents,omitempty"`
	FixerAgent         string            `yaml:"fixer_agent,omitempty" json:"fixer_agent,omitempty"`
	// FixerFallbackAgents opts into routing repairs around an undeliverable
	// fixer, in list order. Empty preserves the historical delivery behavior.
	FixerFallbackAgents []string `yaml:"fixer_fallback_agents,omitempty" json:"fixer_fallback_agents,omitempty"`
	// FixerFallbackAfterUndeliverable is the consecutive refusal threshold;
	// zero uses 3, only when FixerFallbackAgents is non-empty.
	FixerFallbackAfterUndeliverable int `yaml:"fixer_fallback_after_undeliverable,omitempty" json:"fixer_fallback_after_undeliverable,omitempty"`
	// FixExhaustedRerouteAttempts is how many fix attempts past the
	// re-engagement cap (escalation.MaxReEngagements) the reroute policy may
	// spend before a head parks for a person: an extra attempt is dispatched
	// to a fixer agent none of the PR's recorded attempts ran on (an explicit
	// reroute to another clanker), and the head parks only when that too is
	// exhausted or unavailable. 0 means DefaultFixExhaustedRerouteAttempts;
	// negative disables the reroute (the cap parks as before).
	FixExhaustedRerouteAttempts int `yaml:"fix_exhausted_reroute_attempts,omitempty" json:"fix_exhausted_reroute_attempts,omitempty"`
	// Severity controls which review findings block vs. comment/backlog.
	Severity ReviewSeverityConfig `yaml:"severity,omitempty" json:"severity,omitempty"`
	// Backlog controls where non-blocking review findings are filed.
	Backlog ReviewBacklogConfig `yaml:"backlog,omitempty" json:"backlog,omitempty"`
	// PostComments tells review-swarm reviewers to publish their verdict as a
	// PR comment via the `hive-review` relay, in addition to returning the
	// JSON aggregate. Opt-in: the zero value keeps the verdict internal, which
	// is the only safe default because on a hive WITHOUT auto-merge the
	// aggregate has no consumer and the reviewer is silent by construction.
	// Turning this on is what makes a review reach the human who has to decide.
	PostComments bool `yaml:"post_comments,omitempty" json:"post_comments,omitempty"`
	// MaxPerspectivesPerPR caps how many review perspectives one PR may be
	// given, as a LIFETIME budget per head SHA — not a per-cycle limit. It
	// exists because parallel review slots are a fixed budget spent in PR
	// order: without a cap, the first PR in a deep queue absorbs every slot
	// for its own perspectives, so adding reviewers buys more opinions on one
	// PR instead of coverage across many. Capping it spends the same budget
	// breadth-first.
	//
	// Coverage IS traded away deliberately, and that is the point. A
	// per-cycle cap could not bound anything a publishing reviewer does to a
	// PR: the perspectives skipped this cycle stayed "missing" next cycle and
	// were dispatched then, so a 5-perspective default still arrived as 5
	// separate comments on the same PR, one per cadence interval. Setting
	// this to 1 is what makes "the hive left one review comment on this PR"
	// true. See hivecommons/hive#7562.
	//
	// The budget is keyed on the head SHA, so pushing new commits earns a
	// fresh budget — a rewritten PR is reviewed again, an untouched one is
	// not. Zero means no cap, which stays the default, so this only changes
	// a hive that opts in because its queue is too deep to review in depth.
	//
	// The cap limits what is asked, not what is owed once asked: every
	// perspective a head was asked for must report before it can approve.
	// Under CombinedPerspectives it does not apply at all (a combined review
	// asks every perspective), so every perspective is owed.
	MaxPerspectivesPerPR int `yaml:"max_perspectives_per_pr,omitempty" json:"max_perspectives_per_pr,omitempty"`
	// Perspectives selects which review perspectives run against each PR, in
	// dispatch order. Empty means the built-in set.
	//
	// It is a per-hive editorial choice, not a behavioural invariant: a fleet
	// governing infrastructure repos wants security on every PR, a docs fleet
	// wants docs-currency and little else. It may also name a perspective this
	// hive invented, which is defined by giving it focus text in
	// PerspectivePrompts. A name that is neither built in nor described there
	// fails config load rather than being dropped — a typo'd "sekurity" that
	// silently disappeared would read as enabled everywhere it is displayed
	// while nothing reviewed it.
	Perspectives []string `yaml:"perspectives,omitempty" json:"perspectives,omitempty"`
	// PerspectivePrompts is what each perspective is told to look for, keyed by
	// perspective name. It overrides the built-in focus line and is how a
	// hive-defined perspective is described at all.
	//
	// This is the editorial half of the setting above. A repo with its own
	// conventions wants the style perspective told what those conventions ARE
	// rather than left to infer them from the tree; a hive can only get that
	// by writing it down. An entry that is blank means "use the built-in".
	PerspectivePrompts map[string]string `yaml:"perspective_prompts,omitempty" json:"perspective_prompts,omitempty"`
	// PerspectivesSource live-links the perspective names and focus text to a
	// kind: ReviewPerspectives file in a GitHub repo (hivecommons/hive#17975),
	// so maintainers can change the set through ordinary PRs. When it is set
	// and resolved it wins over Perspectives/PerspectivePrompts, which remain
	// the fallback. A partially filled source (no owner, repo or path) is
	// treated as unset, matching DefinitionSourceConfig.IsSet. Only names and
	// focus are sourced: combined_perspectives, plan_match and
	// max_perspectives_per_pr stay operator-owned.
	PerspectivesSource *DefinitionSourceConfig `yaml:"perspectives_source,omitempty" json:"perspectives_source,omitempty"`
	// LinkedPerspectives is the set most recently resolved from
	// PerspectivesSource. It is runtime-only and never persisted, so a fetched
	// document can never be written back into the overlay. Read the effective
	// set through EffectivePerspectives, never this field directly.
	LinkedPerspectives *LinkedPerspectives `yaml:"-" json:"-"`
	// PerspectiveModels pins the backend/model one perspective's swarm review
	// runs with, keyed by perspective name. An entry replaces the reviewer
	// agent's review_models pool for that perspective only; the agent's
	// exclude_author_model / exclude_author_family / fallback settings still
	// apply to it, so a pinned model that matches the author's family is
	// still refused when exclude_author_family is on. Perspectives not named
	// here use the agent's pool as usual. Empty by default.
	PerspectiveModels map[string]ReviewModelPoolEntry `yaml:"perspective_models,omitempty" json:"perspective_models,omitempty"`
	// CombinedPerspectives reviews every perspective in ONE agent session that
	// leaves ONE comment, instead of one session and one comment per
	// perspective.
	//
	// Breadth and quiet used to be in direct conflict: covering five
	// perspectives meant five comments on one PR, and MaxPerspectivesPerPR
	// bought quiet by never running four of the five. Combining them removes
	// the trade — one comment however many perspectives are covered, and the
	// expensive part of a review (reading the diff and the surrounding tree)
	// is done once instead of five times. The verdicts stay separate, so any
	// single perspective can still withhold approval.
	//
	// Recommended on, but deliberately NOT default-on (hivecommons/hive#12126,
	// decision recorded here and in docs/review-swarm.md): a plain bool's
	// zero value is the dashboard toggle's "off", the relay derives its
	// per-head review quota from this flag, combined dispatch sends one
	// reviewer (not the fan-out set), and a single schema slip in a combined
	// verdict discards every perspective at once. Flipping the zero value
	// would change all of that under running hives mid-cycle. Operators opt
	// in explicitly; the example config and docs promote it.
	CombinedPerspectives bool `yaml:"combined_perspectives,omitempty" json:"combined_perspectives,omitempty"`
	// MaxReviewsPerHead caps how many top-level hive reviews one PR head may
	// receive before the relay refuses further ones (revisions and thread
	// replies excepted). 0 derives the cap: 1 with combined_perspectives, one
	// per perspective otherwise. Negative disables the backstop.
	MaxReviewsPerHead int `yaml:"max_reviews_per_head,omitempty" json:"max_reviews_per_head,omitempty"`
	// AllAuthors is accepted for backwards compatibility and does nothing.
	// Every open PR is reviewed regardless of who opened it — hive agent,
	// human, clanker, dependabot or any other bot — whenever review is on
	// (require_approval and fan_out); there is no author-class opt-out below
	// that switch (hivecommons/hive#12974). A set value is logged once as
	// deprecated by WarnDeprecatedReviewAllAuthors. The field stays so that
	// MigrateReviewFixHumanPRs can still read the legacy pairing.
	//
	// Deprecated: review dispatch no longer filters by author.
	AllAuthors bool `yaml:"all_authors,omitempty" json:"all_authors,omitempty"`
	// FixHumanPRs once let the review-fix kick push commits onto PRs that
	// this hive's agents did NOT open: a contributor's fork branch (through
	// "allow edits by maintainers"), a maintainer's branch in the upstream
	// repo, or another bot's PR (hivecommons/hive#8421). It no longer does:
	// the pushed commit is signed off by the hive, not the PR author, and the
	// squash sign-off gate rejects it as bot-signoff, a red only the author
	// can clear (hivecommons/hive#12897). A changes_requested verdict on such
	// a PR stops at the published review, with the fix proposed there as a
	// suggestion or patch block, whichever way this is set. On still makes
	// the review-thread reconciler answer review-bot threads on those PRs,
	// again with suggestions rather than pushes. AllAuthors never implies it.
	//
	// Pointer so "never set" is distinguishable from an explicit false: a hive
	// that already ran with all_authors on was pushing fixes to every PR, and
	// an upgrade must not silently stop that. MigrateReviewFixHumanPRs turns a
	// nil into an explicit true on such a hive, once, and logs it; an explicit
	// false is never overwritten. Read via FixHumanPRsEnabled(), never
	// dereferenced raw.
	FixHumanPRs *bool `yaml:"fix_human_prs,omitempty" json:"fix_human_prs,omitempty"`
	// ContributorPRs gates owner-authorized maintenance actions on contributor
	// PRs. Zero value is deliberately off: only an owner who opts in may let
	// Hive ask GitHub to sync a fork PR branch with the base branch.
	ContributorPRs ContributorPRsConfig `yaml:"contributor_prs,omitempty" json:"contributor_prs,omitempty"`
	// OperatorApprovalLabels is review.operator_approval_labels, the
	// owner-only gate for writing Prow's approval labels on a person's
	// dashboard approval (hivecommons/hive#27979). Zero value is deliberately
	// off: the ruled option B checks the approver and refuses plainly, and
	// only an owner who has confirmed the mechanism lets the hive write the
	// labels itself.
	OperatorApprovalLabels OperatorApprovalLabelsConfig `yaml:"operator_approval_labels,omitempty" json:"operator_approval_labels,omitempty"`
	// OwnThreads governs how the hive treats its own inline review threads
	// (hivecommons/hive#21663). Zero value is off.
	OwnThreads OwnThreadsConfig `yaml:"own_threads,omitempty" json:"own_threads,omitempty"`
	// AcknowledgeNoFindings makes a clean review leave a one-line record
	// instead of nothing. Silence keeps a PR uncluttered but is
	// indistinguishable from a reviewer that never ran, so where review
	// coverage itself is the thing being demonstrated, a reviewed-and-clean
	// PR should say so. Requires PostComments.
	AcknowledgeNoFindings bool `yaml:"acknowledge_no_findings,omitempty" json:"acknowledge_no_findings,omitempty"`
	// ReviseRepos allowlists repos where the reviewer revises its own previous
	// review in place instead of posting a second one. Editing a review does
	// not notify anyone, so correcting a verdict the hive got wrong costs the
	// maintainers nothing; posting again costs every subscriber a
	// notification. Empty means no repo may be revised, which is the right
	// default: silently rewriting what a maintainer already read is a power
	// worth granting deliberately, per repo.
	ReviseRepos []string `yaml:"revise_repos,omitempty" json:"revise_repos,omitempty"`
	// ReviseVerdictsBefore (RFC3339) re-opens PRs whose verdict was recorded
	// before this instant, even though their head SHA has not moved. It exists
	// for the case where the reviewer itself was wrong rather than the PR:
	// dispatch normally skips any PR that already has a verdict for its head
	// SHA, which is correct while the reviewer is trustworthy and a trap once
	// a reviewer-side defect is found. Without it, verdicts produced by a
	// known-broken reviewer stay frozen until someone happens to push a
	// commit.
	//
	// The cutoff is self-limiting: a re-review records a fresh timestamp that
	// is necessarily after it, so each PR is revisited at most once per bump.
	// Only repos in ReviseRepos are eligible, so this cannot re-post anywhere
	// the hive has not been granted the quieter in-place path.
	ReviseVerdictsBefore string `yaml:"revise_verdicts_before,omitempty" json:"revise_verdicts_before,omitempty"`
	// PendingTTL is how long a dispatched review may go without a verdict
	// before its dispatch record expires and the perspectives are asked
	// again (Go duration string, default DefaultPendingReviewTTL). A reviewer
	// kick turn that dies — model timeout, proxy read timeout, pod restart —
	// posts no verdict, and before this the pending record made every
	// perspective look covered until someone pushed a new commit
	// (hivecommons/hive#12045). "0" or unset means the default; a negative
	// value disables expiry.
	PendingTTL string `yaml:"pending_ttl,omitempty" json:"pending_ttl,omitempty"`
	// PendingFixTTL is how long a dispatched review fix may go without a new
	// head before its pending row expires and the next bounded attempt is
	// dispatched (Go duration string, default DefaultPendingFixTTL;
	// hivecommons/hive#14604). "0" or unset means the default; a negative
	// value disables expiry.
	PendingFixTTL string `yaml:"pending_fix_ttl,omitempty" json:"pending_fix_ttl,omitempty"`
	// MaxRedispatch caps how many times one PR head's pending reviews may
	// expire before the planner stops re-kicking and records a requires_human
	// hold (reason prefix review-dispatch-exhausted). 0 means
	// DefaultMaxRedispatch.
	MaxRedispatch int `yaml:"max_redispatch,omitempty" json:"max_redispatch,omitempty"`
	// HeadMaxRetries caps how many times one head's review of a perspective
	// may be re-sent when it posts no verdict (agents.<name>.review_heads,
	// hivecommons/hive#13542). 0 means max_redispatch applies.
	HeadMaxRetries int `yaml:"head_max_retries,omitempty" json:"head_max_retries,omitempty"`
	// StallReportCycles is how many consecutive cycles a head may wait for a
	// free reviewer before the hive files its own self-report. 0 means
	// review.DefaultReviewStallSelfReportCycles. A head held with every
	// reviewer busy is work with no visible path to clearing; the report is
	// how it stops being silent (hivecommons/hive#22933).
	StallReportCycles int `yaml:"stall_report_cycles,omitempty" json:"stall_report_cycles,omitempty"`
	// BotAuthors lists PR author logins whose PRs are reviewed with
	// BotAuthorModel instead of the reviewer's usual model. Entries match
	// case-insensitively; a leading `*` matches any login with that suffix
	// (`*[bot]`). The hive's own GitHub App login never matches. Unset means
	// DefaultReviewBotAuthors.
	BotAuthors []string `yaml:"bot_authors,omitempty" json:"bot_authors,omitempty"`
	// BotAuthorModel is the model (or backend/model) a review of a
	// BotAuthors PR runs with. Empty (the default) leaves the route off. The
	// reviewer agent's engine must be able to run the model.
	BotAuthorModel string `yaml:"bot_author_model,omitempty" json:"bot_author_model,omitempty"`
	// BotAuthorFullReviewPaths are path globs (`**` spans directories) that
	// keep a bot-authored PR on the full-strength model when it touches any of
	// them. Unset means DefaultReviewBotAuthorFullReviewPaths.
	BotAuthorFullReviewPaths []string `yaml:"bot_author_full_review_paths,omitempty" json:"bot_author_full_review_paths,omitempty"`
	// DeltaRereview scopes a re-review to what changed since the head the
	// hive last judged. When a PR already carries a verdict for an earlier
	// head SHA, the new head's kick carries that verdict and its findings
	// and tells the reviewer to read `git diff <prev_head>..<new_head>` plus
	// re-check the flagged items, not the whole PR again. Re-reviews were
	// 53% of one hosted hive's reviewer spend over two weeks (Oct 13-27
	// 2026). nil means on; `delta_rereview: false` turns it off. First
	// reviews, a prior `reject`, and a prior `changes_requested` whose
	// findings are older than delta_max_age stay full reviews.
	DeltaRereview *bool `yaml:"delta_rereview,omitempty" json:"delta_rereview,omitempty"`
	// DeltaTrivialLines is the delta size (added plus deleted lines) under
	// which a re-review skips the model call: when the diff between the
	// reviewed head and the new head is empty, or the previous verdict is an
	// approve and the diff touches only files it had no finding in and is
	// smaller than this, the previous verdict is re-stamped onto the new
	// head with a note. A changes_requested or requires_human is carried
	// only across an empty diff: any real change gets a delta review. 0
	// means DefaultReviewDeltaTrivialLines; negative disables the skip.
	DeltaTrivialLines int `yaml:"delta_trivial_lines,omitempty" json:"delta_trivial_lines,omitempty"`
	// DeltaMaxAge is how old a `changes_requested` verdict with findings may
	// be and still anchor a delta re-review (Go duration string). Older than
	// this the new head gets a full review, since the flagged code and the
	// reviewer's memory of it have both moved on. Empty means
	// DefaultReviewDeltaMaxAge.
	DeltaMaxAge string `yaml:"delta_max_age,omitempty" json:"delta_max_age,omitempty"`
	// Preflight configures the facts the hive gathers before a review: the
	// repository's own rule documents, named operator rules, and dependency
	// vulnerability and release-age data (hivecommons/hive#19069). Per-repo
	// overrides live at repos.<repo>.review_preflight.
	Preflight ReviewPreflightConfig `yaml:"preflight,omitempty" json:"preflight,omitempty"`
	// HumanDecisionLabel names an EXISTING repo label to apply when the review
	// swarm holds a PR for a human. The review comment's in-body marker is
	// always the primary signal and never depends on this: a label makes the
	// holds filterable from the PR list, which a comment buried in a thread
	// cannot do, but a queue is triaged by people reading comments.
	//
	// The label is never created. A hive reviews other people's repos, so
	// inventing a label there would edit someone else's taxonomy uninvited.
	// If the name is empty, misspelled, or absent from the repo, labeling is
	// skipped and the marker still lands — a typo must degrade to today's
	// behaviour, never suppress a review.
	//
	// There is deliberately NO default and no built-in name. Label taxonomies
	// are per-project: the name that means "a person must decide" in one org
	// does not exist in another, so shipping a default would be a name that
	// resolves nowhere for most hives while looking configured. Each hive
	// names a label its own governed repos already maintain.
	HumanDecisionLabel string `yaml:"human_decision_label,omitempty" json:"human_decision_label,omitempty"`
	// SelfAuthoredDecisionPolicy controls maintainer-call review markers on
	// Hive-authored PRs. "resolve" (default) treats every decision question
	// as advisory and approves unless it matches a review.DecisionRiskClass
	// (permissions/credentials, security, sensitive paths, data loss,
	// merge/trust policy, external side effects, licensing, unverifiable) or
	// carries `<!-- hive-decision-risk: high -->`; "escalate" preserves the
	// old behavior where every decision question parks the PR.
	SelfAuthoredDecisionPolicy string `yaml:"self_authored_decision_policy,omitempty" json:"self_authored_decision_policy,omitempty"`
	// ConfidenceScore appends a one-line 0–5 mergeability score to each review
	// comment the hive posts (hivecommons/hive#8182): "**Confidence: 4/5**
	// (safe) — 1 medium finding". The score is derived from the verdicts and
	// finding severities the perspectives reported, never asked of the model,
	// so it means the same thing on every PR. It is always recorded in the
	// verdict artifact; this only controls whether the comment shows it. Off
	// by default: a review surface a repo did not ask for is noise, and the
	// verdict marker already routes the decision.
	ConfidenceScore bool `yaml:"confidence_score,omitempty" json:"confidence_score,omitempty"`
	// PriorityLabels mirrors each open PR's place in the PR review queue onto
	// exactly one review-priority/high|normal|low label (hivecommons/hive#9590;
	// option 2 of src/docs/review-queue-triage.md), so the order shows up in
	// plain `gh` searches and outside tools. The governor applies it
	// mechanically from the computed rank; no agent, and never the PR's
	// author, writes it. Like HumanDecisionLabel the labels are never created:
	// a repo that does not already have them is skipped. Off by default: a
	// label on every PR is churn a repo must ask for.
	PriorityLabels bool     `yaml:"priority_labels,omitempty" json:"priority_labels,omitempty"`
	RequireLabels  []string `yaml:"require_labels,omitempty" json:"require_labels,omitempty"`
	// VerdictLabels mirrors the review swarm's state for each PR's current
	// head onto exactly one label (hivecommons/hive#13833): reviewing while
	// the head's review is pending, then the settled verdict. Independent of
	// the automerge engine's stage labels, so a hive with repo auto-merge
	// off still shows the outcome on the PR. Like HumanDecisionLabel the
	// labels are never created; a repo without them is skipped. Labels are
	// informational and never block.
	VerdictLabels ReviewVerdictLabelsConfig `yaml:"verdict_labels,omitempty" json:"verdict_labels,omitzero"`
	// OutOfScopeBacklogDisabled opts out of filing cited out-of-scope review
	// findings as follow-up issues. Default is enabled: the review can stay
	// narrow without losing real adjacent defects.
	OutOfScopeBacklogDisabled bool `yaml:"out_of_scope_backlog_disabled,omitempty" json:"out_of_scope_backlog_disabled,omitempty"`
	// MaxOutOfScopeBacklogIssues caps how many backlog issues one PR review may
	// file. Zero uses github.DefaultReviewBacklogIssueCap.
	MaxOutOfScopeBacklogIssues int `yaml:"max_out_of_scope_backlog_issues,omitempty" json:"max_out_of_scope_backlog_issues,omitempty"`
	// Recommendations maintains a single, continuously-updated issue per
	// repository that answers "what should I merge next?" for a human working
	// the queue by hand.
	Recommendations RecommendationsConfig `yaml:"recommendations,omitempty" json:"recommendations,omitempty"`
	// PlanMatch gates the plan_match review perspective
	// (hivecommons/hive#8317), which scores a PR against the approved plan
	// wave its Hive-Run / Hive-Plan trailers name.
	PlanMatch PlanMatchConfig `yaml:"plan_match,omitempty" json:"plan_match,omitempty"`
	// Reviewers configures the reviewer agents themselves; see
	// ReviewersConfig and review.reviewers.autoscale (hivecommons/hive#14685).
	Reviewers ReviewersConfig `yaml:"reviewers,omitempty" json:"reviewers,omitzero"`
	// ExternalVerdicts admits review verdicts submitted by a reviewer that
	// runs outside the hive (a ClankeR on an operator's laptop). Disabled
	// and empty by default; see review_external_verdicts.go.
	ExternalVerdicts ExternalVerdictsConfig `yaml:"external_verdicts,omitempty" json:"external_verdicts,omitzero"`
}

// LinkedPerspectives is a review perspective set resolved from
// ReviewConfig.PerspectivesSource. It is already validated by the resolver;
// pkg/config deliberately does not import pkg/review to re-check it.
type LinkedPerspectives struct {
	Names []string
	Focus map[string]string
	// Source is the provenance shown to operators, e.g. owner/repo/path@ref.
	Source string
	// Warning carries the last resolve failure while an older, still-valid set
	// stays in effect. Empty when the latest document was applied.
	Warning string
}

// EffectivePerspectives returns the perspective names and focus text every
// consumer should use: the linked set when PerspectivesSource is set and has
// resolved, otherwise the inline Perspectives and PerspectivePrompts. With no
// source configured the result is exactly the inline values, unchanged.
func (r ReviewConfig) EffectivePerspectives() (names []string, focus map[string]string) {
	if r.PerspectivesSource.IsSet() && r.LinkedPerspectives != nil {
		return r.LinkedPerspectives.Names, r.LinkedPerspectives.Focus
	}
	return r.Perspectives, r.PerspectivePrompts
}

// ContributorPRsConfig is the owner-only gate for contributor PR maintenance.
type ContributorPRsConfig struct {
	// BaseSync enables automatic update-branch attempts for fork PRs that are
	// behind and have "allow edits by maintainers" on. Default off.
	BaseSync bool `yaml:"base_sync,omitempty" json:"base_sync,omitempty"`
}

// OperatorApprovalLabelsConfig is review.operator_approval_labels, the
// owner-only gate for what a person's dashboard approval does on a repository
// Prow manages (hivecommons/hive#27979).
type OperatorApprovalLabelsConfig struct {
	// LabelWrite lets the hive put Prow's own `lgtm` and `approved` labels on
	// a pull request itself, for a dashboard approval by an approver Prow's
	// rules would take (write access, an OWNERS approver of every changed
	// path, not the pull request's author). The ruling on #27979 (option B)
	// keeps the hive posting the relayed commands and checking the approver
	// only: Prow takes a label its own bot did not add as approval without
	// asking an OWNERS file again, so writing it is merge authority under the
	// hive's account, which the ruling does not grant. Default off; an owner
	// who has confirmed the mechanism turns it on.
	LabelWrite bool `yaml:"label_write,omitempty" json:"label_write,omitempty"`
}

// OwnThreadsConfig is review.own_threads, the owner-only switches for the
// hive's own inline review threads.
type OwnThreadsConfig struct {
	// ResolveFixedBlocking lets the hive resolve its own blocking note
	// (marked medium, high or critical) on a base that requires conversation
	// resolution once GitHub reports the thread outdated and the hive's
	// review of the current head approved it. While it is on, every review
	// is also asked to re-check the hive's open blocking notes, and only a
	// review asked that way counts (hivecommons/hive#21666, #21694).
	// Default off.
	ResolveFixedBlocking bool `yaml:"resolve_fixed_blocking,omitempty" json:"resolve_fixed_blocking,omitempty"`
}

// PlanMatchConfig is the switch for the plan_match review perspective
// (hivecommons/hive#8317). Off by default: the perspective only earns its cost
// on a hive whose implementation PRs carry run trailers and whose plans live
// in its bead stores. When on, plan_match is appended to the hive's review
// perspective set; a PR without a run trailer gets a not-applicable report
// that neither helps nor hurts its confidence score.
type PlanMatchConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// DuplicateSweepConfig gates the cross-PR duplicate sweep
// (hivecommons/hive#7469, capability B): a periodic pass that clusters open
// PRs by changed-file set and suggests which one to keep.
//
// TWO knobs, both zero-valued off, because they authorize different things.
// Enabled turns the clustering on — that alone only reads, logs and audits,
// which is the dry run an operator should read before the hive speaks on
// contributors' PRs. PostComments is the separate grant that lets it write.
// Neither one ever closes, labels, approves or merges: changed-file identity
// is a candidate generator whose false positives (three dependency bumps
// sharing one manifest; three unrelated fixes to one busy file) are
// indistinguishable from true positives at this layer, so the product is a
// suggestion a human acts on, and there is no code path that acts on it here.
type DuplicateSweepConfig struct {
	// Enabled turns the sweep on in report-only mode.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// PostComments additionally authorizes the suggestion comment. It has no
	// effect unless Enabled is also set — a hive that has not opted into the
	// scan cannot be made to comment by this key alone.
	PostComments bool `yaml:"post_comments,omitempty" json:"post_comments,omitempty"`
	// MaxComments caps comments written per pass. Zero means
	// github.DefaultDuplicateSweepMaxComments.
	MaxComments int `yaml:"max_comments,omitempty" json:"max_comments,omitempty"`
	// MaxPRsPerRepo caps how many open PRs are fingerprinted per repo per
	// pass — the sweep's API budget. Zero means
	// github.DefaultDuplicateSweepMaxPRsPerRepo.
	MaxPRsPerRepo int `yaml:"max_prs_per_repo,omitempty" json:"max_prs_per_repo,omitempty"`
	// BotAuthors are extra logins to treat as a regenerating bot in addition
	// to accounts whose login ends in "[bot]". A bot series gets one summary
	// comment on the newest PR instead of one comment per PR.
	BotAuthors []string `yaml:"bot_authors,omitempty" json:"bot_authors,omitempty"`
}

// AutoMergeConfig gates the App-self-merge sweep (SweepSelfAuthoredAutoMerges).
// Prow structurally forbids self-approval on a PR's own author, so a PR the
// Forge App itself opens can never collect the lgtm+approved labels tide
// requires — nobody but the App authored it, and the App cannot review its
// own work. The sweep is Hive's only route to landing such a PR: it merges
// directly over the GitHub REST API (squash), bypassing tide entirely,
// exactly as the existing human-queue sweep already does for tide-pending/
// unstable states (see mergeableFromState). This block controls ONLY that
// self-authored path; the human "Approved ... for Hive auto-merge" queue
// (governor.labels.automerge) is untouched and still requires a distinct
// human queuer.
type AutoMergeConfig struct {
	// SelfAuthored enables SweepSelfAuthoredAutoMerges: the App merges its own
	// open, CI-green PRs without a human queue-approval review, at every
	// intent tier (including Tier3, which normally requires HumanApproval —
	// see intent.Evaluate). *bool so "unset" is distinguishable from an
	// explicit false: default is ON, matching the operator intent that the
	// App should never be blocked behind a review it is structurally unable
	// to obtain for its own PRs. Set `auto_merge.self_authored: false` to
	// disable and fall back to fully manual merges for App PRs.
	SelfAuthored *bool `yaml:"self_authored,omitempty" json:"self_authored,omitempty"`
	// Repos carries per-repository auto-merge overrides such as required
	// status checks.
	Repos map[string]AutoMergeRepoConfig `yaml:"repos,omitempty" json:"repos,omitempty"`
	// MaxMerges caps merges per sweep pass, shared semantics with
	// AutoMergeSweepOptions.MaxMerges for the human queue sweep. Zero means
	// DefaultAutoMergeSweepMaxMerges.
	MaxMerges int `yaml:"max_merges,omitempty" json:"max_merges,omitempty"`
	// MinHeadAge is the minimum age of a PR head before automerge may trust an
	// unknown required-check set. It closes the post-push window where slow
	// GitHub Actions check-runs have not registered yet. Non-positive values
	// use DefaultAutoMergeMinHeadAge.
	MinHeadAge time.Duration `yaml:"min_head_age,omitempty" json:"min_head_age,omitempty"`
	// NudgeRepeatAfter is how long a contributor PR must stay red for the
	// same reason class before the hive rewrites its one
	// `hive:contributor-nudge` comment a second (and last) time
	// (hivecommons/hive#17067). Default DefaultNudgeRepeatAfter (72h);
	// governor.labels.stage.contributor_nudge.renudge_interval, when set,
	// takes precedence for backwards compatibility.
	NudgeRepeatAfter string `yaml:"nudge_repeat_after,omitempty" json:"nudge_repeat_after,omitempty"`
	// RequiredChecks is the operator-declared list of status-check
	// contexts/check-run names that the self-merge sweep's commitGreen must
	// gate on, e.g. ["build-gate"]. This is the scope-free alternative to
	// asking GitHub's branch-protection API (Repositories.GetRequiredStatusChecks)
	// which one, and only one, of these checks are actually required: older Hive
	// App installations often lacked administration:read, so that call failed
	// closed to the coarser isMetaCheck/isIgnorableCICheck allowlist — which
	// still blocked on non-required checks like "Detect untested files"
	// (cancelled) or "Analyze (python)" (CodeQL failure). Declaring the
	// branch's actual required set here removes the dependency on that API for
	// naming required checks.
	//
	// Unset/empty means "not config-declared" (RequiredCheckSet returns
	// requiredKnown=false) — callers then fall back to the branch-protection
	// API, and if that also cannot determine the set, to the allowlist. There
	// is deliberately no hardcoded default here: the required-checks set is
	// per-repo (e.g. console's main branch requires only "build-gate"), so
	// the operator must declare it per-hive in `auto_merge.required_checks`.
	RequiredChecks []string `yaml:"required_checks,omitempty" json:"required_checks,omitempty"`
	// AllowUnprotectedBase is deprecated and no longer changes merge-request
	// behavior. It remains in the schema so existing configs keep loading; the
	// watcher now merges into any protected or unprotected branch the App can
	// write, subject to the positive CI-evidence gate below.
	AllowUnprotectedBase []string `yaml:"allow_unprotected_base,omitempty" json:"allow_unprotected_base,omitempty"`
	// NoCIOK is the explicit per-repo exception list for repositories that have
	// no CI by design. A listed repo may downgrade the merge-request relay's
	// "zero statuses + zero check runs + zero workflow runs" verdict from
	// unverified to green. Red or pending evidence still refuses/waits.
	NoCIOK []string `yaml:"no_ci_ok,omitempty" json:"no_ci_ok,omitempty"`
	// QueueOnApproveAndUnhold is the per-repo opt-in for RFC #13617 Proposal 2
	// (hivecommons/hive#13629): at ACMM L5, when one trusted merger both
	// submits an APPROVED review on an agent PR's current head and removes its
	// level `hold`, the queued sweep queues the PR through the same path as the
	// dashboard's queue-auto-merge button. Nothing else counts as consent.
	// Empty (the default) changes nothing. Entries are owner/repo or bare names.
	QueueOnApproveAndUnhold []string `yaml:"queue_on_approve_and_unhold,omitempty" json:"queue_on_approve_and_unhold,omitempty"`
	// TrustedBotAuthors lists bot logins whose open PRs the self-authored
	// automerge sweep treats like the App's own: merged once mergeable and
	// CI-green through the identical gates (required checks, hold/exempt
	// labels, intent tier, approval desk, head re-verify). Without this the
	// sweep skipped every non-App PR as "not-app-authored" and a dependency
	// bot burst (26 dependabot PRs in one morning on kubestellar/console) sat
	// green for hours waiting on an agent's capped quick-merge window.
	//
	// nil/unset means DefaultTrustedBotAuthors. An explicit empty list
	// (`trusted_bot_authors: []`) disables the lane. Matched case-insensitively
	// by exact login, e.g. "dependabot[bot]".
	TrustedBotAuthors []string `yaml:"trusted_bot_authors,omitempty" json:"trusted_bot_authors,omitempty"`
	// TrustedBotSkipReview makes the review swarm's verdict advisory for PRs
	// authored by a TrustedBotAuthors login. The trusted-bot lane's contract
	// is "safety is established by CI": a dependency bump a reviewer routed
	// to requires_human must not park at "needs a person" when its required
	// checks are green. nil/unset means true; set false to let a
	// requires_human / changes_requested swarm verdict hold trusted-bot PRs
	// exactly like the App's own.
	TrustedBotSkipReview *bool `yaml:"trusted_bot_skip_review,omitempty" json:"trusted_bot_skip_review,omitempty"`
	// BotTakeover lets the sweep re-author a trusted `github-actions[bot]` PR
	// whose required `pull_request` checks can never run because the bot
	// opened it with a workflow GITHUB_TOKEN (#12003). The App pushes the
	// same change as one signed-off commit to `hive/takeover-<n>`, opens a PR
	// that supersedes the bot PR, and closes the bot PR. It applies only when
	// github-actions[bot] is in TrustedBotAuthors.
	BotTakeover BotTakeoverAutoMergeConfig `yaml:"bot_takeover,omitempty" json:"bot_takeover,omitempty"`
	// DependencyBotAdopt lets the dependency-bot hand-off sweep ask the hive
	// to adopt a red Renovate/Dependabot PR that needs a code change, instead
	// of only handing it to a person. It applies to a dependency-bot PR whose
	// author is also in TrustedBotAuthors, once the red-CI hand-off would
	// fire, when the review swarm's own verdict on that exact head is
	// changes_requested: the sweep adds the `adoption/supersede` label (what
	// the dashboard's Adopt decision adds), and the existing adoption path
	// copies the PR to `hive/adopt-<n>` for the fix loop. Default off.
	DependencyBotAdopt DependencyBotAdoptAutoMergeConfig `yaml:"dependency_bot_adopt,omitempty" json:"dependency_bot_adopt,omitempty"`
	// DependencyBotRedIssue lets the dependency-bot hand-off sweep file one
	// issue in the repository when a dependency-bot PR's red-CI hand-off
	// fires (or, for a PR its own earlier hand-off parked, its newer head is
	// red again), the adoption request did not apply, no bot rebase is
	// pending, every failing required check on the PR head passes on the
	// base tip, and the failure reproduced in-suite or across two successive
	// heads: the bump then most likely needs a companion change in the
	// repository. One issue per PR and set of failing checks, found again
	// by a marker in its body. The hand-off itself is unchanged and names
	// the issue. Default off.
	DependencyBotRedIssue DependencyBotRedIssueAutoMergeConfig `yaml:"dependency_bot_red_issue,omitempty" json:"dependency_bot_red_issue,omitempty"`
	// TrustedAuthors enables a separate, default-off sweep for human-authored
	// PRs whose AUTHOR already holds merge authority. Unlike the App
	// self-authored lane, this never bypasses to create new authority: the
	// author must be in authorized_users at the configured role, and by default
	// GitHub must also report push/maintain/admin permission on the repository.
	TrustedAuthors TrustedAuthorAutoMergeConfig `yaml:"trusted_authors,omitempty" json:"trusted_authors,omitempty"`
	// ContributorLane merges PRs that THIS hive's contributor lane produced
	// for a contributor it dispatched (the linked issue carries the hive's
	// own `hive:claim kind=contributor` marker naming the PR author and this
	// hive) once CI is green, the reviewer verdict approves and the head has
	// soaked. Default ON: the maintainer already trusted the hive to hand the
	// work out, so a green hive-produced PR waiting for a manual `/lgtm` is
	// the stall the lane exists to remove (#11756, #11840 sat green for hours
	// as `untrusted-author-role` / `not-app-authored`). The claim alone only
	// proves a lease, so the tier also requires the marker's contributor to
	// hold an operator-granted tier (require_tiers) and a GitHub login proven
	// against GitHub (#12041); everyone else's PRs wait for a human.
	ContributorLane ContributorLaneAutoMergeConfig `yaml:"contributor_lane,omitempty" json:"contributor_lane,omitempty"`
	// ContributorTier controls automatic contributor trust ratchets used by
	// the contributor lane.
	ContributorTier ContributorTierAutoMergeConfig `yaml:"contributor_tier,omitempty" json:"contributor_tier,omitempty"`
	// CIAwareness holds every automerge lane's merge while any GitHub
	// Actions workflow run on the PR head is in flight or ended failed, not
	// only the required checks, and stretches the contributor-lane soak to
	// the repository's typical CI duration. Default ON; see
	// CIAwarenessConfig.
	CIAwareness CIAwarenessConfig `yaml:"ci_awareness,omitempty" json:"ci_awareness,omitempty"`
	// CIRerun re-runs CI a bounded number of times on heads nobody will push
	// to (default OFF), and names a required check that never reports; see
	// CIRerunConfig.
	CIRerun CIRerunConfig `yaml:"ci_rerun,omitempty" json:"ci_rerun,omitempty"`
	// ForkPRs governs the two automatic actions Hive takes on a pull request
	// whose head lives in a fork: releasing Prow's presubmits with the
	// `ok-to-test` label, and re-homing a PR whose only failure is the
	// structural fork-head refusal of `native-queue-policy`. Both default ON;
	// `auto_merge.fork_prs.*.enabled: false` turns either off, and the
	// process-wide `HIVE_FORK_PR_AUTOMATION=0` kill switch turns both off.
	ForkPRs ForkPRAutomationConfig `yaml:"fork_prs,omitempty" json:"fork_prs,omitempty"`
	// HumanMergePaths maps owner/repo to glob patterns (same syntax as
	// intent.guardrail_path_patterns) for paths a person must merge. Unset
	// means no such paths. This key only declares the paths; enforcement
	// lives in the merge sweeps.
	HumanMergePaths map[string][]string `yaml:"human_merge_paths,omitempty" json:"human_merge_paths,omitempty"`
	// DecisionGate holds credential, keystore, auth and secret paths (and
	// sentinel-flagged PRs) for a person's decision on the head before any
	// automerge lane merges them. Default on; see DecisionGateConfig.
	DecisionGate DecisionGateConfig `yaml:"decision_gate,omitempty" json:"decision_gate,omitempty"`

	// HumanMergePinOnly holds the opt-in pin-only exception, enforced by the
	// automerge sweep and /approve gates (#16266), and the hive-merge relay
	// (#16265).
	HumanMergePinOnly map[string]PinOnlyException `yaml:"human_merge_pin_only,omitempty" json:"human_merge_pin_only,omitempty"`
	// HumanMergeOwnerApproval lists owner/repo names where a trusted
	// merger's explicit approval of a pull request's current head releases
	// the human-merge-path label (needs-owner-merge): the merge lanes then
	// merge it once every
	// other gate passes. Explicit approval is a GitHub Approve review on that
	// head, a `/hive decision approve` (typed or from the dashboard) or a
	// `/hive approve` posted after the head, by a trusted merger. A later push
	// needs a new approval. Unset (the default) keeps the rule absolute: a
	// person merges every such pull request by hand.
	HumanMergeOwnerApproval []string `yaml:"human_merge_owner_approval,omitempty" json:"human_merge_owner_approval,omitempty"`
	// Promotions maps owner/repo to the repository's branch-promotion rules
	// (automerge_promotions.go): a pull request that promotes a source
	// branch taking changes only through pull requests to a target, opened
	// by a listed author from a listed head ref, whose head tree and test
	// merge are exactly the source branch's current tree. Where the self-authored sweep runs, the sentinel
	// does not flag sensitive_path on it and that sweep's promotion lane may
	// merge it with no linked issue and no author tier; trust carries over
	// from the source to the target. The other merge gates still apply,
	// except require_current_base, which the test-merge check replaces (the
	// hive never updates a promotion branch). Unset (the default) changes
	// nothing.
	Promotions map[string][]PromotionRule `yaml:"promotions,omitempty" json:"promotions,omitempty"`
	// Unset uses the default owner-merge rule; explicit empty lists disable
	// their half of the title/label rule.
	HumanMergeTitlePrefixes []string `yaml:"human_merge_title_prefixes,omitempty" json:"human_merge_title_prefixes,omitempty"`
	HumanMergeLabels        []string `yaml:"human_merge_labels,omitempty" json:"human_merge_labels,omitempty"`
	// RequireCurrentBase lists owner/repo names whose automerge sweeps only
	// merge heads containing the current base tip. Explicit entries are
	// strict: inability to update the branch never bypasses the gate.
	RequireCurrentBase []string `yaml:"require_current_base,omitempty" json:"require_current_base,omitempty"`
	// RequireCurrentBaseDefault applies to repos in neither override list.
	// Unset is off. Default-only gating may fall back to the tested head
	// when branch updates are unavailable.
	RequireCurrentBaseDefault *bool `yaml:"require_current_base_default,omitempty" json:"require_current_base_default,omitempty"`
	// SkipCurrentBase opts repos out of the default; explicit on wins.
	SkipCurrentBase []string `yaml:"skip_current_base,omitempty" json:"skip_current_base,omitempty"`
	// MergeForwardTrustedHuman lists owner/repo names where a role/trusted
	// author/human PR that GitHub reports as conflicting ("dirty") gets the
	// base merged into its same-repo head branch as a new App-authored,
	// signed-off merge commit; no human commit is rewritten. A real conflict
	// leaves the branch untouched and posts one note naming the files both
	// sides changed. Fork heads are never written. Empty (the default) keeps
	// the PR parked for its author.
	MergeForwardTrustedHuman []string `yaml:"merge_forward_trusted_human,omitempty" json:"merge_forward_trusted_human,omitempty"`
	// SquashOnly lists owner/repo names whose policy forbids merge commits.
	// Elsewhere a role/trusted PR whose head mixes the contributor's commits
	// with hive commits, each signed off by its own author, is merged with a
	// merge commit (`merge-method/merge`) instead of being parked for a
	// person, because a squash would misattribute the hive's sign-off. In a
	// squash-only repo the lane keeps the squash convention and the PR goes
	// back to its author (or, adopted, to stage/085 naming this policy).
	SquashOnly []string `yaml:"squash_only,omitempty" json:"squash_only,omitempty"`
	// CreditIssueAuthors puts `Co-authored-by: <issue author>` on the commit
	// the hive's merge lands for every human who opened an issue the PR
	// closes (`Fixes|Closes|Resolves #N`), minus the PR author, skipping
	// bots, and never duplicating a trailer the branch already carries
	// (hivecommons/hive#14581). The credit is additive — the PR author
	// still authors the squash, every Signed-off-by is kept — and reaches
	// the PRs external clankers open, which bypass the hive's own
	// open-time attribution. nil/unset means ON; `credit_issue_authors:
	// false` sends the merge with GitHub's default message as before.
	CreditIssueAuthors *bool `yaml:"credit_issue_authors,omitempty" json:"credit_issue_authors,omitempty"`
	// MergeTrain orders approved PRs on the same base whose changed files
	// overlap: one front merges at a time, the siblings wait as
	// "queued-behind" (stage 080, never a human stage) and are updated or
	// rebased right after the front lands instead of each going
	// `conflicting` with nothing owning the repair
	// (hivecommons/hive#15117). Default ON.
	MergeTrain MergeTrainAutoMergeConfig `yaml:"merge_train,omitempty" json:"merge_train,omitempty"`
	// BranchUpdates bounds and orders the branch updates (GitHub's
	// update-branch) the automerge lanes make to bring a behind pull request
	// up to date with its base (hivecommons/hive#26219).
	BranchUpdates BranchUpdatesAutoMergeConfig `yaml:"branch_updates,omitempty" json:"branch_updates,omitempty"`
	// NativeMergeQueue lets the sweep lanes enqueue an eligible PR into
	// GitHub's native merge queue instead of merging it directly when the
	// base branch requires one (hivecommons/hive#15198). Default OFF and
	// opt-in per repo: a hive that never sets it keeps the pre-queue
	// behaviour, including the `merge-queue-required` park.
	NativeMergeQueue NativeMergeQueueAutoMergeConfig `yaml:"native_merge_queue,omitempty" json:"native_merge_queue,omitempty"`
	// TrainPullRequest lands a merge train's ready members on a base that
	// has no usable native merge queue as one pull request: a branch that
	// merges the members' exact heads onto the base, opened as one PR,
	// tested once and merged with a merge commit so GitHub marks every
	// member merged (hivecommons/hive#26268). Default OFF and opt-in per
	// repo/base: a hive that never sets it keeps the one-front-at-a-time
	// drain exactly as it is.
	TrainPullRequest TrainPullRequestAutoMergeConfig `yaml:"train_pull_request,omitempty" json:"train_pull_request,omitempty"`
	// QueueAwareBaseSync decides whether a BEHIND pull request on a base
	// whose merge queue re-tests the merged result skips the base sync
	// (update-branch/rebase) that would only cost a fresh CI run
	// (hivecommons/hive#22645): "off" keeps today's behaviour exactly,
	// "shadow" (the default) only logs and counts each sync it would skip
	// with an estimated runner-minute cost, "enforce" skips it. The probe
	// runs independently of native_merge_queue.enabled and reuses
	// native_merge_queue.probe_ttl for its cache.
	QueueAwareBaseSync string `yaml:"queue_aware_base_sync,omitempty" json:"queue_aware_base_sync,omitempty"`
	// HiveSuperseding is the owner's rule for the hive's own superseding
	// copies of other PRs (@clubanderson: "if a pr is superseded by a pr
	// that a hive agent creates, it should auto merge"). Default ON.
	HiveSuperseding HiveSupersedingAutoMergeConfig `yaml:"hive_superseding,omitempty" json:"hive_superseding,omitempty"`
	// PRGate lets the hive publish the PR-contents merge gate as commit
	// statuses itself, for repositories whose required `verify PR contents`
	// check comes from a pull_request_target workflow GitHub is about to
	// block by default (hivecommons/hive#19038). Default OFF with an explicit
	// repository scope: nothing is posted unless a mode is set AND the
	// repository is listed.
	PRGate PRGateConfig `yaml:"pr_gate,omitempty" json:"pr_gate,omitempty"`
	// PROverlap compares every open pull-request head with every other as
	// soon as it is listed and reports the relations, early trains and
	// consolidation candidates on the stage tracker
	// (hivecommons/hive#26250). Default ON; it changes no merge decision.
	PROverlap PROverlapAutoMergeConfig `yaml:"pr_overlap,omitempty" json:"pr_overlap,omitempty"`
}

// Queue-aware base sync modes (auto_merge.queue_aware_base_sync).
const (
	QueueAwareBaseSyncOff     = "off"
	QueueAwareBaseSyncShadow  = "shadow"
	QueueAwareBaseSyncEnforce = "enforce"
)

// QueueAwareBaseSyncModes lists the accepted auto_merge.queue_aware_base_sync
// values.
var QueueAwareBaseSyncModes = []string{QueueAwareBaseSyncOff, QueueAwareBaseSyncShadow, QueueAwareBaseSyncEnforce}

// EffectiveQueueAwareBaseSync is auto_merge.queue_aware_base_sync with the
// default applied: empty means shadow. An unknown value (Validate refuses it
// at load) is read as shadow, which never changes what is written.
func (a AutoMergeConfig) EffectiveQueueAwareBaseSync() string {
	switch mode := strings.ToLower(strings.TrimSpace(a.QueueAwareBaseSync)); mode {
	case QueueAwareBaseSyncOff, QueueAwareBaseSyncEnforce:
		return mode
	}
	return QueueAwareBaseSyncShadow
}

// ValidateQueueAwareBaseSync rejects an unknown auto_merge.queue_aware_base_sync.
func (a AutoMergeConfig) ValidateQueueAwareBaseSync() error {
	switch strings.ToLower(strings.TrimSpace(a.QueueAwareBaseSync)) {
	case "", QueueAwareBaseSyncOff, QueueAwareBaseSyncShadow, QueueAwareBaseSyncEnforce:
		return nil
	}
	return fmt.Errorf("auto_merge.queue_aware_base_sync must be off, shadow or enforce, got %q", a.QueueAwareBaseSync)
}

// PR gate modes (auto_merge.pr_gate.mode).
const (
	PRGateModeOff     = "off"
	PRGateModeShadow  = "shadow"
	PRGateModeEnforce = "enforce"
)

// PRGateConfig is auto_merge.pr_gate.*.
type PRGateConfig struct {
	// Mode is "off" (default), "shadow" (post only the shadow-named status
	// `verify PR contents (hive)` and compare it with the workflow result) or
	// "enforce" (post the real required context names). Empty means off.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Repos is the explicit scope (owner/repo, case-insensitive). Empty means
	// no repository: there is deliberately no "every repository" default.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
}

// ModeFor returns the configured mode for repo (owner/repo): off unless the
// repository is listed and the mode is a known non-off value.
func (g PRGateConfig) ModeFor(repo string) string {
	mode := strings.ToLower(strings.TrimSpace(g.Mode))
	if mode != PRGateModeShadow && mode != PRGateModeEnforce {
		return PRGateModeOff
	}
	if !repoListSet(g.Repos)[strings.ToLower(strings.TrimSpace(repo))] {
		return PRGateModeOff
	}
	return mode
}

// Validate rejects an unknown mode and an active mode with no repository.
func (g PRGateConfig) Validate() error {
	switch strings.ToLower(strings.TrimSpace(g.Mode)) {
	case "", PRGateModeOff:
		return nil
	case PRGateModeShadow, PRGateModeEnforce:
		if len(repoListSet(g.Repos)) == 0 {
			return fmt.Errorf("auto_merge.pr_gate.mode %q needs auto_merge.pr_gate.repos (owner/repo) listing where it applies", g.Mode)
		}
		return nil
	}
	return fmt.Errorf("auto_merge.pr_gate.mode must be off, shadow or enforce, got %q", g.Mode)
}

// BranchUpdatesAutoMergeConfig is auto_merge.branch_updates.
type BranchUpdatesAutoMergeConfig struct {
	// MaxPerRepoPerSweep is how many branch updates one automerge lane may
	// make in one repository in one sweep. Each update starts a full CI run
	// on the updated head. Unset or 0 uses
	// DefaultBranchUpdatesMaxPerRepoPerSweep. A pull request past the budget
	// waits with reason behind-update-budget-exhausted and is retried on the
	// next sweep.
	MaxPerRepoPerSweep int `yaml:"max_per_repo_per_sweep,omitempty" json:"max_per_repo_per_sweep,omitempty"`
	// MergeReadyOnlyOnStrictBase applies the current-base discipline of
	// auto_merge.require_current_base to a repository once GitHub reports
	// one of its pull requests "behind", which it does only when the base
	// branch requires up-to-date branches. On such a base only one pull
	// request can merge per base tip, so only a pull request that is ready
	// to merge apart from being behind is updated, one per base at a time;
	// the others wait in arrival order. Unset is on. Off restores the
	// earlier behaviour: every behind pull request the lane is allowed to
	// update is updated, within MaxPerRepoPerSweep.
	MergeReadyOnlyOnStrictBase *bool `yaml:"merge_ready_only_on_strict_base,omitempty" json:"merge_ready_only_on_strict_base,omitempty"`
}

// DefaultBranchUpdatesMaxPerRepoPerSweep is
// auto_merge.branch_updates.max_per_repo_per_sweep's default.
const DefaultBranchUpdatesMaxPerRepoPerSweep = 5

// EffectiveMaxPerRepoPerSweep applies the default budget.
func (b BranchUpdatesAutoMergeConfig) EffectiveMaxPerRepoPerSweep() int {
	if b.MaxPerRepoPerSweep <= 0 {
		return DefaultBranchUpdatesMaxPerRepoPerSweep
	}
	return b.MaxPerRepoPerSweep
}

// MergeReadyOnlyOnStrictBaseEnabled reports the
// auto_merge.branch_updates.merge_ready_only_on_strict_base switch; unset is
// on.
func (b BranchUpdatesAutoMergeConfig) MergeReadyOnlyOnStrictBaseEnabled() bool {
	return b.MergeReadyOnlyOnStrictBase == nil || *b.MergeReadyOnlyOnStrictBase
}

type MergeTrainAutoMergeConfig struct {
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxRebaseAttempts bounds rebase-resolve tasks before human escalation.
	MaxRebaseAttempts int `yaml:"max_rebase_attempts,omitempty" json:"max_rebase_attempts,omitempty"`
	// RequeueTurnsPerPass is how many of the hive's own pull requests whose
	// recorded front is gone one lane pass over a repository evaluates again,
	// priority class first, then oldest (hivecommons/hive#26371). Unset is
	// DefaultMergeTrainRequeueTurnsPerPass; 0 is off.
	RequeueTurnsPerPass *int `yaml:"requeue_turns_per_pass,omitempty" json:"requeue_turns_per_pass,omitempty"`
	// FrontGreenWithin bounds how long the front of a merge train may hold
	// a base's refresh slot without merging, counted from taking the slot or
	// from its latest refresh (hivecommons/hive#26258). Past it the front
	// yields to the next ready member and rejoins behind the ready members.
	// A duration string ("45m"); default DefaultMergeTrainFrontGreenWithin.
	FrontGreenWithin string `yaml:"front_green_within,omitempty" json:"front_green_within,omitempty"`
	// MaxConcurrentRefreshes caps how many train fronts with disjoint files
	// may refresh side by side on one base (hivecommons/hive#26258). It
	// applies only where GitHub itself does not require up-to-date
	// branches; where it does, one refresh per base tip is inherent.
	// Default DefaultMergeTrainMaxConcurrentRefreshes.
	MaxConcurrentRefreshes int `yaml:"max_concurrent_refreshes,omitempty" json:"max_concurrent_refreshes,omitempty"`
	// RefreshedSeatWindow bounds how long a train seat follows a head the
	// hive itself refreshed while CI runs on the refresh
	// (hivecommons/hive#26252). A duration string ("30m"); default
	// DefaultMergeTrainRefreshedSeatWindow.
	RefreshedSeatWindow string `yaml:"refreshed_seat_window,omitempty" json:"refreshed_seat_window,omitempty"`
	// SkipDisjointRefresh treats a behind head as current when every commit
	// the base gained since the pull request's merge base touches no file
	// the pull request changes, so the head merges as tested instead of
	// paying a CI run for a refresh (hivecommons/hive#26258). Never where
	// GitHub requires up-to-date branches or the repository is listed in
	// auto_merge.require_current_base. Default off: a base change in one
	// file can still break a pull request that edits another.
	SkipDisjointRefresh *bool `yaml:"skip_disjoint_refresh,omitempty" json:"skip_disjoint_refresh,omitempty"`
	// SkipDisjointMaxBaseCommits is how many commits the base may be ahead
	// for SkipDisjointRefresh to apply (hivecommons/hive#28017). It changes
	// nothing while that switch is off. Default
	// DefaultMergeTrainSkipDisjointMaxBaseCommits.
	SkipDisjointMaxBaseCommits int `yaml:"skip_disjoint_max_base_commits,omitempty" json:"skip_disjoint_max_base_commits,omitempty"`
	// FrontMaxPasses is the most pull requests outside a front's merge
	// train that may merge past it in a row while it is green on its
	// refresh; each one sends the front back for another refresh, so past
	// the limit the front merges first (hivecommons/hive#26258). Unset is
	// DefaultMergeTrainFrontMaxPasses; 0 is no limit.
	FrontMaxPasses *int `yaml:"front_max_passes,omitempty" json:"front_max_passes,omitempty"`
	// Stack tests a merge train's ready members as a stack on throwaway
	// refs (hivecommons/hive#26315). Off until a repository is listed.
	Stack MergeTrainStackConfig `yaml:"stack,omitempty" json:"stack,omitzero"`
}

const (
	DefaultMergeTrainMaxRebaseAttempts = 2
	// DefaultMergeTrainFrontGreenWithin: a full CI run on the hives that
	// reported hivecommons/hive#26258 took 30 to 44 minutes, so a front that
	// has not merged 45 minutes after its last refresh has stalled past one
	// run.
	DefaultMergeTrainFrontGreenWithin = 45 * time.Minute
	// DefaultMergeTrainMaxConcurrentRefreshes: one refresh per base at a
	// time, the behaviour before the setting existed.
	DefaultMergeTrainMaxConcurrentRefreshes = 1
	// DefaultMergeTrainRefreshedSeatWindow is the bound hivecommons/hive#26257
	// shipped as a constant.
	DefaultMergeTrainRefreshedSeatWindow = 30 * time.Minute
	// DefaultMergeTrainFrontMaxPasses: three unrelated merges in a row cost
	// a front three extra CI runs; the fourth waits for it.
	DefaultMergeTrainFrontMaxPasses = 3
	// DefaultMergeTrainSkipDisjointMaxBaseCommits is the bound
	// hivecommons/hive#26258 shipped as a constant.
	DefaultMergeTrainSkipDisjointMaxBaseCommits = 10
	// DefaultMergeTrainRequeueTurnsPerPass is enough to put a line of
	// stranded pull requests back in a few passes without turning one lane's
	// pass into a full sweep of another's.
	DefaultMergeTrainRequeueTurnsPerPass = 5
)

func (m MergeTrainAutoMergeConfig) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// EffectiveMaxRebaseAttempts applies the default rebase loop guard.
func (m MergeTrainAutoMergeConfig) EffectiveMaxRebaseAttempts() int {
	if m.MaxRebaseAttempts <= 0 {
		return DefaultMergeTrainMaxRebaseAttempts
	}
	return m.MaxRebaseAttempts
}

// EffectiveFrontGreenWithin parses FrontGreenWithin with its default.
func (m MergeTrainAutoMergeConfig) EffectiveFrontGreenWithin() time.Duration {
	return parseDurationOr(m.FrontGreenWithin, DefaultMergeTrainFrontGreenWithin)
}

// EffectiveMaxConcurrentRefreshes applies the default cap.
func (m MergeTrainAutoMergeConfig) EffectiveMaxConcurrentRefreshes() int {
	if m.MaxConcurrentRefreshes <= 0 {
		return DefaultMergeTrainMaxConcurrentRefreshes
	}
	return m.MaxConcurrentRefreshes
}

// EffectiveRefreshedSeatWindow parses RefreshedSeatWindow with its default.
func (m MergeTrainAutoMergeConfig) EffectiveRefreshedSeatWindow() time.Duration {
	return parseDurationOr(m.RefreshedSeatWindow, DefaultMergeTrainRefreshedSeatWindow)
}

// EffectiveFrontMaxPasses applies the default; an explicit 0 is no limit.
func (m MergeTrainAutoMergeConfig) EffectiveFrontMaxPasses() int {
	if m.FrontMaxPasses == nil {
		return DefaultMergeTrainFrontMaxPasses
	}
	return *m.FrontMaxPasses
}

// EffectiveRequeueTurnsPerPass applies the default; an explicit 0 is off.
func (m MergeTrainAutoMergeConfig) EffectiveRequeueTurnsPerPass() int {
	if m.RequeueTurnsPerPass == nil {
		return DefaultMergeTrainRequeueTurnsPerPass
	}
	return *m.RequeueTurnsPerPass
}

// SkipDisjointRefreshEnabled reports auto_merge.merge_train.skip_disjoint_refresh;
// unset is off.
func (m MergeTrainAutoMergeConfig) SkipDisjointRefreshEnabled() bool {
	return m.SkipDisjointRefresh != nil && *m.SkipDisjointRefresh
}

// EffectiveSkipDisjointMaxBaseCommits applies the default bound.
func (m MergeTrainAutoMergeConfig) EffectiveSkipDisjointMaxBaseCommits() int {
	if m.SkipDisjointMaxBaseCommits <= 0 {
		return DefaultMergeTrainSkipDisjointMaxBaseCommits
	}
	return m.SkipDisjointMaxBaseCommits
}

// Validate rejects a merge-train duration that does not parse or is not
// positive, and a negative refresh cap or skip bound.
func (m MergeTrainAutoMergeConfig) Validate() error {
	if m.RequeueTurnsPerPass != nil && *m.RequeueTurnsPerPass < 0 {
		return fmt.Errorf("auto_merge.merge_train.requeue_turns_per_pass must not be negative, got %d", *m.RequeueTurnsPerPass)
	}
	for _, setting := range []struct{ name, raw string }{
		{"auto_merge.merge_train.front_green_within", m.FrontGreenWithin},
		{"auto_merge.merge_train.refreshed_seat_window", m.RefreshedSeatWindow},
	} {
		raw := strings.TrimSpace(setting.raw)
		if raw == "" {
			continue
		}
		if d, err := time.ParseDuration(raw); err != nil || d <= 0 {
			return fmt.Errorf("%s must be a positive duration, got %q", setting.name, raw)
		}
	}
	if m.FrontMaxPasses != nil && *m.FrontMaxPasses < 0 {
		return fmt.Errorf("auto_merge.merge_train.front_max_passes must not be negative, got %d", *m.FrontMaxPasses)
	}
	if m.MaxConcurrentRefreshes < 0 {
		return fmt.Errorf("auto_merge.merge_train.max_concurrent_refreshes must not be negative, got %d", m.MaxConcurrentRefreshes)
	}
	if m.SkipDisjointMaxBaseCommits < 0 {
		return fmt.Errorf("auto_merge.merge_train.skip_disjoint_max_base_commits must not be negative, got %d", m.SkipDisjointMaxBaseCommits)
	}
	return m.Stack.Validate()
}

// DefaultNudgeRepeatAfter is auto_merge.nudge_repeat_after's default: a
// contributor PR red for the same reason class is re-nudged once after 72h.
const DefaultNudgeRepeatAfter = 72 * time.Hour

// EffectiveNudgeRepeatAfter parses NudgeRepeatAfter (default 72h).
func (a AutoMergeConfig) EffectiveNudgeRepeatAfter() time.Duration {
	return parseDurationOr(a.NudgeRepeatAfter, DefaultNudgeRepeatAfter)
}

// CreditIssueAuthorsEnabled reports the auto_merge.credit_issue_authors
// switch; unset is on.
func (a AutoMergeConfig) CreditIssueAuthorsEnabled() bool {
	return a.CreditIssueAuthors == nil || *a.CreditIssueAuthors
}

// RequireCurrentBaseFor resolves explicit on, explicit off, then the default.
func (a AutoMergeConfig) RequireCurrentBaseFor(repo string) bool {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" {
		return false
	}
	if v := a.CurrentBaseOverrideFor(key); v != nil {
		return *v
	}
	return a.CurrentBaseDefaultEnabled()
}

// CurrentBaseDefaultEnabled resolves the hive-wide default (unset is off).
func (a AutoMergeConfig) CurrentBaseDefaultEnabled() bool {
	return a.RequireCurrentBaseDefault != nil && *a.RequireCurrentBaseDefault
}

// CurrentBaseOverrideFor returns explicit on/off, or nil to inherit.
func (a AutoMergeConfig) CurrentBaseOverrideFor(repo string) *bool {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" {
		return nil
	}
	if repoListSet(a.RequireCurrentBase)[key] {
		v := true
		return &v
	}
	if repoListSet(a.SkipCurrentBase)[key] {
		v := false
		return &v
	}
	return nil
}

// SetCurrentBaseOverride records the dashboard's per-repo tri-state,
// removing the repo from the other list (or both when inheriting).
func (a *AutoMergeConfig) SetCurrentBaseOverride(repo string, value *bool) {
	if a == nil {
		return
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return
	}
	drop := func(list []string) []string {
		out := list[:0:0]
		for _, r := range list {
			if !strings.EqualFold(strings.TrimSpace(r), repo) {
				out = append(out, r)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	a.RequireCurrentBase = drop(a.RequireCurrentBase)
	a.SkipCurrentBase = drop(a.SkipCurrentBase)
	switch {
	case value == nil:
	case *value:
		a.RequireCurrentBase = append(a.RequireCurrentBase, repo)
	default:
		a.SkipCurrentBase = append(a.SkipCurrentBase, repo)
	}
}

// RequireCurrentBaseStrictFor reports explicit on, which must not fall back
// to an un-updated head when update-branch is unavailable.
func (a AutoMergeConfig) RequireCurrentBaseStrictFor(repo string) bool {
	return repoListSet(a.RequireCurrentBase)[strings.ToLower(strings.TrimSpace(repo))]
}

// HumanMergeTitlePrefixesEffective preserves explicit empty lists.
func (a AutoMergeConfig) HumanMergeTitlePrefixesEffective() []string {
	if a.HumanMergeTitlePrefixes == nil {
		return append([]string(nil), prstage.DefaultHumanMergeTitlePrefixes...)
	}
	return append(make([]string, 0, len(a.HumanMergeTitlePrefixes)), a.HumanMergeTitlePrefixes...)
}

// HumanMergeLabelsEffective preserves explicit empty lists.
func (a AutoMergeConfig) HumanMergeLabelsEffective() []string {
	if a.HumanMergeLabels == nil {
		return append([]string(nil), prstage.DefaultHumanMergeLabels...)
	}
	return append(make([]string, 0, len(a.HumanMergeLabels)), a.HumanMergeLabels...)
}

// HumanMergeRule is the shared rule for the automerge lanes and dashboard.
func (a AutoMergeConfig) HumanMergeRule() prstage.HumanMergeRule {
	return prstage.HumanMergeRule{TitlePrefixes: a.HumanMergeTitlePrefixesEffective(), Labels: a.HumanMergeLabelsEffective()}
}

// MergeForwardTrustedHumanFor reports whether repo (owner/repo, matched
// case-insensitively) is listed in auto_merge.merge_forward_trusted_human.
func (a AutoMergeConfig) MergeForwardTrustedHumanFor(repo string) bool {
	return repoListSet(a.MergeForwardTrustedHuman)[strings.ToLower(strings.TrimSpace(repo))]
}

// SquashOnlyFor reports whether repo (owner/repo, matched case-insensitively)
// is listed in auto_merge.squash_only.
func (a AutoMergeConfig) SquashOnlyFor(repo string) bool {
	return repoListSet(a.SquashOnly)[strings.ToLower(strings.TrimSpace(repo))]
}

// HumanMergeOwnerApprovalFor reports whether repo (owner/repo) is listed in
// auto_merge.human_merge_owner_approval: an owner's explicit approval of a
// pull request's current head releases its human-merge-path label
// (needs-owner-merge) there.
func (a AutoMergeConfig) HumanMergeOwnerApprovalFor(repo string) bool {
	return repoListSet(a.HumanMergeOwnerApproval)[strings.ToLower(strings.TrimSpace(repo))]
}

// SupersessionSweepConfig tunes the supersession sweep
// (github.SweepSupersededOpenPRs), which finds open PRs whose claimed issue was
// already closed by a different merged PR (hivecommons/hive#11418).
type SupersessionSweepConfig struct {
	// CloseContributorPRs authorizes closing superseded human-authored PRs
	// after the grace window. Default off.
	CloseContributorPRs bool `yaml:"close_contributor_prs,omitempty" json:"close_contributor_prs,omitempty"`
	// CloseHeldDuplicatePRs authorizes closing a registered relay's PR held
	// as a duplicate once the winner merged, after the grace window, under
	// the same guards as CloseContributorPRs but without that key
	// (hivecommons/hive#29023). Default off.
	CloseHeldDuplicatePRs bool `yaml:"close_held_duplicate_prs,omitempty" json:"close_held_duplicate_prs,omitempty"`
	// GracePeriod is how long a human-authored PR stays open after the
	// supersession notice. Non-positive means the sweep default.
	GracePeriod time.Duration `yaml:"grace_period,omitempty" json:"grace_period,omitempty"`
}

// SharedCIRerunConfig gates the shared-CI rerun sweep
// (github.SweepSharedCIReruns): when a `[shared-ci]` incident issue closes,
// or its check passes on the PR's base tip again while it stays open, Hive
// re-runs the failed jobs of every open PR stamped with that incident's
// `<!-- hive-shared-ci-<n> -->` marker or listed in its tracker, once per PR
// per incident.
type SharedCIRerunConfig struct {
	// Enabled is *bool so unset means on; set `shared_ci_rerun.enabled: false`
	// to disable.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports whether the sweep runs; unset means on.
func (c SharedCIRerunConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// DefaultSharedCIIssuesMinPRs is how many open PRs in one repository must
// fail the same check before the shared-CI issue sweep files a tracking
// issue for it. It matches hive-baseline-check.sh's default sibling
// threshold, so the sweep and the agents' triage helper call the same
// failure shared.
const DefaultSharedCIIssuesMinPRs = 3

// SharedCIIssuesConfig gates the shared-CI issue sweep
// (github.SweepSharedCIIssues): when one check fails with the same failure
// signature on min_prs or more open PRs in a repository, or has tripped the
// red-main breaker, Hive files (or keeps up to date) one
// `[shared-ci] <check> failing across <owner/repo>` tracking issue instead
// of waiting for an agent to triage a red PR.
type SharedCIIssuesConfig struct {
	// Enabled is *bool so unset means on; set `shared_ci_issues.enabled:
	// false` to disable.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MinPRs is the number of open PRs that must fail one check with the
	// same failure signature; 0 means DefaultSharedCIIssuesMinPRs. Values
	// below 2 are raised to 2: one red PR is that PR's own business.
	MinPRs int `yaml:"min_prs,omitempty" json:"min_prs,omitempty"`
}

// IsEnabled reports whether the sweep runs; unset means on.
func (c SharedCIIssuesConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// MinPRsOrDefault returns the effective PR threshold.
func (c SharedCIIssuesConfig) MinPRsOrDefault() int {
	switch {
	case c.MinPRs <= 0:
		return DefaultSharedCIIssuesMinPRs
	case c.MinPRs < 2:
		return 2
	}
	return c.MinPRs
}

// AutoMergeRepoConfig carries per-repository auto-merge overrides.
type AutoMergeRepoConfig struct {
	// RequiredChecks overrides auto_merge.required_checks for this repository.
	// An explicit empty list means the repo declares no required checks; an
	// omitted field falls back to the global default.
	RequiredChecks []string `yaml:"required_checks,omitempty" json:"required_checks,omitempty"`
}

// BotTakeoverAutoMergeConfig is auto_merge.bot_takeover.*.
type BotTakeoverAutoMergeConfig struct {
	// Enabled turns the takeover on. nil/unset means ON; an explicit
	// `enabled: false` disables it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

func (b BotTakeoverAutoMergeConfig) IsEnabled() bool {
	return b.Enabled == nil || *b.Enabled
}

// DependencyBotAdoptAutoMergeConfig is auto_merge.dependency_bot_adopt.*.
type DependencyBotAdoptAutoMergeConfig struct {
	// Enabled turns the adoption request on. Unset means OFF: the sweep
	// only hands a red dependency-bot PR to a person, as before.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports auto_merge.dependency_bot_adopt.enabled (default false).
func (d DependencyBotAdoptAutoMergeConfig) IsEnabled() bool {
	return d.Enabled
}

// DependencyBotRedIssueAutoMergeConfig is auto_merge.dependency_bot_red_issue.*.
type DependencyBotRedIssueAutoMergeConfig struct {
	// Enabled turns the issue filing on. Unset means OFF: the sweep only
	// hands a red dependency-bot PR to a person, as before.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports auto_merge.dependency_bot_red_issue.enabled (default false).
func (d DependencyBotRedIssueAutoMergeConfig) IsEnabled() bool {
	return d.Enabled
}

type TrustedAuthorAutoMergeConfig struct {
	Enabled                 bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Repos                   []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	RequireRole             string   `yaml:"require_role,omitempty" json:"require_role,omitempty"`
	RequireGitHubPermission *bool    `yaml:"require_github_permission,omitempty" json:"require_github_permission,omitempty"`
	ExcludeLabels           []string `yaml:"exclude_labels,omitempty" json:"exclude_labels,omitempty"`
}

// ContributorLaneAutoMergeConfig is the policy for the contributor-lane
// auto-merge tier (auto_merge.contributor_lane.*). Every field is optional;
// the zero value is the default-on policy described on each field.
type ContributorLaneAutoMergeConfig struct {
	// Enabled turns the tier on. nil/unset means ON (see
	// AutoMergeConfig.ContributorLane for why the default is on); an explicit
	// `enabled: false` disables it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// SoakMinutes is how long the head SHA must stay unchanged and green
	// before the tier merges. 0/unset means DefaultContributorLaneSoakMinutes.
	SoakMinutes int `yaml:"soak_minutes,omitempty" json:"soak_minutes,omitempty"`
	// RequireReviewerVerdict requires an approving aggregate reviewer verdict
	// for the current head whenever a reviewer agent is enabled. nil/unset
	// means ON. A hive with no reviewer agent satisfies the gate vacuously.
	RequireReviewerVerdict *bool `yaml:"require_reviewer_verdict,omitempty" json:"require_reviewer_verdict,omitempty"`
	// Repos restricts the tier to these repositories (bare name or
	// owner/repo). Empty means every watched repository.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// ExcludeLabels keeps a PR out of the tier. nil means
	// DefaultContributorLaneExcludeLabels.
	ExcludeLabels []string `yaml:"exclude_labels,omitempty" json:"exclude_labels,omitempty"`
	// RequireTiers lists the contributor trust tiers whose claimed PRs the
	// tier may merge; the tier= stamped on the hive:claim marker must be one
	// of them. nil/empty means DefaultContributorLaneRequireTiers. Only
	// operator-granted tiers are accepted (ContributorLaneGrantableTiers):
	// newcomer and contributor are reached by self-registration and
	// automatic promotion, so they never confer unattended merge.
	RequireTiers []string `yaml:"require_tiers,omitempty" json:"require_tiers,omitempty"`
	// RegistryTiersSufficient admits a PR whose author holds a RequireTiers
	// tier in this hive's contributor registry (the operator-set trust tier
	// on the contributor profile) without a linked issue or hive:claim
	// marker. nil/unset means ON. With it off, only the claim-marker path
	// admits a PR, so a trusted contributor's PR that references rather
	// than closes its issue, or was claimed outside the relay, waits for a
	// human (`contributor-lane:no-linked-issue` / `no-claim`).
	RegistryTiersSufficient *bool `yaml:"registry_tiers_sufficient,omitempty" json:"registry_tiers_sufficient,omitempty"`
	// AutoPromotionScope is where the clean-merged-PR ratchet
	// (auto_merge.contributor_tier.auto_promote_after_merged) counts an
	// author's merges. `hive` (default) counts clean merged PRs across every
	// repository this hive manages: trust in a contributor is a property of
	// the person, and the small satellite repos of a multi-repo hive never
	// reach a per-repo threshold on their own. `repo` counts only the PR's
	// own repository (the pre-#14517 behaviour). Revert and sentinel-alert
	// evidence is applied per PR in either scope.
	AutoPromotionScope string `yaml:"auto_promotion_scope,omitempty" json:"auto_promotion_scope,omitempty"`
	// ApproveHeldRunsForRegistryTrusted lets the contributor lane approve
	// `pull_request` workflow runs GitHub holds for approval
	// (`action_required`) on a PR whose author the registry path admitted at
	// a RequireTiers tier, once per head, when the only thing between the PR
	// and merge is a required check those held runs would produce. Authors
	// admitted by claim marker, auto-promotion or association are never
	// approved for. nil/unset means ON. Needs the App's Actions: Read and
	// write permission; without it the approve call fails and the lane keeps
	// waiting for a person.
	ApproveHeldRunsForRegistryTrusted *bool `yaml:"approve_held_runs_for_registry_trusted,omitempty" json:"approve_held_runs_for_registry_trusted,omitempty"`
	// OwnerApprovalReleasesWorkflowFence lets a hive owner / trusted
	// merger's explicit approval on the current head — a GitHub APPROVED
	// review, or a dashboard / `/hive decision approve` — release the
	// contributor lane's workflow-path fence, so the lane merges a PR that
	// edits a fenced file — `.github/workflows/**` or
	// `.github/actions/**`, the workflow boundary guard's rule files, or
	// the pinned workflow golden files — itself once the
	// other gates are clear (hivecommons/hive#14664, #28724). Approval on
	// an earlier head does not count. nil/unset means ON. Merging a PR
	// whose diff includes workflow files needs the
	// App's Workflows: Read and write permission; without it the lane marks
	// the PR hive:unauthorized and parks it for a person's merge click.
	// false keeps every workflow-path PR a person's merge.
	OwnerApprovalReleasesWorkflowFence *bool `yaml:"owner_approval_releases_workflow_fence,omitempty" json:"owner_approval_releases_workflow_fence,omitempty"`
	// WorkflowFenceScope picks which edits trip the workflow-path fence.
	// `all` (the default) fences every edit under `.github/workflows/**`
	// or `.github/actions/**` and, since #28724, the workflow boundary
	// guard's rule files and the pinned workflow golden files.
	// `human_merge_paths` fences only an edit to a file that also matches
	// the repository's auto_merge.human_merge_paths, so routine workflow
	// edits go through review, CI and soak like any other change; a
	// repository with no human_merge_paths entry keeps the full fence. An
	// unknown value is rejected by Validate and treated as `all`.
	WorkflowFenceScope string `yaml:"workflow_fence_scope,omitempty" json:"workflow_fence_scope,omitempty"`
}

// Contributor-lane workflow fence scopes
// (auto_merge.contributor_lane.workflow_fence_scope).
const (
	ContributorLaneWorkflowFenceScopeAll             = "all"
	ContributorLaneWorkflowFenceScopeHumanMergePaths = "human_merge_paths"
)

// ContributorLaneWorkflowFenceScopes lists the accepted workflow_fence_scope
// values.
var ContributorLaneWorkflowFenceScopes = []string{ContributorLaneWorkflowFenceScopeAll, ContributorLaneWorkflowFenceScopeHumanMergePaths}

// normalizedWorkflowFenceScope is workflow_fence_scope trimmed and
// lower-cased, with unset meaning `all`.
func (c ContributorLaneAutoMergeConfig) normalizedWorkflowFenceScope() string {
	scope := strings.ToLower(strings.TrimSpace(c.WorkflowFenceScope))
	if scope == "" {
		return ContributorLaneWorkflowFenceScopeAll
	}
	return scope
}

// EffectiveWorkflowFenceScope returns the workflow fence scope the lane
// applies: `human_merge_paths` only when set to exactly that (any case),
// otherwise `all`, so an unknown value never narrows the fence.
func (c ContributorLaneAutoMergeConfig) EffectiveWorkflowFenceScope() string {
	if c.normalizedWorkflowFenceScope() == ContributorLaneWorkflowFenceScopeHumanMergePaths {
		return ContributorLaneWorkflowFenceScopeHumanMergePaths
	}
	return ContributorLaneWorkflowFenceScopeAll
}

// DefaultForkOKToTestMinAge is how long a fork PR must exist before Hive
// releases Prow's presubmits with `ok-to-test` when no age is configured.
const DefaultForkOKToTestMinAge = 5 * time.Minute

// DefaultForkRehomeMaxPerPass caps automatic fork-PR re-homes per sweep pass
// when no cap is configured.
const DefaultForkRehomeMaxPerPass = 1

// ForkPRAutomationConfig is auto_merge.fork_prs.*: the two automatic actions
// Hive may take on a pull request whose head lives in a fork. Both default
// ON and both are independently switchable; HIVE_FORK_PR_AUTOMATION=0 is the
// process-wide kill switch for the pair.
type ForkPRAutomationConfig struct {
	// OKToTest releases Prow's presubmits on a non-draft, non-held fork PR
	// by applying the `ok-to-test` label once per head SHA.
	OKToTest ForkOKToTestConfig `yaml:"ok_to_test,omitempty" json:"ok_to_test,omitempty"`
	// Rehome is accepted for v5 configs and has no effect: v6 never
	// re-homes a fork PR into the base repository (supersedeAdoptedPR).
	Rehome ForkRehomeConfig `yaml:"rehome,omitempty" json:"rehome,omitempty"`
}

// ForkOKToTestConfig is auto_merge.fork_prs.ok_to_test.*.
type ForkOKToTestConfig struct {
	// Enabled turns the label on. nil/unset means ON.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MinAgeMinutes is the soak before a fork PR is labelled. 0/unset means
	// DefaultForkOKToTestMinAge. Negative values also mean the default.
	MinAgeMinutes int `yaml:"min_age_minutes,omitempty" json:"min_age_minutes,omitempty"`
	// Repos restricts the label to these repositories (bare name or
	// owner/repo). Empty means every watched repository.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// AppOwn extends the label to the hive App's own fork pull requests
	// (hivecommons/hive#24266): when the App opens a PR from its fork of a
	// repository, Prow's trigger gate holds its presubmits for an
	// `ok-to-test` nobody but a person could add. nil/false (the default)
	// keeps those PRs with a person: the label stands for the hive
	// releasing its own PR's tests, so an operator opts in.
	AppOwn *bool `yaml:"app_own,omitempty" json:"app_own,omitempty"`
}

// IsEnabled reports whether ok-to-test labelling is on (default ON).
func (c ForkOKToTestConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// AppOwnEnabled reports whether the App's own fork PRs are labelled too
// (auto_merge.fork_prs.ok_to_test.app_own, default OFF).
func (c ForkOKToTestConfig) AppOwnEnabled() bool { return c.AppOwn != nil && *c.AppOwn }

// EffectiveMinAge returns the configured soak, or DefaultForkOKToTestMinAge.
func (c ForkOKToTestConfig) EffectiveMinAge() time.Duration {
	if c.MinAgeMinutes <= 0 {
		return DefaultForkOKToTestMinAge
	}
	return time.Duration(c.MinAgeMinutes) * time.Minute
}

// RepoSet normalizes Repos to a lower-cased set of bare and owner/repo names.
func (c ForkOKToTestConfig) RepoSet() map[string]bool {
	if len(c.Repos) == 0 {
		return nil
	}
	out := make(map[string]bool, len(c.Repos))
	for _, repo := range c.Repos {
		repo = strings.ToLower(strings.TrimSpace(repo))
		if repo == "" {
			continue
		}
		out[repo] = true
		if _, name, ok := strings.Cut(repo, "/"); ok && name != "" {
			out[name] = true
		}
	}
	return out
}

// ForkRehomeConfig is auto_merge.fork_prs.rehome.*.
type ForkRehomeConfig struct {
	// Enabled turns automatic re-homing on. nil/unset means ON.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxPerPass caps re-homes per sweep pass. 0/unset means
	// DefaultForkRehomeMaxPerPass.
	MaxPerPass int `yaml:"max_per_pass,omitempty" json:"max_per_pass,omitempty"`
}

// IsEnabled reports whether automatic re-homing is on (default ON).
func (c ForkRehomeConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// EffectiveMaxPerPass returns the configured cap, or
// DefaultForkRehomeMaxPerPass, and never a negative value.
func (c ForkRehomeConfig) EffectiveMaxPerPass() int {
	if c.MaxPerPass <= 0 {
		return DefaultForkRehomeMaxPerPass
	}
	return c.MaxPerPass
}

// Contributor-lane auto-promotion scopes
// (auto_merge.contributor_lane.auto_promotion_scope).
const (
	ContributorLaneAutoPromotionScopeHive = "hive"
	ContributorLaneAutoPromotionScopeRepo = "repo"
)

// ContributorLaneAutoPromotionScopes lists the accepted
// auto_promotion_scope values.
var ContributorLaneAutoPromotionScopes = []string{ContributorLaneAutoPromotionScopeHive, ContributorLaneAutoPromotionScopeRepo}

// EffectiveAutoPromotionScope returns the normalized auto_promotion_scope,
// defaulting to ContributorLaneAutoPromotionScopeHive.
func (c ContributorLaneAutoMergeConfig) EffectiveAutoPromotionScope() string {
	scope := strings.ToLower(strings.TrimSpace(c.AutoPromotionScope))
	if scope == "" {
		return ContributorLaneAutoPromotionScopeHive
	}
	return scope
}

// ContributorTierAutoMergeConfig is auto_merge.contributor_tier.*.
type ContributorTierAutoMergeConfig struct {
	// AutoPromoteAfterMerged lets the contributor lane conservatively treat a
	// contributor as trusted after this many recently merged PRs by the same
	// author in the repository, provided that window has no reverts or sentinel
	// alerts — including reverts of those PRs merged by someone else — and
	// the author is not `revoked` in the contributor registry. 0/unset means
	// DefaultContributorTierAutoPromoteAfterMerged;
	// negative disables the ratchet.
	AutoPromoteAfterMerged int `yaml:"auto_promote_after_merged,omitempty" json:"auto_promote_after_merged,omitempty"`
}

// DefaultContributorTierAutoPromoteAfterMerged is the clean merged-PR count
// needed before the contributor lane trusts a contributor automatically.
const DefaultContributorTierAutoPromoteAfterMerged = 5

func (c ContributorTierAutoMergeConfig) EffectiveAutoPromoteAfterMerged() int {
	if c.AutoPromoteAfterMerged < 0 {
		return 0
	}
	if c.AutoPromoteAfterMerged == 0 {
		return DefaultContributorTierAutoPromoteAfterMerged
	}
	return c.AutoPromoteAfterMerged
}

// DefaultContributorLaneRequireTiers is the contributor-lane tier allow-list
// when auto_merge.contributor_lane.require_tiers is unset.
var DefaultContributorLaneRequireTiers = []string{"trusted", "merger"}

// ContributorLaneGrantableTiers are the contributor trust tiers only an
// operator can grant, and so the only values require_tiers accepts.
var ContributorLaneGrantableTiers = []string{"trusted", "merger", "advisor"}

// DefaultContributorLaneSoakMinutes is the contributor-lane soak when
// auto_merge.contributor_lane.soak_minutes is unset: thirty minutes of
// unchanged, green head gives a maintainer who does want to look a window
// without parking reviewed work for hours.
const DefaultContributorLaneSoakMinutes = 30

// DefaultContributorLaneExcludeLabels is the contributor-lane exclude set when
// auto_merge.contributor_lane.exclude_labels is unset.
var DefaultContributorLaneExcludeLabels = []string{"hold", "do-not-merge", "needs-human", "blocked", "needs-rebase", "needs-e2e"}

func (c ContributorLaneAutoMergeConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

func (c ContributorLaneAutoMergeConfig) EffectiveSoakMinutes() int {
	if c.SoakMinutes <= 0 {
		return DefaultContributorLaneSoakMinutes
	}
	return c.SoakMinutes
}

func (c ContributorLaneAutoMergeConfig) EffectiveRequireReviewerVerdict() bool {
	return c.RequireReviewerVerdict == nil || *c.RequireReviewerVerdict
}

// EffectiveRegistryTiersSufficient reports whether a RequireTiers tier in
// the contributor registry admits a PR without a claim marker (default on).
func (c ContributorLaneAutoMergeConfig) EffectiveRegistryTiersSufficient() bool {
	return c.RegistryTiersSufficient == nil || *c.RegistryTiersSufficient
}

// EffectiveApproveHeldRunsForRegistryTrusted reports whether the contributor
// lane may approve held workflow runs for registry-admitted authors (default on).
func (c ContributorLaneAutoMergeConfig) EffectiveApproveHeldRunsForRegistryTrusted() bool {
	return c.ApproveHeldRunsForRegistryTrusted == nil || *c.ApproveHeldRunsForRegistryTrusted
}

// EffectiveOwnerApprovalReleasesWorkflowFence reports whether a trusted
// merger's explicit approval on the current head lets the contributor lane
// merge a workflow-path PR (default on).
func (c ContributorLaneAutoMergeConfig) EffectiveOwnerApprovalReleasesWorkflowFence() bool {
	return c.OwnerApprovalReleasesWorkflowFence == nil || *c.OwnerApprovalReleasesWorkflowFence
}

func (c ContributorLaneAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(c.Repos)
}

func (c ContributorLaneAutoMergeConfig) ExcludeLabelSet() map[string]bool {
	labels := c.ExcludeLabels
	if labels == nil {
		labels = DefaultContributorLaneExcludeLabels
	}
	set := make(map[string]bool, len(labels))
	for _, label := range labels {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			continue
		}
		set[label] = true
	}
	return set
}

// RequireTierSet returns the normalized require_tiers set, falling back to
// DefaultContributorLaneRequireTiers when none is configured.
func (c ContributorLaneAutoMergeConfig) RequireTierSet() map[string]bool {
	tiers := c.RequireTiers
	set := make(map[string]bool, len(tiers))
	for _, tier := range tiers {
		tier = strings.ToLower(strings.TrimSpace(tier))
		if tier != "" {
			set[tier] = true
		}
	}
	if len(set) == 0 {
		for _, tier := range DefaultContributorLaneRequireTiers {
			set[tier] = true
		}
	}
	return set
}

// EffectiveRequireTiers returns RequireTierSet as a sorted list for display.
func (c ContributorLaneAutoMergeConfig) EffectiveRequireTiers() []string {
	set := c.RequireTierSet()
	out := make([]string, 0, len(set))
	for tier := range set {
		out = append(out, tier)
	}
	sort.Strings(out)
	return out
}

// IsContributorLaneGrantableTier reports whether tier is one an operator
// must grant (see ContributorLaneGrantableTiers).
func IsContributorLaneGrantableTier(tier string) bool {
	tier = strings.ToLower(strings.TrimSpace(tier))
	for _, t := range ContributorLaneGrantableTiers {
		if tier == t {
			return true
		}
	}
	return false
}

func (c ContributorLaneAutoMergeConfig) Validate() error {
	if c.SoakMinutes < 0 {
		return fmt.Errorf("auto_merge.contributor_lane.soak_minutes must be 0 (default 30) or greater, got %d", c.SoakMinutes)
	}
	for _, tier := range c.RequireTiers {
		if !IsContributorLaneGrantableTier(tier) {
			return fmt.Errorf("auto_merge.contributor_lane.require_tiers: %q is not an operator-granted tier (allowed: %s)", tier, strings.Join(ContributorLaneGrantableTiers, ", "))
		}
	}
	if scope := c.EffectiveAutoPromotionScope(); scope != ContributorLaneAutoPromotionScopeHive && scope != ContributorLaneAutoPromotionScopeRepo {
		return fmt.Errorf("auto_merge.contributor_lane.auto_promotion_scope: %q is not valid (allowed: %s)", c.AutoPromotionScope, strings.Join(ContributorLaneAutoPromotionScopes, ", "))
	}
	if scope := c.normalizedWorkflowFenceScope(); scope != ContributorLaneWorkflowFenceScopeAll && scope != ContributorLaneWorkflowFenceScopeHumanMergePaths {
		return fmt.Errorf("auto_merge.contributor_lane.workflow_fence_scope: %q is not valid (allowed: %s)", c.WorkflowFenceScope, strings.Join(ContributorLaneWorkflowFenceScopes, ", "))
	}
	return nil
}

func (c ContributorTierAutoMergeConfig) Validate() error {
	return nil
}

// DefaultAutoMergeMinHeadAge is the fail-closed post-push quiet period used
// when auto_merge.min_head_age is unset.
const DefaultAutoMergeMinHeadAge = 3 * time.Minute

// DefaultTrustedBotAuthors is the TrustedBotAuthors value when the operator
// declares none. Only dependabot: its PRs are single-dependency bumps whose
// safety is entirely established by the repo's own CI, which the sweep gates on.
var DefaultTrustedBotAuthors = []string{"dependabot[bot]"}

// KnownBotAuthors are dependency/maintenance bots the dashboard offers as
// one-click toggles for TrustedBotAuthors. Only DefaultTrustedBotAuthors are on
// by default; the rest are listed so an operator can enable them without
// having to know the exact login spelling.
var KnownBotAuthors = []string{
	"dependabot[bot]",
	"renovate[bot]",
	"mergeraptor[bot]",
	"pre-commit-ci[bot]",
	"github-actions[bot]",
}

var DefaultTrustedAuthorExcludeLabels = []string{"hold", "do-not-merge", "needs-human", "needs-e2e"}

// TrustedBotAuthorSet returns the lower-cased membership set of bot logins the
// self-authored sweep may merge. nil TrustedBotAuthors → DefaultTrustedBotAuthors;
// an explicit empty list → empty set (lane disabled).
func (a AutoMergeConfig) TrustedBotAuthorSet() map[string]bool {
	src := a.TrustedBotAuthors
	if src == nil {
		src = DefaultTrustedBotAuthors
	}
	set := make(map[string]bool, len(src))
	for _, login := range src {
		login = strings.ToLower(strings.TrimSpace(login))
		if login == "" {
			continue
		}
		set[login] = true
	}
	return set
}

// TrustedBotSkipsReview reports whether the review swarm's verdict is
// advisory for trusted-bot lane PRs (auto_merge.trusted_bot_skip_review,
// default true).
func (a AutoMergeConfig) TrustedBotSkipsReview() bool {
	return a.TrustedBotSkipReview == nil || *a.TrustedBotSkipReview
}

func (t TrustedAuthorAutoMergeConfig) EffectiveRequireRole() string {
	role := strings.ToLower(strings.TrimSpace(t.RequireRole))
	if role == "" {
		return RoleMerger
	}
	return role
}

func (t TrustedAuthorAutoMergeConfig) EffectiveRequireGitHubPermission() bool {
	return t.RequireGitHubPermission == nil || *t.RequireGitHubPermission
}

func (t TrustedAuthorAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(t.Repos)
}

func (t TrustedAuthorAutoMergeConfig) ExcludeLabelSet() map[string]bool {
	labels := t.ExcludeLabels
	if labels == nil {
		labels = DefaultTrustedAuthorExcludeLabels
	}
	set := make(map[string]bool, len(labels))
	for _, label := range labels {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			continue
		}
		set[label] = true
	}
	return set
}

// HoldLabel is the first exclude label ("hold" by default): the one the
// 085 comment names as what stops the tier merging a PR whose reviewer
// question is still open. "" when the list is explicitly empty.
func (t TrustedAuthorAutoMergeConfig) HoldLabel() string {
	labels := t.ExcludeLabels
	if labels == nil {
		labels = DefaultTrustedAuthorExcludeLabels
	}
	for _, label := range labels {
		if label = strings.TrimSpace(label); label != "" {
			return label
		}
	}
	return ""
}

func (t TrustedAuthorAutoMergeConfig) Validate() error {
	if !t.Enabled {
		return nil
	}
	role := t.EffectiveRequireRole()
	if role != RoleMerger && role != RoleOwner {
		return fmt.Errorf("auto_merge.trusted_authors.require_role must be %q or %q, got %q", RoleMerger, RoleOwner, t.RequireRole)
	}
	return nil
}

func (a AutoMergeConfig) AllowUnprotectedBaseSet() map[string]bool {
	return repoListSet(a.AllowUnprotectedBase)
}

func (a AutoMergeConfig) NoCIOKSet() map[string]bool {
	return repoListSet(a.NoCIOK)
}

// QueueOnApproveAndUnholdACMMLevel is the only ACMM level at which
// auto_merge.queue_on_approve_and_unhold applies (hivecommons/hive#13629).
const QueueOnApproveAndUnholdACMMLevel = 5

// QueueOnApproveAndUnholdAllowed reports whether repo (owner/repo or bare
// name, matched case-insensitively) opted into queueing on a trusted merger's
// approval plus level-hold removal, and the hive runs at
// QueueOnApproveAndUnholdACMMLevel. An unset level fails closed.
func (a AutoMergeConfig) QueueOnApproveAndUnholdAllowed(repo string, acmmLevel *int) bool {
	if acmmLevel == nil || *acmmLevel != QueueOnApproveAndUnholdACMMLevel {
		return false
	}
	set := repoListSet(a.QueueOnApproveAndUnhold)
	if len(set) == 0 {
		return false
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" {
		return false
	}
	if set[repo] {
		return true
	}
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		return set[repo[i+1:]]
	}
	return false
}

// HumanMergePathsFor returns the human-merge path patterns configured for repo
// (owner/repo, matched case-insensitively), or nil when none are set.
func (a AutoMergeConfig) HumanMergePathsFor(repo string) []string {
	repo = strings.TrimSpace(repo)
	for k, patterns := range a.HumanMergePaths {
		if strings.EqualFold(strings.TrimSpace(k), repo) && len(patterns) > 0 {
			return patterns
		}
	}
	return nil
}

// RequiredCheckSet returns the global config-declared required-status-check set
// as a membership map, and whether the global config actually declared one.
// Empty/unset RequiredChecks returns (nil, false) — "not config-declared".
func (a AutoMergeConfig) RequiredCheckSet() (map[string]bool, bool) {
	return requiredCheckSetFromList(a.RequiredChecks, false)
}

// RequiredCheckSetForRepo returns the per-repo required-check override for repo
// when one is configured, otherwise the global RequiredCheckSet. Repo may be a
// bare name or owner/repo; configured keys are matched case-insensitively by
// exact owner/repo or by bare repo name. An explicit per-repo empty list is a
// known empty set.
func (a AutoMergeConfig) RequiredCheckSetForRepo(repo string) (map[string]bool, bool) {
	if cfg, ok := a.repoConfigFor(repo); ok {
		return requiredCheckSetFromRepoConfig(a, cfg)
	}
	return a.RequiredCheckSet()
}

// RequiredChecksOverrideFor returns repo's own auto_merge.repos required_checks
// list and true when one is configured (an explicit empty list included), using
// the same key matching as RequiredCheckSetForRepo. A repo that falls back to
// the hive-wide list returns (nil, false).
func (a AutoMergeConfig) RequiredChecksOverrideFor(repo string) ([]string, bool) {
	cfg, ok := a.repoConfigFor(repo)
	if !ok || cfg.RequiredChecks == nil {
		return nil, false
	}
	return append([]string{}, cfg.RequiredChecks...), true
}

// repoConfigFor finds repo's auto_merge.repos entry: an exact owner/repo key
// first, then a bare-name match, both case-insensitive.
func (a AutoMergeConfig) repoConfigFor(repo string) (AutoMergeRepoConfig, bool) {
	repo = strings.TrimSpace(repo)
	bare := repo
	if i := strings.LastIndex(bare, "/"); i >= 0 {
		bare = bare[i+1:]
	}
	for key, cfg := range a.Repos {
		if strings.EqualFold(strings.TrimSpace(key), repo) {
			return cfg, true
		}
	}
	for key, cfg := range a.Repos {
		kBare := strings.TrimSpace(key)
		if i := strings.LastIndex(kBare, "/"); i >= 0 {
			kBare = kBare[i+1:]
		}
		if bare != "" && strings.EqualFold(kBare, bare) {
			return cfg, true
		}
	}
	return AutoMergeRepoConfig{}, false
}

func requiredCheckSetFromRepoConfig(a AutoMergeConfig, cfg AutoMergeRepoConfig) (map[string]bool, bool) {
	if cfg.RequiredChecks == nil {
		return a.RequiredCheckSet()
	}
	return requiredCheckSetFromList(cfg.RequiredChecks, true)
}

func requiredCheckSetFromList(checks []string, declaredEmptyKnown bool) (map[string]bool, bool) {
	if len(checks) == 0 {
		if declaredEmptyKnown {
			return map[string]bool{}, true
		}
		return nil, false
	}
	set := make(map[string]bool, len(checks))
	for _, name := range checks {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		set[name] = true
	}
	if len(set) == 0 && !declaredEmptyKnown {
		return nil, false
	}
	return set, true
}

// SelfAuthoredEnabled reports whether the App-self-merge sweep is on for this
// hive. Default ON (nil == enabled): see AutoMergeConfig.SelfAuthored.
func (a AutoMergeConfig) SelfAuthoredEnabled() bool {
	return a.SelfAuthored == nil || *a.SelfAuthored
}

// ACMMLevelOrZero returns the configured ACMM level, or 0 when unset. It is the
// convenience the effective-fail-mode and other level-gated lookups use so they
// need not repeat the nil-pointer dance on cfg.ACMMLevel.
func (c *Config) ACMMLevelOrZero() int {
	if c == nil || c.ACMMLevel == nil {
		return 0
	}
	return *c.ACMMLevel
}

// SelfAuthoredAutoMergeAllowed reports whether the App-self-merge sweep may
// run at all for this hive, given its ACMM level. Both conditions must hold:
// the auto_merge.self_authored flag must be ON (SelfAuthoredEnabled) AND the
// hive's ACMM level must be at or above SelfMergeMinACMMLevel. A nil/unset
// ACMM level is treated as NOT high enough (fail closed) — an operator who
// has not explicitly opted a hive into a high ACMM level never gets
// self-merge by accident.
func (a AutoMergeConfig) SelfAuthoredAutoMergeAllowed(acmmLevel *int) bool {
	if !a.SelfAuthoredEnabled() {
		return false
	}
	if acmmLevel == nil {
		return false
	}
	return *acmmLevel >= SelfMergeMinACMMLevel
}

// DefaultEscalationThreshold matches escalation.DefaultThreshold; duplicated
// here (a constant, checked by test) to avoid a config→escalation import.
const DefaultEscalationThreshold = 3

// DefaultMaxParallelReviews matches review.DefaultMaxParallelReviews; duplicated
// here to avoid a config→review import cycle.
const DefaultMaxParallelReviews = 5

// EffectiveFanOut resolves review fan-out: review.fan_out, or review.require_approval.
//
// The enforcing merge gate classifies a head as no-review-bundle whenever the
// verdict artifact has no aggregate for the current head SHA. That reason is
// only meaningful while something is dispatching reviewers for that head. An
// operator who sets require_approval: true and leaves fan_out unset turns the
// gate on and the producer off: the planner dispatches nothing, so no artifact
// can ever be written and every green head is held forever (hivecommons/hive
// #22933). Requiring an approval therefore implies fan-out; a hive that wants
// neither simply leaves require_approval off.
func (r ReviewConfig) EffectiveFanOut() bool {
	return r.FanOut || r.RequireApproval
}

// ReviewDispatchEnabled reports whether the governor eval cycle should plan
// review kicks. It mirrors review.PlanDispatch's own gate (both knobs on) with
// EffectiveFanOut folded in, so the planner and the merge gate cannot disagree
// about whether reviews are running.
func (r ReviewConfig) ReviewDispatchEnabled() bool {
	return r.RequireApproval && r.EffectiveFanOut()
}

// ImplyReviewFanOut turns fan-out on for a config that enforces review without
// it and logs one prominent warning naming the keys to set. It returns true
// when it changed the resolved config. The literal YAML is untouched, so Save
// keeps the operator's intent; every consumer of the resolved config sees
// FanOut=true for this process and every reload repeats the warning until the
// operator writes fan_out: true (or turns require_approval off).
func (c *Config) ImplyReviewFanOut() bool {
	if c == nil || !c.Review.RequireApproval || c.Review.FanOut {
		return false
	}
	c.Review.FanOut = true
	c.Review.fanOutImplied = true
	reviewFanOutImpliedLogOnce.Do(func() {
		slog.Default().Warn("[config] review.require_approval is on but review.fan_out is off: the merge gate would enforce a verdict that nothing is dispatching reviewers to produce, so the swarm would hold every green head as no-review-bundle forever. Fan-out is implied for this process. Set review.fan_out: true in hive.yaml to make the intent explicit (or turn require_approval off to disable review).")
	})
	return true
}

// ImplyReviewDispatchForEnforcingGate turns the review swarm on when
// governor.review_gate.mode is enforce but review.require_approval is off. An
// enforcing self-merge gate withholds every green head until a verdict exists,
// so a hive with no review producer holds those heads forever and self-reports
// the stall (hivecommons/hive#23201). Like require_approval implying fan-out,
// the demand for a verdict implies the producer that can supply it. It only
// acts when a reviewer is configured: with no reviewer the swarm could still
// never produce a verdict, and turning review on would only move the deadlock
// to the other lanes. It returns true when it changed the resolved config.
func (c *Config) ImplyReviewDispatchForEnforcingGate() bool {
	if c == nil || c.Review.ReviewDispatchEnabled() {
		return false
	}
	if c.Governor.ReviewGate.ModeOrDefault() != ReviewGateModeEnforce {
		return false
	}
	if !c.reviewerAgentConfigured() {
		return false
	}
	c.Review.RequireApproval = true
	c.Review.FanOut = true
	c.Review.dispatchImplied = true
	reviewDispatchImpliedLogOnce.Do(func() {
		slog.Default().Warn("[config] governor.review_gate.mode is enforce but review.require_approval is off: the merge gate would hold every green head for a verdict that nothing is dispatching reviewers to produce. Review is implied for this process. Set review.require_approval: true in hive.yaml to make the intent explicit (or turn governor.review_gate.mode off to stop enforcing).")
	})
	return true
}

// reviewerAgentConfigured reports whether any enabled, unpaused, non-on-demand
// agent is review-capable under the dispatcher's rule: review.reviewer_agents
// names it, or its name/role/keywords carry the review token, unless it works
// the adjudication lane (AgentAdjudicates, hivecommons/hive#28781). It mirrors
// review.ReviewCapable without importing the review package (which imports
// config), so load can decide before the dispatcher is built.
func (c *Config) reviewerAgentConfigured() bool {
	if c == nil {
		return false
	}
	allowed := map[string]bool{}
	for _, name := range c.Review.ReviewerAgents {
		if n := strings.TrimSpace(name); n != "" {
			allowed[n] = true
		}
	}
	for name, agent := range c.EnabledAgents() {
		if agent.Paused || agent.OnDemand {
			continue
		}
		if len(allowed) > 0 {
			if allowed[name] || allowed[agent.ReplicaOf] {
				return true
			}
			continue
		}
		// An adjudicator is not a reviewer by role alone
		// (hivecommons/hive#28781).
		if AgentAdjudicates(name, agent) {
			continue
		}
		fields := append([]string{name, agent.Role}, agent.Aliases...)
		fields = append(fields, agent.LaneKeywords...)
		fields = append(fields, agent.DetectKeywords...)
		for _, field := range fields {
			if strings.Contains(strings.ToLower(field), "review") {
				return true
			}
		}
	}
	return false
}

// ReviewFanOutImplied reports whether this process implied fan-out because
// require_approval was on. Display-only; the resolved FanOut already reads true.
func (c *Config) ReviewFanOutImplied() bool {
	return c != nil && c.Review.fanOutImplied
}

// ReviewDispatchImplied reports whether this process turned the review swarm
// on because an enforcing gate required a verdict that review.require_approval
// had left without a producer. Display-only; the resolved config already reads
// RequireApproval and FanOut true.
func (c *Config) ReviewDispatchImplied() bool {
	return c != nil && c.Review.dispatchImplied
}

// reviewFanOutImpliedLogOnce keeps the warning to one line per process across
// boot and every reload.
var reviewFanOutImpliedLogOnce sync.Once

// reviewDispatchImpliedLogOnce keeps the enforcing-gate warning to one line per
// process across boot and every reload.
var reviewDispatchImpliedLogOnce sync.Once

func (r ReviewConfig) EffectiveMaxParallelReviews() int {
	if r.MaxParallelReviews > 0 {
		return r.MaxParallelReviews
	}
	return DefaultMaxParallelReviews
}

// FixHumanPRsEnabled reports whether review.fix_human_prs is on for PRs the
// hive's own agents did not open (see FixHumanPRs: it no longer permits a
// push). Nil (never set) and an explicit false both
// mean no: pushing to someone else's branch is a power to grant deliberately.
func (r ReviewConfig) FixHumanPRsEnabled() bool {
	return r.FixHumanPRs != nil && *r.FixHumanPRs
}

// reviewFixHumanPRsMigrationLogOnce keeps the upgrade notice to one line per
// process. Load runs at boot and on every config reload, and until the next
// Save materialises the migrated value each reload would repeat it.
var reviewFixHumanPRsMigrationLogOnce sync.Once

// MigrateReviewFixHumanPRs is the upgrade step for review.fix_human_prs
// (hivecommons/hive#8421). Before that setting existed, review.all_authors
// alone made the fixer agent push commits onto every changes_requested PR,
// whoever opened it. The stored value is kept for audit/UI continuity even
// though fix dispatch now still requires hive authorship, so:
//
//   - all_authors true and fix_human_prs never set: fix_human_prs becomes an
//     explicit true, logged once, so the dashboard shows the legacy state and
//     the operator can turn it off deliberately.
//   - anything else (new hives, all_authors off): left nil, which reads as
//     false. An explicit false is never touched.
//
// Every other review field is left exactly as the operator set it. Returns
// true when it changed the config.
func (c *Config) MigrateReviewFixHumanPRs() bool {
	if c == nil || !c.Review.AllAuthors || c.Review.FixHumanPRs != nil {
		return false
	}
	enabled := true
	c.Review.FixHumanPRs = &enabled
	reviewFixHumanPRsMigrationLogOnce.Do(func() {
		slog.Default().Warn("[config] migrating review.fix_human_prs: all_authors is on and fix_human_prs was never set, so it is now stored as true for audit/UI continuity. Review-fix pushes still require hive authorship; turn the legacy setting off under Features > Review Gate > Reviewers if it is not wanted.")
	})
	return true
}

// reviewAllAuthorsDeprecationLogOnce keeps the deprecation notice to one
// line per process across boot and every reload.
var reviewAllAuthorsDeprecationLogOnce sync.Once

// WarnDeprecatedReviewAllAuthors logs once when review.all_authors is set.
// The knob is a no-op: every open PR is reviewed whenever review is on
// (hivecommons/hive#12974). The value is left in place for audit/UI
// continuity and for MigrateReviewFixHumanPRs. Returns true when the knob
// is set.
func (c *Config) WarnDeprecatedReviewAllAuthors() bool {
	if c == nil || !c.Review.AllAuthors {
		return false
	}
	reviewAllAuthorsDeprecationLogOnce.Do(func() {
		slog.Default().Warn("[config] review.all_authors is deprecated and has no effect: the review swarm reviews every open PR regardless of author whenever review is on (require_approval and fan_out). Remove it from hive.yaml.")
	})
	return true
}

// EffectiveThreshold resolves the configured threshold with its default.
func (e EscalationConfig) EffectiveThreshold() int {
	if e.Threshold > 0 {
		return e.Threshold
	}
	return DefaultEscalationThreshold
}

// DefaultStaleHoldAfter is how long a held PR may stay all green before the
// hive raises it, when escalation.stale_hold_after is unset.
const DefaultStaleHoldAfter = 2 * time.Hour

// StaleHoldAfterEnv overrides escalation.stale_hold_after.
const StaleHoldAfterEnv = "HIVE_STALE_HOLD_AFTER"

// staleHoldOff is the spelling that disables the stale-hold signal or the
// release-when-green label.
const staleHoldOff = "off"

// DefaultStaleHoldLabels are the hold labels the stale-hold signal watches
// when escalation.stale_hold_labels is unset.
var DefaultStaleHoldLabels = []string{"hold", "do-not-merge/hold"}

// DefaultReleaseWhenGreenLabel is the opt-in release label when
// escalation.release_when_green_label is unset.
const DefaultReleaseWhenGreenLabel = "hold/until-green"

// EffectiveStaleHoldAfter resolves the stale-hold threshold: the
// HIVE_STALE_HOLD_AFTER value read through getenv (nil means os.Getenv)
// wins over the config value, which wins over DefaultStaleHoldAfter. Zero
// means disabled. An unparsable or negative value falls back to the next
// source rather than disabling the signal by accident.
func (e EscalationConfig) EffectiveStaleHoldAfter(getenv func(string) string) time.Duration {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, raw := range []string{getenv(StaleHoldAfterEnv), e.StaleHoldAfter} {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if strings.EqualFold(v, staleHoldOff) || v == "0" {
			return 0
		}
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return DefaultStaleHoldAfter
}

// EffectiveStaleHoldLabels resolves the watched hold labels.
func (e EscalationConfig) EffectiveStaleHoldLabels() []string {
	var out []string
	for _, l := range e.StaleHoldLabels {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), DefaultStaleHoldLabels...)
	}
	return out
}

// EffectiveReleaseWhenGreenLabel resolves the opt-in release label; "" means
// releases are disabled.
func (e EscalationConfig) EffectiveReleaseWhenGreenLabel() string {
	v := strings.TrimSpace(e.ReleaseWhenGreenLabel)
	switch {
	case v == "":
		return DefaultReleaseWhenGreenLabel
	case strings.EqualFold(v, staleHoldOff):
		return ""
	}
	return v
}

// RecommendationsConfig controls the hive's "what should I merge next?" issue.
//
// This exists for a repository whose maintainers do NOT want the hive merging
// anything — the common case when trust is still being earned. A hive that may
// not merge can still do the expensive part of the work: read every open PR,
// establish which ones are actually mergeable right now, and put that answer
// somewhere a person can act on in one sitting. The issue is rewritten in
// place on a cadence, so it is one notification, not a stream.
type RecommendationsConfig struct {
	// Enabled turns the recommendations issue on. Off by default: opening an
	// issue in someone's repository is not something to do uninvited.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repos limits which repositories get an issue. Empty means every
	// repository the hive already watches that has open PRs.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// Labels are applied when the issue is first opened. They are never
	// re-applied on an update, so a maintainer who removes one keeps it
	// removed. The labels must already exist in the repository — a hive does
	// not invent labels in someone else's taxonomy (the same rule
	// HumanDecisionLabel follows).
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	// MinReadyToOpen is how many mergeable PRs must exist before the hive
	// opens the issue for the first time. It defaults to 1: an issue that
	// opens saying "nothing is ready" is noise. Once the issue exists it is
	// kept current regardless, including when the answer becomes "nothing is
	// ready right now" — that is a useful state to be able to read.
	MinReadyToOpen int `yaml:"min_ready_to_open,omitempty" json:"min_ready_to_open,omitempty"`
}

func (a AutoMergeConfig) EffectiveMinHeadAge() time.Duration {
	if a.MinHeadAge > 0 {
		return a.MinHeadAge
	}
	return DefaultAutoMergeMinHeadAge
}

// NativeMergeQueueAutoMergeConfig is auto_merge.native_merge_queue.*.
type NativeMergeQueueAutoMergeConfig struct {
	// Enabled turns the native-queue hand-off on. Default off.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repos restricts the hand-off to these repositories (owner/repo,
	// case-insensitive). Empty means every watched repository once Enabled.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// Bases further restricts hand-off to exact owner/repo#base pairs.
	// Repository names are case-insensitive; branch names are case-sensitive.
	// Empty preserves the original all-queue-bases behaviour for YAML users.
	Bases []string `yaml:"bases,omitempty" json:"bases,omitempty"`
	// SkipCurrentBaseGate lets a queue-enabled base bypass the
	// auto_merge.require_current_base gate and the behind update-branch,
	// because the merge group re-tests the merged result and a new head
	// would drop the PR from the queue. Default off: the gate stays in
	// force on queue bases exactly as on any other base.
	SkipCurrentBaseGate bool `yaml:"skip_current_base_gate,omitempty" json:"skip_current_base_gate,omitempty"`
	// ProbeTTL bounds how long a base branch's "has a merge queue" answer
	// is reused before it is re-read from GraphQL. 0/unset means
	// DefaultNativeMergeQueueProbeTTL.
	ProbeTTL time.Duration `yaml:"probe_ttl,omitempty" json:"probe_ttl,omitempty"`
}

// DefaultNativeMergeQueueProbeTTL is how long a base branch's merge-queue
// probe is cached when auto_merge.native_merge_queue.probe_ttl is unset.
const DefaultNativeMergeQueueProbeTTL = 30 * time.Minute

// RepoSet is auto_merge.native_merge_queue.repos as a lower-cased membership
// map; nil means the allow-list is empty (every repo once Enabled).
func (n NativeMergeQueueAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(n.Repos)
}

// EnabledFor reports whether repo (owner/repo, matched case-insensitively)
// may hand PRs to a native merge queue: Enabled and either no allow-list or
// listed in it.
func (n NativeMergeQueueAutoMergeConfig) EnabledFor(repo string) bool {
	if !n.Enabled {
		return false
	}
	set := n.RepoSet()
	if len(set) == 0 {
		return true
	}
	return set[strings.ToLower(strings.TrimSpace(repo))]
}

// EffectiveProbeTTL is probe_ttl with the default applied.
func (n NativeMergeQueueAutoMergeConfig) EffectiveProbeTTL() time.Duration {
	if n.ProbeTTL <= 0 {
		return DefaultNativeMergeQueueProbeTTL
	}
	return n.ProbeTTL
}

// TrainPullRequestAutoMergeConfig is auto_merge.train_pull_request.*.
type TrainPullRequestAutoMergeConfig struct {
	// Enabled turns the train pull request on. Default off.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repos restricts the train pull request to these repositories
	// (owner/repo, case-insensitive). Empty means every watched
	// repository once Enabled.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// Bases further restricts it to exact owner/repo#base pairs.
	// Repository names are case-insensitive; branch names are
	// case-sensitive. Empty serves every base of an allowed repository
	// that has no native merge queue.
	Bases []string `yaml:"bases,omitempty" json:"bases,omitempty"`
	// BatchSize is how many of a train's ready members one train pull
	// request carries (hivecommons/hive#26268's k). 0 means
	// DefaultTrainPullRequestBatchSize; the range is 2 to
	// MaxTrainPullRequestBatchSize because a train of one gains nothing
	// from a train pull request.
	BatchSize int `yaml:"batch_size,omitempty" json:"batch_size,omitempty"`
	// MaxBuilds bounds how many train pull requests one train may build
	// (the first build plus the bisection rebuilds) before it gives the
	// base back to the one-front-at-a-time drain. 0 means
	// DefaultTrainPullRequestMaxBuilds.
	MaxBuilds int `yaml:"max_builds,omitempty" json:"max_builds,omitempty"`
	// ProofTTL bounds how long a train pull request may wait for its
	// checks before the base falls back to the ordinary drain. 0 means
	// DefaultTrainPullRequestProofTTL.
	ProofTTL time.Duration `yaml:"proof_ttl,omitempty" json:"proof_ttl,omitempty"`
	// CheckEvery bounds how often an open train pull request is re-read
	// while its checks run. 0 means DefaultTrainPullRequestCheckEvery.
	CheckEvery time.Duration `yaml:"check_every,omitempty" json:"check_every,omitempty"`
	// MemberWait bounds how long an open train pull request waits for a
	// member whose own checks are running again on the commit the train
	// carries. Past it the member leaves and the train is rebuilt without
	// it, so one slow member cannot hold every merge on the base
	// (hivecommons/hive#27720). 0 means DefaultTrainPullRequestMemberWait.
	MemberWait time.Duration `yaml:"member_wait,omitempty" json:"member_wait,omitempty"`
	// PartnerWait bounds how long a ready pull request waits in line for a
	// second one to share a train with. Past it it merges alone, by the path
	// it would take without trains (hivecommons/hive#28920). The wait stands
	// still while a train is open. 0 means DefaultTrainPullRequestPartnerWait.
	PartnerWait time.Duration `yaml:"partner_wait,omitempty" json:"partner_wait,omitempty"`
	// OnlyWhenFaster opens a train only while the hive's own recent numbers
	// say it lands the ready pull requests sooner than merging them one at a
	// time; otherwise the base merges as with trains off
	// (hivecommons/hive#28920). Unset means on.
	OnlyWhenFaster *bool `yaml:"only_when_faster,omitempty" json:"only_when_faster,omitempty"`
	// SingleMergeTime is how long one merge takes when nothing has to be
	// tested again. 0 means DefaultTrainPullRequestSingleMergeTime.
	SingleMergeTime time.Duration `yaml:"single_merge_time,omitempty" json:"single_merge_time,omitempty"`
	// MinSaving is how much sooner a train must be. 0 means
	// DefaultTrainPullRequestMinSaving.
	MinSaving time.Duration `yaml:"min_saving,omitempty" json:"min_saving,omitempty"`
}

// Defaults and bounds for auto_merge.train_pull_request.*.
const (
	// DefaultTrainPullRequestMemberWait is how long a train waits for a
	// member's own re-running checks: a label written to a pull request
	// re-runs its label-triggered checks for a minute or two, and ten
	// minutes covers that with room while staying far below proof_ttl.
	DefaultTrainPullRequestMemberWait = 10 * time.Minute
	// DefaultTrainPullRequestPartnerWait is how long a ready pull request
	// waits for a second one: about the time one combined CI run takes, so a
	// lone one is never held longer than riding a train would take.
	DefaultTrainPullRequestPartnerWait = 10 * time.Minute
	// DefaultTrainPullRequestSingleMergeTime is how long one merge takes: a
	// label merger such as Prow Tide lands about one a minute.
	DefaultTrainPullRequestSingleMergeTime = time.Minute
	// DefaultTrainPullRequestMinSaving keeps a train from opening for a gain
	// smaller than the error of the forecast.
	DefaultTrainPullRequestMinSaving = 2 * time.Minute
	// DefaultTrainPullRequestBatchSize is k, the members one train pull
	// request carries, when batch_size is unset.
	DefaultTrainPullRequestBatchSize = 5
	// MaxTrainPullRequestBatchSize caps k: GitHub's own merge queue caps a
	// merge group at 100, but a train pull request that large is one
	// all-or-bisect bet; the integration-candidate machinery also bounds
	// a combined batch at 8.
	MaxTrainPullRequestBatchSize = 8
	// DefaultTrainPullRequestMaxBuilds bounds the builds (bisection
	// included) one train may spend before it drains one at a time.
	DefaultTrainPullRequestMaxBuilds = 8
	// DefaultTrainPullRequestProofTTL is how long a train pull request may
	// wait for its checks before the base falls back.
	DefaultTrainPullRequestProofTTL = 90 * time.Minute
	// DefaultTrainPullRequestCheckEvery is how often an open train pull
	// request is re-read while its checks run.
	DefaultTrainPullRequestCheckEvery = 3 * time.Minute
)

// RepoSet is auto_merge.train_pull_request.repos as a lower-cased
// membership map; nil means the allow-list is empty (every repo once
// Enabled).
func (t TrainPullRequestAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(t.Repos)
}

// BaseSet is auto_merge.train_pull_request.bases as an exact
// owner/repo#base membership map (repository lower-cased, branch case
// kept); nil when unset, serving every base of an allowed repository.
func (t TrainPullRequestAutoMergeConfig) BaseSet() map[string]bool {
	if len(t.Bases) == 0 {
		return nil
	}
	set := make(map[string]bool, len(t.Bases))
	for _, scope := range t.Bases {
		repo, base, ok := strings.Cut(strings.TrimSpace(scope), "#")
		if ok && repo != "" && base != "" {
			set[strings.ToLower(repo)+"#"+base] = true
		}
	}
	return set
}

// Validate rejects an out-of-range batch size or build bound and
// non-positive explicit durations.
func (t TrainPullRequestAutoMergeConfig) Validate() error {
	if t.BatchSize < 0 || t.BatchSize == 1 || t.BatchSize > MaxTrainPullRequestBatchSize {
		return fmt.Errorf("auto_merge.train_pull_request.batch_size must be %d (the default), 0, or between 2 and %d, got %d", DefaultTrainPullRequestBatchSize, MaxTrainPullRequestBatchSize, t.BatchSize)
	}
	if t.MaxBuilds < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.max_builds must not be negative, got %d", t.MaxBuilds)
	}
	if t.ProofTTL < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.proof_ttl must not be negative, got %s", t.ProofTTL)
	}
	if t.CheckEvery < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.check_every must not be negative, got %s", t.CheckEvery)
	}
	if t.MemberWait < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.member_wait must not be negative, got %s", t.MemberWait)
	}
	if t.PartnerWait < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.partner_wait must not be negative, got %s", t.PartnerWait)
	}
	if t.SingleMergeTime < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.single_merge_time must not be negative, got %s", t.SingleMergeTime)
	}
	if t.MinSaving < 0 {
		return fmt.Errorf("auto_merge.train_pull_request.min_saving must not be negative, got %s", t.MinSaving)
	}
	return nil
}

// EffectiveMemberWait is member_wait with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveMemberWait() time.Duration {
	if t.MemberWait <= 0 {
		return DefaultTrainPullRequestMemberWait
	}
	return t.MemberWait
}

// OpensOnlyWhenFaster is only_when_faster with the default applied.
func (t TrainPullRequestAutoMergeConfig) OpensOnlyWhenFaster() bool {
	return t.OnlyWhenFaster == nil || *t.OnlyWhenFaster
}

// EffectiveSingleMergeTime is single_merge_time with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveSingleMergeTime() time.Duration {
	if t.SingleMergeTime <= 0 {
		return DefaultTrainPullRequestSingleMergeTime
	}
	return t.SingleMergeTime
}

// EffectiveMinSaving is min_saving with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveMinSaving() time.Duration {
	if t.MinSaving <= 0 {
		return DefaultTrainPullRequestMinSaving
	}
	return t.MinSaving
}

// EffectivePartnerWait is partner_wait with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectivePartnerWait() time.Duration {
	if t.PartnerWait <= 0 {
		return DefaultTrainPullRequestPartnerWait
	}
	return t.PartnerWait
}

// EffectiveBatchSize is batch_size with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveBatchSize() int {
	if t.BatchSize <= 0 {
		return DefaultTrainPullRequestBatchSize
	}
	return t.BatchSize
}

// EffectiveMaxBuilds is max_builds with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveMaxBuilds() int {
	if t.MaxBuilds <= 0 {
		return DefaultTrainPullRequestMaxBuilds
	}
	return t.MaxBuilds
}

// EffectiveProofTTL is proof_ttl with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveProofTTL() time.Duration {
	if t.ProofTTL <= 0 {
		return DefaultTrainPullRequestProofTTL
	}
	return t.ProofTTL
}

// EffectiveCheckEvery is check_every with the default applied.
func (t TrainPullRequestAutoMergeConfig) EffectiveCheckEvery() time.Duration {
	if t.CheckEvery <= 0 {
		return DefaultTrainPullRequestCheckEvery
	}
	return t.CheckEvery
}
