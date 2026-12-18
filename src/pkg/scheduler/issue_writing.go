package scheduler

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issuewriting"
)

// SetIssueWritingResolver installs the resolver behind
// issues.write_for_floor_tier: the switch and the contributor model list the
// filing kicks ask agents to write for. Without one the scheduler reads the
// switch from its config and has no contributor data.
func (s *Scheduler) SetIssueWritingResolver(r *issuewriting.Resolver) {
	s.issueWriting.Store(r)
}

// writingGuideVar is what ${WRITING_GUIDE} expands to: the owner's writing
// guide, then the issue-writing block when issues.write_for_floor_tier is
// on. Both sit where every default filing policy puts the variable, ahead of
// the body template, so the block reaches every issue-writing agent without
// a copy in any policy. With the switch off the expansion is byte-identical
// to the guide alone.
func (s *Scheduler) writingGuideVar() string {
	guide := s.cfg.Project.WritingGuideSection()
	block := s.issueWritingGuidance()
	switch {
	case block == "":
		return guide
	case guide == "":
		return block
	}
	return strings.TrimRight(guide, "\n") + "\n\n" + block
}

// issueWritingGuidance is the issue-writing block for a kick, or "" when
// the switch is off. It is the same for every agent: the models
// contributors recently ran do not depend on who files the issue.
func (s *Scheduler) issueWritingGuidance() string {
	r := s.issueWriting.Load()
	if r == nil {
		cfg := s.cfg
		r = issuewriting.New(issuewriting.Options{Config: func() *config.Config { return cfg }})
	}
	if !r.Enabled() {
		return ""
	}
	return issuewriting.Guidance(r.Models())
}

// writingGuidePlaceholder is the variable a policy renders to carry the
// writing guide and, with issues.write_for_floor_tier on, the issue-writing
// block.
const writingGuidePlaceholder = "${WRITING_GUIDE}"

// issueWritersTTL is how long IssueWritingAgents serves its last answer
// while the agents' template settings are unchanged.
const issueWritersTTL = 60 * time.Second

// issueWritersMemo is IssueWritingAgents' last answer and the template
// settings it was computed for.
type issueWritersMemo struct {
	mu    sync.Mutex
	key   string
	at    time.Time
	names []string
}

// IssueWritingAgents lists, sorted, the enabled agents whose kick template
// renders ${WRITING_GUIDE}: the resident agents whose kicks carry the
// issue-writing block when issues.write_for_floor_tier is on. It walks the
// same template chain a kick does (prompt_source, kick_template, the ACMM
// pack template, the convention template), so the list and the kicks agree;
// an agent with no template gets a hardcoded kick, which carries no writing
// guide.
//
// It is read by dashboard and admin MCP GETs, so it is cheap: it builds no
// kick and logs nothing, a prompt_source is read from the cache only (with
// no cached body the agent is judged by the template it would fall back to,
// as at kick time when the source is unreachable), and the answer is
// memoised for issueWritersTTL, or until an agent's enablement or template
// settings or the ACMM level change.
func (s *Scheduler) IssueWritingAgents() []string {
	if s == nil || s.cfg == nil {
		return nil
	}
	enabled := s.cfg.EnabledAgents()
	key := issueWritersKey(s.cfg, enabled)
	now := time.Now()
	s.issueWriters.mu.Lock()
	defer s.issueWriters.mu.Unlock()
	if s.issueWriters.key == key && now.Sub(s.issueWriters.at) < issueWritersTTL {
		return append([]string(nil), s.issueWriters.names...)
	}
	var out []string
	for name := range enabled {
		renders := false
		s.resolveTemplatedKickWalk(name, func(template string) (string, bool) {
			renders = strings.Contains(template, writingGuidePlaceholder)
			return "", false
		}, true)
		if renders {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	s.issueWriters.key, s.issueWriters.at, s.issueWriters.names = key, now, out
	return append([]string(nil), out...)
}

// issueWritersKey fingerprints what IssueWritingAgents depends on in the
// config: each enabled agent's name, replica base, kick_template and
// prompt_source, and the ACMM level.
func issueWritersKey(cfg *config.Config, enabled map[string]config.AgentConfig) string {
	names := make([]string, 0, len(enabled))
	for name := range enabled {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	if cfg.ACMMLevel != nil {
		fmt.Fprintf(&b, "acmm=%d;", *cfg.ACMMLevel)
	}
	for _, name := range names {
		a := enabled[name]
		src := ""
		if ps := a.PromptSource; ps != nil {
			src = ps.Owner + "/" + ps.Repo + "/" + ps.Path + "/" + ps.Ref
		}
		fmt.Fprintf(&b, "%s|%s|%s|%s;", name, a.ReplicaOf, a.KickTemplate, src)
	}
	return b.String()
}
