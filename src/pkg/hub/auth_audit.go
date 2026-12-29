package hub

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/prosefilter"
)

const (
	// authAuditInterval is how often the full fleet is probed. Security drift is
	// rare and probing every spoke has a cost, so this is deliberately slow.
	authAuditInterval = 30 * time.Minute

	// authAuditStartupDelay lets the hub finish booting (and spokes settle after
	// a fleet-wide rollout) before the first probe, so a spoke that is merely
	// mid-restart isn't misread.
	authAuditStartupDelay = 5 * time.Minute

	// authAuditProbeTimeout bounds each per-spoke probe. Firewalled/unreachable
	// spokes (the heartbeat-only cluster from the hub) simply time out and are reported as
	// "unreachable", never as open.
	authAuditProbeTimeout = 8 * time.Second

	// authAuditPath is the unauthenticated endpoint probed. It returns hive
	// status data on an open spoke (200) and redirects/401s on a protected one.
	authAuditPath = "/api/status"
)

// StartAuthAudit runs the periodic wide-open audit until ctx is cancelled.
// Launch as a goroutine alongside the other hub background loops.
func (s *HubServer) StartAuthAudit(ctx context.Context) {
	s.logger.Info("auth audit started", "interval", authAuditInterval.String(), "startup_delay", authAuditStartupDelay.String())

	// A dedicated client that does NOT follow redirects: a 30x is the SIGNAL
	// that a spoke is protected (redirecting to login), so following it would
	// mask the very thing we're checking.
	client := &http.Client{
		Timeout: authAuditProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			// Spokes use public CAs; this is a read-only unauthenticated probe of
			// our own fleet, so keep default verification. A private-CA spoke that
			// fails TLS is reported unreachable, not open.
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}

	timer := time.NewTimer(authAuditStartupDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.runAuthAudit(ctx, client)
			timer.Reset(authAuditInterval)
		}
	}
}

// runAuthAudit probes every registered spoke once and alerts on any that are
// wide open. It never blocks the caller for long: probes run sequentially with
// a tight per-probe timeout (the fleet is small and this runs off-cadence).
func (s *HubServer) runAuthAudit(ctx context.Context, client *http.Client) {
	s.mu.RLock()
	hives := make([]RegistryEntry, len(s.registry.Hives))
	copy(hives, s.registry.Hives)
	s.mu.RUnlock()

	var open []string
	probed, unreachable := 0, 0
	// Per-cluster tallies so a whole cluster going dark (the heartbeat-only cluster has been
	// intermittently unreachable from the hub) is reported as ONE outage rather
	// than as N individually broken hives.
	clusterProbed := map[string]int{}
	clusterFailed := map[string]int{}
	known := map[string]bool{}
	for _, h := range hives {
		// Only probe hives that report a real dashboard URL (heartbeating spokes).
		base := strings.TrimRight(h.DashboardURL, "/")
		if base == "" || strings.Contains(base, "localhost") || !s.hubFrontedDashboardURL(base) {
			// Not part of the wide-open audit, but if /contribute advertises
			// this hive the hub still checks that its portal answers from
			// here (#23490): a fresh heartbeat proves the pod is alive, not
			// that its public ingress is.
			if s.probeContributeLandingReachability(ctx, client, h) {
				known[h.ID] = true
			}
			continue
		}
		probed++
		known[h.ID] = true
		clusterProbed[h.ClusterID]++
		status, wideOpen, reachable := probeWideOpen(ctx, client, base)
		// Reachability is a STRICTER test than the auth audit's "reachable": a
		// 503 from an ingress with no backend is a completed HTTP transaction,
		// so reachable is true, yet the user still gets an error page. Record
		// the status-based verdict, not the transport one.
		healthy := reachable && urlHealthyStatus(status)
		if s.urlHealth != nil {
			s.urlHealth.observe(h.ID, urlProbeResult{Status: status, Healthy: healthy})
		}
		if !healthy {
			clusterFailed[h.ClusterID]++
		}
		if !reachable {
			unreachable++
			continue
		}
		if wideOpen {
			open = append(open, h.ID)
		}
	}
	// Drop recycled pool slots so the failure counters cannot grow unbounded.
	if s.urlHealth != nil {
		s.urlHealth.forget(known)
		// A hub shutting down mid-pass cancels its remaining probes. Those are
		// not failures of the hives, so do not carry them into the next process.
		if ctx.Err() == nil {
			if err := s.urlHealth.save(); err != nil {
				s.logger.Error("failed to persist url health", "error", err)
			}
		}
	}
	s.reportURLHealth(hives, clusterProbed, clusterFailed)

	if len(open) == 0 {
		s.logger.Info("auth audit: no wide-open spokes", "probed", probed, "unreachable", unreachable)
		return
	}

	// WIDE OPEN found — log loudly and push an ntfy alert if configured.
	msg := fmt.Sprintf("%d WIDE-OPEN hive(s) — unauthenticated %s returned 200: %s",
		len(open), authAuditPath, strings.Join(open, ", "))
	s.logger.Warn("auth audit: WIDE-OPEN spokes detected", "count", len(open), "hives", strings.Join(open, ", "))
	s.pushAuthAuditAlert(msg)
}

// probeWideOpen fetches base+authAuditPath with NO auth. Returns the observed
// HTTP status (0 when the request never completed), wideOpen and reachable.
// wideOpen is true only on a 200 (dashboard served to anyone). A 30x/401/403
// means protected. A transport error means unreachable (e.g. a firewalled
// heartbeat-only-cluster spoke the hub can't reach), never counted as open.
//
// The status is returned so callers can distinguish a SERVING spoke from one
// whose ingress answered with an error: reachable only says the HTTP exchange
// completed, which is true of a 503 from a routed hostname with no backend.
func probeWideOpen(ctx context.Context, client *http.Client, base string) (status int, wideOpen, reachable bool) {
	reqCtx, cancel := context.WithTimeout(ctx, authAuditProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+authAuditPath, nil)
	if err != nil {
		return 0, false, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false, false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, resp.StatusCode == http.StatusOK, true
}

// landingProbeTransport builds the transport for landing probes. It is a var so
// tests can route the dial to a local server.
var landingProbeTransport = func() http.RoundTripper { return pinnedFetchTransport(isPrivateURL) }

// probeContributeLandingReachability records, in the shared urlHealth state, a
// reachability probe of the public URL the /contribute landing links to for a
// hive the wide-open audit does not cover (its dashboard is not hub-fronted,
// e.g. a spoke behind its own cluster ingress). It only probes hives that pass
// the landing's heartbeat gate and reports whether it probed, so the caller
// keeps the result from being forgotten. These observations never raise
// url-unreachable alerts: urlUnreachableAlerts skips non-hub-fronted URLs
// before it reads the failure counts; they only gate the public listing.
func (s *HubServer) probeContributeLandingReachability(ctx context.Context, client *http.Client, h RegistryEntry) bool {
	if s.urlHealth == nil || !contributeLandingEligible(h) {
		return false
	}
	base := strings.TrimSuffix(registryEntryContributeURL(h), "/contribute")
	if base == "" {
		return false
	}
	// The URL is self-reported by the spoke: refuse private targets and dial
	// through the pinned transport so a rebinding name cannot reach one.
	if isPrivateURL(ctx, base) {
		return false
	}
	guarded := &http.Client{
		Timeout:       client.Timeout,
		CheckRedirect: client.CheckRedirect,
		Transport:     landingProbeTransport(),
	}
	status, _, reachable := probeWideOpen(ctx, guarded, base)
	s.urlHealth.observe(h.ID, urlProbeResult{Status: status, Healthy: reachable && urlHealthyStatus(status)})
	return true
}

// reportURLHealth logs the outcome of the reachability side of the audit,
// rolling whole-cluster failures up into a single line. The per-hive alerts
// themselves are built later by urlUnreachableAlerts, from the same state, so
// the log and the alert panel can never disagree about which hives are broken.
func (s *HubServer) reportURLHealth(hives []RegistryEntry, clusterProbed, clusterFailed map[string]int) {
	for clusterID, failed := range clusterFailed {
		if failed == 0 {
			continue
		}
		if clusterOutage(failed, clusterProbed[clusterID]) {
			s.logger.Warn("url reachability: cluster-wide failure, suppressing per-hive alerts",
				"cluster", clusterID, "failed", failed, "probed", clusterProbed[clusterID])
			continue
		}
		s.logger.Warn("url reachability: hives whose public URL did not serve",
			"cluster", clusterID, "failed", failed, "probed", clusterProbed[clusterID])
	}
}

// pushAuthAuditAlert sends a high-priority ntfy notification when a wide-open
// spoke is found, if HIVE_NTFY_SERVER + HIVE_NTFY_TOPIC are configured. It is
// best-effort: failure to alert is logged but never fatal. The log Warn above
// is always emitted regardless, so an external log-based alert still fires.
func (s *HubServer) pushAuthAuditAlert(message string) {
	s.pushNtfy("auth audit", "Hive: WIDE-OPEN spoke detected", "warning,lock", message)
}

// pushNtfy posts a high-priority ntfy notification when HIVE_NTFY_SERVER and
// HIVE_NTFY_TOPIC are configured, and reports whether it was accepted.
func (s *HubServer) pushNtfy(logPrefix, title, tags, message string) bool {
	server := strings.TrimRight(os.Getenv("HIVE_NTFY_SERVER"), "/")
	topic := os.Getenv("HIVE_NTFY_TOPIC")
	if server == "" || topic == "" {
		return false
	}
	message = prosefilter.Sanitize(message)
	req, err := http.NewRequest(http.MethodPost, server+"/"+topic, strings.NewReader(message))
	if err != nil {
		s.logger.Warn(logPrefix+": failed to build ntfy request", "error", err)
		return false
	}
	req.Header.Set("Title", title)
	req.Header.Set("Priority", "high")
	if tags != "" {
		req.Header.Set("Tags", tags)
	}
	client := &http.Client{Timeout: ntfyPushTimeout}
	resp, err := client.Do(req)
	if err != nil {
		s.logger.Warn(logPrefix+": ntfy push failed", "error", err)
		return false
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.logger.Warn(logPrefix+": ntfy rejected notification", "status", resp.StatusCode)
		return false
	}
	return true
}

// ntfyPushTimeout bounds one ntfy notification request.
const ntfyPushTimeout = 8 * time.Second
