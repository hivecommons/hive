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
//
// hivecommons/hive#20373 replaced that text. The supervisor read the whole bead
// store each pass (82-246 KB on live spokes), and its titles drifted ("still",
// "reaffirmed"), so the title fold in bd create could not merge a re-report.
// The policy must take the agents from ${AGENT_LIST}, keep titles to the
// stable "<agent> <Condition>=False" part of a hive-status faults line, read a
// bounded slice of the store, name its tools, and end after one pass. Its
// review (#20376) then made the pass safe next to the fault beads #20445
// writes in code: no model-written fault beads, no closes after a failed
// health read, and closes limited to fault beads whose fault cleared.
func TestSupervisorPolicyDedupesBeadsAndEndsPass(t *testing.T) {
	required := []string{
		// Which agents, and what counts as a fault.
		"The agents the operator enabled are: ${AGENT_LIST}",
		"`Ready`, `Authenticated` or `Producing`",
		"`Unknown` is not a fault. A paused agent is not a fault",
		"An empty bead store is not a fault",
		// A failed or empty health read changes nothing (#20376 review).
		"If it exits non-zero or prints nothing, also skip steps 2 to 4: write no bead and close no bead",
		// Hive writes the per-agent fault beads in code (#20445), so the
		// model writes none: bd create folds scanner-2 and scanner-3 into one.
		"Do not write fault beads. Hive writes one advisory bead per fault itself",
		"Do not run `bd create` for a `hive-status faults` line",
		`Never put "still", "again" or "reaffirmed" in a title`,
		"Write at most 5 beads in a pass",
		// A bounded read with the bd flags from #20374, filtered to the
		// fault shape before the cap so delegation beads, which are never
		// closed and never refreshed, cannot fill the slice for good.
		"bd list --status=open --sort seen --brief | grep -E",
		"(Ready|Authenticated|Producing)=False$' | head -n 20",
		"Filter before you take 20, so delegation beads, which you never close, cannot fill the slice",
		"never print the full list",
		"Close a bead only with `bd close`, never with `bd update`",
		// Close only cleared faults: not faults past a cap, not delegation
		// beads, not faults hive still reports.
		"`bd close <id>` only when both hold: its title has the fault shape `<agent> <Condition>=False` and nothing else",
		"no line `hive-status faults` printed in step 1 starts with that title",
		"Close no other bead: not a fault that is still printed, not a delegation bead",
		"`bd update` and `bd close`",
		// The tools, and the end of the pass.
		"Use only the commands named in this policy",
		"Do not search the process list, `/proc` or the file system",
		"Never run `bd show`, `bd remember` or `bd <command> --help`",
		"A reply with no tool call is correct here",
		"Do not re-verify beads you just wrote, and do not start another pass in the same turn",
	}
	// The old rules behind the restated beads and the whole-store read.
	forbidden := []string{
		"recent activity per actor",
		"no bead activity in expected window",
		"run `bd list --status=open`",
		"jq -r '(.agents",
		// The whole-store jq read and the close-what-you-did-not-write rule
		// that closed live faults and delegation beads (#20376 review).
		"sort_by(.last_seen_at // .updated_at)",
		"--status closed",
		"except a bead whose title you wrote in step 2",
		"Running `bd create` again with the same title is how you confirm a finding",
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
				for _, phrase := range forbidden {
					if strings.Contains(body, phrase) {
						t.Errorf("%s %s still carries %q", tree, name, phrase)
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
