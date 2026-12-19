package commands

import (
	"fmt"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

func newHivesOptOutCommand(env *commandEnv) *cobra.Command {
	var optIn bool
	cmd := &cobra.Command{
		Use:   "optout <name>",
		Short: "Keep your own name off a hive's public leaderboard (opt back in with --opt-in)",
		Args:  argsExact(1),
		Long: "Set the leaderboard opt-out for the contributor whose registration token this profile holds: " +
			"the hive stops listing you on its public leaderboard and `hivectl hives stats` answers leaderboard: null. " +
			"--opt-in clears the opt-out and lists you again. The token is the only identity sent, so a hive can " +
			"change only your standing, never anyone else's. After the hive confirms, the command prints your fresh " +
			"stats so the leaderboard line shows the change. A hive without the endpoint reports that it does not " +
			"offer the leaderboard opt-out and the command exits non-zero.",
		Example: `  hivectl hives optout acme
  hivectl hives optout acme --opt-in`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !validOutput(env.options.output) {
				return fmt.Errorf("invalid output format %q", env.options.output)
			}
			deps, err := env.hivesDeps()
			if err != nil {
				return err
			}
			set, err := loadProfiles(cmd, deps, false)
			if err != nil {
				return err
			}
			profile, _ := set.Find(args[0])
			if profile == nil {
				return fmt.Errorf("no hive named %q; see 'hivectl hives list'", args[0])
			}
			stored, err := hivectl.SetContributorLeaderboardOptOut(cmd.Context(), profile.Hub, profile.RegistrationToken, !optIn, env.options.timeout)
			if err != nil {
				return err
			}
			env.noteData(map[string]any{"leaderboard_opt_out": stored})
			out := cmd.OutOrStdout()
			if stored {
				_, _ = fmt.Fprintln(out, "You are now opted out of the leaderboard on this hive.")
			} else {
				_, _ = fmt.Fprintln(out, "You are listed on the leaderboard on this hive again.")
			}
			stats, err := hivectl.FetchContributorStats(cmd.Context(), profile.Hub, profile.RegistrationToken, env.options.timeout)
			if err != nil {
				// The opt-out itself succeeded; a stats hiccup is reported as
				// a warning, not as a failed state change.
				env.warn(cmd, "could not confirm with stats: %v", err)
				return nil
			}
			printContributorStats(cmd, profile.Name, stats)
			return nil
		},
	}
	cmd.Flags().BoolVar(&optIn, "opt-in", false, "clear the opt-out and appear on the leaderboard again")
	return cmd
}
