package fleetreport

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// App permission fleet report (hivecommons/hive#22485, step 4 of #22480).
//
// When the hub's recorded grant for a GitHub App installation is below the
// hub's desired-permissions manifest, the hub files ONE issue per
// (app slug, permission, manifest version) instead of every affected hive
// showing its own banner. Installations reported after the issue exists go
// into the hub's seen-log comment (SeenLog), one section per account.

// PermissionGapRequirement is the manifest entry a report is about.
type PermissionGapRequirement struct {
	AppSlug         string
	ManifestVersion int
	Permission      string
	Level           string
	Feature         string
	Rationale       string
	Since           string
	MinHiveVersion  string
}

// PermissionGapInstallation is one installation whose grant is short.
// Granted is "" when the installation has not granted the permission at all.
type PermissionGapInstallation struct {
	Account        string
	InstallationID int64
	Granted        string
}

// PermissionGapFingerprint is the dedupe key of a permission fleet report:
// one issue per App slug, permission and manifest version. It is a fixed
// length hash so no fingerprint is a prefix of another (the hub's search
// matches the marker by substring).
func PermissionGapFingerprint(appSlug, permission string, manifestVersion int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("app-permission\x00%s\x00%s\x00%d",
		strings.ToLower(strings.TrimSpace(appSlug)), strings.TrimSpace(permission), manifestVersion)))
	return "app-permission-" + hex.EncodeToString(sum[:8])
}

// BuildPermissionGapReport renders the title and body of a permission fleet
// report. installs are the installations known to be short when the issue is
// filed; later ones are added with PermissionGapSighting.
func BuildPermissionGapReport(req PermissionGapRequirement, installs []PermissionGapInstallation, now time.Time) (string, string) {
	fp := PermissionGapFingerprint(req.AppSlug, req.Permission, req.ManifestVersion)
	title := fmt.Sprintf("App permission %s: %s is below the hub manifest on installations of %s (manifest v%d)",
		safeToken(req.Permission), safeToken(req.Level), safeToken(req.AppSlug), req.ManifestVersion)

	var b strings.Builder
	fmt.Fprintf(&b, "<!-- hive-fleet-fingerprint:%s -->\n", fp)
	fmt.Fprintf(&b, "<!-- hive:app-permission-report app=%s permission=%s manifest=%d -->\n\n",
		labelValue(req.AppSlug), labelValue(req.Permission), req.ManifestVersion)
	fmt.Fprintf(&b, "The hub's desired-permissions manifest for the GitHub App `%s` (version %d) requires `%s: %s`, and the hub has recorded an installation grant below it. ",
		safeToken(req.AppSlug), req.ManifestVersion, safeToken(req.Permission), safeToken(req.Level))
	b.WriteString("The hub files one report per App, permission and manifest version; installations found short later are added to the hub's seen-log comment on this issue instead of opening another one.\n\n")

	b.WriteString("## Requirement\n\n| Field | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| app | `%s` |\n", safeToken(req.AppSlug))
	fmt.Fprintf(&b, "| manifest version | %d |\n", req.ManifestVersion)
	fmt.Fprintf(&b, "| permission | `%s` |\n", safeToken(req.Permission))
	fmt.Fprintf(&b, "| required level | %s |\n", safeToken(req.Level))
	fmt.Fprintf(&b, "| needed for | %s |\n", permissionCell(req.Feature))
	fmt.Fprintf(&b, "| rationale | %s |\n", permissionCell(req.Rationale))
	fmt.Fprintf(&b, "| since | %s |\n", permissionCell(req.Since))
	fmt.Fprintf(&b, "| min hive version | %s |\n", permissionCell(req.MinHiveVersion))
	fmt.Fprintf(&b, "| reported at | %s |\n\n", now.UTC().Format(time.RFC3339))

	b.WriteString("## Installations below the manifest\n\n| Account | Installation | Granted |\n|---|---|---|\n")
	for _, in := range installs {
		fmt.Fprintf(&b, "| %s | %d | %s |\n", permissionCell(in.Account), in.InstallationID, grantedCell(in.Granted))
	}

	b.WriteString("\n## What to do\n\n")
	fmt.Fprintf(&b, "1. **App owner:** if the App does not declare `%s: %s` yet, add it on the App's Permissions & events page and save. No installation can grant a permission the App does not declare.\n",
		safeToken(req.Permission), safeToken(req.Level))
	b.WriteString("2. **Each installation owner:** accept the pending permission request on the installation's settings page (Review request, then Accept new permissions).\n\n")
	b.WriteString("Every hive rechecks its installation's grant at least every 10 minutes, with or without webhooks, so an accepted grant clears its banner without a restart. A later manifest version that is still short files a new report.\n")
	return title, safeText(b.String())
}

// PermissionGapSighting is the seen-log section for one more installation
// short on a report's permission. It starts with SeenMarker keyed by the
// account, so a repeat sighting replaces that account's section.
func PermissionGapSighting(fp string, in PermissionGapInstallation, now time.Time) string {
	return safeText(fmt.Sprintf("%s\nAlso below the manifest: **%s** (installation %d), granted %s, at %s; recorded by the hub.",
		SeenMarker(fp, in.Account), permissionCell(in.Account), in.InstallationID, grantedCell(in.Granted), now.UTC().Format(time.RFC3339)))
}

func grantedCell(level string) string {
	if strings.TrimSpace(level) == "" {
		return "none"
	}
	return "`" + safeToken(level) + "`"
}

// permissionCell renders operator- or GitHub-supplied text as one table cell.
func permissionCell(value string) string {
	value = strings.Join(strings.Fields(safeText(value)), " ")
	value = strings.ReplaceAll(value, "|", "\\|")
	if value == "" {
		return "-"
	}
	return value
}
