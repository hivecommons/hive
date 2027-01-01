package config

import (
	"os"
	"strings"
)

// dashboardTokenFromSecret returns the dashboard token supplied by the
// deployment Secret — the DASHBOARD_AUTH_TOKEN env projection, else the
// mounted token file — or "" when neither is present. It is the authoritative
// source for a hosted spoke (see the override in applyBootstrapEnv): the hub
// reads the same Secret to build its X-Hive-Proxy-Auth proof, so the two sides
// can only agree if both resolve the token from here.
func dashboardTokenFromSecret() string {
	if v := strings.TrimSpace(os.Getenv("DASHBOARD_AUTH_TOKEN")); v != "" {
		return v
	}
	return readDashboardAuthTokenFile()
}

func readDashboardAuthTokenFile() string {
	path := strings.TrimSpace(os.Getenv("DASHBOARD_AUTH_TOKEN_FILE"))
	if path == "" {
		path = dashboardAuthTokenFile
	}
	data, err := os.ReadFile(path) // #nosec G703 -- DASHBOARD_AUTH_TOKEN_FILE is operator deployment config, read once at load
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
