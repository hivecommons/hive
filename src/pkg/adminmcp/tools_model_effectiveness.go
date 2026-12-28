package adminmcp

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// pr_models_read, contributor_model_stats_read and effective_models_read read
// model effectiveness, which the dashboard shows and the MCP could not:
// Governor → "PRs by model" (GET /api/governor/pr-models), the contributor run
// stats by model (GET /api/contribute/run-stats/models) and the Operations
// page's "Most effective models" table (GET /api/contribute/effective-models),
// the only view that splits hive-agent PRs from contributor PRs and says how
// much history the numbers cover. spend_read gives cost by model but not
// outcomes, and contributors_list gives per-contributor totals with no window
// or merge outcome.
//
// The endpoints quietly fall back to their default window or filter on a value
// they do not know, so the tools check window, days and filter first and
// refuse a bad value with its reason rather than answer for a window the
// caller did not ask for.

const (
	ToolPRModelsRead              = "pr_models_read"
	ToolContributorModelStatsRead = "contributor_model_stats_read"
	ToolEffectiveModelsRead       = "effective_models_read"
	ToolContributorOutcomesRead   = "contributor_outcomes_read"

	prModelsPath              = "/api/governor/pr-models"
	contributorModelStatsPath = "/api/contribute/run-stats/models"
	effectiveModelsPath       = "/api/contribute/effective-models"
	contributorOutcomesPath   = "/api/contribute/contributor-outcomes"

	defaultPRModelsWindow            = "7d"
	defaultContributorModelStatsDays = 7
	maxContributorModelStatsDays     = 365
	defaultEffectiveModelsFilter     = "all"
)

// prModelsWindows are the windows GET /api/governor/pr-models knows, the same
// three the Governor card's 7d / 30d / all pills ask for. GET
// /api/contribute/effective-models knows the same three.
var prModelsWindows = []string{"7d", "30d", "all"}

// prModelsViews are pr_models_read's views: the detailed card payload, or
// the verdict summary (#22628) the card shows by default.
const (
	prModelsViewDetailed = "detailed"
	prModelsViewSummary  = "summary"
)

var prModelsViews = []string{prModelsViewDetailed, prModelsViewSummary}

// effectiveModelsFilters are the filters GET /api/contribute/effective-models
// knows, the Operations panel's All work / Hive agents / Contributor relays
// chips.
var effectiveModelsFilters = []string{"all", "hive", "contributor"}

const prModelsReadDescription = "Read Governor → \"PRs by model\" through GET /api/governor/pr-models, the endpoint the dashboard card reads. window is 7d (default), 30d or all. Returns window, min_merged_prs, total, unknown, and buckets: one per canonical model with prs, merged, closed_unmerged, open, rework (first-pass merge rate, review rounds, fix attempts, follow-up commits, median time to merge), effectiveness (rank, eligible, score, runs, verified-PR run rate, failure rate, nothing-to-ship rate, the no-PR run split and rework_runs, rework_pushed_runs, rework_no_push_runs) and per-agent counts (agents); buckets are the model-only rollup (model_rollup: \"model_only\"), mixing every run configuration of a model, and each bucket's configurations splits its PRs by run configuration (config_id, a readable configuration line naming backend, executor, prewalk planner and advisor with each effort, mode solo/prewalk/advisor/prewalk+advisor/unreported (the relay did not report prewalk/advisor)/unknown, legacy, counts, rework and effectiveness joined to runs of that configuration only). Also most_reworked (up to ten PRs) and fixer_queue. view=summary returns instead the verdict summary the card shows by default (#22628): rule, baseline, baseline_first_pass, baseline_interval, baseline_first_pass_interval, baseline_counts (the pooled counts behind the baseline; a run factor resting on fewer than min_rate_denominator runs is left out, #24701), baseline_unavailable (the baseline low bound is 0, so no row is good), min_merged_prs, columns (the summary numbers with data in the window), counts per verdict, and rows, one per canonical model whatever harness, effort or setup produced it (every unknown or placeholder model is one \"model not recorded\" line), each with breakdown (its run configurations with prs, merged_prs and merge_rate, unranked), grouped good, mixed, poor, not_enough_data, each with verdict_why (the rule that decided the verdict: code good, mixed_overlap, mixed_concentrated, poor, not_enough_data or baseline_unavailable, codes, a plain-language text, the data behind it and the numbers compared, #24950), reason (a summary of its numbers), prs, merged_prs, decided_prs, merge_rate, first_pass_rate, median_time_to_merge_minutes, cost_per_merged_pr_usd when known, runs, score_interval, baseline_interval (the row's own baseline: the other models' PRs in the repos it worked in, weighted by its share of PRs in each, under baseline_scope repo) and contributors, top_contributor_share and concentrated (a row resting on one contributor, or mostly on one, says so in its reason and is never good); contributor_comparison puts side by side the models of each contributor who used more than one, numbered, never named; it depends on the window only, and matches the dashboard and Operations → Most effective models exactly. limit caps the buckets rows and offset skips rows; a capped answer says so in _admin_mcp and gives next_offset. No cost: use spend_read for spend by model. Run stats here join contributor runs to every PR of a model; effective_models_read splits hive-agent PRs from contributor PRs. Read-only."

const prModelsSourceDescription = " filter and agent narrow both views, the verdict summary included: filter=hive counts only PRs the hive's own agents opened (per the hive's own record of them) and adds agents, and agent=<name> keeps one of them."

const contributorModelStatsReadDescription = "Read the contributor run stats by model through GET /api/contribute/run-stats/models: per model, runs, verified_pr_share (runs that ended in a verified PR) and failure_rate, over window_days. models is the model-only rollup (model_rollup: \"model_only\"); configurations splits the same runs by run configuration, each run in one row, with config_id, a readable configuration line, mode, legacy, run_config and role_usage (per role: used, not_observed, off, unknown). Records without configuration metadata are legacy/unknown, never solo. days is 0-365 (default 7); 0 reads every recorded run. Rows are sorted by model name. limit caps the models rows and offset skips rows; a capped answer says so in _admin_mcp and gives next_offset. Read-only."

const effectiveModelsReadDescription = "Read the Operations page's \"Most effective models\" table through GET /api/contribute/effective-models, the endpoint the panel reads. window is 7d (default), 30d or all. filter is all (default), hive (PRs the hive's own agents opened; these have no contributor runs, so run columns are empty) or contributor (only PRs a verified contributor run produced, with those runs). Returns window, filter, min_merged_prs, ranked (models with at least min_merged_prs merged PRs, best score first, with effectiveness_rank), insufficient (the rest) and coverage (closed_pr_lookback_days, closed_prs_partial, closed_prs_since, runs_since, runs_partial: how much history the window really covers; closed_prs_since is when the hive's stored PR history starts). Each row has model, backends, sources, runtime, score, prs, merged_prs, first-pass merges and rate, average review rounds and fix attempts, runs, verified-PR, failed and nothing-to-ship run counts and rates (nothing-to-ship counts the runs that gave up and the wrong_base runs, which wrong_base_runs also reports; no_work_needed_runs, needs_decision_runs and blocked_runs are reported apart and not charged), and rework (fix-pr) run counts: rework_runs, rework_pushed_runs and rework_no_push_runs (rework runs are not in runs; rework_no_push_runs counts only runs that missed a fix: they pushed nothing and the next rework run of the same PR pushed a fix within 24 hours; its share of rework_pushed_runs plus rework_no_push_runs scales the score by its own factor, once the two add up to 10). Those rows are the model-only rollup (model_rollup: \"model_only\"); configurations.ranked and configurations.insufficient rank run configurations on their own with the same score and sample rule, each row adding config_id, a readable configuration line, mode, legacy, executor, prewalk and advisor. ranked is returned whole; limit caps the insufficient rows and offset skips rows of it. Read-only."

const contributorOutcomesReadDescription = "Read the Operations page's \"Contributor PR outcomes\" table through GET /api/contribute/contributor-outcomes. window is 7d (default), 30d or all. Returns window, total_prs, outside_queue_prs, outside_queue_share, coverage and contributors: one row per contributor with prs, merged, closed_unmerged, open, outside_queue_prs, outside_queue_share, setups (\"in queue\" and/or \"outside the queue\"), revert_eligible_14d, reverted_14d and revert_rate_14d computed with the same 14-day revert window as effective_models_read. limit caps the contributors rows and offset skips rows; a capped answer says so in _admin_mcp and gives next_offset. Read-only."

// ModelEffectivenessTool reports whether tool is one of the model
// effectiveness reads.
func ModelEffectivenessTool(tool string) bool {
	return tool == ToolPRModelsRead || tool == ToolContributorModelStatsRead || tool == ToolEffectiveModelsRead || tool == ToolContributorOutcomesRead
}

// ModelEffectivenessReadPath is the one GET a model effectiveness tool makes,
// with its window checked. A window, days, filter or offset value the
// endpoint or the tool does not know is refused with its reason, before any
// request is made.
func ModelEffectivenessReadPath(tool string, args map[string]any) (string, error) {
	if _, err := OffsetFromArgs(args); err != nil {
		return "", err
	}
	switch tool {
	case ToolPRModelsRead:
		window, err := prModelsWindowArg(args)
		if err != nil {
			return "", err
		}
		view, err := prModelsViewArg(args)
		if err != nil {
			return "", err
		}
		source, err := modelsSourceQuery(args)
		if err != nil {
			return "", err
		}
		if view == prModelsViewSummary {
			return prModelsPath + "?window=" + window + source + "&view=" + prModelsViewSummary, nil
		}
		return prModelsPath + "?window=" + window + source + modelEffectivenessFilterQuery(args), nil
	case ToolContributorModelStatsRead:
		days, err := contributorModelStatsDaysArg(args)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s?days=%d", contributorModelStatsPath, days), nil
	case ToolEffectiveModelsRead:
		window, err := prModelsWindowArg(args)
		if err != nil {
			return "", err
		}
		filter, err := effectiveModelsFilterArg(args)
		if err != nil {
			return "", err
		}
		agent, err := modelsAgentQuery(args, filter)
		if err != nil {
			return "", err
		}
		return effectiveModelsPath + "?window=" + window + "&filter=" + filter + agent + modelEffectivenessFilterQuery(args), nil
	case ToolContributorOutcomesRead:
		window, err := prModelsWindowArg(args)
		if err != nil {
			return "", err
		}
		return contributorOutcomesPath + "?window=" + window, nil
	}
	return "", fmt.Errorf("%s is not a model effectiveness tool", tool)
}

func prModelsWindowArg(args map[string]any) (string, error) {
	raw, ok := args["window"]
	if !ok || raw == nil {
		return defaultPRModelsWindow, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("window must be one of %s, got %v", strings.Join(prModelsWindows, ", "), raw)
	}
	window := strings.ToLower(strings.TrimSpace(s))
	if window == "" {
		return defaultPRModelsWindow, nil
	}
	for _, w := range prModelsWindows {
		if window == w {
			return window, nil
		}
	}
	return "", fmt.Errorf("window must be one of %s, got %q", strings.Join(prModelsWindows, ", "), s)
}

// prModelsViewArg is pr_models_read's view: detailed (default, the full
// card payload) or summary, the verdict summary the card shows by default
// (#22628).
func prModelsViewArg(args map[string]any) (string, error) {
	raw, ok := args["view"]
	if !ok || raw == nil {
		return prModelsViewDetailed, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("view must be one of %s, got %v", strings.Join(prModelsViews, ", "), raw)
	}
	view := strings.ToLower(strings.TrimSpace(s))
	if view == "" {
		return prModelsViewDetailed, nil
	}
	for _, v := range prModelsViews {
		if view == v {
			return view, nil
		}
	}
	return "", fmt.Errorf("view must be one of %s, got %q", strings.Join(prModelsViews, ", "), s)
}

func effectiveModelsFilterArg(args map[string]any) (string, error) {
	raw, ok := args["filter"]
	if !ok || raw == nil {
		return defaultEffectiveModelsFilter, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("filter must be one of %s, got %v", strings.Join(effectiveModelsFilters, ", "), raw)
	}
	filter := strings.ToLower(strings.TrimSpace(s))
	if filter == "" {
		return defaultEffectiveModelsFilter, nil
	}
	for _, f := range effectiveModelsFilters {
		if filter == f {
			return filter, nil
		}
	}
	return "", fmt.Errorf("filter must be one of %s, got %q", strings.Join(effectiveModelsFilters, ", "), s)
}

// modelsSourceQuery is pr_models_read's filter and agent; "all" adds nothing.
func modelsSourceQuery(args map[string]any) (string, error) {
	filter, err := effectiveModelsFilterArg(args)
	if err != nil {
		return "", err
	}
	agent, err := modelsAgentQuery(args, filter)
	if err != nil || filter == defaultEffectiveModelsFilter {
		return "", err
	}
	return "&filter=" + filter + agent, nil
}

// modelsAgentQuery is the agent argument, which needs filter=hive.
func modelsAgentQuery(args map[string]any, filter string) (string, error) {
	raw, ok := args["agent"]
	if !ok || raw == nil {
		return "", nil
	}
	agent, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("agent must be an agent name, got %v", raw)
	}
	if agent = strings.TrimSpace(agent); agent == "" {
		return "", nil
	}
	if filter != "hive" {
		return "", fmt.Errorf("agent needs filter=hive, got filter=%s", filter)
	}
	return "&agent=" + url.QueryEscape(agent), nil
}

func contributorModelStatsDaysArg(args map[string]any) (int, error) {
	bad := func(v any) error {
		return fmt.Errorf("days must be a whole number from 0 to %d (0 reads every recorded run), got %v", maxContributorModelStatsDays, v)
	}
	days := defaultContributorModelStatsDays
	switch v := args["days"].(type) {
	case nil:
	case float64:
		if v != math.Trunc(v) {
			return 0, bad(v)
		}
		days = int(v)
	case int:
		days = v
	case string:
		if strings.TrimSpace(v) == "" {
			break
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, bad(fmt.Sprintf("%q", v))
		}
		days = n
	default:
		return 0, bad(v)
	}
	if days < 0 || days > maxContributorModelStatsDays {
		return 0, bad(days)
	}
	return days, nil
}

// modelRowsField is the list a model effectiveness tool pages: buckets for
// pr_models_read, models for contributor_model_stats_read and insufficient
// for effective_models_read, whose ranked list is short (only models with
// enough merged PRs) and is always returned whole.
func modelRowsField(tool string) string {
	switch tool {
	case ToolContributorModelStatsRead:
		return "models"
	case ToolEffectiveModelsRead:
		return "insufficient"
	case ToolContributorOutcomesRead:
		return "contributors"
	}
	return "buckets"
}

// ModelEffectivenessResult returns the endpoint's answer as the dashboard gets
// it, with only the per-model rows (see modelRowsField) cut to the page that
// offset and limit ask for. An answer that fits from offset 0 is returned
// unchanged. A cut answer carries <field>_total, offset, next_offset when
// more rows follow, and an _admin_mcp note naming the field, so a capped list
// is never mistaken for the whole.
func ModelEffectivenessResult(tool string, data any, args map[string]any) (any, error) {
	body, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the hive answered %s with an unexpected shape", tool)
	}
	offset, err := OffsetFromArgs(args)
	if err != nil {
		return nil, err
	}
	field := modelRowsField(tool)
	if view, _ := body["view"].(string); view == prModelsViewSummary {
		field = "rows"
	}
	rows, _ := body[field].([]any)
	limit := LimitFromArgs(args)
	total := len(rows)
	if offset == 0 && total <= limit {
		return body, nil
	}
	start := min(offset, total)
	end := min(start+limit, total)
	out := make(map[string]any, len(body)+4)
	for k, v := range body {
		out[k] = v
	}
	out[field] = rows[start:end]
	out[field+"_total"] = total
	out["offset"] = offset
	more := ""
	if end < total {
		out["next_offset"] = end
		more = fmt.Sprintf(" Pass offset=%d for the next page.", end)
	}
	var note string
	switch {
	case start == 0:
		note = fmt.Sprintf("%s holds the first %d of %d rows; raise limit (up to %d) to read more.%s", field, end, total, MaxResultLimit, more)
	case start >= total:
		note = fmt.Sprintf("offset %d is past the last of the %d %s rows.", offset, total, field)
	default:
		note = fmt.Sprintf("%s holds rows %d-%d of %d.%s", field, start+1, end, total, more)
	}
	out["_admin_mcp"] = map[string]any{
		"truncated":        start > 0 || end < total,
		"limit":            limit,
		"offset":           offset,
		"total":            total,
		"truncated_fields": []string{field},
		"note":             note,
	}
	return out, nil
}

func modelEffectivenessFilterQuery(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	var suffix strings.Builder
	for _, key := range []string{"harness", "harness_version", "reviewer_model", "hive_version", "issue_quality", "sort"} {
		s, ok := args[key].(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		suffix.WriteByte('&')
		suffix.WriteString(key)
		suffix.WriteByte('=')
		suffix.WriteString(url.QueryEscape(s))
	}
	return suffix.String()
}

func prModelsReadSchema() map[string]any {
	return map[string]any{
		"window":          map[string]any{"type": "string", "enum": prModelsWindows, "description": "PRs opened in the last 7 days (7d, the default), the last 30 days (30d), or ever (all)."},
		"filter":          map[string]any{"type": "string", "enum": effectiveModelsFilters, "description": "Whose work is counted, in both views: all (default); hive: only PRs the hive's own agents opened, so verdicts compare models on the hive's own work, with an agents list (agent, prs); contributor: only PRs a contributor run produced. The card's All work / Hive agents / Contributor relays buttons."},
		"agent":           modelsAgentSchema(),
		"view":            map[string]any{"type": "string", "enum": prModelsViews, "description": "detailed (default): the full card payload. summary: the verdict summary the card shows by default, one row per model with verdict (good, mixed, poor, not_enough_data), a one-line reason and at most five numbers; the same verdicts as the dashboard and Operations → Most effective models. limit and offset then page rows."},
		"harness":         map[string]any{"type": "string", "description": "Optional harness name filter (e.g. claude, codex, omp, copilot)."},
		"harness_version": map[string]any{"type": "string", "description": "Optional harness CLI version filter."},
		"reviewer_model":  map[string]any{"type": "string", "description": "Optional reviewer model filter."},
		"hive_version":    map[string]any{"type": "string", "description": "Optional hive version filter."},
		"issue_quality":   map[string]any{"type": "string", "enum": []string{"code_given", "specified", "partial", "bare"}, "description": "Optional issue-specification grade filter."},
		"sort":            map[string]any{"type": "string", "enum": []string{"raw", "adjusted", "issue_quality_adjusted"}, "description": "Ranking order: raw (default), adjusted (difficulty-adjusted), or issue_quality_adjusted."},
		"limit":           modelRowsLimitSchema("buckets"),
		"offset":          modelRowsOffsetSchema("buckets"),
	}
}

func modelsAgentSchema() map[string]any {
	return map[string]any{"type": "string", "description": "One hive agent by name (e.g. scanner); needs filter=hive."}
}

func contributorModelStatsReadSchema() map[string]any {
	return map[string]any{
		"days":   map[string]any{"type": "integer", "minimum": 0, "maximum": maxContributorModelStatsDays, "description": fmt.Sprintf("Runs from the last N days, 0-%d (default %d); 0 reads every recorded run.", maxContributorModelStatsDays, defaultContributorModelStatsDays)},
		"limit":  modelRowsLimitSchema("models"),
		"offset": modelRowsOffsetSchema("models"),
	}
}

func effectiveModelsReadSchema() map[string]any {
	return map[string]any{
		"window":          map[string]any{"type": "string", "enum": prModelsWindows, "description": "PRs opened in the last 7 days (7d, the default), the last 30 days (30d), or ever (all)."},
		"agent":           modelsAgentSchema(),
		"filter":          map[string]any{"type": "string", "enum": effectiveModelsFilters, "description": "all (default): every attributed PR, with contributor run stats; hive: PRs the hive's own agents opened, no run stats; contributor: PRs a verified contributor run produced, with those runs. The Operations panel's All work / Hive agents / Contributor relays chips."},
		"harness":         map[string]any{"type": "string", "description": "Optional harness name filter (e.g. claude, codex, omp, copilot)."},
		"harness_version": map[string]any{"type": "string", "description": "Optional harness CLI version filter."},
		"reviewer_model":  map[string]any{"type": "string", "description": "Optional reviewer model filter."},
		"hive_version":    map[string]any{"type": "string", "description": "Optional hive version filter."},
		"issue_quality":   map[string]any{"type": "string", "enum": []string{"code_given", "specified", "partial", "bare"}, "description": "Optional issue-specification grade filter."},
		"sort":            map[string]any{"type": "string", "enum": []string{"raw", "adjusted", "issue_quality_adjusted"}, "description": "Ranking order: raw (default), adjusted (difficulty-adjusted), or issue_quality_adjusted."},
		"limit":           modelRowsLimitSchema("insufficient"),
		"offset":          modelRowsOffsetSchema("insufficient"),
	}
}

func contributorOutcomesReadSchema() map[string]any {
	return map[string]any{
		"window": map[string]any{"type": "string", "enum": prModelsWindows, "description": "PRs opened in the last 7 days (7d, the default), the last 30 days (30d), or ever (all)."},
		"limit":  modelRowsLimitSchema("contributors"),
		"offset": modelRowsOffsetSchema("contributors"),
	}
}

func modelRowsLimitSchema(field string) map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     1,
		"maximum":     MaxResultLimit,
		"description": fmt.Sprintf("%s rows to return, 1-%d (default %d).", field, MaxResultLimit, DefaultResultLimit),
	}
}

func modelRowsOffsetSchema(field string) map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     0,
		"description": fmt.Sprintf("%s rows to skip (default 0); pass the previous answer's next_offset to read the next page.", field),
	}
}
