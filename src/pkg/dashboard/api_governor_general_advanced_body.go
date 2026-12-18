package dashboard

import (
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// generalAdvancedBody is the body of PUT /api/config/governor/general-advanced.
// Every field is a pointer, so an absent key leaves that setting untouched.
// It is a named type so the admin MCP's governor.general_settings operation
// can be checked against it: TestGeneralAdvancedBodyMatchesAdminMCPOp fails
// when a field is added here and not there.
type generalAdvancedBody struct {
	EvalIntervalS      *int    `json:"eval_interval_s"`
	AttributionTrailer *bool   `json:"attribution_trailer"`
	ExplainMode        *string `json:"explain_mode"`
	// APIBudgetPacing is governor.api_budget_pacing: spread the hive's GitHub
	// calls over the rate-limit window. The loop reads it every cycle.
	APIBudgetPacing *bool `json:"api_budget_pacing"`
	// WriteForFloorTier is issues.write_for_floor_tier: write contributor
	// work items for the weakest tier likely to pick them up. Read on every
	// kick and every relay request, so no restart is needed.
	WriteForFloorTier *bool `json:"write_for_floor_tier"`
	// PlainTextAgentFooter is project.plain_text_agent_footer: agent
	// attribution footers without the emoji. Hive-wide, read when a
	// session launches, so it applies to new sessions without a restart.
	PlainTextAgentFooter *bool `json:"plain_text_agent_footer"`
	// Description is project.description (hivecommons/hive#24616): the
	// owner's one-line summary a hub lists next to the hive's name. Checked
	// with config.ValidateHiveDescription; empty removes it.
	Description *string `json:"description"`
	governorLoopSettings
}

// apiBudgetPacingStateFor is the pacing state the general-advanced settings
// report next to the toggle. The loop publishes it each time it recomputes
// its interval, so right after a save it can still describe the old setting;
// then the saved value is shown with a note that it has not applied yet.
func apiBudgetPacingStateFor(cfg *config.Config) github.APIBudgetPacing {
	state := github.APIBudgetPacingSnapshot()
	if want := cfg.Governor.APIBudgetPacing; state.Enabled != want {
		state = github.APIBudgetPacing{Enabled: want, Factor: 1, EffectiveIntervalS: state.EffectiveIntervalS,
			Reason: "saved; applies from the next eval cycle"}
	}
	return state
}
