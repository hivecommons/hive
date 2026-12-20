package adminmcp

// budget_pace_read reads the governor's live budget pace and the pace offload
// recommendation (hivecommons/hive#24945) from GET /api/governor/budget-pace,
// so Buzzsaw or any other admin MCP client can show the same numbers without
// owning the logic.
const (
	ToolBudgetPaceRead = "budget_pace_read"

	budgetPacePath = "/api/governor/budget-pace"
)

const budgetPaceReadDescription = "Read the governor's live budget pace and the pace offload recommendation through GET " + budgetPacePath + ". Returns mode (governor.budget.pace_offload: off, recommend or on), policy (the effective pace_offload_policy thresholds and caps), pace_ok, and pace when there is one: source (tokens, or usage_gauge when total_tokens is 0), elapsed_fraction, used_fraction, ratio (actual ÷ expected spend; 1 is on pace), projected_exhaustion, exhausts_before_reset, period_days and days_to_exhaustion; no_pace_reason says why there is none. recommendation is the one step the policy would take now (action none, offload or hand_back, role, contributor, a one-line reason). role_spend is the lifetime token spend per hive agent role it ranks by, contributors and eligible_contributors count the connected relays it picks from, offloaded lists the roles currently recommended for a contributor. acting is always false: this is advice only, in every mode. To let contributors take a role, set contributor_first on the agent (agents.<name>.contributor_first). Read-only."
