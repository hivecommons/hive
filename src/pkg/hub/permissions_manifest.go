package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/apphealth"
)

// Hub-published desired-permissions manifest (hivecommons/hive#22483, step 2
// of #22480).
//
// A permission requirement belongs to the GitHub App, not to one hive binary.
// The hub loads a versioned manifest of the permissions the App's hives need
// and serves it to the fleet:
//
//   - every heartbeat response carries the manifest version
//     (permissions_manifest_version), so a hive learns about a new requirement
//     without waiting for its own upgrade;
//   - the full manifest is served at GET /api/hub/permissions-manifest to a
//     hive presenting its heartbeat bearer;
//   - when the hub holds the hive's installation grant (step 1, #22482) and
//     that grant is below the manifest, the heartbeat response also carries
//     permission_recheck naming the short permissions.
//
// The manifest is a file, like the hub's other configuration under
// /data/saas; HIVE_HUB_PERMISSIONS_MANIFEST points it elsewhere (for example a
// mounted ConfigMap). It is re-read every permissionsManifestReloadInterval.
// A manifest that cannot be read, does not parse, fails validation, moves the
// version backwards, or changes content without bumping the version is
// refused, and the last good manifest stays in force.

// permissionsManifestPath is the default manifest location. A var so tests
// can point it at a temp file.
var permissionsManifestPath = "/data/saas/app-permissions-manifest.json"

// permissionsManifestEnv overrides permissionsManifestPath when set.
const permissionsManifestEnv = "HIVE_HUB_PERMISSIONS_MANIFEST"

// permissionsManifestReloadInterval is how often the file is re-read, so an
// edited ConfigMap takes effect without a hub restart.
const permissionsManifestReloadInterval = time.Minute

// Manifest bounds. The manifest is operator-authored, but it is relayed to
// every hive, so it is kept small.
const (
	maxPermissionsManifestBytes = 256 << 10
	maxManifestPermissions      = 100
	maxManifestShortField       = 64
	maxManifestProseField       = 500
)

var (
	manifestAppSlugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
	manifestPermissionRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// PermissionsManifest is the App's desired permission set, as published by
// the hub. Version increases with every content change.
type PermissionsManifest struct {
	AppSlug     string               `json:"app_slug"`
	Version     int                  `json:"version"`
	Permissions []ManifestPermission `json:"permissions"`
}

// ManifestPermission is one required App permission. Level is "read",
// "write" or "admin". MinHiveVersion and Since are informational for the hive
// that merges the manifest; the hub does not interpret them.
type ManifestPermission struct {
	Name           string `json:"name"`
	Level          string `json:"level"`
	Feature        string `json:"feature,omitempty"`
	MinHiveVersion string `json:"min_hive_version,omitempty"`
	Rationale      string `json:"rationale,omitempty"`
	Since          string `json:"since,omitempty"`
}

// PermissionRecheck asks a hive to re-run its App permission preflight now:
// the hub's recorded grant for the hive's installation is below the manifest.
type PermissionRecheck struct {
	ManifestVersion int             `json:"manifest_version"`
	InstallationID  int64           `json:"installation_id"`
	Missing         []PermissionGap `json:"missing"`
}

// PermissionGap is one manifest permission the recorded grant does not meet.
// Granted is "" when the installation has not granted the permission at all.
type PermissionGap struct {
	Name     string `json:"name"`
	Required string `json:"required"`
	Granted  string `json:"granted,omitempty"`
}

// permissionsManifestState holds the last good manifest. The stored manifest
// is never mutated after it is published, so readers may share the pointer.
type permissionsManifestState struct {
	mu      sync.RWMutex
	current *PermissionsManifest
	lastErr string
}

// permissionsManifestFile returns the manifest path in effect.
func permissionsManifestFile() string {
	if p := strings.TrimSpace(os.Getenv(permissionsManifestEnv)); p != "" {
		return p
	}
	return permissionsManifestPath
}

// parsePermissionsManifest decodes and validates a manifest.
func parsePermissionsManifest(data []byte) (*PermissionsManifest, error) {
	var m PermissionsManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if !manifestAppSlugRe.MatchString(m.AppSlug) {
		return nil, fmt.Errorf("app_slug %q is not a GitHub App slug", m.AppSlug)
	}
	if m.Version < 1 {
		return nil, fmt.Errorf("version must be a positive integer, got %d", m.Version)
	}
	if len(m.Permissions) == 0 {
		return nil, errors.New("permissions is empty")
	}
	if len(m.Permissions) > maxManifestPermissions {
		return nil, fmt.Errorf("permissions has %d entries, limit %d", len(m.Permissions), maxManifestPermissions)
	}
	seen := make(map[string]bool, len(m.Permissions))
	for i, p := range m.Permissions {
		if !manifestPermissionRe.MatchString(p.Name) {
			return nil, fmt.Errorf("permissions[%d]: name %q is not a GitHub permission name", i, p.Name)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("permissions[%d]: %q listed twice", i, p.Name)
		}
		seen[p.Name] = true
		switch p.Level {
		case "read", "write", "admin":
		default:
			return nil, fmt.Errorf("permissions[%d] %s: level %q is not read, write or admin", i, p.Name, p.Level)
		}
		if len(p.MinHiveVersion) > maxManifestShortField || len(p.Since) > maxManifestShortField {
			return nil, fmt.Errorf("permissions[%d] %s: min_hive_version or since longer than %d bytes", i, p.Name, maxManifestShortField)
		}
		if len(p.Feature) > maxManifestProseField || len(p.Rationale) > maxManifestProseField {
			return nil, fmt.Errorf("permissions[%d] %s: feature or rationale longer than %d bytes", i, p.Name, maxManifestProseField)
		}
	}
	return &m, nil
}

// readPermissionsManifestFile reads at most maxPermissionsManifestBytes.
func readPermissionsManifestFile(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-configured hub config path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxPermissionsManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPermissionsManifestBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxPermissionsManifestBytes)
	}
	return data, nil
}

// reloadPermissionsManifest re-reads the manifest file. It returns nil when
// the manifest in force is unchanged or was replaced, and the refusal reason
// otherwise; a refusal always keeps the last good manifest. A missing file is
// not an error while no manifest has ever loaded (none configured).
func (s *HubServer) reloadPermissionsManifest() error {
	path := permissionsManifestFile()
	st := &s.permissionsManifest
	data, err := readPermissionsManifestFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			st.mu.RLock()
			none := st.current == nil
			st.mu.RUnlock()
			if none {
				return nil
			}
		}
		return s.refusePermissionsManifest(path, fmt.Errorf("read: %w", err))
	}
	next, err := parsePermissionsManifest(data)
	if err != nil {
		return s.refusePermissionsManifest(path, err)
	}

	st.mu.Lock()
	cur := st.current
	switch {
	case cur == nil || next.Version > cur.Version:
		st.current = next
		st.lastErr = ""
	case next.Version == cur.Version && reflect.DeepEqual(next, cur):
		st.lastErr = ""
		st.mu.Unlock()
		return nil
	case next.Version == cur.Version:
		st.mu.Unlock()
		return s.refusePermissionsManifest(path, fmt.Errorf("content changed without a version bump (version %d)", next.Version))
	default:
		st.mu.Unlock()
		return s.refusePermissionsManifest(path, fmt.Errorf("version %d is older than the manifest in force (%d)", next.Version, cur.Version))
	}
	st.mu.Unlock()
	if s.logger != nil {
		s.logger.Info("permissions manifest loaded",
			"path", path, "app_slug", next.AppSlug, "version", next.Version, "permissions", len(next.Permissions))
	}
	return nil
}

// refusePermissionsManifest records a refusal, logging it once per distinct
// reason so a bad file does not log every reload.
func (s *HubServer) refusePermissionsManifest(path string, err error) error {
	st := &s.permissionsManifest
	st.mu.Lock()
	changed := st.lastErr != err.Error()
	st.lastErr = err.Error()
	kept := 0
	if st.current != nil {
		kept = st.current.Version
	}
	st.mu.Unlock()
	if changed && s.logger != nil {
		s.logger.Warn("permissions manifest refused; keeping the last good one",
			"path", path, "error", err, "kept_version", kept)
	}
	return err
}

// currentPermissionsManifest returns the manifest in force, or nil.
func (s *HubServer) currentPermissionsManifest() *PermissionsManifest {
	s.permissionsManifest.mu.RLock()
	defer s.permissionsManifest.mu.RUnlock()
	return s.permissionsManifest.current
}

// startPermissionsManifestReload loads the manifest at once, then re-reads it
// every permissionsManifestReloadInterval until ctx ends.
func (s *HubServer) startPermissionsManifestReload(ctx context.Context) {
	_ = s.reloadPermissionsManifest()
	t := time.NewTicker(permissionsManifestReloadInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = s.reloadPermissionsManifest()
		}
	}
}

// handlePermissionsManifest serves the full manifest to a hive presenting its
// per-hive heartbeat bearer and X-Hive-ID, the credential pair the ask relay
// uses. 404 means no manifest is configured.
func (s *HubServer) handlePermissionsManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth := r.Header.Get("Authorization")
	hiveID := r.Header.Get(marketplaceHiveIDHeader)
	if !strings.HasPrefix(auth, "Bearer ") || hiveID == "" || hiveID != sanitizeHeartbeatField(hiveID) || !isValidName(hiveID) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.hubSecret == "" || !s.verifyHeartbeatBearer(strings.TrimPrefix(auth, "Bearer "), hiveID) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	m := s.currentPermissionsManifest()
	if m == nil {
		writeJSONError(w, http.StatusNotFound, "no permissions manifest configured")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, m.Version))
	_ = json.NewEncoder(w).Encode(m)
}

// permissionRecheckFor returns the recheck signal for one heartbeat, or nil.
// grantFor is the hub's installation grant record (installationGrantFor, fed by
// verified installation webhooks, #22482).
//
// It is sent only when every link is established: a manifest is in force, the
// hive reports running that manifest's App and an installation, the hub has a
// recorded, unsuspended grant for that installation, the grant belongs to the
// hive's org (so a hive cannot learn another org's grant by reporting its
// installation ID), and the grant is below at least one manifest permission.
func permissionRecheckFor(m *PermissionsManifest, payload *HeartbeatPayload, grantFor func(int64) (installationGrant, bool)) *PermissionRecheck {
	if m == nil || payload == nil || payload.GitHubInstallationID == 0 {
		return nil
	}
	if !strings.EqualFold(payload.GitHubAppSlug, m.AppSlug) {
		return nil
	}
	grant, ok := grantFor(payload.GitHubInstallationID)
	if !ok || grant.Suspended {
		return nil
	}
	if payload.Org == "" || !strings.EqualFold(grant.Account, payload.Org) {
		return nil
	}
	if grant.AppID != 0 && payload.GitHubAppID != 0 && grant.AppID != payload.GitHubAppID {
		return nil
	}
	reqs := make([]apphealth.PermissionRequirement, 0, len(m.Permissions))
	for _, p := range m.Permissions {
		reqs = append(reqs, apphealth.PermissionRequirement{Permission: p.Name, Level: p.Level, Feature: p.Feature})
	}
	missing := apphealth.MissingPermissions(grant.Permissions, reqs)
	if len(missing) == 0 {
		return nil
	}
	out := &PermissionRecheck{
		ManifestVersion: m.Version,
		InstallationID:  payload.GitHubInstallationID,
		Missing:         make([]PermissionGap, 0, len(missing)),
	}
	for _, r := range missing {
		out.Missing = append(out.Missing, PermissionGap{Name: r.Permission, Required: r.Level, Granted: grant.Permissions[r.Permission]})
	}
	return out
}

// applyPermissionsManifest stamps the manifest version and, when the recorded
// grant is short, the recheck signal onto a heartbeat response. A short grant
// is also queued for the fleet report (#22485, permissions_fleet_report.go).
func (s *HubServer) applyPermissionsManifest(resp *HeartbeatResponse, payload *HeartbeatPayload) {
	m := s.currentPermissionsManifest()
	if m == nil {
		return
	}
	resp.PermissionsManifestVersion = m.Version
	resp.PermissionRecheck = permissionRecheckFor(m, payload, s.installationGrantFor)
	s.notePermissionGaps(m, resp.PermissionRecheck, payload.HiveID, payload.Org)
}
