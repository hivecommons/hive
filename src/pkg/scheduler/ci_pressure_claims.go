package scheduler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// CI PRESSURE CLAIM DEFERRAL (hivecommons/hive#22936, part of #22638).
//
// A new issue claimed by an implementing agent becomes a new PR and a new CI
// run. When governor.ci_pressure.mode is enforce and a repository's
// published level is busy or worse (under scope org every repository carries
// the org level), an implementing kick is not offered new issues from that
// repository, its IssueRefs leave them out, and it carries a CI PRESSURE
// notice: keep working open PRs, open nothing new, push nothing that only
// refreshes a branch. Kicks whose mode cannot open PRs (the scanner's filing
// kicks, read-only lanes) are unchanged. At saturated the whole new-PR kick
// is already withheld (#22651); this covers busy. observe logs what enforce
// would defer and changes nothing; off changes nothing.

// ciPressureNoticeMaxRepos caps the repositories the notice names.
const ciPressureNoticeMaxRepos = 5

func (s *Scheduler) ciPressureMode() string {
	if s == nil || s.cfg == nil {
		return config.CIPressureModeOff
	}
	return s.cfg.Governor.CIPressure().Mode
}

// ciPressureImplementingKick reports whether agentName's kick is dispatched
// to implement (its mode can open PRs). An empty name, the legacy stateless
// path, is not.
func (s *Scheduler) ciPressureImplementingKick(agentName string) bool {
	return agentName != "" && s.kickWriteMode(agentName).CanCreatePRs()
}

// deferIssuesForCIPressure drops, for an implementing kick in enforce mode,
// the issues of repositories whose CI is busy or worse, and logs the
// deferral. In observe it logs what enforce would defer and returns issues
// unchanged; off returns them unchanged without a word.
func (s *Scheduler) deferIssuesForCIPressure(agentName, target string, issues []github.Issue) []github.Issue {
	mode := s.ciPressureMode()
	if mode == config.CIPressureModeOff || len(issues) == 0 || !s.ciPressureImplementingKick(agentName) {
		return issues
	}
	var kept []github.Issue
	deferred := 0
	levels := map[string]github.CIPressureStatus{}
	for _, issue := range issues {
		if st, busy := github.CIPressureBusyOrWorseStatus(issue.Repo); busy {
			deferred++
			levels[issue.Repo] = st
			continue
		}
		kept = append(kept, issue)
	}
	if deferred == 0 {
		return issues
	}
	if s.logger != nil {
		repos := make([]string, 0, len(levels))
		for repo := range levels {
			repos = append(repos, repo)
		}
		sort.Strings(repos)
		st := levels[repos[0]]
		attrs := []any{"agent", agentName, "target", target, "mode", mode, "deferred", deferred,
			"repos", repos, "level", st.Level, "queued", st.Queued, "in_progress", st.InProgress,
			"queued_jobs", st.QueuedJobs, "running_jobs", st.RunningJobs}
		if mode == config.CIPressureModeEnforce {
			s.logger.Info("ci pressure: issue claims deferred", attrs...)
		} else {
			s.logger.Info("ci pressure: issue claims would be deferred in enforce mode", attrs...)
		}
	}
	if mode != config.CIPressureModeEnforce {
		return issues
	}
	return kept
}

// ciPressureClaimNotice is the kick's CI PRESSURE notice, or "" outside
// enforce mode, for a kick that does not implement, or when no repository is
// busy or worse.
func (s *Scheduler) ciPressureClaimNotice(agentName string) string {
	if s.ciPressureMode() != config.CIPressureModeEnforce || !s.ciPressureImplementingKick(agentName) {
		return ""
	}
	busy := github.CIPressureBusyRepos()
	if len(busy) == 0 {
		return ""
	}
	repos := make([]string, 0, len(busy))
	for repo := range busy {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	parts := make([]string, 0, ciPressureNoticeMaxRepos+1)
	for i, repo := range repos {
		if i == ciPressureNoticeMaxRepos {
			parts = append(parts, fmt.Sprintf("and %d more", len(repos)-i))
			break
		}
		st := busy[repo]
		part := fmt.Sprintf("%s (%s, %d queued runs", repo, st.Level, st.Queued)
		if st.QueuedJobs > 0 || st.RunningJobs > 0 {
			part += fmt.Sprintf(", org-wide %d queued / %d running jobs", st.QueuedJobs, st.RunningJobs)
		}
		parts = append(parts, part+")")
	}
	var b strings.Builder
	b.WriteString("CI PRESSURE (governor.ci_pressure enforce — already enforced; the issue list below reflects it):\n")
	b.WriteString("  CI is backed up on " + strings.Join(parts, ", ") + ". New issue claims in these repos are paused until the queue drains.\n")
	b.WriteString("  ⛔ Do NOT claim new issues or open new PRs there, and do not push commits that only refresh a branch. Keep working your open PRs: red-CI fixes and review feedback.\n")
	return b.String()
}
