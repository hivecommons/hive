package config

import "strings"

// The values of decisions.board_verdict.
const (
	// BoardVerdictEvaluate: the board and the decision endpoint read the one
	// verdict (stageengine.Evaluate). The row's ask, buttons, hold,
	// readiness and words come from it; the browser renders them and works
	// nothing out.
	BoardVerdictEvaluate = "evaluate"
	// BoardVerdictLegacy: the answers the row pipeline works out today.
	// The default, and the roll back.
	BoardVerdictLegacy = "legacy"
)

// BoardVerdictMode is the effective decisions.board_verdict. Unset or
// unknown keeps the legacy answer, so a bad value cannot turn the verdict
// on by accident.
func (c DecisionsConfig) BoardVerdictMode() string {
	switch mode := strings.ToLower(strings.TrimSpace(c.BoardVerdict)); mode {
	case BoardVerdictEvaluate:
		return BoardVerdictEvaluate
	}
	return BoardVerdictLegacy
}
