package commands

import (
	"fmt"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// backendsStore and backendsLookPath are seams so tests use a temp config dir
// and a fake PATH instead of the developer's machine.
var (
	backendsStore    = hivectl.DefaultProfileStore
	backendsLookPath func(string) (string, error)
)

// newBackendsCommand implements `hivectl backends` (hivecommons/hive#24846
// H24): the backend check without a repository checkout.
func newBackendsCommand(env *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "backends",
		Short:   "Check which AI backends this machine can run relays with (no checkout needed)",
		Example: "  hivectl backends list -o json\n  hivectl backends check claude -o json",
	}
	cmd.AddCommand(newBackendsCheckCommand(env), newBackendsListCommand(env))
	return cmd
}

func newBackendsCheckCommand(env *commandEnv) *cobra.Command {
	var noRecord bool
	cmd := &cobra.Command{
		Use:   "check <backend>",
		Short: "Check a backend's CLI is installed and let relays use it (#24846 H24)",
		Long: "Looks for the backend's executable on PATH and, when found, records the backend in\n" +
			"checked-backends so `hives add --relay` and `hives relay edit --backend` accept it. It\n" +
			"works on a machine with no hive checkout. It checks the executable only: the model call\n" +
			"and sandbox checks of `just contribute-check` are not run, and the result says so in\n" +
			"its scope field. Exits non-zero when the executable is not found.",
		Example: "  hivectl backends check claude -o json",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := backendsStore()
			if err != nil {
				return err
			}
			res, err := store.CheckBackend(args[0], !noRecord, backendsLookPath)
			if err != nil {
				return err
			}
			if !res.Found {
				if perr := env.print(cmd, res); perr != nil {
					return perr
				}
				return fmt.Errorf("backend %s: %s not found on PATH", res.Backend, res.Binary)
			}
			if structuredOutput(env.options.output) {
				return env.print(cmd, res)
			}
			note := "recorded for relays"
			if !res.Recorded {
				note = "not recorded (--no-record)"
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ %s: %s at %s, %s\n  %s\n", res.Backend, res.Binary, res.Path, note, res.Scope)
			return nil
		},
	}
	cmd.Flags().BoolVar(&noRecord, "no-record", false, "only report; do not record the backend in checked-backends")
	return cmd
}

func newBackendsListCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List known backends, whether their CLI is installed and whether relays may use them",
		Args:  argsNone(),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := backendsStore()
			if err != nil {
				return err
			}
			rows, err := store.ListBackends(backendsLookPath)
			if err != nil {
				return err
			}
			if structuredOutput(env.options.output) {
				return env.print(cmd, map[string]any{"schema": hivectl.BackendCheckSchemaV1, "items": rows})
			}
			for _, r := range rows {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-10s installed=%-5t checked=%t\n", r.Backend, r.Found, r.Checked)
			}
			return nil
		},
	}
}
