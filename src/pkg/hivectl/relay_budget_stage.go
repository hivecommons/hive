package hivectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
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

	// stagedActivityMaxBytes caps one host-side read of the staged copy's
	// relay-activity.jsonl: the relay prunes the store to the newest 1000
	// terminal and 10000 lifecycle rows (#13293 defaults), so anything past
	// this bound is not the relay's store but something planted in its place.
	stagedActivityMaxBytes int64 = 64 << 20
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
// interval while the container runs, the omp sync-back timer's shape. Its
// cancellation is deferred to the end of the launch, which runs after
// cleanup has already removed the staging tree, so a tick racing shutdown
// can find the stage gone: the read fails and the pass leaves the staged
// state alone — at worst one ⚠ from a write whose rows were read before the
// tree went. The omp timer shares the shape.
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

// syncStagedActivityBack hands the staged copy's relay-activity.jsonl back to
// the instance dir before the stage is removed. The relay appends its rows to
// the staged copy — the container's config dir — so without this the instance
// dir lacks every row the run wrote, and the next launch's pre-staging
// RefreshBudgetState would price the month without them: a restarted relay
// could spend the cap again. The staged copy is the relay's own durable view
// of the store (it started as a copy of the instance file, and the relay
// alone appended to and pruned it), so it replaces the instance file
// wholesale, in RefreshBudgetState's atomic 0600 shape. It runs after the
// rootless chown-back, which is what makes the staged tree host-readable; a
// copy that cannot be made is warned about, never fatal — the rows are lost,
// as they were before, but the launch still cleans up. The staged dir is the
// container's config dir, so the file is read through readStagedFile: a link
// planted there to a host path is refused on the open, never followed into
// the instance dir (#27216).
func (p *relayLaunchPlan) syncStagedActivityBack(st *relayLaunchStaging) {
	staged := filepath.Join(st.configStage, relayActivityFileName)
	data, err := readStagedFile(staged, stagedActivityMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		fmt.Fprintf(p.stderr, "⚠  could not read the relay's staged activity rows (%v); the next launch prices the month without them (#27199)\n", err)
		return
	}
	dst := p.cfg.Instance.RelayActivityPath()
	if err := p.cfg.Instance.writeFile(dst, "relay-activity-*.jsonl.tmp", data); err != nil {
		fmt.Fprintf(p.stderr, "⚠  could not save the relay's staged activity rows to %s; the next launch prices the month without them (#27199)\n", dst)
	}
}
