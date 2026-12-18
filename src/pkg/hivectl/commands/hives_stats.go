package commands

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

func newHivesStatsCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "stats <name>",
		Short: "Show your own standing on a hive: tasks, PRs, trust tier and leaderboard rank",
		Args:  argsExact(1),
		Long: "Ask the hive for the stats of the contributor whose registration token this profile holds: " +
			"tasks completed, pull requests opened and merged, trust tier with what it allows and what the next tier " +
			"needs, and leaderboard position (shown as not listed when you opted out of the leaderboard). " +
			"The token is the only identity sent, so a hive can answer only for you. With -o json it prints the " +
			"hive.contributor.stats/v1 object; fields a newer hive adds are ignored. A hive without the endpoint " +
			"reports that it does not offer stats and the command exits non-zero.",
		Example: `  hivectl hives stats acme
  hivectl hives stats acme -o json`,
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
			stats, err := hivectl.FetchContributorStats(cmd.Context(), profile.Hub, profile.RegistrationToken, env.options.timeout)
			if err != nil {
				return err
			}
			if env.options.output != "table" {
				return env.print(cmd, stats)
			}
			printContributorStats(cmd, profile.Name, stats)
			return nil
		},
	}
}

func printContributorStats(cmd *cobra.Command, hive string, s hivectl.ContributorStats) {
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "%s on %s (%s)\n", s.Contributor, hive, strings.ReplaceAll(s.Window, "_", " "))
	_, _ = fmt.Fprintf(out, "Tasks completed: %d\nPRs opened: %d\nPRs merged: %d\n", s.TasksCompleted, s.PRsOpened, s.PRsMerged)
	_, _ = fmt.Fprintf(out, "Tier: %s\n", s.Tier.Name)
	for _, a := range s.Tier.Allows {
		_, _ = fmt.Fprintf(out, "  allows: %s\n", a)
	}
	if next := s.Tier.Next; next != nil {
		_, _ = fmt.Fprintf(out, "Next tier: %s\n", next.Name)
		for _, r := range next.Requires {
			_, _ = fmt.Fprintf(out, "  requires: %s\n", r)
		}
		keys := make([]string, 0, len(next.Progress))
		for k := range next.Progress {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			_, _ = fmt.Fprintf(out, "  progress %s: %d\n", k, next.Progress[k])
		}
	}
	if lb := s.Leaderboard; lb != nil {
		_, _ = fmt.Fprintf(out, "Leaderboard: #%d of %d\n", lb.Rank, lb.Of)
		return
	}
	_, _ = fmt.Fprintln(out, "Leaderboard: not listed")
}
