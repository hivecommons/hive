package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	cruxconfig "github.com/hivecommons/hive/crux/config"
)

// A Copilot relay must launch the CLI with the configured reasoning effort, and
// must not report an effort the CLI was not given. The expected value is the
// rule the hive's own Copilot agents already follow: config.CopilotLaunchEffort.

type copilotEffortCase struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Want   string `json:"want"`
}

func copilotEffortCases(t *testing.T) []copilotEffortCase {
	t.Helper()
	cases := []copilotEffortCase{
		{"claude-opus-5.6", "medium", "medium"},
		{"claude-opus-5.6", "none", "none"},
		{"claude-opus-5.6", "minimal", "minimal"},
		{"claude-opus-5.6", "low", "low"},
		{"claude-opus-5.6", "high", "high"},
		{"claude-opus-5.6", "xhigh", "xhigh"},
		{"claude-opus-5.6", "max", "max"},
		{"claude-opus-5.6", "ultra", ""},
		{"claude-opus-5.6", "", ""},
		{"auto", "high", ""},
		{"Auto", "high", ""},
		{"", "high", ""},
	}
	for _, c := range cases {
		if got := cruxconfig.CopilotLaunchEffort(c.Model, c.Effort); got != c.Want {
			t.Fatalf("CopilotLaunchEffort(%q, %q) = %q, want %q", c.Model, c.Effort, got, c.Want)
		}
	}
	return cases
}

// TestCopilotRelayLaunchLineCarriesReasoningEffort runs the function that both
// the container entrypoint and local mode use to build the CLI's launch line.
func TestCopilotRelayLaunchLineCarriesReasoningEffort(t *testing.T) {
	for _, c := range copilotEffortCases(t) {
		cmd := exec.Command("bash", "-c", `source "$1"; backend_selection_flags_shell copilot "$2" "$3" 2>/dev/null`,
			"bash", "../../../config/backends.conf", c.Model, c.Effort)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("backend_selection_flags_shell: %v", err)
		}
		var want []string
		if c.Model != "" {
			want = append(want, "--model "+c.Model)
		}
		if c.Want != "" {
			want = append(want, "--reasoning-effort "+c.Want)
		}
		if got := strings.TrimSpace(string(out)); got != strings.Join(want, " ") {
			t.Errorf("copilot model=%q effort=%q: launch flags %q, want %q", c.Model, c.Effort, got, strings.Join(want, " "))
		}
	}
}

// copilotEffortStubs are the parts of the relay the extracted functions use.
const copilotEffortStubs = `
let BACKEND = 'copilot';
let MODEL = '';
let REASONING_EFFORT = '';
const detectedEffort = '';
const observedEffort = '';
const PI_SELECTION = {};
const NO_MODEL_FLAG_BACKENDS = [];
const HEADLESS_BACKENDS = { copilot: { flag: '-p' } };
const resolveBackend = () => ({ cmd: 'copilot', perm: '--allow-all' });
const launchLineDropsEffort = () => false;
// requestedReasoningEffort reads the relay's top-level COPILOT_LAUNCH_EFFORTS
// constant; funcSourceJS extracts functions only, so the vocabulary is
// restated here — the case table above pins it level for level.
const COPILOT_LAUNCH_EFFORTS = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'];
`

const copilotEffortChecks = `
let wrong = 0;
for (const c of cases) {
  MODEL = c.model;
  REASONING_EFFORT = c.effort;
  const flag = c.want ? '--reasoning-effort ' + c.want : '';
  const argv = ['--allow-all', ...(c.model ? ['--model', c.model] : []), ...(c.want ? ['--reasoning-effort', c.want] : []), '-p', 'PROMPT'].join(' ');
  const got = [effortFlagFor(), buildHeadlessArgv('PROMPT').args.join(' '), effectiveReasoningEffort()];
  const want = [flag, argv, c.want];
  ['interactive flag', 'headless argv', 'effort reported to the hub'].forEach((what, i) => {
    if (got[i] === want[i]) return;
    wrong++;
    console.log('model=' + c.model + ' effort=' + c.effort + ': ' + what + ' "' + got[i] + '", want "' + want[i] + '"');
  });
}
process.exit(wrong ? 1 : 0);
`

// TestCopilotRelayReportsOnlyTheEffortItLaunches runs the relay's own launch and
// report functions under node.
func TestCopilotRelayReportsOnlyTheEffortItLaunches(t *testing.T) {
	cases, err := json.Marshal(copilotEffortCases(t))
	if err != nil {
		t.Fatal(err)
	}
	quotaScopeRunRelayJS(t,
		[]string{"requestedReasoningEffort", "effortFlagFor", "explicitReasoningEffort", "effectiveReasoningEffort", "isClaudeFamilyBackend", "buildHeadlessArgv"},
		copilotEffortStubs, "\nconst cases = "+string(cases)+";\n"+copilotEffortChecks,
		"the relay and the Copilot CLI disagree about the effort")
}
