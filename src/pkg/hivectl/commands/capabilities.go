package commands

import (
	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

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
			})
		},
	}
}
