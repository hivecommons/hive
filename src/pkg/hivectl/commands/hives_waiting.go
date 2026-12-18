package commands

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

func newHivesWaitingCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "waiting [<name>]",
		Short: "List what is waiting on you, one list per hive",
		Long: "Asks each saved hive (or just <name>) for the questions and review requests that are waiting on you, " +
			"using that hive's registration token. Items come with a stable id, the repository, the link and when the wait began.\n\n" +
			"A hive whose hub predates the waiting endpoint is reported as unsupported. That is not an error when several hives " +
			"are queried; naming a single unsupported hive exits non-zero.",
		Example: "  hivectl hives waiting\n  hivectl hives waiting acme -o json",
		Args:    argsMax(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !validOutput(env.options.output) {
				return &usageError{message: fmt.Sprintf("invalid --output %q; expected table, json, yaml, or jsonl", env.options.output)}
			}
			deps, err := env.hivesDeps()
			if err != nil {
				return err
			}
			set, err := loadProfiles(cmd, deps, false)
			if err != nil {
				return err
			}
			var profiles []hivectl.Profile
			if len(args) == 1 {
				p, _ := set.Find(args[0])
				if p == nil {
					return fmt.Errorf("no hive named %q", args[0])
				}
				profiles = []hivectl.Profile{*p}
			} else {
				profiles = set.Ordered()
			}
			fetch := deps.waiting
			if fetch == nil {
				fetch = func(ctx context.Context, hub, token string) (string, []hivectl.WaitingItem, error) {
					return hivectl.FetchWaiting(ctx, hub, token, 0)
				}
			}
			report := hivectl.WaitingReport{Schema: hivectl.WaitingReportSchemaV1, Hives: make([]hivectl.HiveWaiting, 0, len(profiles))}
			failed := 0
			for _, p := range profiles {
				entry := hivectl.HiveWaiting{Name: p.Name, Hub: p.Hub, Items: []hivectl.WaitingItem{}}
				status, items, err := fetch(cmd.Context(), p.Hub, p.RegistrationToken)
				entry.Status = status
				if err != nil {
					entry.Status = hivectl.WaitingStatusError
					entry.Error = err.Error()
					failed++
				} else if items != nil {
					entry.Items = items
				}
				report.Hives = append(report.Hives, entry)
			}
			if len(profiles) == 1 && report.Hives[0].Status == hivectl.WaitingStatusUnsupported {
				return fmt.Errorf("hive %s does not support the waiting list (its hub has no %s)", profiles[0].Name, "/api/v1/contributor/me/waiting")
			}
			if err := printWaiting(env, cmd, report); err != nil {
				return err
			}
			if failed > 0 {
				return fmt.Errorf("%d hive(s) could not be queried", failed)
			}
			return nil
		},
	}
}

func printWaiting(env *commandEnv, cmd *cobra.Command, report hivectl.WaitingReport) error {
	if env.options.output != "table" {
		return env.print(cmd, report)
	}
	out := cmd.OutOrStdout()
	for _, h := range report.Hives {
		switch h.Status {
		case hivectl.WaitingStatusUnsupported:
			_, _ = fmt.Fprintf(out, "%s: unsupported (hub has no waiting list)\n", h.Name)
			continue
		case hivectl.WaitingStatusError:
			_, _ = fmt.Fprintf(out, "%s: error: %s\n", h.Name, h.Error)
			continue
		}
		if len(h.Items) == 0 {
			_, _ = fmt.Fprintf(out, "%s: nothing waiting\n", h.Name)
			continue
		}
		_, _ = fmt.Fprintf(out, "%s:\n", h.Name)
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "  KIND\tREPO\tNUMBER\tSINCE\tID\tURL")
		for _, it := range h.Items {
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%d\t%s\t%s\t%s\n", it.Kind, it.Repo, it.Number,
				it.StartedAt.UTC().Format(time.RFC3339), it.ID, strings.TrimSpace(it.URL))
		}
		_ = w.Flush()
	}
	return nil
}
