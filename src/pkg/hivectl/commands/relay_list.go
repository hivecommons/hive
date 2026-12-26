package commands

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// relayListSchemaV1 names the object `relay list -o json` prints.
const relayListSchemaV1 = "hive.relay.list/v1"

// unnamedRelayName stands for the relay a plain `just contribute-hive` runs,
// which has no saved name. A saved name cannot contain parentheses.
const unnamedRelayName = "(default)"

// relayListV1 is what `relay list` reports: the status of each running relay.
type relayListV1 struct {
	Schema string                  `json:"schema" yaml:"schema"`
	Relays []hivectl.RelayStatusV1 `json:"relays" yaml:"relays"`
}

// newRelayListCommand is `relay list`.
func newRelayListCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List every running relay on this machine, copies included",
		Long: "Print one line for each running relay: every saved hive and named relay, each copy started with " +
			"'relay start --count' (<name>.2, <name>.3 and so on), and the relay a plain 'just contribute-hive' runs, " +
			"shown as " + unnamedRelayName + ". Each line is the one 'hivectl relay status' prints. Stopped relays are " +
			"left out, and so is a relay that is still starting; 'hivectl hives list' shows every saved relay. The " +
			"relays 'bin/clanker-run.sh' starts are the exception: they share the default config directory, one " +
			"'HIVE_CONTRIBUTOR_INSTANCE=<role>-<n>' apiece, and that directory offers relay list only the first live " +
			"pid record and the one status file every instance rewrites, so they appear as at most one " +
			unnamedRelayName + " line, which can read 'error (status_stale)'; 'bin/clanker-run.sh --status' reports " +
			"each of them.",
		Example: "  hivectl relay list\n  hivectl relay list -o json",
		Args:    argsNone(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return env.runRelayList(cmd)
		},
	}
}

// runRelayList prints the status of every relay that runs (`relay list`).
func (e *commandEnv) runRelayList(cmd *cobra.Command) error {
	if !validOutput(e.options.output) {
		return &usageError{message: fmt.Sprintf("invalid --output %q; expected table, json, yaml, or jsonl", e.options.output)}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	list := relayListV1{Schema: relayListSchemaV1, Relays: []hivectl.RelayStatusV1{}}
	if status := relayInstanceStatus(ctx, unnamedRelayName, "", deps.store); status.State != hivectl.RelayStateStopped {
		list.Relays = append(list.Relays, status)
	}
	for _, profile := range set.Profiles {
		names := []string{profile.Name}
		for _, relay := range profile.Relays {
			names = append(names, relay.Name)
		}
		for _, name := range names {
			running, err := runningRelayCopies(ctx, deps.store, set, name, profile.Hub)
			if err != nil {
				return err
			}
			for _, relayCopy := range running {
				list.Relays = append(list.Relays, relayCopy.Status)
			}
		}
	}
	if e.options.output != "table" {
		return e.print(cmd, list)
	}
	if len(list.Relays) == 0 {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "No relays are running.")
		return err
	}
	for _, status := range list.Relays {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), relayStatusLine(status)); err != nil {
			return err
		}
	}
	return nil
}
