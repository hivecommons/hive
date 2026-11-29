package scheduler

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issuetier"
)

// SetIssueTierResolver installs the resolver that picks the tier the filing
// kicks ask agents to write for (issues.write_for_floor_tier). Without one
// the scheduler resolves from config alone: no contributor data, so the lane
// floor.
func (s *Scheduler) SetIssueTierResolver(r *issuetier.Resolver) {
	s.issueTier.Store(r)
}

// writingGuideVar is what ${WRITING_GUIDE} expands to: the owner's writing
// guide, then the "write this issue for a <tier> model" block when
// issues.write_for_floor_tier is on. Both sit where every default filing
// policy puts the variable, ahead of the body template, so the block reaches
// every issue-writing agent without a copy in any policy. With the switch off
// the expansion is byte-identical to the guide alone.
func (s *Scheduler) writingGuideVar(agent string) string {
	guide := s.cfg.Project.WritingGuideSection()
	block := s.issueTierGuidance(agent)
	switch {
	case block == "":
		return guide
	case guide == "":
		return block
	}
	return strings.TrimRight(guide, "\n") + "\n\n" + block
}

// issueTierGuidance is the tier block for an agent's kick, or "" when the
// switch is off. An agent-filed issue carries the agent's [name] tag in its
// title, so the lane it routes to, and the floor that bounds the tier, are
// resolved for a title that is that tag alone: the subject is not written
// yet, and no subject words should steer the keyword routing.
func (s *Scheduler) issueTierGuidance(agent string) string {
	r := s.issueTier.Load()
	if r == nil {
		cfg := s.cfg
		r = issuetier.New(issuetier.Options{Config: func() *config.Config { return cfg }})
	}
	if !r.Enabled() {
		return ""
	}
	target := r.TargetFor("["+strings.ToLower(strings.TrimSpace(agent))+"]", nil)
	return issuetier.Guidance(target.Tier)
}
