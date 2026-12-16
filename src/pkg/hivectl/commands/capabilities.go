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
			report := hivectl.CurrentCapabilities()
			schemas := make(map[string]any, len(report.Schemas))
			for name, version := range report.Schemas {
				schemas[name] = version
			}
			features := make([]any, len(report.Features))
			for i, feature := range report.Features {
				features[i] = feature
			}
			return env.print(cmd, map[string]any{
				"schema":          report.Schema,
				"hivectl_version": report.HivectlVersion,
				"schemas":         schemas,
				"features":        features,
			})
		},
	}
}
