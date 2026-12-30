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
	var backend, model, effort string
	var clearTool bool
	cmd := &cobra.Command{
		Use:   "set <name> [--audit-level <" + strings.Join(hivectl.AuditLevels, "|") + ">] [--shares <n>] [--backend <b>] [--model <m>] [--effort <e>] [--clear-ai-tool]",
		Short: "Change a saved hive's local settings (audit level, shares, AI tool)",
		Long: "Set what this machine's relay records locally for tasks from one hive. --audit-level is one of " +
			strings.Join(hivectl.AuditLevels, ", ") + " (default " + hivectl.DefaultAuditLevel + "); each level " +
			"includes the ones before it. The record stays on this machine (see `hivectl hives audit`); a running " +
			"relay applies the new level from its next task.\n\n" +
			"--backend, --model and --effort change the AI tool saved on the hive's own profile, which wins over what a caller " +
			"asks for when the hive's own relay starts. A new --backend must be one this machine has checked (see hivectl backends check); " +
			"the saved model and effort belong to the old backend and are dropped unless passed too. --clear-ai-tool removes all three, so the " +
			"relay uses what the caller asks for or the default. The registration, named relays, shares and repositories are kept; a running " +
			"relay keeps its settings until it restarts.\n\n" +
			"--shares is the hive's weight under `hivectl hives strategy shares` (1 to " + fmt.Sprint(hivectl.MaxHiveShares) +
			", default " + fmt.Sprint(hivectl.DefaultHiveShares) + "): a relay serving several hives takes tasks from them in proportion to their shares.",
		Example: "  hivectl hives set acme --audit-level commands\n  hivectl hives set acme --shares 3",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			toolChanged := flags.Changed("backend") || flags.Changed("model") || flags.Changed("effort")
			if !flags.Changed("audit-level") && !flags.Changed("shares") && !toolChanged && !clearTool {
				return errors.New("nothing to set: pass --audit-level, --shares, --backend, --model, --effort or --clear-ai-tool")
			}
			if clearTool && toolChanged {
				return errors.New("--clear-ai-tool cannot be combined with --backend, --model or --effort")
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
			if toolChanged || clearTool {
				current, _ := set.Find(args[0])
				if current == nil {
					return fmt.Errorf("%w: %q", hivectl.ErrProfileNotFound, args[0])
				}
				tool := hivectl.AITool{Backend: current.Backend, Model: current.Model, Effort: current.Effort}
				if clearTool {
					tool = hivectl.AITool{}
				}
				if flags.Changed("backend") {
					tool.Backend = strings.TrimSpace(backend)
					if tool.Backend != "" {
						if err := hivectl.RequireCheckedBackend(deps.store.CheckedBackends, tool.Backend); err != nil {
							return err
						}
					}
					if tool.Backend != current.Backend {
						tool.Model, tool.Effort = "", ""
					}
				}
				if flags.Changed("model") {
					tool.Model = strings.TrimSpace(model)
				}
				if flags.Changed("effort") {
					tool.Effort = strings.TrimSpace(effort)
				}
				if profile, err = set.SetAITool(args[0], tool); err != nil {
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
			env.noteData(map[string]any{"name": profile.Name, "audit_level": profile.EffectiveAuditLevel(), "shares": profile.EffectiveShares(), "backend": profile.Backend, "model": profile.Model, "effort": profile.Effort})
			if cmd.Flags().Changed("audit-level") {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Hive %s audit level set to %s (local only)\n", profile.Name, profile.EffectiveAuditLevel())
			}
			if cmd.Flags().Changed("shares") {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Hive %s shares set to %d\n", profile.Name, profile.EffectiveShares())
			}
			if toolChanged || clearTool {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Hive %s AI tool: backend %s, model %s, effort %s; applies when its relay restarts\n", profile.Name, dashIfEmpty(profile.Backend), dashIfEmpty(profile.Model), dashIfEmpty(profile.Effort))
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
	cmd.Flags().StringVar(&backend, "backend", "", "backend the hive's own relay launches with; must be a checked backend, \"\" clears it")
	cmd.Flags().StringVar(&model, "model", "", "model the hive's own relay launches with; \"\" clears it")
	cmd.Flags().StringVar(&effort, "effort", "", "reasoning effort: "+fmt.Sprint(hivectl.ReasoningEfforts)+"; \"\" clears it")
	cmd.Flags().BoolVar(&clearTool, "clear-ai-tool", false, "remove the saved backend, model and effort")
	return cmd
}
