package proxy

import (
	"os"
	"strings"
)

// laneGitHubTunnelEnv is the operator rollback for #20637. Unset (the
// default), the proxy intercepts github.com and registered GHE hosts for every
// identified lane, with or without HIVE_PROXY_INJECT_GH_AUTH, so the
// person's-PR rule, push sign-off and the mode and repo gates read every lane
// push. Only the exact string "true" restores the historical opaque tunnel
// for identified lanes, and the proxy warns at boot when it does. Lanes under
// write_surface.enforce are intercepted either way.
//
// This is not credential injection: interception leaves the lane's own
// credential on the request unless injection is separately turned on.
const laneGitHubTunnelEnv = "HIVE_PROXY_LANE_GITHUB_TUNNEL"

// laneGitHubTunnelOnValue is the only value that turns the rollback on.
const laneGitHubTunnelOnValue = "true"

func laneGitHubTunnelEnabled() bool {
	return strings.TrimSpace(os.Getenv(laneGitHubTunnelEnv)) == laneGitHubTunnelOnValue
}
