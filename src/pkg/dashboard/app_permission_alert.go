package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/apphealth"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// GitHub App permission preflight banners (hivecommons/hive#22441).
//
// apphealth.RequiredPermissions is the table of permissions the hive's enabled
// features need; this file turns the gaps into the dashboard's existing
// system-alert banners (the `systemAlerts` list in /api/status). One alert per
// missing permission, so a banner disappears the moment that single grant
// lands rather than waiting for all of them.

// appPermissionAlertPrefix keys the per-permission "App is missing a
// permission" banners. Keep the prefix so ClearSystemAlertsExcept can expire
// the ones no longer missing on the next pass.
const appPermissionAlertPrefix = "github-app-missing-permission:"

// appPermissionAlertSeverity is a warning: the hive still works, but the
// affected feature will fail or degrade when it reaches the missing grant.
const appPermissionAlertSeverity = "warning"

// appPermissionPreflightInterval bounds how often the preflight calls GitHub.
// The installation's grants change only when an owner accepts a permission
// update, so ten minutes is frequent enough to surface a fix promptly without
// adding meaningful API traffic.
const appPermissionPreflightInterval = 10 * time.Minute

// Hub permissions manifest (hivecommons/hive#22484, step 3 of #22480). A
// hub-linked hive fetches the hub's desired-permissions manifest at each
// preflight and merges it with the compiled table
// (apphealth.RequiredPermissionsWithManifest). It falls back to the compiled
// table alone when the hive is not hub-linked, the hub is unreachable or has
// no manifest. A heartbeat carrying permission_recheck, or announcing a new
// manifest version, runs the preflight at once; the ten-minute poll stays the
// floor for hives without a hub.

// appPermissionManifestPath is the hub endpoint serving the manifest (#22483).
const appPermissionManifestPath = "/api/hub/permissions-manifest"

// appPermissionManifestMaxBody caps the manifest body (the hub's own limit).
const appPermissionManifestMaxBody = 256 << 10

// appPermissionManifestHTTP fetches the manifest; tests swap it.
var appPermissionManifestHTTP = &http.Client{Timeout: 15 * time.Second}

// appPermissionHubState is the hub side of the preflight: the last fetched
// manifest (ETag-validated) and the last heartbeat signal, so a signal that
// repeats every beat triggers one preflight, not one per beat.
type appPermissionHubState struct {
	once    sync.Once
	recheck chan struct{}

	mu         sync.Mutex
	announced  int
	recheckKey string
	etag       string
	manifest   *apphealth.PermissionManifest
}

// appPermissionRecheckChan is the preflight loop's wake-up channel.
func (s *Server) appPermissionRecheckChan() chan struct{} {
	h := &s.appPermHub
	h.once.Do(func() { h.recheck = make(chan struct{}, 1) })
	return h.recheck
}

// HandleHubPermissionSignal receives the permissions fields of a hub
// heartbeat response. It wakes the preflight immediately when the hub
// reports a new recheck (a different manifest version or set of gaps than
// last time) or announces a manifest version other than the one seen before.
// The first announcement after start only records the version, so a rolling
// restart adds no GitHub traffic; the next poll fetches it.
func (s *Server) HandleHubPermissionSignal(manifestVersion int, recheck *spoke.PermissionRecheck) {
	h := &s.appPermHub
	h.mu.Lock()
	wake := false
	if manifestVersion > 0 && manifestVersion != h.announced {
		wake = h.announced != 0
		h.announced = manifestVersion
	}
	key := ""
	if recheck != nil {
		gaps := make([]string, 0, len(recheck.Missing))
		for _, g := range recheck.Missing {
			gaps = append(gaps, g.Name+"="+g.Required+"/"+g.Granted)
		}
		sort.Strings(gaps)
		key = strconv.Itoa(recheck.ManifestVersion) + ":" + strconv.FormatInt(recheck.InstallationID, 10) + ":" + strings.Join(gaps, ",")
		if key != h.recheckKey {
			wake = true
		}
	}
	h.recheckKey = key
	h.mu.Unlock()
	if !wake {
		return
	}
	select {
	case s.appPermissionRecheckChan() <- struct{}{}:
	default: // a preflight is already pending
	}
}

// appPermissionHubBase is the hub base URL when this hive heartbeats to a hub
// and holds the credential the manifest endpoint requires, else "" (not
// hub-linked: the compiled table alone applies).
func (s *Server) appPermissionHubBase() string {
	cfg := s.deps.Config
	base := strings.TrimRight(strings.TrimSpace(cfg.Hub.URL), "/")
	if !cfg.Hub.Enabled || base == "" || strings.TrimSpace(cfg.HiveID) == "" || spoke.SpokeHeartbeatKey() == "" {
		return ""
	}
	return base
}

// fetchHubPermissionManifest returns the hub manifest and a short status for
// the preflight log: "not_linked", "not_configured" (404), "unreachable"
// (any other failure) or "ok". Only "ok" returns a manifest; every other
// status means the compiled table alone.
func (s *Server) fetchHubPermissionManifest(ctx context.Context) (*apphealth.PermissionManifest, string) {
	base := s.appPermissionHubBase()
	if base == "" {
		return nil, "not_linked"
	}
	h := &s.appPermHub
	req, err := s.hubRequest(ctx, http.MethodGet, base+appPermissionManifestPath, nil)
	if err != nil {
		return nil, "unreachable"
	}
	h.mu.Lock()
	cached, etag := h.manifest, h.etag
	h.mu.Unlock()
	if cached != nil && etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := appPermissionManifestHTTP.Do(req)
	if err != nil {
		return nil, "unreachable"
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotModified && cached != nil:
		return cached, "ok"
	case resp.StatusCode == http.StatusNotFound:
		return nil, "not_configured"
	case resp.StatusCode != http.StatusOK:
		return nil, "unreachable"
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, appPermissionManifestMaxBody+1))
	if err != nil || len(body) > appPermissionManifestMaxBody {
		return nil, "unreachable"
	}
	var m apphealth.PermissionManifest
	if err := json.Unmarshal(body, &m); err != nil || m.Version < 1 {
		return nil, "unreachable"
	}
	h.mu.Lock()
	h.manifest, h.etag = &m, resp.Header.Get("ETag")
	h.mu.Unlock()
	return &m, "ok"
}

// appPermissionAlertID is the banner id for one missing permission.
func appPermissionAlertID(permission string) string {
	return appPermissionAlertPrefix + permission
}

// reconcileAppPermissionAlerts is level-triggered: missing is the complete
// current set, so any previously raised permission banner not in it is cleared.
// Each missing permission gets its own alert naming that grant and the App
// settings URL, so granting one removes exactly that banner.
func (s *Server) reconcileAppPermissionAlerts(missing []apphealth.PermissionRequirement, account, appSlug, apiURL string) {
	keep := make(map[string]struct{}, len(missing))
	for _, m := range missing {
		id := appPermissionAlertID(m.Permission)
		keep[id] = struct{}{}
		msg := apphealth.PermissionGapMessage([]apphealth.PermissionRequirement{m}, account, appSlug, apiURL)
		s.AddSystemAlert(id, appPermissionAlertSeverity, msg)
	}
	s.ClearSystemAlertsExcept(appPermissionAlertPrefix, keep)
}

// StartAppPermissionPreflight runs the permission preflight from a background
// ticker. It is safe to call once from Start(); the first probe runs after one
// interval so a rolling pod restart never adds startup GitHub traffic. A hub
// signal (HandleHubPermissionSignal) runs it at once without waiting for the
// tick.
func (s *Server) StartAppPermissionPreflight(ctx context.Context) {
	recheck := s.appPermissionRecheckChan()
	go func() {
		t := time.NewTicker(appPermissionPreflightInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.runAppPermissionPreflight(ctx)
			case <-recheck:
				s.runAppPermissionPreflight(ctx)
			}
		}
	}()
}

// runAppPermissionPreflight probes the installation's granted permissions and
// reconciles the banners. A probe error is treated as "no new information" and
// leaves the existing banners alone: a transient GitHub outage must not make a
// real permission gap disappear.
func (s *Server) runAppPermissionPreflight(ctx context.Context) {
	if s.deps == nil || s.deps.Config == nil {
		return
	}
	auth := s.deps.GHAppAuth
	if auth == nil {
		// Token-authenticated hive: there is no installation to check.
		s.reconcileAppPermissionAlerts(nil, "", "", "")
		return
	}
	info, err := installationPermissionProbe(ctx, auth)
	if err != nil || info == nil {
		return
	}
	cfg := s.deps.Config
	manifest, hubStatus := s.fetchHubPermissionManifest(ctx)
	hiveVersion, _ := fleetReportBuildInfo()
	required, merged := apphealth.RequiredPermissionsWithManifest(cfg, manifest, info.AppSlug, hiveVersion)
	hub := "none"
	if manifest != nil {
		hub = fmt.Sprintf("v%d", manifest.Version)
		if !merged {
			// Older than the compiled table, another App's, or a hive
			// with no repos: fetched but not applied.
			hubStatus = "ignored"
		}
	}
	if s.logger != nil {
		s.logger.Info("permission_set",
			"compiled", fmt.Sprintf("v%d", apphealth.CompiledPermissionsVersion),
			"hub", hub, "hub_status", hubStatus, "app", info.AppSlug, "required", len(required))
	}
	missing := apphealth.MissingPermissions(info.Permissions, required)
	s.reconcileAppPermissionAlerts(missing, info.Account, info.AppSlug, cfg.GitHub.APIURL)
}
