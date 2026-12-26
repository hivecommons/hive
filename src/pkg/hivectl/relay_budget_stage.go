package hivectl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// The staged budget state under rootless Docker (#27199).
//
// relay_launch.go stages the instance dir for rootless Docker and mounts the
// copy as the container's config dir, so the relay's budgetCapReached reads
// budget-state.json as it was at launch: RefreshBudgetState (run from
// `hivectl relay status`) writes the instance dir, and its later writes never
// reach the copy — spend recorded after launch never met the cap check. While
// the container runs, the launcher refreshes the staged copy itself: the
// relay's own activity rows are priced here (the price table lives in
// hivectl, not the relay) and written back through one-shot helpers from the
// daemon's user namespace, because the staged tree belongs to container uid
// 1000, which the host user can neither read nor write.

const (
	// envBudgetRefreshSeconds sets the staged budget-state refresh cadence
	// under rootless Docker; 0 turns it off.
	envBudgetRefreshSeconds = "HIVE_BUDGET_REFRESH_SECONDS"
	// budgetRefreshDefault matches the Claude re-stage cadence: spend is
	// recorded per task, so one refresh a minute keeps the cap check at most
	// one poll behind.
	budgetRefreshDefault = 60
	// budgetStateEnv carries the refreshed state JSON to the write helper.
	// It holds no secret: the cap already travels to the container by env,
	// and the spend is a month total.
	budgetStateEnv = "HIVE_BUDGET_STATE"
)

// budgetStageWriteScript builds the shell the write helper runs: an atomic
// replace (tmp + mv, RefreshBudgetState's shape) owned by container uid 1000
// and mode 0600, so the relay reads exactly what the host-side refresh would
// have written into the instance dir.
func budgetStageWriteScript() string {
	file := "/stage/" + budgetStateFileName
	tmp := file + ".tmp"
	return "umask 077 && printf %s \"$" + budgetStateEnv + "\" > " + tmp +
		" && chown 1000:1000 " + tmp + " && chmod 600 " + tmp + " && mv " + tmp + " " + file
}

// startBudgetRefreshTimer refreshes the staged budget-state.json every
// interval while the container runs, the omp sync-back timer's shape: its
// context is cancelled before the staging dir goes.
func (p *relayLaunchPlan) startBudgetRefreshTimer(st *relayLaunchStaging, budget RelayBudget, interval time.Duration) context.CancelFunc {
	timerCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-timerCtx.Done():
				return
			case now := <-ticker.C:
				p.refreshStagedBudget(timerCtx, st, budget, now)
			}
		}
	}()
	return relayStopTimer(cancel, done)
}

// refreshStagedBudget is one pass: read the staged copy's activity rows
// through a helper, price them, and rewrite the staged budget-state.json
// through a second helper. Both need the chown caps — the staged tree belongs
// to container uid 1000, which container root only reaches with them, the
// same powers chownStages uses (docker has no mount labels to keep). A pass
// that cannot read the rows leaves the staged state alone: the pass is
// retried on the next tick, and a staged copy with no activity file yet holds
// no spend, which a missing state file already says.
func (p *relayLaunchPlan) refreshStagedBudget(ctx context.Context, st *relayLaunchStaging, budget RelayBudget, now time.Time) {
	if budget.MonthlyCapUSD <= 0 || st.configStage == "" {
		return
	}
	out, err := p.runImageHelperCaps(ctx, "cat", nil,
		helperMountsFor(relayHelperMount{host: st.configStage, container: "/stage", readonly: true}),
		relayHelperCapsChown, "/stage/"+relayActivityFileName)
	if err != nil {
		return
	}
	records, _, err := parseRelayAuditStream(bytes.NewReader([]byte(out)))
	if err != nil {
		return
	}
	data, err := json.Marshal(budgetStateFor(budget, records, now))
	if err != nil {
		return
	}
	// The state JSON is passed by env, not argv redirection, so the helper's
	// shell never has to quote it; it contains no secret (see budgetStateEnv).
	if _, err := p.runImageHelperCaps(ctx, "sh", []string{budgetStateEnv + "=" + string(data)},
		helperMountsFor(relayHelperMount{host: st.configStage, container: "/stage"}),
		relayHelperCapsChown, "-c", budgetStageWriteScript()); err != nil && ctx.Err() == nil {
		fmt.Fprintf(p.stderr, "⚠  could not refresh the relay's staged budget state; its cap check keeps the last refreshed spend (#27199)\n")
	}
}
