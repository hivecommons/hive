package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

const selfReportExportFilePerm = 0o600

func newSelfReportCommand(_ *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "selfreport",
		Short:   "Self-reports that could not be filed upstream",
		Example: "  hivectl selfreport export --format markdown",
		Long:    "Work with the fail-open self-report outbox (docs/fleet-report.md). export prints reports the hive could not deliver so a human can file them by hand.",
	}
	cmd.AddCommand(newSelfReportExportCommand())
	return cmd
}

func newSelfReportExportCommand() *cobra.Command {
	var file, format, out string
	cmd := &cobra.Command{
		Use:     "export",
		Short:   "Export queued self-reports as JSON or markdown",
		Example: "  hivectl selfreport export --file /data/selfreport-outbox.json --format markdown",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, err := fleetreport.NewOutbox(file).List()
			if err != nil {
				return err
			}
			if entries == nil {
				entries = []fleetreport.OutboxEntry{}
			}
			var data []byte
			switch format {
			case "json":
				data, err = json.MarshalIndent(entries, "", "  ")
				if err != nil {
					return err
				}
				data = append(data, '\n')
			case "markdown":
				var b strings.Builder
				for _, e := range entries {
					fmt.Fprintf(&b, "## %s\n\nlabels: %s\nattempts: %d\nlast error: %s\n\n%s\n\n", e.Title, strings.Join(e.Labels, ", "), e.Attempts, e.LastError, e.Body)
				}
				data = []byte(b.String())
			default:
				return fmt.Errorf("--format must be json or markdown")
			}
			if out != "" {
				return os.WriteFile(out, data, selfReportExportFilePerm)
			}
			_, err = cmd.OutOrStdout().Write(data)
			return err
		},
	}
	cmd.Flags().StringVar(&file, "file", fleetreport.DefaultOutboxPath, "outbox file")
	cmd.Flags().StringVar(&format, "format", "json", "json or markdown")
	cmd.Flags().StringVar(&out, "out", "", "write to this file instead of stdout")
	return cmd
}
