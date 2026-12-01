package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

// UpstreamPresenceLookup returns the presence verdict the upstream watch
// recorded for the fork issue repo#number, filed for markerRef (the
// upstream-qualified ref its hidden marker carries). ok is false when no
// verdict is known. It must only read.
type UpstreamPresenceLookup func(repo string, number int, markerRef string) (upstreamwatch.PresenceVerdict, bool)

// upstreamPresenceHolder wraps the installed lookup so atomic.Pointer can
// hold a func value.
type upstreamPresenceHolder struct{ fn UpstreamPresenceLookup }

// SetUpstreamPresenceLookup installs (or with nil, removes) the lookup the
// upstream-port kick line reads. It is an atomic swap, not s.mu, because the
// kick list may be formatted while s.mu is held.
func (s *Scheduler) SetUpstreamPresenceLookup(fn UpstreamPresenceLookup) {
	if fn == nil {
		s.upstreamPresence.Store(nil)
		return
	}
	s.upstreamPresence.Store(&upstreamPresenceHolder{fn: fn})
}

// upstreamPresenceContext is the kick line that hands the agent working an
// upstream-port issue the upstream watch's own presence verdict
// (upstreamwatch.Present), so whoever closes the issue uses the check the
// filing used instead of matching commit subjects (hivecommons/hive#20911).
// Only an issue with an upstream-port label and a well-formed marker gets the
// line; a verdict the watch has not recorded reads as unknown. The line
// carries only the recorded verdict, never text from the issue body.
func (s *Scheduler) upstreamPresenceContext(issue github.Issue) string {
	if !s.isUpstreamPortIssue(issue) {
		return ""
	}
	markerRef, ok := upstreamwatch.ParseMarkerRef(issue.Body)
	if !ok {
		return ""
	}
	if _, _, ok := upstreamwatch.MarkerStoredRef(markerRef); !ok {
		return ""
	}
	var v upstreamwatch.PresenceVerdict
	found := false
	if h := s.upstreamPresence.Load(); h != nil && h.fn != nil {
		v, found = h.fn(issue.Repo, issue.Number, markerRef)
	}
	const subjectNote = "a matching commit subject alone does not show the change is in the fork"
	switch {
	case !found:
		return "    ↳ presence check: unknown (the upstream watch has no verdict for this issue); " + subjectNote + "\n"
	case v.Present:
		return fmt.Sprintf("    ↳ presence check (%s): this fork's default branch already carries the upstream change as %s (%s); confirm against that commit\n",
			presenceCheckedAt(v), v.ForkSHA, v.How)
	default:
		return fmt.Sprintf("    ↳ presence check (%s): no commit on this fork's default branch carries the upstream change (same commit or same patch-id); a hand port with a different diff is not detected, and %s\n",
			presenceCheckedAt(v), subjectNote)
	}
}

func presenceCheckedAt(v upstreamwatch.PresenceVerdict) string {
	return v.CheckedAt.UTC().Format("2006-01-02 15:04 UTC")
}

// isUpstreamPortIssue reports whether issue carries a configured
// upstream-port label.
func (s *Scheduler) isUpstreamPortIssue(issue github.Issue) bool {
	if s == nil || s.cfg == nil || len(s.cfg.UpstreamWatch.Repos) == 0 {
		return false
	}
	return hasAnyIssueLabel(issue.Labels, s.upstreamPortLabels())
}

// upstreamPortLabels is the set of labels the upstream watch files issues
// with across the configured repos (per-repo `label`, defaulting to
// upstream/port). A label is matched against this whole set rather than the
// issue's own repo entry because a kick list can span repos.
func (s *Scheduler) upstreamPortLabels() []string {
	labels := make([]string, 0, len(s.cfg.UpstreamWatch.Repos))
	for _, rc := range s.cfg.UpstreamWatch.Repos {
		label := strings.TrimSpace(rc.Label)
		if label == "" {
			label = config.DefaultUpstreamWatchLabel
		}
		labels = append(labels, label)
	}
	return labels
}
