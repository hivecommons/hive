package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// urlUnreachableMinFailures is how many CONSECUTIVE failed probes a hive
	// must accumulate before it is alerted on. The audit runs every
	// authAuditInterval (30m), so this is ~1h of sustained failure — long
	// enough that a spoke restart, an ingress reload or a brief DNS blip has
	// resolved, short enough to catch a genuinely dead link the same morning.
	urlUnreachableMinFailures = 2

	// urlUnreachableMinAge is how long after registration a hive is exempt.
	// A freshly provisioned hive legitimately 503s while cert-manager issues a
	// certificate and the ingress controller reloads; alerting during that
	// window would make every new hive page someone. This is the "not yet
	// servable (normal)" vs "broken (converged long ago)" boundary.
	urlUnreachableMinAge = 2 * time.Hour

	// urlClusterOutageRatio is the share of a cluster's probed hives that must
	// fail before the failures are treated as a single cluster-wide outage
	// instead of per-hive breakage. the heartbeat-only cluster has been intermittently unreachable
	// from the hub, and a partition there must not raise 30 separate alerts.
	urlClusterOutageRatio = 0.5

	// urlClusterOutageMinHives is the smallest cluster size the outage rollup
	// applies to. Below this, "most hives failed" is not evidence of an outage
	// — on a 2-hive cluster a single genuinely broken hive already crosses the
	// ratio, and rolling it up would hide a real defect.
	urlClusterOutageMinHives = 3

	// urlUnreachableMinAlertEvaluations is hub-side hysteresis for Critical
	// URL alerts. A candidate must persist across this many dashboard
	// evaluations before it reaches the Attention panel; the streak clears on
	// the first healthy/ambiguous evaluation.
	urlUnreachableMinAlertEvaluations = 3
)

// urlHealthStatePath is where probe results are kept across hub restarts.
var urlHealthStatePath = "/data/saas/hub-url-health.json"

// urlHealthyStatus reports whether an HTTP status from a spoke's dashboard URL
// means the URL is genuinely serving.
//
// This is the load-bearing distinction that the auth audit's notion of
// "reachable" does NOT make: a 503 from an OpenShift router or an nginx
// controller is a perfectly successful HTTP transaction, so the transport
// succeeded — but there is no backend behind the hostname and the user gets an
// error page. Treating that as reachable is exactly how a dead vanity URL hid
// behind a green dot.
//
// Healthy responses:
//   - 200: the dashboard rendered (the auth audit separately flags this as
//     wide open; for reachability it is a success).
//   - 30x: redirected to login. The hub's own spokes do this, so it is the
//     single most common healthy answer and must never read as a failure.
//   - 401/403: an authenticated endpoint refusing an anonymous caller. This is
//     what every heartbeat-only-cluster spoke returns via its OAuth proxy — healthy.
//
// Anything else (5xx, 404, and any transport error) is a failure.
func urlHealthyStatus(status int) bool {
	switch {
	case status == http.StatusOK:
		return true
	case status >= 300 && status < 400:
		return true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return true
	default:
		return false
	}
}

// urlProbeResult is one probe of one hive's dashboard URL.
type urlProbeResult struct {
	// Status is the HTTP status observed, or 0 when the request never
	// completed (DNS failure, TLS failure, timeout).
	Status int
	// Healthy is urlHealthyStatus(Status), false for a transport error.
	Healthy bool
}

// urlHealthState tracks consecutive failures per hive across audit passes. It
// is the memory that lets a transient blip be distinguished from a hive that
// converged long ago and is still failing.
type urlHealthState struct {
	mu sync.Mutex
	// path is the file load and save use. Empty means memory only. Set once,
	// before the state is shared.
	path string
	// consecutiveFailures[hiveID] counts probes in a row that came back
	// unhealthy. Reset to zero by any healthy probe.
	consecutiveFailures map[string]int
	// lastStatus[hiveID] is the most recent observed status, surfaced in the
	// alert reason so an operator sees "503" rather than just "unreachable".
	lastStatus map[string]int
	// criticalEvaluations[hiveID] counts consecutive hub evaluations where the
	// Critical URL condition was present. Cleared immediately when absent.
	criticalEvaluations map[string]int
}

func newURLHealthState() *urlHealthState {
	return &urlHealthState{
		consecutiveFailures: map[string]int{},
		lastStatus:          map[string]int{},
		criticalEvaluations: map[string]int{},
	}
}

// persistedURLHealth is the JSON shape of urlHealthStatePath. The alert
// hysteresis (criticalEvaluations) is deliberately left out: it counts
// evaluations of one hub process.
type persistedURLHealth struct {
	ConsecutiveFailures map[string]int `json:"consecutiveFailures,omitempty"`
	LastStatus          map[string]int `json:"lastStatus,omitempty"`
}

// save writes the probe results atomically (tmp+rename). Without it every hub
// restart forgets the first of the two failures that hide a hive, so a hub that
// restarts about as often as it probes never hides one (#28124). Only the audit
// loop calls it, so writers need no lock of their own.
func (u *urlHealthState) save() error {
	if u == nil || u.path == "" {
		return nil
	}
	failures, statuses := u.snapshot()
	data, err := json.MarshalIndent(persistedURLHealth{ConsecutiveFailures: failures, LastStatus: statuses}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal url health: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(u.path), 0o755); err != nil {
		return fmt.Errorf("create url health dir: %w", err)
	}
	tmpPath := u.path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return fmt.Errorf("write url health tmp file: %w", err)
	}
	if err := os.Rename(tmpPath, u.path); err != nil {
		return fmt.Errorf("rename url health file: %w", err)
	}
	return nil
}

// load restores what save wrote. A missing file is normal; a corrupt one is
// quarantined so the hub starts fresh instead of failing on every boot.
func (u *urlHealthState) load() error {
	if u == nil || u.path == "" {
		return nil
	}
	data, err := os.ReadFile(u.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read url health: %w", err)
	}
	var stored persistedURLHealth
	if err := json.Unmarshal(data, &stored); err != nil {
		quarantine := u.path + alertAcksQuarantineSuffix
		if renameErr := os.Rename(u.path, quarantine); renameErr != nil {
			return fmt.Errorf("quarantine corrupt url health file: %w (parse error: %v)", renameErr, err)
		}
		return fmt.Errorf("url health file was corrupt, moved to %s: %w", quarantine, err)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for id, n := range stored.ConsecutiveFailures {
		u.consecutiveFailures[id] = n
	}
	for id, status := range stored.LastStatus {
		u.lastStatus[id] = status
	}
	return nil
}

// loadURLHealth points urlHealth at its file and restores the last results.
func (s *HubServer) loadURLHealth() {
	s.urlHealth.path = urlHealthStatePath
	if err := s.urlHealth.load(); err != nil {
		s.logger.Error("failed to load persisted url health, starting fresh", "error", err)
	}
}

// observe records one probe result and returns the running consecutive-failure
// count for that hive.
func (u *urlHealthState) observe(hiveID string, res urlProbeResult) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.lastStatus[hiveID] = res.Status
	if res.Healthy {
		delete(u.consecutiveFailures, hiveID)
		return 0
	}
	u.consecutiveFailures[hiveID]++
	return u.consecutiveFailures[hiveID]
}

// snapshot returns a copy of the current per-hive failure counts and last
// statuses, for building alerts without holding the lock.
func (u *urlHealthState) snapshot() (failures map[string]int, statuses map[string]int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	failures = make(map[string]int, len(u.consecutiveFailures))
	for k, v := range u.consecutiveFailures {
		failures[k] = v
	}
	statuses = make(map[string]int, len(u.lastStatus))
	for k, v := range u.lastStatus {
		statuses[k] = v
	}
	return failures, statuses
}

// forget drops hives that are no longer in the registry so the maps do not
// grow without bound as pool slots are recycled.
func (u *urlHealthState) forget(known map[string]bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for id := range u.consecutiveFailures {
		if !known[id] {
			delete(u.consecutiveFailures, id)
		}
	}
	for id := range u.lastStatus {
		if !known[id] {
			delete(u.lastStatus, id)
		}
	}
	for id := range u.criticalEvaluations {
		if !known[id] {
			delete(u.criticalEvaluations, id)
		}
	}
}

func (u *urlHealthState) criticalEvaluation(hiveID string, active bool) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !active {
		delete(u.criticalEvaluations, hiveID)
		return 0
	}
	u.criticalEvaluations[hiveID]++
	return u.criticalEvaluations[hiveID]
}

// publicReachability returns, for every hive the hub has probed, whether its
// public URL currently counts as reachable from the hub. A hive is unreachable
// once it has failed urlUnreachableMinFailures consecutive probes, the same
// threshold the unreachable alert uses, so a single blip never hides a hive.
// Hives with no probe result are absent: unknown is never read as unreachable.
// Nil-safe; takes only the leaf lock, so call it before acquiring s.mu.
func (u *urlHealthState) publicReachability() map[string]bool {
	if u == nil {
		return nil
	}
	failures, statuses := u.snapshot()
	out := make(map[string]bool, len(statuses))
	for id := range statuses {
		out[id] = failures[id] < urlUnreachableMinFailures
	}
	return out
}

// clusterOutage reports whether a cluster's failures should be rolled up into
// a single outage rather than alerted per hive. Requires both a minimum
// cluster size and a majority of its probed hives failing.
func clusterOutage(failed, probed int) bool {
	if probed < urlClusterOutageMinHives {
		return false
	}
	return float64(failed)/float64(probed) >= urlClusterOutageRatio
}

func (s *HubServer) hubFrontedDashboardURL(rawURL string) bool {
	host := dashboardHost(rawURL)
	if host == "" {
		return false
	}
	suffix := s.hubDomainSuffix()
	if suffix == "" {
		return false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	suffix = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(suffix), "."), ".")
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

func (s *HubServer) hubDomainSuffix() string {
	for _, key := range []string{"HIVE_HUB_PUBLIC_URL", "HIVE_PUBLIC_URL", "HIVE_HUB_BASE_URL", "HIVE_DASHBOARD_URL", "HIVE_HUB_URL"} {
		if suffix := domainSuffixFromBaseURL(os.Getenv(key)); suffix != "" {
			return suffix
		}
	}
	if s != nil {
		if c, ok := s.clusters[defaultClusterID]; ok && c.Domain != "" {
			return c.Domain
		}
	}
	return ""
}

func domainSuffixFromBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// urlUnreachableAlerts builds the per-hive unreachable-URL alerts for the
// current fleet. It is fed into evaluateAlerts' driftAlerts parameter, the
// pre-existing seam for signals computed outside the evaluator, so this shares
// all of the ack/dedup/first-seen machinery rather than adding a parallel one.
//
// A hive is critical when its local listener self-check fails, when the spoke
// confirms no route/ingress exists, or when a hub-fronted URL fails from the
// hub while the spoke heartbeat is stale/offline. If a hub-fronted probe fails
// while heartbeats are fresh and the spoke self-check is OK or unknown, the
// result is only informational: the URL is private from the hub's vantage
// point, not proved dead.
func (s *HubServer) urlUnreachableAlerts(hives []RegistryEntry, now time.Time) []Alert {
	// A HubServer built directly by a test has no urlHealth; no probe has run,
	// so only spoke self-check failures can be reported.
	if s == nil {
		return nil
	}
	failures := map[string]int{}
	statuses := map[string]int{}
	if s.urlHealth != nil {
		failures, statuses = s.urlHealth.snapshot()
	}

	// Recompute the per-cluster tallies from the failure map so the outage
	// suppression here matches what the audit logged.
	clusterProbed := map[string]int{}
	clusterFailed := map[string]int{}
	for _, h := range hives {
		if h.DashboardURL == "" || isUnassignedPlaceholder(h.Org, h.ProvStatus) || (s != nil && !s.hubFrontedDashboardURL(h.DashboardURL)) {
			continue
		}
		clusterProbed[h.ClusterID]++
		if failures[h.ID] > 0 {
			clusterFailed[h.ClusterID]++
		}
	}

	var alerts []Alert
	for _, h := range hives {
		if isUnassignedPlaceholder(h.Org, h.ProvStatus) {
			if s.urlHealth != nil {
				s.urlHealth.criticalEvaluation(h.ID, false)
			}
			continue
		}
		if publicURLSelfCheckFailed(h.PublicURLSelfCheck) {
			if s.urlHealth != nil && s.urlHealth.criticalEvaluation(h.ID, true) < urlUnreachableMinAlertEvaluations {
				continue
			}
			alerts = append(alerts, Alert{
				HiveID:   h.ID,
				HiveName: h.Name,
				Type:     AlertTypeURLUnreachable,
				Severity: AlertSeverityCritical,
				Reason:   publicURLSelfCheckFailureReason(h),
			})
			continue
		}
		if routeExistenceMissing(h.RouteExists) {
			if s.urlHealth != nil && s.urlHealth.criticalEvaluation(h.ID, true) < urlUnreachableMinAlertEvaluations {
				continue
			}
			alerts = append(alerts, Alert{
				HiveID:   h.ID,
				HiveName: h.Name,
				Type:     AlertTypeURLUnreachable,
				Severity: AlertSeverityCritical,
				Reason:   routeExistenceFailureReason(h),
			})
			continue
		}
		if !s.hubFrontedDashboardURL(h.DashboardURL) {
			if s.urlHealth != nil {
				s.urlHealth.criticalEvaluation(h.ID, false)
			}
			continue
		}
		n := failures[h.ID]
		if n < urlUnreachableMinFailures {
			if s.urlHealth != nil {
				s.urlHealth.criticalEvaluation(h.ID, false)
			}
			continue
		}
		if !urlUnreachableEligible(h.RegisteredAt, now) {
			if s.urlHealth != nil {
				s.urlHealth.criticalEvaluation(h.ID, false)
			}
			continue
		}
		if heartbeatFreshForURLCheck(h, now) {
			if s.urlHealth != nil {
				s.urlHealth.criticalEvaluation(h.ID, false)
			}
			alerts = append(alerts, Alert{
				HiveID:   h.ID,
				HiveName: h.Name,
				Type:     AlertTypeURLPrivateNetwork,
				Severity: AlertSeverityInfo,
				Reason:   urlPrivateNetworkReason(h, statuses[h.ID]),
			})
			continue
		}
		if !clusterOutage(clusterFailed[h.ClusterID], clusterProbed[h.ClusterID]) {
			if s.urlHealth != nil && s.urlHealth.criticalEvaluation(h.ID, true) < urlUnreachableMinAlertEvaluations {
				continue
			}
			alerts = append(alerts, Alert{
				HiveID:   h.ID,
				HiveName: h.Name,
				Type:     AlertTypeURLUnreachable,
				// Critical: the user-facing link is dead and the spoke is not
				// freshly heartbeating to contradict the hub-side probe.
				Severity: AlertSeverityCritical,
				Reason:   urlUnreachableReason(h.DashboardURL, statuses[h.ID]),
			})
		} else if s.urlHealth != nil {
			s.urlHealth.criticalEvaluation(h.ID, false)
		}
	}
	return alerts
}

// urlUnreachableFacet reports whether a single hive should show the dead-link
// pill, and why. It applies the SAME gates as urlUnreachableAlerts (minimum
// consecutive failures, minimum age, cluster-outage suppression) by reusing the
// alert list itself, so the pill and the alert panel can never disagree about
// which hives are affected — the contract advisoryStale established.
func urlUnreachableFacet(alerts []Alert, hiveID string) (bool, string) {
	for _, a := range alerts {
		if a.HiveID == hiveID && a.Type == AlertTypeURLUnreachable {
			return true, a.Reason
		}
	}
	return false, ""
}

func privateURLFacet(alerts []Alert, hiveID string) (bool, string) {
	for _, a := range alerts {
		if a.HiveID == hiveID && a.Type == AlertTypeURLPrivateNetwork {
			return true, a.Reason
		}
	}
	return false, ""
}

// urlUnreachableReason renders an operator-facing explanation that names the
// URL and what it actually returned, so the fix is obvious from the alert.
func urlUnreachableReason(url string, status int) string {
	if status == 0 {
		return "public URL " + url + " did not respond (DNS, TLS or timeout)"
	}
	return "public URL " + url + " returned HTTP " + itoa(status)
}

func urlPrivateNetworkReason(h RegistryEntry, status int) string {
	base := "private network — not reachable from the public internet"
	if h.DashboardURL != "" {
		base = "private network — hub could not reach " + h.DashboardURL + " from the public internet"
	}
	if publicURLSelfCheckOK(h.PublicURLSelfCheck) {
		return base + ", but the spoke self-check reports the dashboard URL healthy"
	}
	if status == 0 {
		return base + "; the hive is still heartbeating, so this is likely a hub vantage-point limit"
	}
	return base + " (hub saw HTTP " + itoa(status) + "); the hive is still heartbeating"
}

func publicURLSelfCheckOK(check *PublicURLSelfCheck) bool {
	return check != nil && check.Status == PublicURLSelfCheckOK
}

func publicURLSelfCheckFailed(check *PublicURLSelfCheck) bool {
	return check != nil && check.Status == PublicURLSelfCheckFail
}

func routeExistenceMissing(check *RouteExistenceCheck) bool {
	return check != nil && check.Status == RouteExistenceMissing
}

func publicURLSelfCheckFailureReason(h RegistryEntry) string {
	reason := "dashboard listener failed local self-check for " + h.DashboardURL
	check := h.PublicURLSelfCheck
	if check == nil {
		return reason
	}
	if check.HTTPStatus > 0 {
		reason = "dashboard listener returned HTTP " + itoa(check.HTTPStatus) + " for " + h.DashboardURL
	}
	if errText := check.Error; errText != "" {
		reason += " (spoke self-check: " + errText + ")"
	} else {
		reason += " (spoke self-check failed)"
	}
	return reason
}

func routeExistenceFailureReason(h RegistryEntry) string {
	host := dashboardHost(h.DashboardURL)
	if h.RouteExists != nil && h.RouteExists.Host != "" {
		host = h.RouteExists.Host
	}
	if host == "" {
		return "dashboard route/ingress does not exist"
	}
	return "dashboard route/ingress for " + host + " does not exist"
}

func heartbeatFreshForURLCheck(h RegistryEntry, now time.Time) bool {
	if h.Online {
		return true
	}
	if h.LastHeartbeat == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, h.LastHeartbeat)
	if err != nil {
		return false
	}
	return now.Sub(t) <= maxHeartbeatAge
}

// urlUnreachableEligible reports whether a hive is old enough to be alerted on
// for an unreachable URL. A hive with no parseable registration time is NOT
// eligible — unknown is never alarmed on.
func urlUnreachableEligible(registeredAt string, now time.Time) bool {
	if registeredAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, registeredAt)
	if err != nil {
		return false
	}
	return now.Sub(t) >= urlUnreachableMinAge
}
