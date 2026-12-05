package dashboard

import (
	"fmt"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const waitingForFirstScanReason = "waiting for first governor scan"

func (s *Server) githubHost() string {
	if s.deps == nil || s.deps.Config == nil {
		return ""
	}
	return github.ReachabilityHostOf(s.deps.Config.GitHub.ResolvedAPIURL())
}

func (s *Server) githubReachabilityTracker(create bool) *github.ReachabilityTracker {
	if t := s.githubReach.Load(); t != nil || !create {
		return t
	}
	threshold := config.DefaultGitHubUnreachableThreshold
	if s.deps != nil && s.deps.Config != nil {
		threshold = s.deps.Config.GitHub.EffectiveUnreachableThreshold()
	}
	s.githubReach.CompareAndSwap(nil, github.NewReachabilityTracker(threshold, s.logger))
	return s.githubReach.Load()
}

// ObserveGitHubEnumerate records the outcome of one governor GitHub
// enumeration (nil on success). Nil-safe.
func (s *Server) ObserveGitHubEnumerate(err error) {
	if s == nil {
		return
	}
	s.githubReachabilityTracker(true).Observe(s.githubHost(), err)
}

func (s *Server) githubReachabilityStatus() *github.ReachabilityStatus {
	return s.githubReachabilityTracker(false).Status(s.githubHost())
}

// firstScanWaitReason is why the first governor scan has not completed: the
// generic wait, or the GitHub outage when one is reported.
func (s *Server) firstScanWaitReason() string {
	st := s.githubReachabilityStatus()
	if st == nil {
		return waitingForFirstScanReason
	}
	return fmt.Sprintf("GitHub (%s) is unreachable from this hive since %s (%s); scans are paused. This is a network/egress problem, not a hive fault",
		st.Host, st.FirstFailedAt, st.Classification)
}
