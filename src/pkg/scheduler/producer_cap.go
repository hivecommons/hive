package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// governor.producer_max_issues in the kick (hivecommons/hive#28748).
//
// The hive states how many issues a producer turn files; workers outside the
// pod read it from GET /api/contribute/producer-allowed. The hive's OWN
// producers get the same number here, in their kick, so one setting paces
// both kinds of turn — otherwise an operator lowering the cap would slow the
// Clanker producers while the in-pod agents kept filing at the old rate.

// producerCapKickHeader opens the cap section; the seam is skipped when the
// kick already carries it. Every sibling seam guards on its header constant
// (customerContextKickHeader, maintainerNotesKickHeader, …), never on a
// config key the policy body could legitimately mention.
const producerCapKickHeader = "PRODUCER ISSUE CAP:"

// producerIssueCapSection is the kick section a producer agent whose cap the
// hive states gets. It says "file at most N", matching the worker's rule
// (the lower of the hive's number and the worker's own), because the hive's
// own agents have no HIVE_PRODUCER_MAX_ISSUES of their own: the hive's
// number is the cap.
func producerIssueCapSection(role string, cap int) string {
	plural := "s"
	if cap == 1 {
		plural = ""
	}
	return producerCapKickHeader + fmt.Sprintf(" this hive caps one %s turn at %d issue%s filed (governor.producer_max_issues). File no more than that this turn; a turn that finds more than it may file reports the rest as beads, not as issues.", role, cap, plural)
}

// addProducerIssueCap appends the cap section to a producer agent's kick when
// governor.producer_max_issues states a number for its role. Agents that are
// not producers (they resolve or gate work) get nothing: their turns do not
// file issues on their own mandate. Unset means today's behaviour, so the
// seam adds nothing and the kick is byte-identical to before.
func (s *Scheduler) addProducerIssueCap(agentName, message string) string {
	if message == "" || s.cfg == nil {
		return message
	}
	if s.cfg.AgentQueueEffect(agentName) != config.QueueEffectProduces {
		return message
	}
	// The per-role map is keyed by role, which is the agent's configured Role
	// when it has one (an agent named anything can carry role: quality), else
	// its base agent name — the same resolution agentRole() applies for lane
	// routing, so an in-pod agent and a Clanker worker of one role read one
	// entry.
	role := s.agentRole(agentName)
	cap, ok := s.cfg.Governor.ProducerMaxIssuesFor(role)
	if !ok || cap < 1 || strings.Contains(message, producerCapKickHeader) {
		return message
	}
	return appendKickSection(message, producerIssueCapSection(role, cap))
}
