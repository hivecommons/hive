package dashboard

import (
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forgestate"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/tracing"
)

// metricsEnabled reports whether the /metrics Prometheus endpoint is turned on.
// Off by default (the endpoint exposes cost data unauthenticated); an operator
// opts in with HIVE_METRICS_ENABLED=1|true|yes so a scraper on the pod network
// can collect it.
func metricsEnabled() bool {
	return tracing.MetricsEnabled(os.Getenv)
}

// metricsToken returns the bearer token that guards /metrics. When set
// (HIVE_METRICS_TOKEN), the endpoint requires "Authorization: Bearer <token>";
// point Prometheus at it via bearer_token. The token is REQUIRED whenever
// metrics are enabled: with HIVE_METRICS_ENABLED set but no token configured,
// handleMetrics fails closed (403) instead of serving the cost/agent series to
// anyone on the pod network (#3785).
func metricsToken() string {
	return tracing.MetricsToken(os.Getenv)
}

// Prometheus text-exposition endpoint for hive's ESTIMATED LLM cost.
//
// This is deliberately dependency-free (no prometheus/client_golang): it writes
// the stable text exposition format directly, reusing estimatedCost() so the
// numbers are identical to the dashboard's Cost card and GET /api/cost.
//
// The whole surface is an ESTIMATE (token counts × list price) — the metric
// names carry `estimated` and the HELP text says so, so a downstream FinOps
// tool (e.g. OpenCost's FOCUS custom-cost plugin) never mistakes it for billed
// spend. Values are all-time cumulative counters; scrapers derive rates via
// increase()/rate() the usual way.
//
// Exposed series (labels: hive_id, plus model or agent):
//
//	hive_estimated_cost_usd{hive_id,model}          — per-model cumulative $
//	hive_estimated_cost_usd_by_agent{hive_id,agent} — per-agent cumulative $
//	hive_estimated_cost_usd_total{hive_id}          — grand total $
//	hive_model_input_tokens_total{hive_id,model}    — per-model input tokens
//	hive_model_output_tokens_total{hive_id,model}   — per-model output tokens
//	hive_prs_by_model_total{hive_id,model,outcome}  — attributed PR outcomes
//	hive_pr_rework_by_model{hive_id,model,metric}   — all-time rework evidence for merged attributed PRs
//	hive_reviews_by_model_pair_total{hive_id,author_model,review_model,verdict} — review verdicts by author/reviewer model pair
//	hive_review_outcome_prs{hive_id,reviewed,outcome} — 30d PRs by reviewed cohort and outcome (review effectiveness)
//	hive_review_outcome_median_hours_to_merge{hive_id,reviewed} — 30d median first-seen→merged hours per cohort
//	hive_pr_followup_resumed_total{hive_id}                — PR follow-ups resumed into the authoring session
//	hive_pr_followup_fallback_total{hive_id,reason}        — PR follow-ups sent to the fresh-dispatch path
//	hive_pr_followup_skipped_total{hive_id,reason}         — PRs entering a skipped state (draft, fork, escalated)
//	hive_pr_followup_deferred_total{hive_id}               — routing attempts deferred on a busy session
//	hive_pr_followup_handoffs_total{hive_id,state}         — human-feedback handoffs queued / delivered
//	hive_trajectory_reviews_total{hive_id,decision}        — trajectory lane decisions: reviewed / skipped
//	hive_trajectory_skipped_total{hive_id,reason}          — trajectory reviews skipped, by reason
//	hive_trajectory_ran_total{hive_id,reason}              — trajectory reviews that ran, by reason
//	hive_trajectory_no_verdict_total{hive_id,reason}       — trajectory reviews that ran but gave no verdict
//	hive_pr_followup_pointers_pruned_total{hive_id,reason} — pointers deleted by the sweep
//	hive_stage_derivations_total{hive_id,kind,stage}       — central stage engine derivations (ADR-0025)
//	hive_stage_transition_anomaly_total{hive_id,kind,from,to}    — transitions the admission table rejected
//	hive_stage_writer_writes_total{hive_id,kind,op}        — label writes by the single StageWriter
//	hive_stage_duplicate_pills_healed_total{hive_id,kind}  — duplicate stage pills the writer removed
//	hive_fixer_authority_disagreements_total{hive_id,caller,answer,source} — whoIsFixing against each caller's own check (#28120)
//	hive_github_comments_total{hive_id,op}                — hive comments created / edited / suppressed
//	hive_github_notification_<metric>_total{hive_id,producer,class} — github.notifications.shadow counters
//	hive_github_notification_active_items{hive_id}         — items with a notification-capable write in 24h (shadow)
//	hive_stacked_dispatch_total{hive_id,repo,mode}         — dependent issues promoted to a stacked dispatch (#22849)
//	hive_stack_refresh_heads_total{hive_id,repo,mode}      — hive-initiated update-branch refresh heads (#22849)
//	hive_notification_delivery_total{hive_id,path,backend,outcome} — chat/notify deliveries by outcome (#26056)
//	hive_notification_last_success_timestamp_seconds{hive_id,path,backend,direction} — last good send/poll
//	hive_notification_auth_rejected{hive_id,path,backend}  — 1 while the bot token/permissions are rejected
//	hive_sse_subscribers{hive_id}                          — live contribute SSE subscribers (#26075)
//	hive_sse_events_dropped_total{hive_id}                 — contribute SSE events discarded for full buffers (#26075)
//	hive_sse_streams_ended_total{hive_id,reason}           — contribute SSE streams ended, by close reason (#26075)
//	hive_admin_mcp_tool_calls_total{hive_id,tool,outcome}  — admin MCP tools/call answered by the HTTP endpoint (#26057)
//	hive_meetings_companion_turn_hints_total{hive_id,channel,outcome} — companion smart-turn hints answered, per channel and outcome (#29257)
//	hive_dashboard_requests_total{hive_id,method,route,status_class} — dashboard requests (#28204)
//	hive_dashboard_request_duration_seconds{hive_id,method,route,status_class} — dashboard request latency histogram (#28204)
//	hive_forgestate_<series> — forgestate cache counters and gauges (#28531): drift{repo}, stale{repo},
//	  reconcile_total{repo,result}, webhook_patch_total{repo,result}, writethrough_total{repo,op},
//	  readthrough_total{repo,result}, budget_denied_total{bucket}; none until forgestate records its first sample
//
// The hive_pr_followup_* series (#9583) appear only once the PR follow-up
// resume feature has written its counter file.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	// Mandatory bearer auth (#3399, hardened in #3785): the cost/agent series
	// are business-sensitive, so /metrics FAILS CLOSED when metrics are enabled
	// without a token — enabling HIVE_METRICS_ENABLED alone no longer exposes
	// the data unauthenticated. Operators must also set HIVE_METRICS_TOKEN and
	// configure the scraper's bearer_token to match.
	if !tracing.AuthorizeMetrics(w, r, metricsToken()) {
		return
	}

	est := s.estimatedCost()

	hiveID := ""
	if s.deps != nil && s.deps.Config != nil {
		hiveID = s.deps.Config.HiveID
	}

	var b strings.Builder

	writeHeader := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}

	// Grand total.
	writeHeader("hive_estimated_cost_usd_total",
		"All-time cumulative ESTIMATED cost in USD (token counts x list price; not a bill).", "counter")
	fmt.Fprintf(&b, "hive_estimated_cost_usd_total{hive_id=%s} %g\n", promQuote(hiveID), est.TotalUSD)
	if est.CoinLabel != "" {
		writeHeader("hive_backend_coins_total",
			"All-time cumulative backend coin usage from configured operator conversion.", "counter")
		fmt.Fprintf(&b, "hive_backend_coins_total{hive_id=%s,backend=%s,label=%s} %g\n",
			promQuote(hiveID), promQuote("bob"), promQuote(est.CoinLabel), est.Coins)
	}

	// Per-model cost.
	writeHeader("hive_estimated_cost_usd",
		"All-time cumulative ESTIMATED cost in USD per model (token counts x list price; not a bill).", "counter")
	for _, m := range sortedByName(est.ByModel) {
		fmt.Fprintf(&b, "hive_estimated_cost_usd{hive_id=%s,model=%s,source=%s} %g\n",
			promQuote(hiveID), promQuote(m.Name), promQuote(m.Source), m.USD)
	}

	// Per-agent cost.
	writeHeader("hive_estimated_cost_usd_by_agent",
		"All-time cumulative ESTIMATED cost in USD per agent (token counts x list price; not a bill).", "counter")
	for _, a := range sortedByName(est.ByAgent) {
		fmt.Fprintf(&b, "hive_estimated_cost_usd_by_agent{hive_id=%s,agent=%s} %g\n",
			promQuote(hiveID), promQuote(a.Name), a.USD)
	}

	// Per-model token counters (the price-independent basis of the estimate).
	writeHeader("hive_model_input_tokens_total",
		"All-time cumulative input tokens per model.", "counter")
	for _, m := range sortedByName(est.ByModel) {
		fmt.Fprintf(&b, "hive_model_input_tokens_total{hive_id=%s,model=%s} %d\n", promQuote(hiveID), promQuote(m.Name), m.Input)
	}
	writeHeader("hive_model_output_tokens_total",
		"All-time cumulative output tokens per model.", "counter")
	for _, m := range sortedByName(est.ByModel) {
		fmt.Fprintf(&b, "hive_model_output_tokens_total{hive_id=%s,model=%s} %d\n", promQuote(hiveID), promQuote(m.Name), m.Output)
	}
	writeHeader("hive_prs_by_model_total",
		"All-time cumulative agent-authored pull requests per model and outcome.", "counter")
	for _, s := range s.prometheusPRModelSeries() {
		fmt.Fprintf(&b, "hive_prs_by_model_total{hive_id=%s,model=%s,outcome=%s} %d\n", promQuote(hiveID), promQuote(s.Model), promQuote(s.Outcome), s.Count)
	}
	writeHeader("hive_pr_rework_by_model",
		"All-time aggregate rework evidence for merged agent-authored pull requests per model.", "gauge")
	for _, s := range s.prometheusPRReworkSeries() {
		fmt.Fprintf(&b, "hive_pr_rework_by_model{hive_id=%s,model=%s,metric=%s} %g\n", promQuote(hiveID), promQuote(s.Model), promQuote(s.Metric), s.Value)
	}
	writeHeader("hive_reviews_by_model_pair_total",
		"All-time cumulative review verdicts by author model, review model, and verdict.", "counter")
	for _, s := range prometheusReviewModelPairSeries() {
		fmt.Fprintf(&b, "hive_reviews_by_model_pair_total{hive_id=%s,author_model=%s,review_model=%s,verdict=%s} %d\n", promQuote(hiveID), promQuote(s.AuthorModel), promQuote(s.ReviewModel), promQuote(s.Verdict), s.Count)
	}

	outcomeCounts, outcomeMedians := prometheusReviewOutcomeSeries(time.Now())
	if len(outcomeCounts) > 0 {
		writeHeader("hive_review_outcome_prs",
			"PRs first seen in the last 30 days by whether the hive reviewed them before their outcome, and that outcome.", "gauge")
		for _, s := range outcomeCounts {
			fmt.Fprintf(&b, "hive_review_outcome_prs{hive_id=%s,reviewed=%s,outcome=%s} %d\n", promQuote(hiveID), promQuote(s.Cohort), promQuote(s.Outcome), s.Count)
		}
		writeHeader("hive_review_outcome_median_hours_to_merge",
			"Median hours from first seen to merged over the last 30 days, per cohort.", "gauge")
		for _, s := range outcomeMedians {
			fmt.Fprintf(&b, "hive_review_outcome_median_hours_to_merge{hive_id=%s,reviewed=%s} %.2f\n", promQuote(hiveID), promQuote(s.Cohort), s.Median)
		}
	}

	if verifier, err := s.reviewEvidenceVerifier(); err == nil {
		writeIssueReopenMetrics(&b, hiveID, verifier)
	}
	writePRFollowUpMetrics(&b, hiveID, writeHeader)
	writeTrajectoryMetrics(&b, hiveID, writeHeader)
	writeStageEngineMetrics(&b, hiveID, writeHeader, stageengine.DefaultCounters())
	writeForgeStateMetrics(&b, hiveID, writeHeader, forgestate.DefaultCounters())
	fixerDiffs, _ := s.fixerDiffs.snapshot()
	writeFixerAuthorityMetrics(&b, hiveID, writeHeader, fixerDiffs)
	var stackCfg *config.Config
	if s.deps != nil {
		stackCfg = s.deps.Config
	}
	writeStackedMetrics(&b, hiveID, writeHeader, ghpkg.DefaultStackCounters(), stackCfg)
	writeDeliveryHealthMetrics(&b, hiveID, writeHeader, currentDeliveryHealth())
	writeAdminMCPMetrics(&b, hiveID, writeHeader, adminmcp.DefaultCallCounters())
	writeCompanionTurnMetrics(&b, hiveID, writeHeader, globalCompanionTurnCounters().snapshot())
	if s.deps != nil && s.deps.GHClient != nil {
		writeGitHubNotificationMetrics(&b, hiveID, writeHeader, githubNotificationSnapshotFrom(s.deps.GHClient))
	}
	writeSSEMetrics(&b, hiveID, writeHeader, s.contributeHub)
	if err := tracing.WritePrometheus(r.Context(), &b, hiveID); err != nil && s.logger != nil {
		// The other series are still good; serve them.
		s.logger.Warn("metrics: request metrics unavailable", "error", err)
	}

	w.Header().Set("Content-Type", tracing.PrometheusContentType)
	_, _ = w.Write([]byte(b.String()))
}

type prModelPrometheusSeries struct {
	Model   string
	Outcome string
	Count   int
}

type prModelReworkPrometheusSeries struct {
	Model  string
	Metric string
	Value  float64
}

func (s *Server) prometheusPRModelSeries() []prModelPrometheusSeries {
	actionable := s.lastActionableForPRModels()
	resp := aggregateGovernorPRModels(actionable.PRs.Attributed, governorPRModelsWindowAll, time.Now())
	var out []prModelPrometheusSeries
	for _, b := range resp.Buckets {
		out = append(out,
			prModelPrometheusSeries{Model: b.Model, Outcome: "merged", Count: b.Merged},
			prModelPrometheusSeries{Model: b.Model, Outcome: "open", Count: b.Open},
			prModelPrometheusSeries{Model: b.Model, Outcome: "closed_unmerged", Count: b.ClosedUnmerged},
		)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Outcome < out[j].Outcome
	})
	return out
}

func (s *Server) prometheusPRReworkSeries() []prModelReworkPrometheusSeries {
	actionable := s.lastActionableForPRModels()
	resp := aggregateGovernorPRModels(actionable.PRs.Attributed, governorPRModelsWindowAll, time.Now())
	var out []prModelReworkPrometheusSeries
	for _, b := range resp.Buckets {
		r := b.Rework
		out = append(out,
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "merged_sample_prs", Value: float64(r.SamplePRs)},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "first_pass_merged", Value: float64(r.FirstPassMerged)},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "first_pass_merge_rate", Value: r.FirstPassMergeRate},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "avg_review_rounds", Value: r.AvgReviewRounds},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "avg_fix_attempts", Value: r.AvgFixAttempts},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "avg_follow_up_commits", Value: r.AvgFollowUpCommits},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "human_change_requests", Value: float64(r.HumanChangeRequests)},
			prModelReworkPrometheusSeries{Model: b.Model, Metric: "median_time_to_merge_minutes", Value: float64(r.MedianTimeToMergeMin)},
		)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Metric < out[j].Metric
	})
	return out
}

type reviewModelPairPrometheusSeries struct {
	AuthorModel string
	ReviewModel string
	Verdict     string
	Count       int
}

func prometheusReviewModelPairSeries() []reviewModelPairPrometheusSeries {
	art, err := review.LoadArtifact("")
	if err != nil {
		return nil
	}
	counts := map[string]int{}
	for _, item := range art.Items {
		author := strings.TrimSpace(item.AuthorModel)
		reviewer := strings.TrimSpace(item.ReviewModel)
		if author == "" || reviewer == "" || reviewer == modelfamily.Unknown {
			continue
		}
		verdict := strings.TrimSpace(string(item.Verdict))
		key := author + "\x00" + reviewer + "\x00" + verdict
		counts[key]++
	}
	out := make([]reviewModelPairPrometheusSeries, 0, len(counts))
	for key, count := range counts {
		parts := strings.Split(key, "\x00")
		out = append(out, reviewModelPairPrometheusSeries{AuthorModel: parts[0], ReviewModel: parts[1], Verdict: parts[2], Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AuthorModel != out[j].AuthorModel {
			return out[i].AuthorModel < out[j].AuthorModel
		}
		if out[i].ReviewModel != out[j].ReviewModel {
			return out[i].ReviewModel < out[j].ReviewModel
		}
		return out[i].Verdict < out[j].Verdict
	})
	return out
}

// sortedByName returns the entries sorted by Name so the exposition output is
// stable across scrapes (Prometheus doesn't require order, but stable output
// makes diffs and tests deterministic).
func sortedByName(in []costModelEntry) []costModelEntry {
	out := make([]costModelEntry, len(in))
	copy(out, in)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// promQuote renders a Prometheus text-format label value. The format only
// defines the escapes \\, \" and \n; Go's %q emits others (\x00, \u2028, \t)
// that make the scraper reject the entire payload, so one odd model or agent
// name would blank every series.
func promQuote(v string) string {
	v = strings.ToValidUTF8(v, "\uFFFD")
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(v) + `"`
}
