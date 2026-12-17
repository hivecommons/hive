package commands

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// newHivesSetCommand changes per-hive local settings that are not credentials
// or rank. Today that is the relay's local audit level (#13456).
func newHivesSetCommand(env *commandEnv) *cobra.Command {
	var auditLevel string
	var shares int
	cmd := &cobra.Command{
		Use:   "set <name> [--audit-level <" + strings.Join(hivectl.AuditLevels, "|") + ">] [--shares <n>]",
		Short: "Change a saved hive's local settings (audit level, shares)",
		Long: "Set what this machine's relay records locally for tasks from one hive. --audit-level is one of " +
			strings.Join(hivectl.AuditLevels, ", ") + " (default " + hivectl.DefaultAuditLevel + "); each level " +
			"includes the ones before it. The record stays on this machine (see `hivectl hives audit`); a running " +
			"relay applies the new level from its next task.\n\n" +
			"--shares is the hive's weight under `hivectl hives strategy shares` (1 to " + fmt.Sprint(hivectl.MaxHiveShares) +
			", default " + fmt.Sprint(hivectl.DefaultHiveShares) + "): a relay serving several hives takes tasks from them in proportion to their shares.",
		Example: "  hivectl hives set acme --audit-level commands\n  hivectl hives set acme --shares 3",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("audit-level") && !cmd.Flags().Changed("shares") {
				return errors.New("nothing to set: pass --audit-level or --shares")
			}
			deps, err := env.hivesDeps()
			if err != nil {
				return err
			}
			set, err := loadProfiles(cmd, deps, false)
			if err != nil {
				return err
			}
			var profile hivectl.Profile
			if cmd.Flags().Changed("audit-level") {
				if profile, err = set.SetAuditLevel(args[0], strings.ToLower(strings.TrimSpace(auditLevel))); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("shares") {
				if profile, err = set.SetShares(args[0], shares); err != nil {
					return err
				}
			}
			if err := commit(deps, set); err != nil {
				return err
			}
			result, err := signalHivesRelay(cmd, deps)
			if err != nil {
				return err
			}
			env.noteData(map[string]any{"name": profile.Name, "audit_level": profile.EffectiveAuditLevel(), "shares": profile.EffectiveShares()})
			if cmd.Flags().Changed("audit-level") {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Hive %s audit level set to %s (local only)\n", profile.Name, profile.EffectiveAuditLevel())
			}
			if cmd.Flags().Changed("shares") {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Hive %s shares set to %d\n", profile.Name, profile.EffectiveShares())
			}
			if result.Running {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "  running relay signaled; applies from its next task")
			} else {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "  no running relay found; applies on next start")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&auditLevel, "audit-level", "", "local audit level: "+strings.Join(hivectl.AuditLevels, "|"))
	cmd.Flags().IntVar(&shares, "shares", 0, fmt.Sprintf("this hive's share for the shares strategy, 1 to %d", hivectl.MaxHiveShares))
	return cmd
}
