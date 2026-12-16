package commands

import (
	"fmt"
	"os/exec"
	"text/tabwriter"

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

// capabilityView is one advertised feature. Clients such as Forager check
// `hivectl capabilities` to learn what this hivectl can do for them before
// shelling out (hivecommons/hive#24542): today that is whether the Claude
// Code browser-link sign-in is usable on this machine.
type capabilityView struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
}

type capabilitiesView struct {
	Features []capabilityView `json:"features"`
}

// newCapabilitiesCommand implements `hivectl capabilities`: a local,
// server-free listing of the optional features this hivectl supports, so a
// client can adapt without probing commands and parsing their errors.
func newCapabilitiesCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "capabilities",
		Short: "List the optional features this hivectl supports",
		Long: "List the optional features this hivectl build and host support, as a\n" +
			"machine-readable report for clients that drive hivectl without a\n" +
			"terminal. Features are named <area>.<tool>; today the one feature is\n" +
			"ai_login.claude — the Claude Code browser-link sign-in from\n" +
			"`hivectl ai-login claude` (hivecommons/hive#24542), available when the\n" +
			"claude CLI is installed on this machine. This command is local: it\n" +
			"never contacts the --server.",
		Args:    argsNone(),
		Example: "  hivectl capabilities\n  hivectl capabilities -o json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			features := []capabilityView{claudeLoginCapability()}
			if env.options.output == "table" {
				writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				for _, feature := range features {
					state := "no"
					if feature.Available {
						state = "yes"
					}
					fmt.Fprintf(writer, "%s\t%s\t%s\n", feature.Name, state, feature.Detail) // buffered by tabwriter
				}
				return writer.Flush()
			}
			return env.print(cmd, capabilitiesView{Features: features})
		},
	}
}

// claudeLoginCapability reports whether `hivectl ai-login claude` can run on
// this machine: the flow drives the claude CLI, so the feature is available
// exactly when that CLI is on PATH.
func claudeLoginCapability() capabilityView {
	feature := capabilityView{Name: "ai_login.claude"}
	if path, err := lookClaudeBinary(); err == nil {
		feature.Available = true
		feature.Detail = "claude CLI at " + path
	} else {
		feature.Detail = "claude CLI not found on PATH; install it to use 'hivectl ai-login claude'"
	}
	return feature
}
