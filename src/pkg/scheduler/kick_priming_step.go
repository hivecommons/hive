package scheduler

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// stepKeywordSourceLen bounds how much of a step prompt feeds the knowledge
// keyword extractor.
const stepKeywordSourceLen = 400

// PrimeStepKick returns the skills and knowledge sections a task workflow step
// kick carries for agentName (#24447). Task workflow kicks go straight to the
// runtime rather than through the kick templates, so without this the agent's
// declared skills (agents.<name>.skills, skills.default) and its scoped
// knowledge never reached a step.
//
// The sections are prepended to prompt by the caller. maxBytes is the room
// left under the kick prompt limit after prompt itself; a section that does not
// fit is dropped whole, never truncated, and skills win over knowledge because
// they are declared explicitly. The result is "" when nothing applies or fits.
func (s *Scheduler) PrimeStepKick(agentName, prompt string, maxBytes int) string {
	if s == nil || maxBytes <= 0 {
		return ""
	}
	var out strings.Builder
	add := func(section string) {
		section = strings.TrimSpace(section)
		if section == "" {
			return
		}
		need := len(section) + 2
		if out.Len()+need > maxBytes {
			s.logger.Warn("task workflow step priming: section dropped, kick prompt limit reached",
				"agent", agentName, "section_bytes", len(section), "room_bytes", maxBytes-out.Len())
			return
		}
		out.WriteString(section)
		out.WriteString("\n\n")
	}
	add(s.primeSkills(agentName, ""))

	// The framing block is boilerplate; keywords come from the step's own text.
	body := prompt
	if _, rest, ok := strings.Cut(prompt, "\n\n"); ok {
		body = rest
	}
	if len(body) > stepKeywordSourceLen {
		body = body[:stepKeywordSourceLen]
	}
	inj := s.primeKnowledgeStats(agentName, []github.Issue{{Title: body}})
	add(inj.Section)
	return out.String()
}
