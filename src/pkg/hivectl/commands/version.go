package commands

import (
	"fmt"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

func newVersionCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		Short:   "Show the local hivectl build and contributor relay protocol",
		Example: "  hivectl version -o json",
		Args:    argsNone(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !validOutput(env.options.output) {
				return &usageError{message: fmt.Sprintf("invalid --output %q; expected table, json, yaml, or jsonl", env.options.output)}
			}
			report := hivectl.CurrentVersion(cmd.Context())
			if env.options.output != "table" {
				return env.print(cmd, report)
			}
			protocol := "unknown"
			if report.ContributorProtocolVersion != nil {
				protocol = *report.ContributorProtocolVersion
			}
			version := report.HivectlVersion
			if report.Commit != "" {
				version += " (commit: " + report.Commit + ")"
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "hivectl %s\ncontributor protocol: %s\n", compactString(version), protocol)
			return err
		},
	}
}
