package commands

import "github.com/spf13/cobra"

// newRelayLogsCommand is `relay logs`.
func newRelayLogsCommand(env *commandEnv) *cobra.Command {
	var tail int
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <name>",
		Short: "Follow the logs of a relay and all its copies as one stream",
		Long: "Print the relay log of every running copy of <name> as one stream, each line marked with the copy it " +
			"came from, and keep following until interrupted or until they have all stopped. Interrupting stops only " +
			"this view, never a relay. Name one copy, such as <name>.2, to see only that one. A copy started later is " +
			"not picked up; run the command again.\n\n" +
			"This is the relay's own output (connections, assigned tasks, results), not the agent's session.",
		Example: "  hivectl relay logs acme-opus\n  hivectl relay logs acme-opus --tail 200\n  hivectl relay logs acme-opus.2 --follow=false",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return nil // stub: replaced in step 2
		},
	}
	cmd.Flags().IntVar(&tail, "tail", 20, "lines of history to print from each copy")
	cmd.Flags().BoolVar(&follow, "follow", true, "keep printing new lines; --follow=false prints the history and exits")
	return cmd
}
