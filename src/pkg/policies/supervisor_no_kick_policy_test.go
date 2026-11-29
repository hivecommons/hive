package policies

import (
	"strings"
	"testing"
)

// supervisorPolicyTemplates are the supervisor kick templates. Every built-in
// ACMM pack (level-2 through level-6) uses supervisor-nogithub.md;
// supervisor-advisory.md carries the same rules for operators who select it.
var supervisorPolicyTemplates = []string{
	"supervisor-nogithub.md",
	"supervisor-advisory.md",
}

// TestSupervisorPolicyDoesNotInstructKicks pins hivecommons/hive#19891. Agents
// have no kick route: POST /api/kick/{agent} is owner-only because a kick types
// text into the target agent's CLI (#6557), and the governor already kicks every
// agent on its cadence. A supervisor policy that tells the agent to kick sends it
// hunting for a route on every turn (dashboard API, the hive binary, pluk-send,
// tmux) and reporting "no kick endpoint" all day. The policy must say the
// governor kicks, forbid the search by name, and route stale agents to an
// advisory bead instead.
func TestSupervisorPolicyDoesNotInstructKicks(t *testing.T) {
	forbidden := []string{
		"kick agents, monitor health",
		"Kick agents that need to run",
		"via internal kick mechanism",
	}
	required := []string{
		"Do not kick agents",
		"The governor kicks every agent on its cadence",
		"You have no kick route, and you must not look for one",
		"`/api/kick/*` is owner-only",
		"the `hive` binary",
		"`pluk-send`",
		"tmux",
		"record it in one advisory bead with the agent name and the evidence, and do nothing further for that agent",
		"beads are the only channel you use to do it",
	}

	for _, name := range supervisorPolicyTemplates {
		t.Run(name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			for tree, body := range map[string]string{"source": source, "embedded": embedded} {
				lower := strings.ToLower(body)
				for _, phrase := range forbidden {
					if strings.Contains(lower, strings.ToLower(phrase)) {
						t.Errorf("%s %s still instructs the supervisor to kick: %q", tree, name, phrase)
					}
				}
				for _, phrase := range required {
					if !strings.Contains(body, phrase) {
						t.Errorf("%s %s is missing no-kick guidance %q", tree, name, phrase)
					}
				}
				// The supervisor stays advisory: no GitHub credentials reach it.
				if strings.Contains(body, "${GH_AUTH}") {
					t.Errorf("%s %s must not carry ${GH_AUTH}", tree, name)
				}
			}
		})
	}
}

// TestSupervisorPolicyDedupesBeadsAndEndsPass pins hivecommons/hive#20356. The
// ADVISORY supervisor had no rule to check its open beads before writing one
// and no rule saying when its pass was over, so it ran one turn for hours and
// kept writing beads that said an earlier finding was "reaffirmed" or "still
// open". Each such bead was more for the next pass to read.
func TestSupervisorPolicyDedupesBeadsAndEndsPass(t *testing.T) {
	required := []string{
		"Before writing a bead, run `bd list --status=open`",
		"If an open bead already covers the finding, run `bd update` on it",
		"or write nothing",
		`Never write a bead that only says a finding is "reaffirmed", "still open" or "noted again"`,
		"Write a bead only when a fact changes",
		"read the beads and `hive-status faults` once, write at most a few beads, then finish with the summary",
		"Do not re-verify beads you just wrote",
	}

	for _, name := range supervisorPolicyTemplates {
		t.Run(name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			for tree, body := range map[string]string{"source": source, "embedded": embedded} {
				for _, phrase := range required {
					if !strings.Contains(body, phrase) {
						t.Errorf("%s %s is missing bead-dedupe or pass-end guidance %q", tree, name, phrase)
					}
				}
			}
		})
	}
}

// TestSupervisorPolicyReadsHealthWithHiveStatus pins hivecommons/hive#20377.
// With no tool named for agent health, the supervisor fell back to parsing
// /data/hive-state.json and flagged the cumulative turn_loss counter as a
// fault. hive-status (#20372) is the supported read, and the policy must name
// it, say the cumulative counters are not faults, and forbid the state file.
func TestSupervisorPolicyReadsHealthWithHiveStatus(t *testing.T) {
	forbidden := []string{
		"query bead store for recent activity per actor",
		"no bead activity in expected window",
		"the hive state once",
	}
	required := []string{
		"`hive-status faults`",
		"`hive-status agents --json`",
		"`restart_count` and `turn_loss` are cumulative counters that only grow, so they are not faults",
		"Do not parse `/data/hive-state.json`",
		"If `hive-status` exits non-zero, write no health bead, say so in your reply, and do not look for another source.",
		"Flag stale or stuck agents only from `hive-status faults` output",
		"Do not judge an agent by its bead activity",
	}

	for _, name := range supervisorPolicyTemplates {
		t.Run(name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			for tree, body := range map[string]string{"source": source, "embedded": embedded} {
				for _, phrase := range forbidden {
					if strings.Contains(body, phrase) {
						t.Errorf("%s %s still reads agent health from bead activity: %q", tree, name, phrase)
					}
				}
				for _, phrase := range required {
					if !strings.Contains(body, phrase) {
						t.Errorf("%s %s is missing hive-status health guidance %q", tree, name, phrase)
					}
				}
			}
		})
	}
}
