package tokens

import (
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The covered-backend set for the ccusage source exists twice: config's
// CCUsageBackends (read by TokensConfig.ValidateSource, so it decides what
// `tokens.source.ccusage.backends:` accepts at config-set time) and this
// package's ccusageCommands (read by NewCCUsageSource, so it decides which
// backend actually gets a focused `ccusage <backend> session` report). The
// packages do not import each other and the pair is connected only by a
// comment on ccusageCommands, so a backend added to one list and not the
// other passes config validation and then fails late, at source-construction
// time, on whichever path was skipped.
//
// This mirrors the repo's precedent for mirrored backend lists,
// TestShellAndGoCLIBackendListsAgree (src/pkg/config/backend_list_parity_test.go),
// for the config.CCUsageBackends ↔ tokens.ccusageCommands pair. There are no
// legitimate asymmetries today: every backend either has a focused ccusage
// subcommand with the same name and is in both lists, or (Bob, Aider, Muse,
// and agy until ccusage ships a focused command for it) is in neither. A
// backend that genuinely needs to live in only one list must grow a
// documented exception there first, not silently here.

// TestCCUsageBackendListsAgree is the parity check: config.CCUsageBackends
// and ccusageCommands must name exactly the same backends. It fails naming
// the specific backend and the specific list it is missing from, so a bare
// `CCUsageBackends["newbackend"] = true` (or a new ccusageCommands entry)
// with no matching change on the other side fails on the first `go test`
// run touching this file.
func TestCCUsageBackendListsAgree(t *testing.T) {
	configSet := make(map[string]bool, len(config.CCUsageBackends))
	for name := range config.CCUsageBackends {
		configSet[name] = true
	}
	sourceSet := make(map[string]bool, len(ccusageCommands))
	for name := range ccusageCommands {
		sourceSet[name] = true
	}

	var missing []string
	for name := range configSet {
		if !sourceSet[name] {
			missing = append(missing, "config.CCUsageBackends has "+name+
				" but tokens.ccusageCommands does not: tokens.source validation accepts it and NewCCUsageSource then refuses it")
		}
	}
	for name := range sourceSet {
		if !configSet[name] {
			missing = append(missing, "tokens.ccusageCommands has "+name+
				" but config.CCUsageBackends does not: NewCCUsageSource accepts it and tokens.source validation refuses it")
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("config and tokens ccusage backend lists have drifted:\n  %s", strings.Join(missing, "\n  "))
	}
}

// TestCCUsageLimitDefaultsAgree is the same check for the scan bounds: the
// defaults config documents and resolves for tokens.source.ccusage
// (timeout_seconds, max_output_mib) must be the defaults a source built
// without settings uses, so a hive that leaves the keys out runs with what
// the docs say.
func TestCCUsageLimitDefaultsAgree(t *testing.T) {
	var unset config.CCUsageSourceConfig
	if got, want := DefaultCCUsageTimeout, unset.ScanTimeout(); got != want {
		t.Errorf("tokens.DefaultCCUsageTimeout = %s, config default = %s", got, want)
	}
	if got, want := DefaultCCUsageMaxOutput, unset.ScanMaxOutputBytes(); got != want {
		t.Errorf("tokens.DefaultCCUsageMaxOutput = %d, config default = %d", got, want)
	}
}
