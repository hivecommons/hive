package main

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

// providerGuardInputs is the inference budget latch and the lowest headroom
// of provider (every provider when ""; unknownProviderHeadroom without a
// reading): what the lane controller's provider guards read each cycle, and
// what the review dispatch planner's floor on spare pending-CI reviews reads
// (hivecommons/hive#21830, hivecommons/hive#25260).
func (r *reviewerAutoscaleRuntime) providerGuardInputs(provider, model string) (budgetExceeded bool, headroomPct float64) {
	if r == nil {
		return providerGuardInputsFrom(nil, provider)
	}
	r.mu.Lock()
	reporter := r.headroom
	r.mu.Unlock()
	return providerGuardInputsForModel(reporter, provider, model)
}

// providerGuardInputsLocked is providerGuardInputs for a caller that already
// holds r.mu (Run).
func (r *reviewerAutoscaleRuntime) providerGuardInputsLocked(provider, model string) (budgetExceeded bool, headroomPct float64) {
	return providerGuardInputsForModel(r.headroom, provider, model)
}

func (r *scannerAutoscaleRuntime) providerGuardInputs(provider, model string) (budgetExceeded bool, headroomPct float64) {
	if r == nil {
		return providerGuardInputsFrom(nil, provider)
	}
	r.mu.Lock()
	reporter := r.headroom
	r.mu.Unlock()
	return providerGuardInputsForModel(reporter, provider, model)
}

// providerGuardInputsForModel is providerGuardInputsFrom for a lane whose
// agent runs model: a used-up limit for that one model counts too, and a
// limit for another model does not (hivecommons/hive#26668).
func providerGuardInputsForModel(reporter rotation.HeadroomReporter, provider, model string) (budgetExceeded bool, headroomPct float64) {
	if reporter == nil {
		return providerGuardInputsFrom(nil, provider)
	}
	return providerGuardInputsFrom(modelHeadroom{HeadroomReporter: reporter, model: model}, provider)
}

func providerGuardInputsFrom(reporter rotation.HeadroomReporter, provider string) (budgetExceeded bool, headroomPct float64) {
	cause, _, _, _ := dashboard.InferenceBudgetExceeded()
	headroomPct = unknownProviderHeadroom
	if reporter != nil {
		if pct, ok := reporter.HeadroomResponse().LowestPctRemainingFor(provider); ok {
			headroomPct = pct
		}
	}
	return cause != "", headroomPct
}

// laneProvider is the usage provider whose plan the lane agent's backend
// spends ("anthropic" for claude), or "" when the agent or its backend is
// unknown, which makes the floor read every provider as before. An exhausted
// provider no lane replica runs on must not hold the lane at one replica
// (hivecommons/hive#25260).
func laneProvider(cfg *config.Config, agent string) string {
	if cfg == nil {
		return ""
	}
	return rotation.UsageProviderForBackend(cfg.Agents[agent].Backend, cfg.Governor.Rotation.Providers)
}

// logSpareCIPendingHeld writes the one line per cycle that says the provider
// floor or review.spare_ci_pending kept pending-CI heads out of the spare
// review slots, e.g. "review dispatch: skipped ci-pending heads" skipped=3
// reason="provider headroom 9% < 10%".
func logSpareCIPendingHeld(logger *slog.Logger, held []review.ReviewWait, headroomPct float64, setting config.SpareCIPending) {
	if logger == nil || len(held) == 0 {
		return
	}
	reason := "provider inference budget exceeded"
	switch held[0].Reason {
	case autoscale.GuardProviderHeadroom:
		reason = fmt.Sprintf("provider headroom %g%% < %g%%", headroomPct, autoscale.MinProviderHeadroomPct)
	case review.SpareCIPendingSettingHold:
		reason = fmt.Sprintf("review.spare_ci_pending %s (provider headroom %g%%)", string(setting), headroomPct)
		if headroomPct < 0 {
			reason = fmt.Sprintf("review.spare_ci_pending %s (no provider headroom reading)", string(setting))
		}
	}
	prs := make([]string, 0, len(held))
	for _, w := range held {
		prs = append(prs, fmt.Sprintf("%s#%d", w.Repo, w.Number))
	}
	logger.Info("review dispatch: skipped ci-pending heads", "skipped", len(held), "reason", reason, "guard", held[0].Reason, "prs", strings.Join(prs, ","))
}

// logRedCISkipped writes the one line per cycle that says how many heads the
// review lane left to rework because a gating check was red, e.g.
// "review dispatch: skipped red-ci heads" skipped=2. One Debug line per head
// names the failing checks, so the count is never an unexplained number.
func logRedCISkipped(logger *slog.Logger, skipped []review.ReviewWait) {
	if logger == nil || len(skipped) == 0 {
		return
	}
	prs := make([]string, 0, len(skipped))
	for _, w := range skipped {
		prs = append(prs, fmt.Sprintf("%s#%d", w.Repo, w.Number))
		logger.Debug("review dispatch: head skipped for red CI, left to rework", "repo", w.Repo, "pr", w.Number, "head", w.HeadSHA, "reason", w.Reason)
	}
	logger.Info("review dispatch: skipped red-ci heads", "skipped", len(skipped), "reason", review.ReviewReworkRequired, "prs", strings.Join(prs, ","))
}
