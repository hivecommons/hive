package main

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

// providerGuardInputs is the inference budget latch and the lowest provider
// headroom (unknownProviderHeadroom without a reading): what the lane
// controller's provider guards read each cycle, and what the review dispatch
// planner's floor on spare pending-CI reviews reads (hivecommons/hive#21830).
func (r *reviewerAutoscaleRuntime) providerGuardInputs() (budgetExceeded bool, headroomPct float64) {
	if r == nil {
		return providerGuardInputsFrom(nil)
	}
	r.mu.Lock()
	reporter := r.headroom
	r.mu.Unlock()
	return providerGuardInputsFrom(reporter)
}

// providerGuardInputsLocked is providerGuardInputs for a caller that already
// holds r.mu (Run).
func (r *reviewerAutoscaleRuntime) providerGuardInputsLocked() (budgetExceeded bool, headroomPct float64) {
	return providerGuardInputsFrom(r.headroom)
}

func (r *scannerAutoscaleRuntime) providerGuardInputs() (budgetExceeded bool, headroomPct float64) {
	if r == nil {
		return providerGuardInputsFrom(nil)
	}
	r.mu.Lock()
	reporter := r.headroom
	r.mu.Unlock()
	return providerGuardInputsFrom(reporter)
}

func providerGuardInputsFrom(reporter rotation.HeadroomReporter) (budgetExceeded bool, headroomPct float64) {
	cause, _, _, _ := dashboard.InferenceBudgetExceeded()
	headroomPct = unknownProviderHeadroom
	if reporter != nil {
		headroomPct = lowestProviderHeadroom(reporter.HeadroomResponse())
	}
	return cause != "", headroomPct
}

// logSpareCIPendingHeld writes the one line per cycle that says the provider
// floor kept pending-CI heads out of the spare review slots, e.g.
// "review dispatch: skipped ci-pending heads" skipped=3 reason="provider
// headroom 9% < 10%".
func logSpareCIPendingHeld(logger *slog.Logger, held []review.ReviewWait, headroomPct float64) {
	if logger == nil || len(held) == 0 {
		return
	}
	reason := "provider inference budget exceeded"
	if held[0].Reason == autoscale.GuardProviderHeadroom {
		reason = fmt.Sprintf("provider headroom %g%% < %g%%", headroomPct, autoscale.MinProviderHeadroomPct)
	}
	prs := make([]string, 0, len(held))
	for _, w := range held {
		prs = append(prs, fmt.Sprintf("%s#%d", w.Repo, w.Number))
	}
	logger.Info("review dispatch: skipped ci-pending heads", "skipped", len(held), "reason", reason, "guard", held[0].Reason, "prs", strings.Join(prs, ","))
}
