package commands

import (
	"os/exec"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// lookClaudeBinary resolves the Claude Code CLI for the capabilities report.
// A package-level seam so tests can simulate a host with and without the CLI;
// defaultLookClaudeBinary is its untouched production value, which tests
// restore so one test's fake never leaks into another's.
var (
	lookClaudeBinary        = func() (string, error) { return exec.LookPath("claude") }
	defaultLookClaudeBinary = lookClaudeBinary
)

// capabilityAvailability is one feature's usability on this host. Features
// listed by `hivectl capabilities` are what the binary supports; a feature
// can still be unusable on a particular machine — ai_login.claude needs the
// claude CLI installed — so clients such as Forager check this report before
// driving the command (hivecommons/hive#24542).
type capabilityAvailability struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
}

// newCapabilitiesCommand reports what this hivectl supports without
// contacting a server, so a client can check a feature before relying on it.
func newCapabilitiesCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "capabilities",
		Short:   "Show this hivectl's version, schema versions and supported features",
		Args:    argsNone(),
		Example: "  hivectl capabilities --output json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := hivectl.CurrentCapabilities(cmd.Context())
			// The printer lays out a map[string]any as one key/value row
			// per field in table output (a struct would print as a JSON
			// blob), so the top level stays a map. The nested schemas and
			// features print as JSON cells either way.
			return env.print(cmd, map[string]any{
				"schema":                       report.Schema,
				"hivectl_version":              report.HivectlVersion,
				"schemas":                      report.Schemas,
				"features":                     report.Features,
				"contributor_protocol_version": report.ContributorProtocolVersion,
				"feature_availability":         featureAvailability(),
			})
		},
	}
}

// featureAvailability reports, for the host-dependent features among
// CurrentCapabilities().Features, whether this machine can actually run
// them. Features that need no host state have no entry here.
func featureAvailability() []capabilityAvailability {
	return []capabilityAvailability{claudeLoginAvailability()}
}

// claudeLoginAvailability reports whether `hivectl ai-login claude` can run
// on this machine: the flow drives the claude CLI, so the feature is
// available exactly when that CLI is on PATH.
func claudeLoginAvailability() capabilityAvailability {
	feature := capabilityAvailability{Name: hivectl.FeatureAILoginClaude}
	if path, err := lookClaudeBinary(); err == nil {
		feature.Available = true
		feature.Detail = "claude CLI at " + path
	} else {
		feature.Detail = "claude CLI not found on PATH; install it to use 'hivectl ai-login claude'"
	}
	return feature
}
