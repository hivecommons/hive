package apphealth

import (
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// MissingPermission is one App permission the hive's enabled features need
// that the installation does not grant at the required level.
type MissingPermission struct {
	// Name is the GitHub permission key, e.g. "contents".
	Name string
	// Level is the level the hive needs: "read" or "write".
	Level string
	// Granted is what the installation holds today ("" when none).
	Granted string
}

// RequiredPermissions is the set of App permissions the hive's enabled
// features need (hivecommons/hive#22447). The base set is what every agent PR
// flow runs on; workflows is required only when a lane pushes workflow files,
// and organization_hooks only when webhooks are configured.
func RequiredPermissions(workflowLanes, webhooksConfigured bool) map[string]string {
	required := map[string]string{
		"issues":        "write",
		"pull_requests": "write",
		"contents":      "write",
		"checks":        "read",
	}
	if workflowLanes {
		required["workflows"] = "write"
	}
	if webhooksConfigured {
		required[github.PermissionOrganizationHooks] = "write"
	}
	return required
}

// PreflightPermissions compares the installation's granted permissions with
// required (name -> level) and returns one entry per permission that is not
// held at that level, sorted by name. "admin" satisfies "write". A nil info
// returns nil: no installation was read, so there is no verdict to give.
//
// It is deliberately a report, not a classification: it never changes
// AppAuthState, because DiagnoseAppAuth records contents, pull_requests and
// workflows without enforcing them (see GrantsAgentPushFlow).
func PreflightPermissions(info *github.InstallationInfo, required map[string]string) []MissingPermission {
	if info == nil {
		return nil
	}
	var missing []MissingPermission
	for name, level := range required {
		if info.Granted(name, level) {
			continue
		}
		missing = append(missing, MissingPermission{
			Name:    name,
			Level:   level,
			Granted: strings.ToLower(strings.TrimSpace(info.Permissions[name])),
		})
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].Name < missing[j].Name })
	return missing
}
