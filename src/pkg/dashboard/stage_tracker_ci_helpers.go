package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// stageTrackerStartupFailureWords writes the caption and detail of a CI
// track failing because a workflow on the head failed to start.
func stageTrackerStartupFailureWords(out *StageTrackerActivity, failures []github.PRWorkflowStartupFailure) {
	names := make([]string, 0, len(failures))
	for _, f := range failures {
		name := strings.TrimSpace(f.Name)
		if name == "" {
			name = strings.TrimSpace(f.Path)
		}
		if name == "" {
			name = "(unnamed workflow)"
		}
		if f.Path != "" && f.Path != name {
			name += " (" + f.Path + ")"
		}
		names = append(names, name)
	}
	out.Caption = "CI failing · " + plural(len(failures), "workflow") + " failed to start (invalid workflow file)"
	out.Detail = fmt.Sprintf("GitHub refused to start %s on the PR's current commit (startup_failure: the workflow file, or a workflow it calls, is not valid), so no check runs were created and required %s %s will never report on this head. Fix the workflow file and push; the run's page on GitHub shows the error.",
		strings.Join(names, ", "), pluralVerb(len(out.ChecksFailing), "check", "checks"), strings.Join(out.ChecksFailing, ", "))
}

// stageTrackerRelistStaleCI asks for one fresh check-run listing of a head
// whose CI snapshot still claims a check running or queued after
// dashboard.stage_tracker.ci_activity_stale_m (default 10).
func (s *Server) stageTrackerRelistStaleCI(pr github.PullRequest, now time.Time) bool {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || pr.HeadSHA == "" {
		return false
	}
	maxAge := s.deps.Config.StageTrackerCIActivityStale()
	if !github.CIActivityStale(pr.CIActivity, now, maxAge) {
		return false
	}
	return s.deps.GHClient.RequestHeadCIRelist(pr.Repo, pr.Number, pr.HeadSHA, pr.BaseRef, maxAge)
}

// stageTrackerCIKnownGreen reports positive knowledge that the checks on the
// current head passed: the required set is green, or, with no required set
// known, every check that reported passed and none is red or pending.
// A head no CI runs on, read and found so, has nothing left to pass. Missing,
// stale or another head's checks are not knowledge.
func stageTrackerCIKnownGreen(ci *StageTrackerActivity) bool {
	if ci == nil {
		return false
	}
	if ci.noCI || stageTrackerCIGateState(ci) == gateCIGreen {
		return true
	}
	return ci.State == "unknown" && ci.ChecksTotal > 0 && ci.ChecksPassed >= ci.ChecksTotal && ci.ChecksFailed == 0 && len(ci.ChecksPending) == 0
}

// onePassedNeedsGreenCI is decisions.one_rule.passed_needs_green_ci for this
// server.
func (s *Server) onePassedNeedsGreenCI() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Decisions.OneRulePassedNeedsGreenCI()
}
