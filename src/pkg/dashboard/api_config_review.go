package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

// handleReviewConfigGet returns the top-level review-swarm gate config
// (Config.Review) so the governor Features tab can prefill the Review Gate
// section. The struct is secret-free, so it is returned as-is.
//
// The built-in perspective list and focus text ride along as read-only
// metadata. The dialog shows an operator what each perspective looks for by
// default so an override is never a one-way door — without it, nothing in the
// UI would remember what the default said once it had been edited away from.
func (s *Server) handleReviewConfigGet(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, reviewSectionResponse(s.deps.Config))
}

type reviewSection struct {
	config.ReviewConfig
	BuiltinPerspectives []map[string]string `json:"builtin_perspectives"`
	// ReviewerCandidates lists every configured agent with the engine it runs
	// on and whether the review gate would dispatch to it, so the Review Gate
	// section can offer a pick-list for review.reviewer_agents and warn when a
	// fan-out would run every review on one engine (#13460).
	ReviewerCandidates []reviewerCandidate `json:"reviewer_candidates"`
	// ReviewerAutoscale says which agent review.reviewers.autoscale scales:
	// the agent as stored, the one it resolves to, and the reason when it
	// resolves to none.
	ReviewerAutoscale reviewerAutoscaleResolved `json:"reviewer_autoscale"`
	// LinkedPerspectiveNames and LinkedPerspectivePrompts shadow the embedded
	// review.perspectives / review.perspective_prompts with the EFFECTIVE set
	// (ReviewConfig.EffectivePerspectives), so a hive whose perspectives are
	// linked to a repo file shows what the reviewer actually runs, not the
	// inline fallback the linked set overrides (hivecommons/hive#17989).
	LinkedPerspectiveNames   []string          `json:"perspectives,omitempty"`
	LinkedPerspectivePrompts map[string]string `json:"perspective_prompts,omitempty"`
	// PerspectivesLinked is true while review.perspectives_source is set. The
	// section is then read-only: PUT refuses perspective edits because the
	// next reload would replace them with the linked set.
	PerspectivesLinked bool `json:"perspectives_linked"`
	// PerspectivesSourceStatus is the resolver's provenance for the linked
	// set (github:owner/repo@ref, github-cache:owner/repo), or "unresolved"
	// when the source is set but nothing has resolved yet, in which case the
	// inline perspectives are still in effect. Empty when not linked.
	PerspectivesSourceStatus string `json:"perspectives_source_status,omitempty"`
	// PerspectivesSourceWarning is the last fetch or malformed-document
	// failure while an older set stays in effect.
	PerspectivesSourceWarning string `json:"perspectives_source_warning,omitempty"`
	// PerspectivesSourceURL is the GitHub blob URL of the linked document.
	PerspectivesSourceURL string `json:"perspectives_source_url,omitempty"`
	// PerspectivesSourceApproved reports whether the linked repo passes
	// GitHubPromptAllowed (seed allowlist or owner approval). False while
	// linked means the resolver will refuse to fetch it, so the dialog says so
	// and points at Settings, Security, Prompt sources (#18797).
	PerspectivesSourceApproved bool `json:"perspectives_source_approved"`
	// ExternalVerdicts shadows the embedded review.external_verdicts block so
	// the Features tab always receives it. The embedded field carries
	// omitzero, which would drop the block while it is off and empty and left
	// the dialog with no switch to turn it on. The view carries an explicit
	// off shape: the config fields themselves are omitempty, so marshalling
	// them directly would render {} rather than enabled:false plus an empty
	// grant list, and a client could not tell off from absent.
	ExternalVerdicts externalVerdictsSection `json:"external_verdicts"`
}

// externalVerdictsSection is the review.external_verdicts block as the
// dashboard always sees it. Every key is always present so "off" is explicit.
// The two limits carry their effective values (the default when unset), so the
// settings form shows the number a verdict is actually held to rather than an
// empty box.
type externalVerdictsSection struct {
	Enabled              bool                          `json:"enabled"`
	Grants               []config.ExternalVerdictGrant `json:"grants"`
	ReviewerLimitPerHour int                           `json:"reviewer_limit_per_hour"`
	PRLimitPerHour       int                           `json:"pr_limit_per_hour"`
	// The two review rates that scale the limits above: complete reviews an
	// hour per granted reviewer runner, and per PR.
	ReviewsPerRunnerPerHour int `json:"reviews_per_runner_per_hour"`
	PRReviewsPerHour        int `json:"pr_reviews_per_hour"`
	// GrantCoverage reports, for each grant in Grants order, the scopes it is
	// matched with and the managed repositories it does not reach
	// (hivecommons/hive#26099). It is read-only: PUT ignores it.
	GrantCoverage []externalVerdictGrantCoverage `json:"grant_coverage"`
}

// externalVerdictGrantCoverage is one grant's reach measured against the
// repositories this hive manages. A grant that enumerates repositories is
// never widened automatically, so UncoveredManagedRepos is where a grant that
// has fallen behind project.repos becomes visible before the reviewer lane
// withholds a PR as review_not_granted.
type externalVerdictGrantCoverage struct {
	Login string `json:"login"`
	// EffectiveRepos is the scope list the grant is matched with: its repos
	// as written, or ["@managed"] when the grant carries none.
	EffectiveRepos []string `json:"effective_repos"`
	// CoversAllManaged is true when the grant follows the managed set by
	// itself (@managed, written or defaulted, or *), so it cannot drift.
	CoversAllManaged bool `json:"covers_all_managed"`
	// UncoveredManagedRepos lists the managed repositories the grant does not
	// reach. Empty when it reaches all of them.
	UncoveredManagedRepos []string `json:"uncovered_managed_repos"`
}

// externalVerdictGrantCoverageFor measures every grant against managedRepos.
// It always returns a non-nil slice so the key renders as [] rather than null.
func externalVerdictGrantCoverageFor(grants []config.ExternalVerdictGrant, managedRepos []string) []externalVerdictGrantCoverage {
	out := make([]externalVerdictGrantCoverage, 0, len(grants))
	for _, grant := range grants {
		out = append(out, externalVerdictGrantCoverage{
			Login:                 grant.Login,
			EffectiveRepos:        grant.EffectiveRepos(),
			CoversAllManaged:      grant.CoversAllManagedRepos(),
			UncoveredManagedRepos: grant.UncoveredManagedRepos(managedRepos),
		})
	}
	return out
}

// perspectivesSourceStatusUnresolved marks a set source with no resolved set.
const perspectivesSourceStatusUnresolved = "unresolved"

// reviewerCandidate is one row of reviewSection.ReviewerCandidates.
type reviewerCandidate struct {
	Name    string `json:"name"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	Enabled bool   `json:"enabled"`
	// Available is false for agents the gate never dispatches to regardless
	// of selection: disabled, paused or on-demand.
	Available bool `json:"available"`
	// KeywordMatch reports whether the agent qualifies by the "review"
	// keyword scan alone, i.e. what runs when reviewer_agents is empty.
	KeywordMatch bool `json:"keyword_match"`
	// ReviewCapable is dashboardAgentReviewCapable under the CURRENT
	// reviewer_agents list: the agents that actually review today.
	ReviewCapable bool `json:"review_capable"`
}

// reviewerCandidates builds the pick-list in stable name order.
func reviewerCandidates(cfg *config.Config) []reviewerCandidate {
	if cfg == nil {
		return []reviewerCandidate{}
	}
	out := make([]reviewerCandidate, 0, len(cfg.Agents))
	for name, a := range cfg.Agents {
		out = append(out, reviewerCandidate{
			Name:          name,
			Backend:       a.Backend,
			Model:         a.Model,
			Enabled:       a.Enabled,
			Available:     a.Enabled && !a.Paused && !a.OnDemand,
			KeywordMatch:  dashboardAgentReviewCapable(name, a, nil),
			ReviewCapable: dashboardAgentReviewCapable(name, a, cfg.Review.ReviewerAgents),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// reviewSectionResponse is the review block as the dashboard sees it: the
// config plus the built-in perspective list and default focus text. Served
// from both the governor bundle and the standalone GET so the Features tab
// sees the same shape whichever it loads from.
func reviewSectionResponse(cfg *config.Config) reviewSection {
	builtin := make([]map[string]string, 0, len(review.DefaultPerspectives))
	for _, p := range review.DefaultPerspectives {
		builtin = append(builtin, map[string]string{"name": string(p), "focus": review.DefaultFocus(p)})
	}
	var rc config.ReviewConfig
	if cfg != nil {
		rc = cfg.Review
	}
	out := reviewSection{ReviewConfig: rc, BuiltinPerspectives: builtin, ReviewerCandidates: reviewerCandidates(cfg), ReviewerAutoscale: reviewerAutoscaleResolution(cfg)}
	// The embedded block carries omitzero, so copy it to the always-rendered
	// shadow field the Features dialog reads (see reviewSection.ExternalVerdicts).
	reviewerLimit, prLimit := rc.ExternalVerdicts.LimitsPerHour()
	out.ExternalVerdicts = externalVerdictsSection{
		Enabled:              rc.ExternalVerdicts.Enabled,
		Grants:               rc.ExternalVerdicts.Grants,
		ReviewerLimitPerHour: reviewerLimit,
		PRLimitPerHour:       prLimit,

		ReviewsPerRunnerPerHour: rc.ExternalVerdicts.EffectiveReviewsPerRunnerPerHour(),
		PRReviewsPerHour:        rc.ExternalVerdicts.EffectivePRReviewsPerHour(),
	}
	if out.ExternalVerdicts.Grants == nil {
		out.ExternalVerdicts.Grants = []config.ExternalVerdictGrant{}
	}
	// cfg.ManagedRepos is nil-safe: with no config there are no grants and
	// no managed set, and the coverage list is empty.
	out.ExternalVerdicts.GrantCoverage = externalVerdictGrantCoverageFor(out.ExternalVerdicts.Grants, cfg.ManagedRepos())
	out.LinkedPerspectiveNames, out.LinkedPerspectivePrompts = rc.EffectivePerspectives()
	if src := rc.PerspectivesSource; src.IsSet() {
		out.PerspectivesLinked = true
		out.PerspectivesSourceURL = perspectivesSourceURL(*src)
		out.PerspectivesSourceApproved = cfg != nil && cfg.GitHubPromptAllowed(src.Slug())
		out.PerspectivesSourceStatus = perspectivesSourceStatusUnresolved
		if lp := rc.LinkedPerspectives; lp != nil {
			if lp.Source != "" {
				out.PerspectivesSourceStatus = lp.Source
			}
			out.PerspectivesSourceWarning = lp.Warning
		}
	}
	return out
}

// perspectivesSourceURL is the github.com blob URL for a linked perspectives
// document. An empty ref resolves to the repo's default branch, which
// GitHub's HEAD alias names without a second API call. Each segment is
// escaped on its own so a slashed ref (release/v5) or nested path keeps its
// separators.
func perspectivesSourceURL(src config.DefinitionSourceConfig) string {
	ref := src.Ref
	if ref == "" {
		ref = "HEAD"
	}
	return "https://github.com/" + url.PathEscape(src.Owner) + "/" + url.PathEscape(src.Repo) +
		"/blob/" + escapePathSegments(ref) + "/" + escapePathSegments(strings.TrimLeft(src.Path, "/"))
}

func escapePathSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// perspectivesSourceLabel names a linked source as owner/repo/path[@ref] for
// operator-facing messages.
func perspectivesSourceLabel(src config.DefinitionSourceConfig) string {
	label := src.Owner + "/" + src.Repo + "/" + strings.TrimLeft(src.Path, "/")
	if src.Ref != "" {
		label += "@" + src.Ref
	}
	return label
}

// reviewConfigPutBody is the PUT /api/config/review body. Every field is a
// pointer, so an absent key leaves that setting untouched. It is a named type
// so the admin MCP op review.settings can be checked against it: that op
// refuses a field this body does not have, and a test fails when this body
// gains a field the op does not know (admin_mcp_review_settings_test.go).
type reviewConfigPutBody struct {
	RequireApproval *bool `json:"require_approval"`
	Shadow          *bool `json:"shadow"` // hive.yaml review.shadow
	// TrustedApprovalSatisfies is review.trusted_approval_satisfies
	// (hivecommons/hive#24888): with require_approval on, a trusted
	// merger's APPROVED review on a PR's current head stands in for the
	// swarm verdict while the swarm has none for that head. Off by default.
	TrustedApprovalSatisfies        *bool     `json:"trusted_approval_satisfies"`
	FanOut                          *bool     `json:"fan_out"`
	MaxParallelReviews              *int      `json:"max_parallel_reviews"`
	MaxPerspectives                 *int      `json:"max_perspectives_per_pr"`
	ReviewerAgents                  *[]string `json:"reviewer_agents"`
	FixerAgent                      *string   `json:"fixer_agent"`
	FixerFallbackAgents             *[]string `json:"fixer_fallback_agents"`
	FixerFallbackAfterUndeliverable *int      `json:"fixer_fallback_after_undeliverable"`
	AllAuthors                      *bool     `json:"all_authors"`
	FixHumanPRs                     *bool     `json:"fix_human_prs"`
	ContributorPRs                  *struct {
		BaseSync *bool `json:"base_sync"`
	} `json:"contributor_prs"`
	// OwnThreads is review.own_threads (hivecommons/hive#21666).
	OwnThreads *struct {
		ResolveFixedBlocking *bool `json:"resolve_fixed_blocking"`
	} `json:"own_threads"`
	AcknowledgeNoFind  *bool   `json:"acknowledge_no_findings"`
	HumanDecisionLabel *string `json:"human_decision_label"`
	SelfDecisionPolicy *string `json:"self_authored_decision_policy"`
	ConfidenceScore    *bool   `json:"confidence_score"`
	PriorityLabels     *bool   `json:"priority_labels"`
	// RequireLabels replaces review.require_labels whole; an empty list
	// turns the PR review label gate off.
	RequireLabels *[]string `json:"require_labels"`
	// VerdictLabels replaces review.verdict_labels whole: its four keys
	// only mean something together (one label per state), and an empty
	// object turns the feature off (hivecommons/hive#13833).
	VerdictLabels     *config.ReviewVerdictLabelsConfig `json:"verdict_labels"`
	MaxReviewsPerHead *int                              `json:"max_reviews_per_head"`
	PostComments      *bool                             `json:"post_comments"`
	// EventDrivenMode is review.event_driven as auto|on|off: the key is a
	// *bool whose unset value means "on when signed webhooks arrive", which
	// a JSON bool cannot express. auto clears it back to unset.
	EventDrivenMode *string `json:"event_driven_mode"`
	EventDebounceS  *int    `json:"event_debounce_s"`
	// PendingTTL is a Go duration; empty or "0" uses the default and a
	// negative value disables expiry, exactly as the loader reads it.
	PendingTTL *string `json:"pending_ttl"`
	// ChecksMaxWait and NoChecksWait bound how long a review waits for the
	// head's checks (hivecommons/hive#27819). Go durations.
	ChecksMaxWait *string `json:"checks_max_wait"`
	NoChecksWait  *string `json:"no_checks_wait"`
	// SpareCIPending is review.spare_ci_pending (hivecommons/hive#21829):
	// always | never | when_headroom_above:<pct>.
	SpareCIPending             *string `json:"spare_ci_pending"`
	MaxRedispatch              *int    `json:"max_redispatch"`
	HeadMaxRetries             *int    `json:"head_max_retries"`
	OutOfScopeBacklogDisabled  *bool   `json:"out_of_scope_backlog_disabled"`
	MaxOutOfScopeBacklogIssues *int    `json:"max_out_of_scope_backlog_issues"`
	// Perspectives and PerspectivePrompts travel together: a hive-defined
	// perspective is only valid once its prompt exists, so validating one
	// without the other would reject a correct pair sent in two requests.
	// The dialog always sends both when it sends either.
	Perspectives *[]string `json:"perspectives"`
	// PerspectivesSource links the perspective set to a repo file
	// (hivecommons/hive#18797). A JSON object sets it, null (or an object
	// missing owner, repo or path) clears it, an absent key leaves it.
	PerspectivesSource   json.RawMessage    `json:"perspectives_source"`
	PerspectivePrompts   *map[string]string `json:"perspective_prompts"`
	CombinedPerspectives *bool              `json:"combined_perspectives"`
	// ReviseRepos / ReviseVerdictsBefore drive the reviewer's revisit
	// lane (#7706). Both were config-file-only until now, which left the
	// pilot switch reachable only by a hand edit that the periodic saver
	// then overwrote. An empty cutoff clears it; a non-empty one must be
	// RFC 3339 so a typo is refused here rather than silently ignored by
	// parseReviseCutoff at dispatch time.
	ReviseRepos          *[]string `json:"revise_repos"`
	ReviseVerdictsBefore *string   `json:"revise_verdicts_before"`
	// Recommendations arrives as a whole object rather than one pointer
	// per knob: its fields are only meaningful together (enabling it
	// without a repo list means "every watched repo"), and the Features
	// dialog always sends the full sub-object it rendered. Absent key
	// still leaves the block untouched, matching the contract above.
	Recommendations *config.RecommendationsConfig `json:"recommendations"`
	// ExternalVerdicts replaces review.external_verdicts whole: the enable
	// switch and the grant list only mean something together, so a per-key
	// write could leave an enabled block that admits nobody. An absent key
	// leaves the block untouched (hivecommons/hive#24977).
	ExternalVerdicts *config.ExternalVerdictsConfig `json:"external_verdicts"`
	// ReviewBots carries the one editable classification.review_bots
	// field (#10481). Logins are deliberately not accepted: adding one
	// grants thread-resolution rights and stays a config-file edit.
	ReviewBots *struct {
		MinPriority *string `json:"min_priority"`
	} `json:"review_bots"`
	// Severity and Backlog are the 'Severity & backlog' settings
	// (#11088). Pointer fields keep "absent means unchanged".
	Severity *struct {
		BlockAt      *string `json:"block_at"`
		CommentBelow *bool   `json:"comment_below"`
		BacklogBelow *bool   `json:"backlog_below"`
	} `json:"severity"`
	Backlog *struct {
		Destination     *string   `json:"destination"`
		ProjectColumnID *string   `json:"project_column_id"`
		LinearState     *string   `json:"linear_state"`
		JiraStatus      *string   `json:"jira_status"`
		Labels          *[]string `json:"labels"`
		MaxPerPRPerDay  *int      `json:"max_per_pr_per_day"`
		MaxPerPR        *int      `json:"max_per_pr"`
		MinSeverity     *string   `json:"min_severity"`
	} `json:"backlog"`
	// ReviewerAutoscale is review.reviewers.autoscale
	// (hivecommons/hive#14685). Pointer fields keep "absent means
	// unchanged"; the band is validated before anything is mutated.
	ReviewerAutoscale *struct {
		Enabled                  *bool    `json:"enabled"`
		Agent                    *string  `json:"agent"`
		Min                      *int     `json:"min"`
		Max                      *int     `json:"max"`
		TargetBacklogPerReviewer *int     `json:"target_backlog_per_reviewer"`
		ScaleUpCycles            *int     `json:"scale_up_cycles"`
		ScaleDownCycles          *int     `json:"scale_down_cycles"`
		Cooldown                 *string  `json:"cooldown"`
		CPUPerReviewer           *float64 `json:"cpu_per_reviewer"`
		MemPerReviewerMB         *int     `json:"mem_per_reviewer_mb"`
	} `json:"reviewer_autoscale"`
	// ReviewerFleet is review.reviewers.fleet (hivecommons/hive#27875), with
	// the same "absent means unchanged" contract.
	ReviewerFleet *struct {
		Enabled         *bool   `json:"enabled"`
		MinScanners     *int    `json:"min_scanners"`
		MaxSharePercent *int    `json:"max_share_percent"`
		CheckEvery      *string `json:"check_every"`
		// MaxConcurrentReviews bounds lending by the reviews running on the
		// whole hive.
		MaxConcurrentReviews *int `json:"max_concurrent_reviews"`
	} `json:"reviewer_fleet"`
}

// handleReviewConfigPut updates the review-swarm merge-gate settings from the
// governor Features dialog. Every field is a pointer so an absent key leaves
// the corresponding config untouched — the same "only what you send is
// changed" contract handleGovernorFeatures uses. saveConfig() persists a
// secret-free overlay that the entrypoint merges on restart.
//
// OWNER-ONLY: flipping require_approval on/off changes merge eligibility for
// every PR, so this follows the same requireOwnerRole gate as the other
// governor-config writers (audit F16/F22).
func (s *Server) handleReviewConfigPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body reviewConfigPutBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// external_verdicts is validated before anything is mutated, so a bad
	// grant rejects the whole request rather than saving a partial block.
	var externalVerdicts *config.ExternalVerdictsConfig
	if body.ExternalVerdicts != nil {
		normalized, err := normalizeExternalVerdictsBody(*body.ExternalVerdicts, reviewPerspectiveCountForLimits(s.deps.Config, body.Perspectives))
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		externalVerdicts = &normalized
	}

	// perspectives_source is parsed and gated before anything is mutated.
	newSource, sourceChange, srcErr := s.parsePerspectivesSourceBody(body.PerspectivesSource)
	if srcErr != nil {
		jsonError(w, srcErr.msg, srcErr.status)
		return
	}
	linkedAfter := s.deps.Config.Review.PerspectivesSource.IsSet()
	if sourceChange {
		linkedAfter = newSource.IsSet()
	}

	// A linked perspective set is owned by its repo file: an inline edit
	// would be saved and then silently replaced by the next reload, so it is
	// refused before anything is mutated. The operator-owned review knobs
	// (combined_perspectives, plan_match, max_perspectives_per_pr) stay
	// editable (hivecommons/hive#17989). Unlinking in the same request lifts
	// the refusal.
	if src := s.deps.Config.Review.PerspectivesSource; linkedAfter && src.IsSet() && (body.Perspectives != nil || body.PerspectivePrompts != nil) {
		jsonError(w, "review perspectives are linked to "+perspectivesSourceLabel(*src)+
			"; change them in that file, or use Unlink in Review Gate (or send perspectives_source: null) to edit them here", http.StatusConflict)
		return
	}

	if body.MaxParallelReviews != nil && *body.MaxParallelReviews < 0 {
		jsonError(w, "max_parallel_reviews must be >= 0", http.StatusBadRequest)
		return
	}

	if body.MaxPerspectives != nil && *body.MaxPerspectives < 0 {
		jsonError(w, "max_perspectives_per_pr must be >= 0", http.StatusBadRequest)
		return
	}

	for _, f := range []struct {
		v    *int
		name string
	}{
		{body.MaxRedispatch, "max_redispatch"},
		{body.FixerFallbackAfterUndeliverable, "fixer_fallback_after_undeliverable"},
		{body.HeadMaxRetries, "head_max_retries"},
		{body.MaxOutOfScopeBacklogIssues, "max_out_of_scope_backlog_issues"},
	} {
		if f.v != nil && *f.v < 0 {
			jsonError(w, f.name+" must be >= 0", http.StatusBadRequest)
			return
		}
	}

	if body.MaxPerspectives != nil && *body.MaxPerspectives > 0 && s.deps.Config.Review.FinalReview.Enabled {
		jsonError(w, "max_perspectives_per_pr cannot be set while review.final_review is on: the cap would stop the final pass from ever being asked", http.StatusBadRequest)
		return
	}

	if body.VerdictLabels != nil {
		if err := body.VerdictLabels.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	var eventDriven *bool
	if body.EventDrivenMode != nil {
		switch strings.ToLower(strings.TrimSpace(*body.EventDrivenMode)) {
		case "", "auto":
		case "on":
			v := true
			eventDriven = &v
		case "off":
			v := false
			eventDriven = &v
		default:
			jsonError(w, "event_driven_mode must be auto, on or off", http.StatusBadRequest)
			return
		}
	}

	// Normalized before any mutation so a bad value rejects the whole
	// request rather than leaving the other fields half-applied.
	var minPriority *string
	if body.ReviewBots != nil && body.ReviewBots.MinPriority != nil {
		p, ok := config.NormalizeReviewBotsMinPriority(*body.ReviewBots.MinPriority)
		if !ok {
			jsonError(w, "review_bots.min_priority must be all, P0, P1, P2, P3, or empty", http.StatusBadRequest)
			return
		}
		minPriority = &p
	}

	cfg := s.deps.Config

	// Severity and backlog are staged on copies and validated with the same
	// Validate the loader runs, so the error names the field and a bad value
	// rejects the whole request before anything is mutated.
	severity, backlog := cfg.Review.Severity, cfg.Review.Backlog
	fleetCfg := cfg.Review.Reviewers.Fleet
	if f := body.ReviewerFleet; f != nil {
		if f.Enabled != nil {
			fleetCfg.Enabled = *f.Enabled
		}
		if f.MinScanners != nil {
			fleetCfg.MinScanners = *f.MinScanners
		}
		if f.MaxSharePercent != nil {
			fleetCfg.MaxSharePercent = *f.MaxSharePercent
		}
		if f.MaxConcurrentReviews != nil {
			fleetCfg.MaxConcurrentReviews = *f.MaxConcurrentReviews
		}
		if f.CheckEvery != nil {
			fleetCfg.CheckEvery = sanitizeString(*f.CheckEvery)
		}
		if err := fleetCfg.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	autoscaleCfg := cfg.Review.Reviewers.Autoscale
	if a := body.ReviewerAutoscale; a != nil {
		if a.Enabled != nil {
			autoscaleCfg.Enabled = *a.Enabled
		}
		if a.Agent != nil {
			autoscaleCfg.Agent = sanitizeString(*a.Agent)
		}
		if a.Min != nil {
			autoscaleCfg.Min = *a.Min
		}
		if a.Max != nil {
			autoscaleCfg.Max = *a.Max
		}
		if a.TargetBacklogPerReviewer != nil {
			autoscaleCfg.TargetBacklogPerReviewer = *a.TargetBacklogPerReviewer
		}
		if a.ScaleUpCycles != nil {
			autoscaleCfg.ScaleUpCycles = *a.ScaleUpCycles
		}
		if a.ScaleDownCycles != nil {
			autoscaleCfg.ScaleDownCycles = *a.ScaleDownCycles
		}
		if a.Cooldown != nil {
			autoscaleCfg.Cooldown = sanitizeString(*a.Cooldown)
		}
		if a.CPUPerReviewer != nil {
			autoscaleCfg.CPUPerReviewer = *a.CPUPerReviewer
		}
		if a.MemPerReviewerMB != nil {
			autoscaleCfg.MemPerReviewerMB = *a.MemPerReviewerMB
		}
		if err := autoscaleCfg.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := reviewerAutoscaleAgentError(cfg, autoscaleCfg, body.ReviewerAgents); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.Severity != nil {
		if body.Severity.BlockAt != nil {
			b, ok := config.NormalizeReviewSeverityBlockAt(*body.Severity.BlockAt)
			if !ok {
				jsonError(w, "review.severity.block_at must be P1, P2, P3, or empty", http.StatusBadRequest)
				return
			}
			severity.BlockAt = b
		}
		if body.Severity.CommentBelow != nil {
			v := *body.Severity.CommentBelow
			severity.CommentBelow = &v
		}
		if body.Severity.BacklogBelow != nil {
			v := *body.Severity.BacklogBelow
			severity.BacklogBelow = &v
		}
	}
	if body.Backlog != nil {
		bl := body.Backlog
		if bl.Destination != nil {
			d, ok := config.NormalizeReviewBacklogDestination(*bl.Destination)
			if !ok {
				jsonError(w, "review.backlog.destination must be github_issue, github_project, linear, or jira", http.StatusBadRequest)
				return
			}
			if !config.ReviewBacklogDestinationAllowed(d, cfg.Governor.WorkSource.Type) {
				jsonError(w, "review.backlog.destination "+d+" requires the matching active work source (governor.work_source.type)", http.StatusBadRequest)
				return
			}
			backlog.Destination = d
		}
		if bl.ProjectColumnID != nil {
			backlog.ProjectColumnID = sanitizeString(*bl.ProjectColumnID)
		}
		if bl.LinearState != nil {
			backlog.LinearState = sanitizeString(*bl.LinearState)
		}
		if bl.JiraStatus != nil {
			backlog.JiraStatus = sanitizeString(*bl.JiraStatus)
		}
		if bl.Labels != nil {
			labels := make([]string, 0, len(*bl.Labels))
			for _, l := range *bl.Labels {
				if l = sanitizeString(l); l != "" {
					labels = append(labels, l)
				}
			}
			backlog.Labels = labels
		}
		if bl.MaxPerPRPerDay != nil {
			backlog.MaxPerPRPerDay = *bl.MaxPerPRPerDay
		}
		if bl.MaxPerPR != nil {
			backlog.MaxPerPR = *bl.MaxPerPR
		}
		if bl.MinSeverity != nil {
			// Empty keeps "use the default" rather than pinning P2 into the file.
			if v := strings.TrimSpace(*bl.MinSeverity); v == "" {
				backlog.MinSeverity = ""
			} else {
				backlog.MinSeverity = strings.ToUpper(v)
			}
		}
	}
	if err := severity.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := backlog.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Staged on a copy and checked with the loader's own validators so the
	// dialog cannot save a value boot would reject.
	dispatch := cfg.Review
	if body.EventDebounceS != nil {
		dispatch.EventDebounceS = *body.EventDebounceS
	}
	if body.PendingTTL != nil {
		dispatch.PendingTTL = strings.TrimSpace(*body.PendingTTL)
	}
	if body.SpareCIPending != nil {
		spare, err := config.ParseSpareCIPending(*body.SpareCIPending)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		dispatch.SpareCIPending = spare
	}
	if err := dispatch.ValidateReviewEventDispatch(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.ChecksMaxWait != nil {
		dispatch.ChecksMaxWait = strings.TrimSpace(*body.ChecksMaxWait)
	}
	if body.NoChecksWait != nil {
		dispatch.NoChecksWait = strings.TrimSpace(*body.NoChecksWait)
	}
	if err := dispatch.ValidateChecksWaits(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := dispatch.ValidatePendingReviewTTL(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Validated against the real resolver rather than a copy of its rules, so
	// what the API accepts is exactly what the hive will load. Rejected here
	// with the resolver's own message, which names the offending perspective.
	if body.Perspectives != nil || body.PerspectivePrompts != nil {
		names := cfg.Review.Perspectives
		if body.Perspectives != nil {
			names = *body.Perspectives
		}
		prompts := cfg.Review.PerspectivePrompts
		if body.PerspectivePrompts != nil {
			prompts = *body.PerspectivePrompts
		}
		if _, err := review.NewPerspectiveSet(names, prompts); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Perspectives != nil {
			cleaned := make([]string, 0, len(names))
			for _, n := range names {
				if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
					cleaned = append(cleaned, n)
				}
			}
			cfg.Review.Perspectives = cleaned
		}
		if body.PerspectivePrompts != nil {
			cleaned := make(map[string]string, len(prompts))
			for k, v := range prompts {
				k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
				if k != "" && v != "" {
					cleaned[k] = v
				}
			}
			if len(cleaned) == 0 {
				cleaned = nil
			}
			cfg.Review.PerspectivePrompts = cleaned
		}
	}
	if sourceChange {
		cfg.Review.PerspectivesSource = newSource
		if newSource == nil {
			cfg.Review.LinkedPerspectives = nil
		}
	}
	if body.CombinedPerspectives != nil {
		cfg.Review.CombinedPerspectives = *body.CombinedPerspectives
	}
	if body.ReviseVerdictsBefore != nil {
		cutoff := strings.TrimSpace(*body.ReviseVerdictsBefore)
		if cutoff != "" {
			if _, err := time.Parse(time.RFC3339, cutoff); err != nil {
				jsonError(w, "revise_verdicts_before must be RFC 3339 (e.g. 2026-09-19T14:00:00Z) or empty", http.StatusBadRequest)
				return
			}
		}
		cfg.Review.ReviseVerdictsBefore = cutoff
	}
	if body.ReviseRepos != nil {
		repos := make([]string, 0, len(*body.ReviseRepos))
		for _, repo := range *body.ReviseRepos {
			if repo = strings.TrimSpace(repo); repo != "" {
				repos = append(repos, repo)
			}
		}
		cfg.Review.ReviseRepos = repos
	}
	if body.RequireApproval != nil {
		cfg.Review.RequireApproval = *body.RequireApproval
	}
	if body.Shadow != nil {
		cfg.Review.Shadow = *body.Shadow
	}
	if body.TrustedApprovalSatisfies != nil {
		cfg.Review.TrustedApprovalSatisfies = *body.TrustedApprovalSatisfies
	}
	if body.FanOut != nil {
		cfg.Review.FanOut = *body.FanOut
	}
	if body.MaxParallelReviews != nil {
		cfg.Review.MaxParallelReviews = *body.MaxParallelReviews
	}
	if body.MaxPerspectives != nil {
		cfg.Review.MaxPerspectivesPerPR = *body.MaxPerspectives
	}
	if body.ReviewerAgents != nil {
		agents := make([]string, 0, len(*body.ReviewerAgents))
		for _, a := range *body.ReviewerAgents {
			if a = strings.TrimSpace(a); a != "" {
				agents = append(agents, a)
			}
		}
		cfg.Review.ReviewerAgents = agents
	}
	if body.FixerAgent != nil {
		cfg.Review.FixerAgent = strings.TrimSpace(*body.FixerAgent)
	}
	if body.FixerFallbackAgents != nil {
		cfg.Review.FixerFallbackAgents = (config.ReviewConfig{FixerFallbackAgents: *body.FixerFallbackAgents}).EffectiveFixerFallbackAgents()
	}
	if body.FixerFallbackAfterUndeliverable != nil {
		cfg.Review.FixerFallbackAfterUndeliverable = *body.FixerFallbackAfterUndeliverable
	}
	if body.AllAuthors != nil {
		cfg.Review.AllAuthors = *body.AllAuthors
	}
	// Stored as the explicit value sent, never cleared back to nil: once an
	// operator has decided either way, the upgrade migration in
	// config.MigrateReviewFixHumanPRs must not decide again for them.
	if body.FixHumanPRs != nil {
		enabled := *body.FixHumanPRs
		cfg.Review.FixHumanPRs = &enabled
	}
	if body.ContributorPRs != nil && body.ContributorPRs.BaseSync != nil {
		cfg.Review.ContributorPRs.BaseSync = *body.ContributorPRs.BaseSync
	}
	if body.OwnThreads != nil && body.OwnThreads.ResolveFixedBlocking != nil {
		cfg.Review.OwnThreads.ResolveFixedBlocking = *body.OwnThreads.ResolveFixedBlocking
	}
	if body.AcknowledgeNoFind != nil {
		cfg.Review.AcknowledgeNoFindings = *body.AcknowledgeNoFind
	}
	// Deliberately not validated against the repos' label sets: the hive
	// governs many repos and a label present in one may be absent in another,
	// so rejecting the name here would block a setting that is correct
	// elsewhere. An unusable name degrades to "no label applied" at review
	// time, where the review marker still carries the signal.
	if body.HumanDecisionLabel != nil {
		cfg.Review.HumanDecisionLabel = strings.TrimSpace(*body.HumanDecisionLabel)
	}
	if body.SelfDecisionPolicy != nil {
		policy := strings.ToLower(strings.TrimSpace(*body.SelfDecisionPolicy))
		switch policy {
		case "", config.ReviewSelfAuthoredDecisionResolve:
			cfg.Review.SelfAuthoredDecisionPolicy = ""
		case config.ReviewSelfAuthoredDecisionEscalate:
			cfg.Review.SelfAuthoredDecisionPolicy = policy
		default:
			jsonError(w, "self_authored_decision_policy must be resolve or escalate", http.StatusBadRequest)
			return
		}
	}
	if body.ConfidenceScore != nil {
		cfg.Review.ConfidenceScore = *body.ConfidenceScore
	}
	if body.VerdictLabels != nil {
		v := *body.VerdictLabels
		v.Reviewing = strings.TrimSpace(v.Reviewing)
		v.Approve = strings.TrimSpace(v.Approve)
		v.ChangesRequested = strings.TrimSpace(v.ChangesRequested)
		v.RequiresHuman = strings.TrimSpace(v.RequiresHuman)
		cfg.Review.VerdictLabels = v
	}
	if body.PriorityLabels != nil {
		cfg.Review.PriorityLabels = *body.PriorityLabels
	}
	if body.RequireLabels != nil {
		cfg.Review.RequireLabels = config.ReviewConfig{RequireLabels: *body.RequireLabels}.NormalizedRequireLabels()
	}
	if body.MaxReviewsPerHead != nil {
		cfg.Review.MaxReviewsPerHead = *body.MaxReviewsPerHead
	}
	if body.PostComments != nil {
		cfg.Review.PostComments = *body.PostComments
	}
	if body.EventDrivenMode != nil {
		cfg.Review.EventDriven = eventDriven
	}
	cfg.Review.EventDebounceS = dispatch.EventDebounceS
	cfg.Review.PendingTTL = dispatch.PendingTTL
	cfg.Review.ChecksMaxWait, cfg.Review.NoChecksWait = dispatch.ChecksMaxWait, dispatch.NoChecksWait
	cfg.Review.SpareCIPending = dispatch.SpareCIPending
	if body.MaxRedispatch != nil {
		cfg.Review.MaxRedispatch = *body.MaxRedispatch
	}
	if body.HeadMaxRetries != nil {
		cfg.Review.HeadMaxRetries = *body.HeadMaxRetries
	}
	if body.OutOfScopeBacklogDisabled != nil {
		cfg.Review.OutOfScopeBacklogDisabled = *body.OutOfScopeBacklogDisabled
	}
	if body.MaxOutOfScopeBacklogIssues != nil {
		cfg.Review.MaxOutOfScopeBacklogIssues = *body.MaxOutOfScopeBacklogIssues
	}
	// Repo names are trimmed but NOT validated against the watched set: a
	// hive's repo list changes underneath a dialog that was opened minutes
	// ago, and rejecting the write would lose the operator's other edits.
	// An unwatched name simply never matches at render time.
	if body.Recommendations != nil {
		rec := *body.Recommendations
		repos := make([]string, 0, len(rec.Repos))
		for _, repo := range rec.Repos {
			if repo = strings.TrimSpace(repo); repo != "" {
				repos = append(repos, repo)
			}
		}
		rec.Repos = repos
		if rec.MinReadyToOpen < 0 {
			rec.MinReadyToOpen = 0
		}
		// Labels has no control in the Features dialog, so the browser always
		// omits it. Replacing the struct wholesale would silently erase a
		// label list configured in hive.yaml the first time an operator
		// toggled this on; carry the existing value across instead.
		if rec.Labels == nil {
			rec.Labels = cfg.Review.Recommendations.Labels
		}
		cfg.Review.Recommendations = rec
	}
	if externalVerdicts != nil {
		cfg.Review.ExternalVerdicts = *externalVerdicts
	}

	cfg.Review.Severity = severity
	cfg.Review.Backlog = backlog
	cfg.Review.Reviewers.Autoscale = autoscaleCfg
	cfg.Review.Reviewers.Fleet = fleetCfg

	// Written into hive.yaml's review_bots block only; EffectiveReviewBots
	// lets it override the project file's threshold without copying the
	// project file's logins here. "" clears the override.
	if minPriority != nil {
		cfg.Classification.ReviewBots.MinPriority = *minPriority
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after review update", "error", err)
	}
	s.auditFromRequest(r, "config_review", auditDetail("section", "review"), "")
	// The GitHub client caches the revise allowlist and the perspective set at
	// boot; without this the file changes but the running relay keeps the old
	// values until the next restart, and the operator sees "updated" for a
	// setting that is not in effect.
	if s.deps.ReviewConfigApplied != nil {
		s.deps.ReviewConfigApplied(cfg.Review)
	}
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// reviewPerspectiveCountForLimits returns how many review perspectives the
// external verdict limits are checked against: the set this same PUT is
// writing when it carries one, otherwise the hive's effective set. An empty
// selection, incoming or stored, is not zero perspectives: the swarm reviews
// with the built-in set then (review.NewPerspectiveSet), so the count falls
// back to config.DefaultReviewPerspectiveCount the same way
// ReviewConfig.EffectivePerspectiveCount does. Otherwise a default hive could
// save reviewer_limit_per_hour: 2 and never fully review a PR again.
func reviewPerspectiveCountForLimits(cfg *config.Config, incoming *[]string) int {
	if incoming != nil {
		return config.ReviewConfig{Perspectives: *incoming}.EffectivePerspectiveCount()
	}
	if cfg == nil {
		return config.DefaultReviewPerspectiveCount
	}
	return cfg.Review.EffectivePerspectiveCount()
}

// normalizeExternalVerdictsBody validates a review.external_verdicts value
// with the config package's own rules and returns the trimmed, normalized
// copy to store. Login and role are lower-cased the way the loader and
// ExternalVerdictsConfig.Allowed compare them, so a grant stored as OctoCat or
// Reviewer remains editable and can still be switched off from the dashboard;
// rejecting the case instead would strand a hand-edited hive.yaml value behind
// a 400. Enabled with no grants is refused outright: it would admit nobody
// while looking like a grant.
func normalizeExternalVerdictsBody(in config.ExternalVerdictsConfig, perspectiveCount int) (config.ExternalVerdictsConfig, error) {
	out := config.ExternalVerdictsConfig{
		Enabled:              in.Enabled,
		ReviewerLimitPerHour: in.ReviewerLimitPerHour,
		PRLimitPerHour:       in.PRLimitPerHour,

		ReviewsPerRunnerPerHour: in.ReviewsPerRunnerPerHour,
		PRReviewsPerHour:        in.PRReviewsPerHour,
	}
	// The limits are validated whatever the switch says, so a typo is
	// reported when it is saved rather than when the route later refuses a
	// verdict for a reason that looks like the rate-limit failures it is
	// meant to prevent.
	if err := out.ValidateLimits(perspectiveCount); err != nil {
		return out, err
	}
	out.Grants = make([]config.ExternalVerdictGrant, 0, len(in.Grants))
	// Turning the switch off must always be possible from the dashboard, even
	// when the stored grants use shapes the stricter enabled-path checks below
	// would refuse (the YAML loader accepts more than they do). A disabled
	// block authorizes nothing, so it is normalized and stored without those
	// checks; the structural checks apply only to the enabled state they
	// govern.
	if !in.Enabled {
		for _, grant := range in.Grants {
			out.Grants = append(out.Grants, config.ExternalVerdictGrant{
				Login: strings.ToLower(strings.TrimSpace(grant.Login)),
				Role:  strings.ToLower(strings.TrimSpace(grant.Role)),
				Repos: trimmedExternalVerdictRepos(grant.Repos),
			})
		}
		return out, nil
	}
	if len(in.Grants) == 0 {
		return out, fmt.Errorf("review.external_verdicts.enabled is on but no grants are listed; an empty grant list admits nobody, so add a grant or turn the switch off")
	}
	seenLogin := map[string]int{}
	for i, grant := range in.Grants {
		login := strings.ToLower(strings.TrimSpace(grant.Login))
		if login == "" {
			return out, fmt.Errorf("review.external_verdicts.grants[%d].login is required", i)
		}
		// Allowed stops at the first grant for a login and refuses when the
		// repository is not on it, so a second grant for the same login is
		// dead at runtime. Refuse it by name instead of saving a grant the
		// route will ignore; the operator merges the repositories onto one.
		if first, dup := seenLogin[login]; dup {
			return out, fmt.Errorf("review.external_verdicts.grants[%d].login %q duplicates grants[%d]; a login may have only one grant, so put every repository on that grant", i, login, first)
		}
		seenLogin[login] = i
		role := strings.ToLower(strings.TrimSpace(grant.Role))
		if role != config.ExternalVerdictRoleReviewer {
			return out, fmt.Errorf("review.external_verdicts.grants[%d].role %q must be %q", i, grant.Role, config.ExternalVerdictRoleReviewer)
		}
		repos := trimmedExternalVerdictRepos(grant.Repos)
		if len(repos) == 0 {
			// A list that was sent but holds only blank entries is a
			// malformed list, not an omitted one: refuse it rather than
			// widen it to the managed set.
			if len(grant.Repos) > 0 {
				return out, fmt.Errorf("review.external_verdicts.grants[%d].repos holds only blank entries; name a scope (owner/name, owner/*, %q or %q) or omit repos to cover every repository this hive manages",
					i, config.ExternalVerdictScopeManagedRepos, config.ExternalVerdictScopeAllRepos)
			}
			// No repos: the grant covers every repository this hive manages
			// (hivecommons/hive#26099). It is stored as the explicit @managed
			// scope so the saved config says what it means and a reader of
			// the file does not have to know the default.
			repos = []string{config.ExternalVerdictScopeManagedRepos}
		}
		for j, repo := range repos {
			if !externalVerdictRepoShape(repo) {
				return out, fmt.Errorf("review.external_verdicts.grants[%d].repos[%d] %q must be owner/name, owner/*, %q or %q; omit repos to cover every repository this hive manages",
					i, j, repo, config.ExternalVerdictScopeManagedRepos, config.ExternalVerdictScopeAllRepos)
			}
		}
		out.Grants = append(out.Grants, config.ExternalVerdictGrant{Login: login, Role: role, Repos: repos})
	}
	// The loader's validators catch duplicate grants and anything else the
	// config package must agree on.
	if err := out.Validate(); err != nil {
		return out, err
	}
	return out, nil
}

// trimmedExternalVerdictRepos trims the repository names without changing
// their shape, so an off block saves whatever the loader accepted.
func trimmedExternalVerdictRepos(in []string) []string {
	out := make([]string, 0, len(in))
	for _, repo := range in {
		if repo = strings.TrimSpace(repo); repo != "" {
			out = append(out, repo)
		}
	}
	return out
}

// externalVerdictRepoShape reports whether repo is an accepted grant scope:
// owner/name, owner/*, @managed or *. It delegates to the config package's
// rule so the dashboard and the YAML loader accept exactly the same shapes and
// a value saved here is never one the loader (or the route) would refuse.
func externalVerdictRepoShape(repo string) bool {
	return config.ExternalVerdictRepoPatternValid(repo)
}

// perspectivesSourceError is a refusal from parsePerspectivesSourceBody.
type perspectivesSourceError struct {
	msg    string
	status int
}

// promptSourcesSettingsPath is where an owner approves a repo as a prompt
// and definition source.
const promptSourcesSettingsPath = "Settings, Security, Prompt sources"

// parsePerspectivesSourceBody validates the perspectives_source request value
// like an agent's definition_source: an object missing owner, repo or path
// counts as unset (a clear), and a set source must name a repo that
// GitHubPromptAllowed accepts (seed allowlist or owner approval). changed is
// false when the key was absent. The returned source is nil for a clear.
func (s *Server) parsePerspectivesSourceBody(raw json.RawMessage) (src *config.DefinitionSourceConfig, changed bool, perr *perspectivesSourceError) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var in struct {
		Owner string `json:"owner"`
		Repo  string `json:"repo"`
		Path  string `json:"path"`
		Ref   string `json:"ref"`
	}
	if string(raw) == "null" {
		return nil, true, nil
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, false, &perspectivesSourceError{"perspectives_source must be an object with owner, repo, path and optional ref, or null to unlink", http.StatusBadRequest}
	}
	ds := &config.DefinitionSourceConfig{
		Type:  "github",
		Owner: sanitizeString(in.Owner),
		Repo:  sanitizeString(in.Repo),
		Path:  strings.TrimLeft(sanitizeString(in.Path), "/"),
		Ref:   sanitizeString(in.Ref),
	}
	if !ds.IsSet() {
		return nil, true, nil
	}
	if !s.deps.Config.GitHubPromptAllowed(ds.Slug()) {
		return nil, false, &perspectivesSourceError{fmt.Sprintf(
			"perspectives_source: repo %q is not approved as a prompt source. An owner can approve it under %s, or add it to github_prompt_allowlist on the config volume",
			ds.Slug(), promptSourcesSettingsPath), http.StatusBadRequest}
	}
	return ds, true, nil
}
