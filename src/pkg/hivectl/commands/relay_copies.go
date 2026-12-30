package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// relayRetireWait is how long scaling down waits for a copy to confirm that it
// takes no more work.
const relayRetireWait = 15 * time.Second

// runRelayStartCount brings the saved relay or hive `name` to exactly `count`
// running copies (`relay start --count`). Each copy is started, supervised and
// stopped on its own, so a copy that dies does not affect the others.
func (e *commandEnv) runRelayStartCount(cmd *cobra.Command, name, quotaReserve, memory, quotaGuard string, autoUpdate *bool, count int, wait time.Duration, ignoreMemory bool) error {
	display, hive, _, set, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	if err := set.CheckRelayCopies(display, count); err != nil {
		return &usageError{message: err.Error()}
	}
	// The saved auto-update choice (#28142) is written once, on the saved
	// relay every copy derives from, before any copy starts.
	if autoUpdate != nil {
		if err := e.saveRelayAutoUpdate(cmd, display, set, *autoUpdate); err != nil {
			return err
		}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	running, err := runningRelayCopies(ctx, deps.store, set, display, hive)
	if err != nil {
		return err
	}
	plan := hivectl.PlanRelayCopies(running, count)
	// Say what happens to the copies that take no new work: neither a drain
	// this command withdraws nor one it leaves alone is visible in the status
	// lines alone (#28143).
	for _, c := range running {
		if !c.Leaving() {
			continue
		}
		copyName := hivectl.RelayCopyName(display, c.Number)
		switch {
		case c.Status.DrainRequestedBy == hivectl.RelayDrainByStartCount && slices.Contains(plan.Resume, c.Number):
			e.warn(cmd, "%s: put back to work; the drain an earlier --count asked for is withdrawn", copyName)
		case slices.Contains(plan.Retire, c.Number):
			// retireRelayCopy below reports what happens to it.
		default:
			e.warn(cmd, "%s: left drained, taking no new work; this count does not withdraw a drain it did not ask for ('hivectl relay resume %s' puts it back)", copyName, copyName)
		}
	}
	changed := false
	runErr := func() error {
		for _, n := range plan.Resume {
			copyName := hivectl.RelayCopyName(display, n)
			did, err := relayInstanceResume(ctx, deps.store.InstanceStore(copyName))
			if err != nil {
				return fmt.Errorf("resume relay %s: %w", copyName, err)
			}
			changed = changed || did
		}
		for _, n := range plan.Retire {
			did, err := e.retireRelayCopy(ctx, cmd, deps.store, display, hive, n)
			if err != nil {
				return err
			}
			changed = changed || did
		}
		start := plan.Start
		var short error
		if len(start) > 0 && !ignoreMemory {
			limit := memory
			if limit == "" {
				limit = os.Getenv("HIVE_CONTAINER_MEMORY")
			}
			if fit, ok := hivectl.RelayCopiesThatFit(limit); ok && fit < len(start) {
				short = fmt.Errorf("not enough free memory: %d more of %s to start, but only %d fit; "+
					"lower HIVE_CONTAINER_MEMORY, ask for fewer, or pass --ignore-memory", len(start), display, fit)
				start = start[:fit]
			}
		}
		for i, n := range start {
			copyName := hivectl.RelayCopyName(display, n)
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Starting %s (%d of %d)\n", copyName, i+1, len(start))
			_, did, err := e.startRelayTarget(ctx, cmd, copyName, hive, deps.store.InstanceStore(copyName), quotaReserve, memory, quotaGuard, wait)
			if err != nil {
				return err
			}
			changed = changed || did
		}
		return short
	}()
	e.noteChanged(changed)
	// Report what runs now even after a failure: the copies already started
	// keep running.
	after, err := runningRelayCopies(ctx, deps.store, set, display, hive)
	if err != nil {
		return errors.Join(runErr, err)
	}
	report := hivectl.RelayCopiesV1{Schema: hivectl.RelayCopiesSchemaV1, Name: display, Requested: count, Copies: []hivectl.RelayStatusV1{}}
	for _, c := range after {
		// A copy a person or the launcher drained runs and counts towards the
		// count; only a copy an earlier count drained is on its way out (#28143).
		if !c.Leaving() || c.Status.DrainRequestedBy != hivectl.RelayDrainByStartCount {
			report.Running++
		}
		report.Copies = append(report.Copies, c.Status)
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), relayStatusLine(c.Status))
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: %d of %d copies running\n", display, report.Running, count)
	e.noteData(report)
	return runErr
}

// runningRelayCopies reads the status of name and each of its copies and
// returns the ones that run, lowest number first.
func runningRelayCopies(ctx context.Context, store *hivectl.ProfileStore, set *hivectl.ProfileSet, name, hive string) ([]hivectl.RelayCopy, error) {
	numbers, err := store.RelayCopyNumbers(set, name)
	if err != nil {
		return nil, err
	}
	var running []hivectl.RelayCopy
	for _, n := range append([]int{1}, numbers...) {
		copyName := hivectl.RelayCopyName(name, n)
		status := relayInstanceStatus(ctx, copyName, hive, store.InstanceStore(copyName))
		if status.State != hivectl.RelayStateStopped {
			running = append(running, hivectl.RelayCopy{Number: n, Status: status})
		}
	}
	return running, nil
}

// retireRelayCopy tells copy n to take no more work, then stops it if it holds
// no task. A busy copy is left to finish; the next `relay start --count` stops
// it. The drain it asks for names the count as the asker, so a later start
// resumes the copy, and it never takes a drain someone else asked for over
// (#28143). It reports whether it changed anything.
func (e *commandEnv) retireRelayCopy(ctx context.Context, cmd *cobra.Command, store *hivectl.ProfileStore, name, hive string, n int) (bool, error) {
	copyName := hivectl.RelayCopyName(name, n)
	instance := store.InstanceStore(copyName)
	changed, err := relayInstanceDrainCount(ctx, instance)
	if errors.Is(err, hivectl.ErrRelayNotRunning) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("drain relay %s: %w", copyName, err)
	}
	// Stop only after the relay itself reports the drain: until then it could
	// still take a task.
	deadline := time.Now().Add(relayRetireWait)
	for {
		status := relayInstanceStatus(ctx, copyName, hive, instance)
		c := hivectl.RelayCopy{Number: n, Status: status}
		if status.State == hivectl.RelayStateStopped {
			return true, nil
		}
		if c.Leaving() && c.Busy() {
			e.warn(cmd, "%s is finishing its task and takes no new work; run the same command again later to stop it", copyName)
			return changed, nil
		}
		if c.Leaving() {
			_, err := stopRelayCopy(ctx, store, name, n)
			return true, err
		}
		if time.Now().After(deadline) {
			e.warn(cmd, "%s has not confirmed that it takes no new work, so it was left running; run the same command again", copyName)
			return changed, nil
		}
		select {
		case <-ctx.Done():
			return changed, ctx.Err()
		case <-time.After(relayWatchInterval):
		}
	}
}

// stopRelayCopy stops copy n and, for copy 2 and up, deletes the credential
// copies in its instance directory; the next start writes them again. It
// reports whether the copy was running.
func stopRelayCopy(ctx context.Context, store *hivectl.ProfileStore, name string, n int) (bool, error) {
	copyName := hivectl.RelayCopyName(name, n)
	stopped, err := relayInstanceStop(ctx, store.InstanceStore(copyName))
	if err != nil {
		return stopped > 0, fmt.Errorf("stop relay %s: %w", copyName, err)
	}
	if n < 2 {
		return stopped > 0, nil
	}
	return stopped > 0, store.ForgetInstanceCredentials(copyName)
}

// forgetStoppedRelayCopy deletes the credential copies of a stopped copy such
// as <name>.2; its next start writes them again. A saved relay or hive keeps
// its files.
func (e *commandEnv) forgetStoppedRelayCopy(cmd *cobra.Command, name string) error {
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	if !set.IsRelayCopy(name) {
		return nil
	}
	return deps.store.ForgetInstanceCredentials(name)
}

// stopRelayCopies stops every running copy of name except name itself, highest
// number first, and reports whether it stopped any.
func (e *commandEnv) stopRelayCopies(ctx context.Context, cmd *cobra.Command, name string) (bool, error) {
	deps, err := e.hivesDeps()
	if err != nil {
		return false, err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return false, err
	}
	numbers, err := deps.store.RelayCopyNumbers(set, name)
	if err != nil {
		return false, err
	}
	stopped := false
	for i := len(numbers) - 1; i >= 0; i-- {
		// Not skipped by status: a copy that is still starting reads as
		// stopped, and the stop call waits for it.
		did, err := stopRelayCopy(ctx, deps.store, name, numbers[i])
		stopped = stopped || did
		if err != nil {
			return stopped, err
		}
		if did {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: stopped\n", hivectl.RelayCopyName(name, numbers[i]))
		}
	}
	return stopped, nil
}
