package dashboard

import "sort"

// Per-run model breakdown (hivecommons/hive#25038): the relay reads every
// model its task's own session records name — the main thread's model and
// the subagents' models under the session's subagents/ directory — and
// reports them beside model_source as models_used: [{model, turns, tokens?,
// subagent_turns?}]. The run's Model stays the main-thread model; the
// breakdown only says what else worked on the task, so a row's score can
// keep crediting the main model while the reader learns the run was not one
// model alone.

// modelsUsedMaxRows bounds how many per-model rows one report may carry: the
// relay caps its own list at eight, its most-used models first, and a larger
// report is a client the hub does not trust.
const modelsUsedMaxRows = 8

// modelsUsedMaxTurns bounds one row's turn count and modelsUsedMaxTokens its
// token count: counts above these are not honest turn totals.
const (
	modelsUsedMaxTurns  = 100_000_000
	modelsUsedMaxTokens = 2_000_000_000
)

// sanitizeModelsUsed bounds a relay-reported per-run model breakdown: each
// model name is bounded the way every capability field is, a row survives
// only with a model and a positive turn count, tokens and subagent turns
// only when positive (and subagent turns never above the row's own turns),
// and at most modelsUsedMaxRows rows are kept, most turns first. A nil or
// empty report stays nil, so a run that reports nothing reads as unknown.
func sanitizeModelsUsed(reported []RunModelUsage) []RunModelUsage {
	if len(reported) == 0 {
		return nil
	}
	rows := make([]RunModelUsage, 0, len(reported))
	for _, mu := range reported {
		model := sanitizeCapabilityField(mu.Model)
		if model == "" || mu.Turns <= 0 || mu.Turns > modelsUsedMaxTurns {
			continue
		}
		row := RunModelUsage{Model: model, Turns: mu.Turns}
		if mu.Tokens > 0 && mu.Tokens <= modelsUsedMaxTokens {
			row.Tokens = mu.Tokens
		}
		if mu.SubagentTurns > 0 && mu.SubagentTurns <= mu.Turns {
			row.SubagentTurns = mu.SubagentTurns
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Turns != rows[j].Turns {
			return rows[i].Turns > rows[j].Turns
		}
		return rows[i].Model < rows[j].Model
	})
	if len(rows) > modelsUsedMaxRows {
		rows = rows[:modelsUsedMaxRows]
	}
	return rows
}
