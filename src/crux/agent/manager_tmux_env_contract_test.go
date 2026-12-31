package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/internal/testutil"
)

// The root-module secret env-var names this module hand-copies into
// inheritedCredentialEnvVars are a cross-module wire contract
// (hivecommons/hive#29169): crux deliberately never requires the root Go
// module (src/go.work — that is what keeps it consumable on its own), so it
// cannot import the constants that own these names. The registry in the root
// module, internal/testutil/secret_env_contract.txt, is the single
// checked-in list; the root side requires its entries to match the leaf
// declarations, and this test, the crux side, requires the strip list to
// cover every entry. A root-side rename that misses this list therefore
// fails CI here instead of delivering the renamed per-hive signing key into
// the tmux global environment of every agent pane.
//
// The registry lives in the hive root tree; when this module is built
// standalone (hivecommons/crux) it is absent, and the parity is hive's to
// keep, not crux's.
const secretEnvContractRegistry = "../../internal/testutil/secret_env_contract.txt"

// secretEnvContractNames loads the root module's registry of secret env-var
// names, skipping (unless behavioural coverage is required) when the registry
// is absent because this module is built standalone.
func secretEnvContractNames(t *testing.T) []string {
	t.Helper()

	data, err := os.ReadFile(secretEnvContractRegistry)
	if err != nil {
		if os.IsNotExist(err) {
			testutil.SkipUnlessRequired(t, secretEnvContractRegistry+" is not part of the crux module (standalone build)")
			return nil
		}
		t.Fatalf("reading %s: %v", secretEnvContractRegistry, err)
	}
	var names []string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		for _, marker := range []string{"#", "//"} {
			if idx := strings.Index(line, marker); idx >= 0 {
				line = strings.TrimSpace(line[:idx])
			}
		}
		if line == "" {
			continue
		}
		names = append(names, strings.Fields(line)[0])
	}
	if len(names) == 0 {
		t.Fatalf("%s contains no entries", secretEnvContractRegistry)
	}
	return names
}

func TestInheritedCredentialEnvVarsCoverSecretEnvContract(t *testing.T) {
	strip := make(map[string]bool, len(inheritedCredentialEnvVars))
	for _, name := range inheritedCredentialEnvVars {
		strip[name] = true
	}

	var missing []string
	for _, name := range secretEnvContractNames(t) {
		if !strip[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("the root module's secret env-var registry names %s, which inheritedCredentialEnvVars does not strip — each would reach every agent pane via the tmux global environment:\n  %s\nCover them in manager_tmux_env.go (or retire the registry line) in the same PR that renames or adds the name.",
			strings.Join(missing, ", "), strings.Join(missing, "\n  "))
	}
}
