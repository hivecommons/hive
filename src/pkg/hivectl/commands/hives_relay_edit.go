package commands

import (
	"errors"
	"fmt"
	"net"
	"strings"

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
	// Budget is the relay's declared budget kind and cap (#25051 H20).
	Budget      *hivesRelayEditBudget      `json:"budget,omitempty" yaml:"budget,omitempty"`
	ModelServer *hivesRelayEditModelServer `json:"model_server,omitempty" yaml:"model_server,omitempty"`
}

// hivesRelayEditModelServer reports the URL and whether a key variable is
// named; the variable's name and any key value are not printed.
type hivesRelayEditModelServer struct {
	URL    string `json:"url" yaml:"url"`
	KeyEnv bool   `json:"key_env" yaml:"key_env"`
}

type hivesRelayEditBudget struct {
	Kind          string  `json:"kind" yaml:"kind"`
	MonthlyCapUSD float64 `json:"monthly_cap_usd,omitempty" yaml:"monthly_cap_usd,omitempty"`
}

func newHivesRelayEditCommand(env *commandEnv) *cobra.Command {
	var model, effort, backend, budgetKind, modelServer, modelServerKeyEnv string
	var monthlyCap float64
	cmd := &cobra.Command{
		Use:   "edit <relay> [--backend <backend>] [--model <model>] [--effort <effort>] [--budget-kind <kind>] [--monthly-cap <usd>] [--model-server <url>] [--model-server-key-env <name>]",
		Short: "Change a saved relay's backend, model or reasoning effort (#24846 H11, H24)",
		Long: "Changes the backend, model or reasoning effort a saved relay launches with, in profiles.yml. " +
			"A new --backend must be one this machine has checked (see hivectl backends check). The quota reserve, name and instance directory are kept. A relay that is already " +
			"running keeps its settings until it is restarted. --effort \"\" returns to the backend's default. " +
			"--budget-kind declares what the relay's work costs: subscription (the default; the quota guard measures it), pay_per_use or local; " +
			"pay_per_use and local relays are not held by quota_unmeasurable. --monthly-cap sets a calendar-month cap in dollars for a pay_per_use relay " +
			"(0 removes it); new tasks are held as budget_hold once the estimated spend reaches it. The declaration stays on this machine (#25051 H20). " +
			"--model-server <url> points the relay at a model server on this machine or a private network (Ollama, llama.cpp, vLLM, LM Studio): a public host is refused, " +
			"a loopback host is reached from the container through the runtime's host alias, and the relay's budget kind is local unless it declares another. " +
			"--model-server-key-env names the variable holding its API key (never the key). --model-server \"\" removes it. Needs backend claude, codex or opencode (#25051 H19).",
		Example: "  hivectl hives relay edit acme-opus --model claude-opus-4-6 --effort high -o json",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("model") && !cmd.Flags().Changed("effort") && !cmd.Flags().Changed("backend") &&
				!cmd.Flags().Changed("budget-kind") && !cmd.Flags().Changed("monthly-cap") &&
				!cmd.Flags().Changed("model-server") && !cmd.Flags().Changed("model-server-key-env") {
				return errors.New("nothing to edit: pass --backend, --model, --effort, --budget-kind, --monthly-cap, --model-server or --model-server-key-env")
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
			if cmd.Flags().Changed("backend") {
				next.Backend = strings.TrimSpace(backend)
				if err := hivectl.RequireCheckedBackend(deps.store.CheckedBackends, next.Backend); err != nil {
					return err
				}
			}
			if next.Backend != relay.Backend && hivectl.BackendPicksModel(next.Backend) {
				next.Model = "" // the previous backend's; --model below still sets one
			}
			if cmd.Flags().Changed("model") {
				next.Model = model
			}
			if cmd.Flags().Changed("effort") {
				next.Effort = effort
			}
			if cmd.Flags().Changed("budget-kind") {
				next.Budget.Kind = strings.ReplaceAll(strings.TrimSpace(budgetKind), "-", "_")
				if next.Budget.Kind != hivectl.BudgetKindPayPerUse {
					next.Budget.MonthlyCapUSD = 0
				}
			}
			if cmd.Flags().Changed("monthly-cap") {
				next.Budget.MonthlyCapUSD = monthlyCap
			}
			if cmd.Flags().Changed("model-server") {
				next.ModelServer = hivectl.ModelServer{URL: strings.TrimSpace(modelServer), KeyEnv: next.ModelServer.KeyEnv, Unknown: next.ModelServer.Unknown}
				if next.ModelServer.URL == "" {
					next.ModelServer.KeyEnv = ""
				}
			}
			if cmd.Flags().Changed("model-server-key-env") {
				next.ModelServer.KeyEnv = strings.TrimSpace(modelServerKeyEnv)
			}
			if !next.ModelServer.IsZero() {
				if err := next.ModelServer.Validate(net.LookupIP); err != nil {
					return err
				}
				if err := hivectl.RequireModelServerBackend(next.Backend); err != nil {
					return err
				}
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
			data := hivesRelayEdit{Name: updated.Name, Hive: hive, Backend: updated.Backend, Model: updated.Model, Effort: updated.Effort}
			if budget := updated.Budget.WithModelServer(updated.ModelServer); !budget.IsZero() {
				data.Budget = &hivesRelayEditBudget{Kind: budget.EffectiveKind(), MonthlyCapUSD: budget.MonthlyCapUSD}
			}
			if !updated.ModelServer.IsZero() {
				data.ModelServer = &hivesRelayEditModelServer{URL: updated.ModelServer.URL, KeyEnv: updated.ModelServer.KeyEnv != ""}
			}
			env.noteData(data)
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Relay %s on %s: backend %s, model %s, effort %s; applies when the relay restarts\n", updated.Name, hive, updated.Backend, dashIfEmpty(updated.Model), dashIfEmpty(updated.Effort))
			return nil
		},
	}
	cmd.Flags().StringVar(&backend, "backend", "", "backend the relay launches with; must be a checked backend")
	cmd.Flags().StringVar(&model, "model", "", "model the relay launches with")
	cmd.Flags().StringVar(&effort, "effort", "", "reasoning effort: "+fmt.Sprint(hivectl.ReasoningEfforts)+", or empty for the backend's default")
	cmd.Flags().StringVar(&budgetKind, "budget-kind", "", "what the relay's work costs: "+strings.Join(hivectl.BudgetKinds, ", "))
	cmd.Flags().StringVar(&modelServer, "model-server", "", "model server URL on this machine or a private network; \"\" removes it")
	cmd.Flags().StringVar(&modelServerKeyEnv, "model-server-key-env", "", "name of the environment variable holding the model server's API key")
	cmd.Flags().Float64Var(&monthlyCap, "monthly-cap", 0, "monthly spend cap in dollars for a pay_per_use relay; 0 removes it")
	return cmd
}
