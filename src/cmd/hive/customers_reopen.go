package main

// Late open of a Customers colony.db another process held at boot (#22690).
// During a pod handover the old pod keeps colony.db's lock until it exits,
// and under a rolling update it only exits once the new pod is Ready. One
// failed open must not leave the Customers section off for the new pod's
// whole life, and a retry that blocks boot would hold Ready back until the
// old pod gives up the lock, which it never does first. So the open is
// retried in the background, as the hub's boot open retries (#20103), and
// the section is attached when the lock frees.

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	cstore "github.com/hivecommons/colony/store"

	"github.com/hivecommons/hive/pkg/customers"
)

// Lock retry timing, variables so tests can shrink them.
var (
	// customersReopenBackoff is the first pause between attempts on a
	// locked colony.db; it doubles up to customersReopenBackoffMax. Each
	// attempt also waits the colony store's own lock timeout (5s).
	customersReopenBackoff    = 1 * time.Second
	customersReopenBackoffMax = 30 * time.Second
	// customersReopenWait bounds the retries: a lock still held after it
	// leaves the section off until the next restart, as before.
	customersReopenWait = 10 * time.Minute
)

// customersOpenFunc opens the Customers store once.
type customersOpenFunc func() (*customersDashboard, func(), error)

// reopenCustomersWhenUnlocked retries open while it fails with
// store.ErrLocked, with doubling backoff, until wait has passed or ctx ends.
// Every other error returns at once. The first retry is logged at Warn and
// repeats at Debug: a Warn per attempt repeats past the fleet self-report
// threshold while a handover lock is still held (#23450, as #22858 for the
// boot open). It returns nil when the store did not open.
func reopenCustomersWhenUnlocked(ctx context.Context, logger *slog.Logger, open customersOpenFunc, wait time.Duration) (*customersDashboard, func()) {
	deadline := time.Now().Add(wait)
	backoff := customersReopenBackoff
	for attempt := 1; ; attempt++ {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if logger != nil {
				logger.Error("[customers] colony.db still locked by another process; the Customers section stays off until a restart",
					"attempts", attempt-1)
			}
			return nil, nil
		}
		pause := min(backoff, remaining)
		if logger != nil {
			if attempt == 1 {
				logger.Warn("[customers] colony.db locked by another process; retrying",
					"attempt", attempt, "retry_in", pause, "gives_up_in", remaining.Round(time.Second))
			} else {
				logger.Debug("[customers] colony.db locked by another process; retrying",
					"attempt", attempt, "retry_in", pause, "gives_up_in", remaining.Round(time.Second))
			}
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil
		case <-timer.C:
		}
		backoff = min(backoff*2, customersReopenBackoffMax)
		svc, stop, err := open()
		if svc != nil {
			if logger != nil {
				logger.Info("[customers] colony.db lock acquired after retry", "attempts", attempt+1)
			}
			return svc, stop
		}
		if !errors.Is(err, cstore.ErrLocked) {
			return nil, nil
		}
	}
}

// bootCustomers opens the Customers store at boot. A colony.db another
// process still holds is retried in the background (#22690).
func (b *boot) bootCustomers() {
	svc, stop, err := wireCustomers(b.cfg, b.customersResolvers(), b.logger)
	switch {
	case svc != nil:
		b.cleanup.push(stop)
		b.cleanup.push(b.attachCustomers(svc))
	case errors.Is(err, cstore.ErrLocked):
		mode := customers.ParseStoreMode(b.cfg.CustomersStoreMode())
		resolvers := b.customersResolvers()
		open := func() (*customersDashboard, func(), error) {
			return openCustomersAtMode(customersDataDir, customersGraphDir, mode, resolvers, b.logger)
		}
		b.cleanup.push(b.reopenCustomersInBackground(open, customersReopenWait))
	}
}

// reopenCustomersInBackground runs reopenCustomersWhenUnlocked on its own
// goroutine and attaches the store if it opens. The returned func stops the
// retry and closes whatever it opened.
func (b *boot) reopenCustomersInBackground(open customersOpenFunc, wait time.Duration) func() {
	ctx, cancel := context.WithCancel(b.ctx)
	done := make(chan struct{})
	var (
		mu       sync.Mutex
		lateStop func()
	)
	go func() {
		defer close(done)
		svc, stop := reopenCustomersWhenUnlocked(ctx, b.logger, open, wait)
		if svc == nil {
			return
		}
		fill := b.attachCustomers(svc)
		mu.Lock()
		lateStop = func() {
			fill()
			if stop != nil {
				stop()
			}
		}
		mu.Unlock()
	}()
	return func() {
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		if lateStop != nil {
			lateStop()
		}
	}
}

// attachCustomers wires an open Customers store into the hive: the
// accept-time helpers, enrichment, the dashboard section and the sweeps. It
// returns the func that stops the profile fill it starts.
func (b *boot) attachCustomers(svc *customersDashboard) func() {
	// Step E (#18884): the budgeted GitHub search on accept. Off unless
	// customers.mention_search.enabled; never reached by the sweep.
	svc.mentions = newCustomersMentionSearch(svc.svc, b.customersMentionConfig, b.currentGitHubClient)
	// Phase 3 of customers-hub-consent (#19163): pull hub-consented
	// fields for a person just accepted. Off unless
	// customers.hub_import.enabled and a hub registration.
	svc.hubImport = func(ctx context.Context, person string) {
		b.runCustomersHubImport(ctx, b.customersMentionConfig(), person)
	}
	// #19302: fill profile fields from each customer's public forge
	// profile (backfill, periodic refresh, on accept and on demand).
	// Off unless customers.profile_fill.enabled.
	svc.profileFill = newCustomersProfileFill(svc.svc.Store(), customersProfileFillDeps{
		cfg:         b.customersMentionConfig,
		client:      b.currentGitHubClient,
		linearToken: b.dashSrv.LinearAgentAccessToken,
		orgs:        newCustomersOrgNames(),
		logger:      b.logger,
	})
	stopFill := svc.startCustomersProfileFill(b.ctx)
	// Customers enrichment: public affiliation from cncf/gitdm (on by
	// default with Customers) and devstats activity (on by default only
	// on a CNCF-project hive); explicit switches win.
	wireCustomersEnrichment(svc.svc, customersDataDir, b.customersMentionConfig, b.logger)
	b.dashSrv.SetCustomersService(svc)
	if b.sched != nil {
		installCustomersAgentContext(svc, b.sched.SetCustomerContextLookup)
	}
	b.customers.Store(svc)
	return stopFill
}
