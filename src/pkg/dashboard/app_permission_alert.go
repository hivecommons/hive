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
	ghpkg "github.com/hivecommons/hive/pkg/github"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// GitHub App permission preflight banners (hivecommons/hive#22441).
//
// apphealth.RequiredPermissions is the floor of permissions the hive's enabled
// features need; this file turns the gap between the installed App's declared
// permissions and the source App's set into the dashboard's existing
// system-alert banner (the `systemAlerts` list in /api/status). A single alert
// enumerates every gap, so an operator sees the whole diff and one remedy.

// appPermissionAlertPrefix keys the "App is missing permissions" banner. The
// prefix is kept (and still matched by ClearSystemAlertsExcept) so alerts from
// the previous per-permission scheme — `github-app-missing-permission:<name>` —
// are expired the first time the consolidated alert reconciles.
const appPermissionAlertPrefix = "github-app-missing-permission:"

// appPermissionAlertAllID is the SINGLE banner that now enumerates every
// missing permission. One alert (rather than one per permission) keeps the
// list in one place and one remedy, and avoids N overlapping banners that each
// repeat the same source-App context.
const appPermissionAlertAllID = appPermissionAlertPrefix + "all"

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
	base := strings.TrimRight(strings.TrimSpace(cfg.HubView().URL), "/")
	if !cfg.HubView().Enabled || base == "" || strings.TrimSpace(cfg.HiveID) == "" || spoke.SpokeHeartbeatKey() == "" {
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

// appIdentityProbe resolves the authenticated App (owner, slug, declared
// permissions) from GET /app; tests swap it.
var appIdentityProbe = func(ctx context.Context, auth *ghpkg.AppAuth) (ghpkg.AppIdentity, error) {
	if auth == nil {
		return ghpkg.AppIdentity{}, fmt.Errorf("GitHub App auth not configured")
	}
	return auth.Identity(ctx)
}

// reconcileAppPermissionAlerts is level-triggered: missing is the complete
// current set, so when it is empty every permission banner is cleared. A
// non-empty set is rendered as ONE alert enumerating all the gaps, so an
// operator sees the whole diff at once instead of one banner per permission.
func (s *Server) reconcileAppPermissionAlerts(missing []apphealth.PermissionRequirement, ctx apphealth.PermissionGapContext) {
	if len(missing) == 0 && len(ctx.InstallationPending) == 0 {
		s.ClearSystemAlertsExcept(appPermissionAlertPrefix, nil)
		return
	}
	s.AddSystemAlert(appPermissionAlertAllID, appPermissionAlertSeverity, apphealth.PermissionGapMessage(missing, ctx))
	s.ClearSystemAlertsExcept(appPermissionAlertPrefix, map[string]struct{}{appPermissionAlertAllID: {}})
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
		s.reconcileAppPermissionAlerts(nil, apphealth.PermissionGapContext{})
		return
	}
	// The preflight is the documented ten-minute re-read (and the hub's
	// recheck signal): it reads GitHub, and refreshes what the other probes reuse.
	auth.ForgetInstallation()
	info, err := installationPermissionProbe(ctx, auth)
	if err != nil || info == nil {
		return
	}
	cfg := s.deps.Config
	manifest, hubStatus := s.fetchHubPermissionManifest(ctx)
	hiveVersion, _ := fleetReportBuildInfo()
	required, merged := apphealth.RequiredPermissionsWithManifest(cfg, manifest, info.AppSlug, hiveVersion)
	required = s.withoutUnusableHookPermission(required)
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

	// The primary comparison is the App's DECLARED permissions (GET /app)
	// against the source App's permission set (the hub manifest merged over the
	// compiled floor). The installation's granted permissions are consulted
	// only to separate "the App does not declare it" from "the App declares it
	// but this installation has not accepted the update yet".
	gapCtx := apphealth.PermissionGapContext{AppSlug: info.AppSlug, APIURL: cfg.GitHub.APIURL}
	granted := info.Permissions
	if ident, ierr := appIdentityProbe(ctx, auth); ierr == nil {
		granted = ident.Permissions
		gapCtx.AppSlug = ident.Slug
		gapCtx.AppOwner = ident.Owner
		gapCtx.AppOwnerType = ident.OwnerType
		if manifest != nil && merged {
			// Name the source App only when its manifest actually shaped the
			// requirement set; an ignored manifest is not a source comparison.
			gapCtx.SourceAppSlug = manifest.AppSlug
		}
	} else if s.logger != nil {
		// No GET /app means no owner for a settings link and no way to tell an
		// App-level gap from an unaccepted installation update. Fall back to
		// the installation's grants and do not claim a source-App comparison.
		s.logger.Debug("permission preflight: could not resolve the authenticated App; using installation grants without a settings link",
			"error", ierr)
	}
	missing := apphealth.MissingPermissions(granted, required)
	if gapCtx.AppOwner != "" {
		// Permissions the App declares but this installation has not granted.
		// Anything already in `missing` is absent at the App level, so it is
		// not reported a second time as pending. This runs even when `missing`
		// is empty: an App that declares everything but whose installation has
		// not accepted a permission update is still a real gap.
		atApp := make(map[string]struct{}, len(missing))
		for _, m := range missing {
			atApp[m.Permission] = struct{}{}
		}
		for _, m := range apphealth.MissingPermissions(info.Permissions, required) {
			if _, dup := atApp[m.Permission]; !dup {
				gapCtx.InstallationPending = append(gapCtx.InstallationPending, m)
			}
		}
	}
	s.reconcileAppPermissionAlerts(missing, gapCtx)
}

// withoutUnusableHookPermission drops organization_hooks from the required
// permissions while this hive polls by design (owner_chose_polling or
// not_reachable): the permission only serves one-click webhook creation, which
// such a hive has no use for. It runs after the hub manifest merge because the
// manifest can name the permission too.
func (s *Server) withoutUnusableHookPermission(required []apphealth.PermissionRequirement) []apphealth.PermissionRequirement {
	switch s.webhookHealthSnapshot().ReasonCode {
	case ghpkg.WebhookReasonOwnerChosePolling, ghpkg.WebhookReasonNotReachable:
	default:
		return required
	}
	out := make([]apphealth.PermissionRequirement, 0, len(required))
	for _, r := range required {
		if r.Permission != apphealth.PermissionOrganizationHooks {
			out = append(out, r)
		}
	}
	return out
}
