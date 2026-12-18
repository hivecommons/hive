package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Default-branch build state in the meeting attendee's hive status brief
// (hivecommons/hive#21585): "Betty, what's the latest build on main?".

// hiveStatusBuildTimeout bounds the read so a slow forge never holds up
// the rest of the brief.
const hiveStatusBuildTimeout = 3 * time.Second

// hiveStatusBuild words the build on the primary repo's default branch, or
// "" when the dashboard has no GitHub client. A result that was not read in
// full is never worded as green.
func (s *Server) hiveStatusBuild(ctx context.Context) string {
	if s.deps == nil || s.deps.GHClient == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, hiveStatusBuildTimeout)
	defer cancel()
	build, err := s.deps.GHClient.PrimaryDefaultBranchBuild(ctx)
	if build.Repo == "" {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("The default-branch build of %s could not be read; do not state a build result. ", build.Repo)
	}
	where := fmt.Sprintf("Latest build on %s, the default branch of %s", build.Branch, build.Repo)
	if sha := build.SHA; len(sha) >= 7 {
		where += " (commit " + sha[:7] + ")"
	}
	var b strings.Builder
	counts := fmt.Sprintf("%d checks passed, %d failed, %d still running", build.Passed, len(build.Failing), build.Pending)
	switch {
	case len(build.Failing) > 0:
		fmt.Fprintf(&b, "%s: failing; %s.", where, counts)
		hiveStatusList(&b, " Failing checks", build.Failing)
	case build.Truncated:
		fmt.Fprintf(&b, "%s: unknown, too many checks to read them all; do not state a build result.", where)
	case build.Pending > 0:
		fmt.Fprintf(&b, "%s: still running; %s.", where, counts)
	case build.Passed > 0:
		fmt.Fprintf(&b, "%s: passing; %s.", where, counts)
	default:
		fmt.Fprintf(&b, "%s: unknown, no checks or statuses on it.", where)
	}
	b.WriteString(" ")
	return b.String()
}
