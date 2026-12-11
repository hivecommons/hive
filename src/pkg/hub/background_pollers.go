package hub

import (
	"context"
	"sync"
)

// StartBackgroundPollers launches the hub's long-lived SaaS pollers. It is the
// explicit lifecycle entrypoint the composition root (cmd/hive runHub) calls
// once, after constructing the server and before serving traffic.
//
// This used to happen implicitly inside registerSaaSRoutes behind a
// !testing.Testing() guard, which coupled production code to the testing
// package and hid a lifecycle decision inside route registration. Route
// registration is now side-effect free; anything that constructs a HubServer
// without calling this method (every test, and any embedder that only wants
// the handlers) gets no background goroutines. Pollers immediately hit the
// GitHub API and read the package-level saas path variables, so starting them
// must remain an explicit, caller-owned choice.
//
// The provided ctx bounds every poller; cancelling it stops them all. The
// returned channel closes once every poller goroutine has exited, giving
// callers (the composition root ignores it; tests rely on it) a deterministic
// join for that contract.
func (s *HubServer) StartBackgroundPollers(ctx context.Context) <-chan struct{} {
	// The colony customer store (HIVE_HUB_CUSTOMER_STORE) opens and runs its
	// boot import before any poller can write a user record. The default is
	// colony (#19972); it is a no-op only in json mode with no colony.db.
	s.startHubCustomerStore(ctx)
	var wg sync.WaitGroup
	start := func(poller func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			poller(ctx)
		}()
	}
	// Recover any provisioning job lost with the previous process's in-memory
	// queue BEFORE the watcher starts timing records out (#21226).
	s.reconcileProvisioningQueue()
	start(s.startProvisionWatcher)
	start(s.StartLatestSHAPoller)
	// Periodically probe every spoke's unauthenticated /api/status and alert
	// on any that answer 200 (wide open) — catches auth drift automatically.
	start(s.StartAuthAudit)
	// Advisory-suppression profile (#4167): one structured log line every
	// cycle saying how many hives are stale and how many are stale but
	// UNREPORTED. Read-only measurement — no alert, no registry write.
	start(s.StartAdvisoryDiagnostics)
	// NPS relay pull (#9619): merges standalone hives' NPS responses from the
	// relay into the admin view. Returns at once unless a relay URL and pull
	// secret are configured.
	start(s.StartNPSRelayPull)
	// Fleet-alert bookkeeping persistence + hub-restart grace window (#11826).
	start(s.startAlertStatePersistence)
	// Live-vs-approved org reconciliation for assigned hives (#11847).
	start(s.startPlaceholderOrgSweep)
	// Hourly commit of spoke benchmark records to hivecommons/benchmarks
	// (hivecommons/hive#17694).
	start(s.StartBenchmarksPublisher)
	// Workflow marketplace nightly ingest + first-boot seed (#17620 phase 7).
	start(s.StartMarketplaceRefresh)
	// Skin marketplace hourly soak promotion (RFC #22969 S-35).
	start(s.StartSkinSoakPromotion)
	// Self-service (byo-) registrations past HIVE_HUB_SELFSERVICE_EXPIRY with
	// no accepted heartbeat are revoked and dropped from the registry (#18146).
	start(s.startSelfServiceExpirySweep)
	start(s.startCustomerConsentSweep)
	// Desired-permissions manifest (#22483): load now, then re-read so an
	// edited file or ConfigMap applies without a restart.
	start(s.startPermissionsManifestReload)
	// App permission fleet report (#22485): files one issue per App,
	// permission and manifest version for grants below the manifest.
	start(s.startPermissionReports)
	s.githubActivityMu.Lock()
	s.githubActivityCtx = ctx
	feed := s.githubActivityFeed
	if feed != nil {
		child, cancel := context.WithCancel(ctx)
		s.githubActivityCancel = cancel
		start(func(context.Context) { feed.Run(child) })
	}
	s.githubActivityMu.Unlock()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}
