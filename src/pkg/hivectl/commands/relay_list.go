package commands

import "github.com/spf13/cobra"

// newRelayListCommand is `relay list`.
func newRelayListCommand(_ *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List every running relay on this machine, copies included",
		Args:  argsNone(),
		RunE:  func(*cobra.Command, []string) error { return nil },
	}
}
