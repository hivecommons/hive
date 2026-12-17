package commands

import (
	"errors"
	"fmt"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// newHivesRelayCommand groups the commands that act on one saved relay.
func newHivesRelayCommand(env *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relay",
		Short: "Change a saved relay of a hive",
	}
	cmd.AddCommand(reportsResult(env, newHivesRelayEditCommand(env)))
	return cmd
}

// hivesRelayEdit is the data of a `hives relay edit` result.
type hivesRelayEdit struct {
	Name    string `json:"name" yaml:"name"`
	Hive    string `json:"hive" yaml:"hive"`
	Backend string `json:"backend" yaml:"backend"`
	Model   string `json:"model" yaml:"model"`
	Effort  string `json:"effort" yaml:"effort"`
}

func newHivesRelayEditCommand(env *commandEnv) *cobra.Command {
	var model, effort string
	cmd := &cobra.Command{
		Use:   "edit <relay> [--model <model>] [--effort <effort>]",
		Short: "Change a saved relay's model or reasoning effort (#24846 H11)",
		Long: "Changes the model or reasoning effort a saved relay launches with, in profiles.yml. " +
			"The backend, quota reserve, name and instance directory are kept. A relay that is already " +
			"running keeps its settings until it is restarted. --effort \"\" returns to the backend's default.",
		Example: "  hivectl hives relay edit acme-opus --model claude-opus-4-6 --effort high -o json",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("model") && !cmd.Flags().Changed("effort") {
				return errors.New("nothing to edit: pass --model or --effort")
			}
			deps, err := env.hivesDeps()
			if err != nil {
				return err
			}
			set, err := loadProfiles(cmd, deps, false)
			if err != nil {
				return err
			}
			profile, relay := set.FindRelay(args[0])
			if relay == nil {
				return fmt.Errorf("%w: %q", hivectl.ErrRelayNotFound, args[0])
			}
			next := *relay
			if cmd.Flags().Changed("model") {
				next.Model = model
			}
			if cmd.Flags().Changed("effort") {
				next.Effort = effort
			}
			hive := profile.Name
			updated, err := set.UpdateRelay(args[0], next)
			if err != nil {
				return err
			}
			if err := commit(deps, set); err != nil {
				return err
			}
			env.noteTarget(updated.Name)
			env.noteData(hivesRelayEdit{Name: updated.Name, Hive: hive, Backend: updated.Backend, Model: updated.Model, Effort: updated.Effort})
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Relay %s on %s: model %s, effort %s; applies when the relay restarts\n", updated.Name, hive, updated.Model, dashIfEmpty(updated.Effort))
			return nil
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "model the relay launches with")
	cmd.Flags().StringVar(&effort, "effort", "", "reasoning effort: "+fmt.Sprint(hivectl.ReasoningEfforts)+", or empty for the backend's default")
	return cmd
}
