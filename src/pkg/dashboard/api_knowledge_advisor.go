package dashboard

import (
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/retro"
)

// advisorSmallNBeads is the per-arm closed-bead count below which the
// rank-versus-holdout comparison is too thin to read as a result.
const advisorSmallNBeads = 30

const advisorSmallNCaveat = "Small sample: fewer than 30 closed beads in the deliver or holdout arm, so the means below are not evidence yet."

// advisorStarvedAfter is how long a decision window that holds a
// rate-limited call, no completion and nothing delivered must run before
// the summary reports the deliver arm as starved
// (hivecommons/hive#28619): a throttled hour must not read as starvation,
// but days of 429s with zero completions must not stay silent either.
const advisorStarvedAfter = 24 * time.Hour

// advisorDeliverStarved reports whether the deliver arm cannot fill because
// no decision in the window returned a completion or delivered anything
// while the endpoint has been answering 429: the window holds at least one
// rate-limited decision, and the first 429 is at least advisorStarvedAfter
// old. The returned timestamp is that first rate-limited decision, empty
// when not starved.
func advisorDeliverStarved(sum retro.AdvisorDecisionSummary, now time.Time) (bool, string) {
	if sum.ByVerdict[retro.AdvisorVerdictRateLimited] == 0 || sum.TokenSamples > 0 {
		return false, ""
	}
	if sum.ByOutcome["delivered"] > 0 || sum.ByOutcome["fallback-matcher"] > 0 {
		return false, ""
	}
	first, err := time.Parse(time.RFC3339, sum.FirstRateLimited)
	if err != nil || now.Sub(first) < advisorStarvedAfter {
		return false, ""
	}
	return true, sum.FirstRateLimited
}

// advisorDecisionSummarizer is the decision-log side of the summary source;
// *retro.AdvisorDecisionStore implements it.
type advisorDecisionSummarizer interface {
	Summarize(since time.Time) retro.AdvisorDecisionSummary
}

type knowledgeAdvisorSource struct {
	decisions advisorDecisionSummarizer
	// arms is retro.AdvisorAttribution.Report (or retro.Lane.AdvisorArmReport);
	// nil when no bead stores are wired.
	arms func() retro.AdvisorArmReport
}

// SetKnowledgeAdvisorSummary installs the sources behind
// GET /api/knowledge/advisor/summary. arms may be nil (no bead stores).
func (s *Server) SetKnowledgeAdvisorSummary(decisions advisorDecisionSummarizer, arms func() retro.AdvisorArmReport) {
	if decisions == nil && arms == nil {
		s.advisorSummary.Store(nil)
		return
	}
	s.advisorSummary.Store(&knowledgeAdvisorSource{decisions: decisions, arms: arms})
}

type advisorArmJSON struct {
	Arm                   string  `json:"arm"`
	Beads                 int     `json:"beads"`
	MeanFixAttempts       float64 `json:"mean_fix_attempts"`
	MeanCIFailureCount    float64 `json:"mean_ci_failure_count"`
	MeanKicksReceived     float64 `json:"mean_kicks_received"`
	MeanClaimToCloseHours float64 `json:"mean_claim_to_close_hours"`
	ClaimToCloseSamples   int     `json:"claim_to_close_samples"`
}

type advisorErrorReasonJSON struct {
	Class  string `json:"class"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

func toAdvisorArmJSON(a retro.ArmSummary) advisorArmJSON {
	return advisorArmJSON{Arm: a.Arm, Beads: a.Beads, MeanFixAttempts: a.MeanFixAttempts, MeanCIFailureCount: a.MeanCIFailureCount, MeanKicksReceived: a.MeanKicksReceived, MeanClaimToCloseHours: a.MeanClaimToCloseHours, ClaimToCloseSamples: a.ClaimToCloseSamples}
}

// handleKnowledgeAdvisorSummary serves GET /api/knowledge/advisor/summary: the
// read-only rank-versus-holdout comparison for the knowledge advisor
// (hivecommons/hive#18897). Counts and means only; it never returns a slug,
// ref, agent, kick id or any content. ?since=<RFC3339> narrows the decision
// counts and cost means; the per-arm bead means always cover every closed work
// bead (the attribution has no window). coverage says how many closed beads
// had no ref or no matching decision, so an empty arms list is distinguishable
// from no closed beads (hivecommons/hive#19577). deliver_starved flags a model
// endpoint that has been answering 429 for over a day with no completion and
// nothing delivered, so a deliver arm that cannot fill reads as a problem
// instead of silence (hivecommons/hive#28619).
func (s *Server) handleKnowledgeAdvisorSummary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if role := r.Header.Get("X-Hive-Role"); role != "" && !config.RoleAtLeast(role, config.RoleRead) {
		jsonError(w, "read access required", http.StatusForbidden)
		return
	}
	var since time.Time
	if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			jsonError(w, "since must be an RFC 3339 timestamp", http.StatusBadRequest)
			return
		}
		since = t
	}

	settings := map[string]interface{}{"enabled": false, "mode": config.AdvisorLLMModeOff}
	if s.deps != nil && s.deps.Config != nil {
		k := s.deps.Config.Knowledge
		a := k.AdvisorLLM
		mode := strings.TrimSpace(a.Mode)
		model := strings.TrimSpace(a.Model)
		if model == "" {
			model = strings.TrimSpace(s.deps.Config.Governor.LiteLLM.DefaultModel)
		}
		if !k.Advisor || mode == "" || model == "" {
			mode = config.AdvisorLLMModeOff
		}
		settings = map[string]interface{}{
			"enabled":                  k.Advisor,
			"mode":                     mode,
			"model":                    model,
			"holdout_percent":          a.HoldoutPercent,
			"max_calls_per_day":        orDefaultInt(a.MaxCallsPerDay, config.AdvisorLLMMaxCallsPerDayCap),
			"max_calls_per_agent_hour": orDefaultInt(a.MaxCallsPerAgentHour, config.AdvisorLLMMaxCallsPerAgentHourCap),
			"candidates":               orDefaultInt(a.Candidates, config.DefaultAdvisorLLMCandidates),
			"on_error":                 firstNonEmptyString(strings.TrimSpace(a.OnError), config.AdvisorLLMOnErrorSilence),
			// problem says why shadow/rank cannot make a model call (no
			// model, endpoint or key, or an unreadable key file); null when
			// it can. Config keys and paths only, never a key value.
			"problem": nilIfEmpty(s.deps.Config.KnowledgeAdvisorLLMProblem()),
		}
	}

	var sum retro.AdvisorDecisionSummary
	var report retro.AdvisorArmReport
	if src := s.advisorSummary.Load(); src != nil {
		if src.decisions != nil {
			sum = src.decisions.Summarize(since)
		}
		if src.arms != nil {
			report = src.arms()
		}
	}
	arms := report.Arms
	byMode, byArm, byOutcome := sum.ByMode, sum.ByArm, sum.ByOutcome
	if byMode == nil {
		byMode = map[string]int{}
	}
	if byArm == nil {
		byArm = map[string]int{}
	}
	if byOutcome == nil {
		byOutcome = map[string]int{}
	}
	byVerdict, byBudget, byErrorClass := sum.ByVerdict, sum.ByBudget, sum.ByErrorClass
	if byVerdict == nil {
		byVerdict = map[string]int{}
	}
	if byBudget == nil {
		byBudget = map[string]int{}
	}
	if byErrorClass == nil {
		byErrorClass = map[string]int{}
	}
	topReasons := make([]advisorErrorReasonJSON, 0, len(sum.TopErrorReasons))
	for _, e := range sum.TopErrorReasons {
		topReasons = append(topReasons, advisorErrorReasonJSON{Class: e.Class, Reason: e.Reason, Count: e.Count})
	}

	armRows := []advisorArmJSON{}
	var mixed, none *advisorArmJSON
	deliverBeads, holdoutBeads := 0, 0
	for _, a := range arms {
		row := toAdvisorArmJSON(a)
		switch a.Arm {
		case retro.AdvisorArmMixed:
			mixed = &row
		case retro.AdvisorArmNone:
			none = &row
		default:
			armRows = append(armRows, row)
			if a.Arm == retro.AdvisorArmDeliver {
				deliverBeads = a.Beads
			}
			if a.Arm == retro.AdvisorArmHoldout {
				holdoutBeads = a.Beads
			}
		}
	}
	smallN := deliverBeads < advisorSmallNBeads || holdoutBeads < advisorSmallNBeads
	starved, starvedSince := advisorDeliverStarved(sum, time.Now())

	window := map[string]interface{}{
		"since":           nil,
		"first_decision":  nilIfEmpty(sum.FirstDecision),
		"last_decision":   nilIfEmpty(sum.LastDecision),
		"rank_mode_start": nilIfEmpty(sum.RankModeStart),
		"decisions":       sum.Total,
	}
	if !since.IsZero() {
		window["since"] = since.UTC().Format(time.RFC3339)
	}
	resp := map[string]interface{}{
		"window":   window,
		"settings": settings,
		"counts": map[string]interface{}{
			"by_mode": byMode, "by_arm": byArm, "by_outcome": byOutcome,
			"by_verdict": byVerdict, "by_budget": byBudget,
		},
		// errors: why model calls got no answer, by class and the most
		// frequent redacted reasons (HTTP status, provider error code,
		// scrubbed message), across both arms.
		"errors": map[string]interface{}{
			"by_class":    byErrorClass,
			"top_reasons": topReasons,
		},
		"arms":       armRows,
		"mixed":      mixed,
		"none":       none,
		"arms_scope": "all closed work beads, advisory beads excluded (not narrowed by since)",
		"coverage": map[string]interface{}{
			"closed_beads":   report.Coverage.ClosedBeads,
			"with_closed_pr": report.Coverage.WithClosedPR,
			"no_ref":         report.Coverage.NoRef,
			"no_decision":    report.Coverage.NoDecision,
		},
		"cost": map[string]interface{}{
			"latency_samples":        sum.LatencySamples,
			"mean_latency_ms":        sum.MeanLatencyMS,
			"token_samples":          sum.TokenSamples,
			"mean_prompt_tokens":     sum.MeanPromptTokens,
			"mean_completion_tokens": sum.MeanCompletionTokens,
		},
		"small_n":       smallN,
		"small_n_beads": advisorSmallNBeads,
		// deliver_starved: the model endpoint has been answering 429 for at
		// least 24 hours, no decision returned a completion and nothing was
		// delivered, so the deliver arm cannot fill and the comparison cannot
		// reach a verdict; starved_since is the first rate-limited decision
		// in the window (#28619).
		"deliver_starved": starved,
		"starved_since":   nilIfEmpty(starvedSince),
		"caveat":          "",
	}
	if smallN {
		resp["caveat"] = advisorSmallNCaveat
	}
	jsonResponse(w, resp)
}

func orDefaultInt(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func nilIfEmpty(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}
