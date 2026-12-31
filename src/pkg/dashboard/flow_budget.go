package dashboard

import (
	"github.com/hivecommons/hive/pkg/autobalance"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The Flow card's forge-budget readers (hivecommons/hive#28747): what the
// panel's budget lines are read from, beside flow_balance.go whose
// flowControl feeds them to the card.

// flowBudgetUsedUp reports whether the forge request budget is used up: the
// API budget is in critical mode, so the hive skips all but the steps that
// keep work moving.
func flowBudgetUsedUp(status *StatusPayload) bool {
	mode, _ := status.APIBudget["mode"].(string)
	return mode == ghpkg.APIBudgetCritical.String()
}

// flowForgeBudget reads the forge request budget the hive's own GitHub
// transport recorded (hivecommons/hive#28747). The panel never calls the
// forge, so this reads the same accounting /api/gh-rate-limits reports, not
// the endpoint itself. nil without a GitHub client or before anything was
// recorded: a forge that reports no budget shows nothing. An adapter on
// another forge that reports one feeds the same line.
func flowForgeBudget(deps *Dependencies) *autobalance.FlowBudget {
	if deps == nil || deps.GHClient == nil {
		return nil
	}
	mode, snapshot := deps.GHClient.APIBudgetMode()
	return flowBudgetFromSnapshot(mode, snapshot)
}

// flowBudgetFromSnapshot shapes the GitHub reader's answer as the panel's
// forge-neutral budget. A reader with nothing recorded yet has no budget to
// report.
func flowBudgetFromSnapshot(mode ghpkg.APIBudgetMode, snapshot ghpkg.APIBudgetSnapshot) *autobalance.FlowBudget {
	if snapshot.Limit <= 0 && snapshot.Remaining <= 0 && snapshot.Reset.IsZero() {
		return nil
	}
	b := &autobalance.FlowBudget{
		Remaining: snapshot.Remaining, Limit: snapshot.Limit,
		Critical: mode == ghpkg.APIBudgetCritical,
	}
	if !snapshot.Reset.IsZero() {
		b.ResetAt = &snapshot.Reset
	}
	return b
}
