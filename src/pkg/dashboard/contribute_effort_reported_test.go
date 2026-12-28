package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// A contributor relay tells the hub which reasoning effort its CLI runs at, and
// the hub holds that value against the hive's minimum effort. So the relay may
// report the operator's AGENT_REASONING_EFFORT only for a backend that gets it.

type relayEffortCase struct {
	Backend string `json:"backend"`
	Effort  string `json:"effort"`
	Config  string `json:"config"` // the effort omp's own config.yml names
	Flag    string `json:"flag"`   // the effort flag on the launch line
	Want    string `json:"want"`   // the effort the hub must be told
}

// relayEffortLaunchFlag returns the effort flag on the launch line that the
// container entrypoint and local mode build for backend.
func relayEffortLaunchFlag(t *testing.T, backend, effort string) string {
	t.Helper()
	out, err := exec.Command("bash", "-c", `source "$1"; backend_selection_flags_shell "$2" acme/m "$3" 2>/dev/null`,
		"bash", "../../../config/backends.conf", backend, effort).Output()
	if err != nil {
		t.Fatalf("backend_selection_flags_shell %s: %v", backend, err)
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "--model acme/m"))
}

// relayEffortStubs are the parts of the relay the extracted functions use.
const relayEffortStubs = `
let BACKEND = '';
let REASONING_EFFORT = '';
let detectedEffort = '';
const MODEL = 'acme/m';
const observedEffort = '';
const MUSE_EFFORTS = ['high'];
const CLAUDE_EFFORTS = ['high'];
const COPILOT_LAUNCH_EFFORTS = ['high'];
const modelFlagFor = () => '--model acme/m';
const agyModelEffort = () => REASONING_EFFORT;
const agyTakesEffortFlag = () => true;
const launchLineDropsModel = () => false;
const launchLineDropsEffort = () => false;
const sanitizeHubText = (raw) => String(raw || '');
const wrong = [];
`

// runRelayEffortJS runs checks for every case against the relay's own functions.
// checks adds a line to the array wrong for each thing that is not right.
func runRelayEffortJS(t *testing.T, cases []relayEffortCase, checks, failMessage string) {
	t.Helper()
	raw, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	quotaScopeRunRelayJS(t,
		[]string{"requestedReasoningEffort", "effortFlagFor", "explicitReasoningEffort", "effectiveReasoningEffort", "modelRejectionLines"},
		relayEffortStubs, "\nfor (const c of "+string(raw)+") {\n"+
			"  BACKEND = c.backend; REASONING_EFFORT = c.effort; detectedEffort = c.config;\n"+checks+
			"}\nconsole.log(wrong.join(', '));\nprocess.exit(wrong.length ? 1 : 0);\n",
		failMessage)
}

// everyRelayBackendAtHigh is one case for each backend a relay can run, with the
// operator's effort set to high, a level every effort control takes.
func everyRelayBackendAtHigh(t *testing.T) []relayEffortCase {
	t.Helper()
	var cases []relayEffortCase
	for _, backend := range shellKnownLocalBackends(t) {
		c := relayEffortCase{Backend: backend, Effort: "high", Flag: relayEffortLaunchFlag(t, backend, "high")}
		// cline has no launch line: buildHeadlessArgv gives the effort to cline-turn.
		if c.Flag != "" || backend == "cline" {
			c.Want = "high"
		}
		cases = append(cases, c)
	}
	return cases
}

// TestRelayReportsNoEffortTheCLIDoesNotGet: litellm, pi, goose and the others
// without an effort flag run at their own effort, whatever the operator set.
func TestRelayReportsNoEffortTheCLIDoesNotGet(t *testing.T) {
	runRelayEffortJS(t, everyRelayBackendAtHigh(t), `
  if (effortFlagFor() !== c.flag) wrong.push(c.backend + ' (the relay adds "' + effortFlagFor() + '", the launch line has "' + c.flag + '")');
  else if (effectiveReasoningEffort() !== c.want) wrong.push(c.backend);
`, "the hub is told an effort these backends do not run at")
}

// TestRelayMinimumEffortHintOnlyWhereItHelps: a refused relay is told to set
// AGENT_REASONING_EFFORT only when its backend gets that value.
func TestRelayMinimumEffortHintOnlyWhereItHelps(t *testing.T) {
	runRelayEffortJS(t, everyRelayBackendAtHigh(t), `
  const hint = modelRejectionLines({ min_reasoning_effort: 'high' }).join(' ');
  if (hint.includes('export AGENT_REASONING_EFFORT') !== (c.want !== '')) wrong.push(c.backend);
`, "these backends get the wrong advice about AGENT_REASONING_EFFORT")
}

// TestOmpRelayGetsReasoningEffort: omp takes the levels that ompThinkingLevels
// in src/crux/agent/manager_launch.go gives the hive's own omp agents. Any other
// value is dropped, and omp then runs at the level its own config names.
func TestOmpRelayGetsReasoningEffort(t *testing.T) {
	var cases []relayEffortCase
	for _, effort := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "auto", "none", "ultra", ""} {
		c := relayEffortCase{Backend: "omp", Effort: effort, Config: "medium", Want: "medium"}
		if effort != "" && effort != "none" && effort != "ultra" {
			c.Flag, c.Want = "--thinking "+effort, effort
		}
		if got := relayEffortLaunchFlag(t, "omp", effort); got != c.Flag {
			t.Errorf("effort %q: launch line has %q, want %q", effort, got, c.Flag)
		}
		cases = append(cases, c)
	}
	runRelayEffortJS(t, cases, `
  if (effortFlagFor() !== c.flag) wrong.push('"' + c.effort + '": the relay adds "' + effortFlagFor() + '", want "' + c.flag + '"');
  if (effectiveReasoningEffort() !== c.want) wrong.push('"' + c.effort + '": the hub is told "' + effectiveReasoningEffort() + '", want "' + c.want + '"');
`, "the relay and omp disagree about the effort")
}
