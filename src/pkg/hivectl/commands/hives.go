package commands

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// `hivectl hives` — named profiles for the hives a contributor lends a CLI to
// (#8097).
//
// These subcommands are the only ones in hivectl that do not talk to a hive
// dashboard: they read and write the contributor's own credential files
// ($HOME/.config/hive/profiles.yml and the contributor.env it generates), and
// `hives add` talks to a CONTRIBUTOR HUB, which is a different endpoint on a
// different URL from --server. So they build their own store and HTTP client
// rather than going through commandEnv.client(), and --server/--token-env do
// not apply to them.
//
// The file format, the five mutations and the two hub calls all live in
// pkg/hivectl (profiles.go, profiles_ops.go, contribute.go), not here. This
// file is the CLI SURFACE over them: flags, prompts, output and the advice each
// failure comes with. The TUI's Hives pane (#8128) is a second surface over the
// same functions rather than a second implementation of any of it.

// hubRegistrar performs the registration half of `just contribute-setup`:
// POST <hub>/api/contribute/register with a GitHub username. Injected so tests
// never reach the network.
type hubRegistrar interface {
	Register(ctx context.Context, hubHTTPBase, githubUser string, client hivectl.RegistrationClient) (hubRegistration, error)
}

// hubReissuer performs the authenticated token rotation path:
// POST <hub>/api/contribute/reissue-token with a GitHub token.
type hubReissuer interface {
	Reissue(ctx context.Context, hubHTTPBase, githubToken string) (hubRegistration, error)
}

// hubRegistration is the hub's answer to a register call, as this package's
// seam sees it. It is hivectl.Registration under another name so the injected
// interface above does not force every test double to import the shared type.
type hubRegistration = hivectl.Registration

// hivesDeps are the seams `hivectl hives` is tested through.
type hivesDeps struct {
	store       *hivectl.ProfileStore
	registrar   hubRegistrar
	reissuer    hubReissuer
	githubUser  func(ctx context.Context) (string, error)
	githubToken func(ctx context.Context) (string, error)
	signalRelay func(ctx context.Context, store *hivectl.ProfileStore) (hivectl.RelaySwitchResult, error)
	now         func() time.Time
	// admission previews a hive's model rules for `hives add --relay`; nil
	// skips the preview (the relay still checks at launch).
	admission func(ctx context.Context, hub, token, backend, model, effort string) (hivectl.AdmissionCheck, error)
	// waiting fetches a hub's waiting list; nil uses hivectl.FetchWaiting.
	waiting func(ctx context.Context, hub, token string) (string, []hivectl.WaitingItem, error)
	// relayRunning reports whether a relay's instance is running; nil means
	// "not running" (tests without a relay).
	relayRunning func(ctx context.Context, instance *hivectl.ProfileStore) (bool, error)
}

func newHivesCommand(env *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "hives",
		Aliases: []string{"hive"},
		Short:   "Manage the named hives you lend a CLI to",
		Long: "Save the hives you contribute to as named profiles, see which one is active, " +
			"and switch, add, rename or remove one without hand-editing ~/.config/hive/contributor.env.\n\n" +
			"Profiles live in ~/.config/hive/profiles.yml (mode 0600). contributor.env is regenerated " +
			"from it, with the active hive first, so the contributor relay keeps reading exactly the " +
			"variables it always has. A relay that is already running picks up a switch on its next start.",
		Example: `  hivectl hives list
  hivectl hives add acme --hub wss://acme.hive.hivecommons.dev/contribute
  hivectl hives reissue acme
  hivectl hives preset adopt https://example.org/preset.yml
  hivectl hives preset refresh
  hivectl hives hub add commons --url https://hub.example.org
  hivectl hives hub adopt commons --follow current
  hivectl hives hub refresh commons
  hivectl hives use acme
  hivectl hives instance acme
  hivectl hives export acme --out acme.hive-profile
  hivectl hives import acme.hive-profile --name acme-laptop
  hivectl hives session acme --label review
  hivectl hives activity
  hivectl hives set acme --audit-level commands
  hivectl hives audit --since 24h
  hivectl hives stats acme
  hivectl hives optout acme
  hivectl hives waiting
  hivectl hives rename acme acme-prod
  hivectl hives remove acme`,
	}
	cmd.AddCommand(newHivesListCommand(env))
	cmd.AddCommand(newHivesRelayCommand(env))
	cmd.AddCommand(reportsResultWhen(env, newHivesReposCommand(env), changesRepoSelection))
	cmd.AddCommand(newHivesActivityCommand(env))
	cmd.AddCommand(newHivesAuditCommand(env))
	cmd.AddCommand(newHivesStatsCommand(env))
	cmd.AddCommand(reportsResult(env, newHivesOptOutCommand(env)))
	cmd.AddCommand(newHivesWaitingCommand(env))
	cmd.AddCommand(newHivesTreeCommand(env))
	cmd.AddCommand(newHivesPresetCommand(env))
	cmd.AddCommand(newHivesHubCommand(env))
	cmd.AddCommand(reportsResult(env, newHivesAddCommand(env)))
	cmd.AddCommand(reportsResult(env, newHivesReissueCommand(env)))
	cmd.AddCommand(reportsResult(env, newHivesUseCommand(env)))
	cmd.AddCommand(newHivesInstanceCommand(env))
	cmd.AddCommand(newHivesExportCommand(env))
	cmd.AddCommand(newHivesImportCommand(env))
	cmd.AddCommand(newHivesSessionCommand(env))
	cmd.AddCommand(reportsResult(env, newHivesMoveCommand(env)))
	cmd.AddCommand(reportsResult(env, newHivesStrategyCommand(env)))
	cmd.AddCommand(reportsResult(env, newHivesSetCommand(env)))
	cmd.AddCommand(reportsResult(env, newHivesEnabledCommand(env, false)))
	cmd.AddCommand(reportsResult(env, newHivesEnabledCommand(env, true)))
	cmd.AddCommand(newHivesWebCommand(env))
	cmd.AddCommand(reportsResult(env, newHivesRenameCommand(env)))
	cmd.AddCommand(reportsResult(env, newHivesRemoveCommand(env)))
	return cmd
}

// defaultHivesDeps wires the production implementations.
func defaultHivesDeps(timeout time.Duration) (*hivesDeps, error) {
	store, err := hivectl.DefaultProfileStore()
	if err != nil {
		return nil, err
	}
	return &hivesDeps{
		store:       store,
		registrar:   httpRegistrar{timeout: timeout},
		reissuer:    httpReissuer{timeout: timeout},
		githubUser:  hivectl.GitHubLogin,
		githubToken: hivectl.GitHubToken,
		signalRelay: hivectl.SignalRunningRelay,
		now:         time.Now,
		admission: func(ctx context.Context, hub, token, backend, model, effort string) (hivectl.AdmissionCheck, error) {
			return hivectl.CheckAdmission(ctx, hub, token, backend, model, effort, timeout)
		},
		relayRunning: relayInstanceRunning,
	}, nil
}

// relayInstanceRunning reads a relay's PID record, as contribute-status and
// the watch view do.
func relayInstanceRunning(ctx context.Context, instance *hivectl.ProfileStore) (bool, error) {
	r, err := hivectl.RunningContributor(ctx, instance)
	return r != nil, err
}

// hivesDepsFor lets tests substitute the whole dependency set for one command
// run. Production callers leave it nil.
var hivesDepsFor func(env *commandEnv) (*hivesDeps, error)

func (e *commandEnv) hivesDeps() (*hivesDeps, error) {
	if hivesDepsFor != nil {
		return hivesDepsFor(e)
	}
	return defaultHivesDeps(e.options.timeout)
}

// loadProfiles reads the profile set, migrating a legacy positional
// contributor.env on first use and telling the operator once that it did.
//
// allowEmpty is for `hives add`, which is the one command that is meaningful
// on a machine with nothing configured yet; every other one has nothing to act
// on and says so with setup guidance instead.
func loadProfiles(cmd *cobra.Command, deps *hivesDeps, allowEmpty bool) (*hivectl.ProfileSet, error) {
	set, migrated, err := deps.store.LoadOrMigrate()
	if errors.Is(err, hivectl.ErrNoProfiles) {
		if allowEmpty {
			return &hivectl.ProfileSet{Version: hivectl.ProfilesVersion}, nil
		}
		return nil, fmt.Errorf("no hives configured yet — run 'hivectl hives add <name> --hub <url>', or 'just contribute-setup <backend>' for the full first-time setup (looked in %s and %s)", deps.store.Path(), deps.store.EnvPath())
	}
	if err != nil {
		return nil, err
	}
	if migrated {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Migrated %d hive(s) from %s into %s. contributor.env is unchanged; it is regenerated from the profiles when you next add, remove, rename or switch a hive.\n",
			len(set.Profiles), deps.store.EnvPath(), deps.store.Path())
	}
	return set, nil
}

// commit saves the profiles and regenerates contributor.env from them. The
// ordering rule it depends on lives with the store (ProfileStore.Commit), so
// the TUI's pane cannot get it wrong differently.
//
// It commits against the revision the set was loaded at: if the TUI, the Web
// UI or another hivectl changed profiles.yml in the meantime, nothing is
// written and the operator is told to re-run against the current hives.
func commit(deps *hivesDeps, set *hivectl.ProfileSet) error {
	err := deps.store.CommitExpecting(set, set.Revision())
	if errors.Is(err, hivectl.ErrStaleRevision) {
		return fmt.Errorf("%w — another hivectl, TUI or Commons web session changed %s while this command ran; nothing was written, re-run it to apply the change to the current hives", err, deps.store.Path())
	}
	return err
}

// ── list ────────────────────────────────────────────────────────────────────

// hivesListRow is one hive profile in `hives list`. Backend, Model and Effort
// are the profile's own saved values, the ones ProjectProfile writes into the
// instance's contributor.env for the profile's relay launch. A value the
// profile does not save is left out of the output.
type hivesListRow struct {
	Scope         string `json:"scope" yaml:"scope"`
	ScopeStatus   string `json:"scope_status,omitempty" yaml:"scope_status,omitempty"`
	Disabled      bool   `json:"disabled" yaml:"disabled"`
	Name          string `json:"name" yaml:"name"`
	Hub           string `json:"hub" yaml:"hub"`
	ContributorID string `json:"contributor_id,omitempty" yaml:"contributor_id,omitempty"`
	Session       string `json:"session,omitempty" yaml:"session,omitempty"`
	Backend       string `json:"backend,omitempty" yaml:"backend,omitempty"`
	Model         string `json:"model,omitempty" yaml:"model,omitempty"`
	Effort        string `json:"effort,omitempty" yaml:"effort,omitempty"`
	Active        bool   `json:"active" yaml:"active"`
	AddedAt       string `json:"added_at,omitempty" yaml:"added_at,omitempty"`
	LastSeen      string `json:"last_seen,omitempty" yaml:"last_seen,omitempty"`
	Reachable     *bool  `json:"reachable,omitempty" yaml:"reachable,omitempty"`
	// Relays are the hive's extra named relays (#24315); the table prints
	// them below the hive rows.
	Relays []hivesListRelay `json:"relays" yaml:"relays"`
}

type hivesListRelay struct {
	Name    string `json:"name" yaml:"name"`
	Backend string `json:"backend" yaml:"backend"`
	Model   string `json:"model" yaml:"model"`
	Effort  string `json:"effort" yaml:"effort"`
	// ModelServer and Budget report a relay's local model server (URL and
	// whether a key variable is named) and budget kind (#25051 H19, H20).
	ModelServer *hivesRelayEditModelServer `json:"model_server,omitempty" yaml:"model_server,omitempty"`
	Budget      *hivesRelayEditBudget      `json:"budget,omitempty" yaml:"budget,omitempty"`
}

func newHivesListCommand(env *commandEnv) *cobra.Command {
	check := false
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List your hive profiles and show which one is active",
		Long: "Lists the hives in ~/.config/hive/profiles.yml in the order the relay will use them: " +
			"active first. Registration tokens are never printed, in any output format.\n\n" +
			"--check additionally asks each hub whether it is answering; it is off by default so the " +
			"list stays usable offline and never blocks on an unreachable hive.",
		Args: argsNone(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return env.runHivesList(cmd, check)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "probe each hub's /api/contribute/status and report whether it answered")
	return cmd
}

func (e *commandEnv) runHivesList(cmd *cobra.Command, check bool) error {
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
	active := set.ActiveProfile()
	observations, err := deps.store.LoadHubObservations()
	if err != nil {
		return err
	}
	rows := make([]hivesListRow, 0, len(set.Profiles))
	for _, p := range set.Ordered() {
		row := hivesListRow{
			Scope:         set.SelectionSummary(p.Name),
			Disabled:      p.Disabled,
			Name:          p.Name,
			Hub:           p.Hub,
			ContributorID: p.ContributorID,
			Session:       p.Session,
			Backend:       p.Backend,
			Model:         p.Model,
			Effort:        p.Effort,
			Active:        active != nil && strings.EqualFold(active.Name, p.Name),
			Relays:        make([]hivesListRelay, 0, len(p.Relays)),
		}
		for _, r := range p.Relays {
			listed := hivesListRelay{Name: r.Name, Backend: r.Backend, Model: r.Model, Effort: r.Effort}
			if !r.ModelServer.IsZero() {
				listed.ModelServer = &hivesRelayEditModelServer{URL: r.ModelServer.URL, KeyEnv: r.ModelServer.KeyEnv != ""}
			}
			if budget := r.Budget.WithModelServer(r.ModelServer); !budget.IsZero() {
				listed.Budget = &hivesRelayEditBudget{Kind: budget.EffectiveKind(), MonthlyCapUSD: budget.MonthlyCapUSD}
			}
			row.Relays = append(row.Relays, listed)
		}
		if !p.AddedAt.IsZero() {
			row.AddedAt = p.AddedAt.UTC().Format(time.RFC3339)
		}
		if seen, ok := observations[p.Hub]; ok {
			row.LastSeen = seen.LastSeen.UTC().Format(time.RFC3339)
			row.ScopeStatus = seen.Subscriptions[p.ContributorID]
		}
		if check {
			reachable := probeHub(cmd.Context(), p.Hub, e.options.timeout)
			row.Reachable = &reachable
		}
		rows = append(rows, row)
	}
	if e.options.output != "table" {
		return e.print(cmd, rows)
	}
	printHivesTable(cmd.OutOrStdout(), rows, check)
	printHivesRelays(cmd.OutOrStdout(), set)
	printCommonsStrategy(cmd.OutOrStdout(), set)
	return nil
}

// printHivesRelays lists each hive's extra relays (#24315), only when any exist.
func printHivesRelays(out io.Writer, set *hivectl.ProfileSet) {
	listed := false
	for _, p := range set.Ordered() {
		for _, r := range p.Relays {
			if !listed {
				_, _ = fmt.Fprintln(out, "\nRelays (start one with: just contribute-hive-instance <relay>):")
				listed = true
			}
			_, _ = fmt.Fprintf(out, "  %s on %s: %s, %s, effort %s\n", r.Name, p.Name, r.Backend, dashIfEmpty(r.Model), dashIfEmpty(r.Effort))
		}
	}
}

func printHivesTable(out io.Writer, rows []hivesListRow, check bool) {
	header := " \tNAME\tHUB\tCONTRIBUTOR ID\tSESSION\tADDED\tLAST SEEN\tSCOPE"
	if check {
		header += "\tREACHABLE"
	}
	var buf bytes.Buffer
	_, _ = fmt.Fprintln(&buf, header)
	for _, row := range rows {
		marker := " "
		if row.Active {
			marker = "*"
		}
		name := row.Name
		if row.Disabled {
			name += " (disabled)"
		}
		if row.ScopeStatus != "" {
			name += " (scope: " + row.ScopeStatus + ")"
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s", marker, name, row.Hub, dashIfEmpty(row.ContributorID), dashIfEmpty(row.Session), dashIfEmpty(row.AddedAt), dashIfEmpty(row.LastSeen)) + "\t" + row.Scope
		if check {
			state := "-"
			if row.Reachable != nil {
				state = "no"
				if *row.Reachable {
					state = "yes"
				}
			}
			line += "\t" + state
		}
		_, _ = fmt.Fprintln(&buf, line)
	}
	// printer's table renderer only understands maps and slices of maps, and
	// its string path compacts server-derived text into one line; the hive
	// list is a fixed set of columns laid out here from the local profile
	// store, so it is written as-is to keep its rows and tab stops.
	_, _ = fmt.Fprintln(out, strings.TrimRight(buf.String(), "\n"))
	_, _ = fmt.Fprintln(out, "\n* = active: the hub the relay solicits from first.")
}

func printCommonsStrategy(out io.Writer, set *hivectl.ProfileSet) {
	if set == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "The Commons strategy: %s\n", set.EffectiveCommonsStrategy())
}

func dashIfEmpty(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

// probeHub reports whether the hub answered its contributor status endpoint.
// The probe itself is hivectl.ProbeHub, shared with the TUI's Hives pane.
func probeHub(ctx context.Context, hub string, timeout time.Duration) bool {
	return hivectl.ProbeHub(ctx, hub, timeout)
}

// ── add ─────────────────────────────────────────────────────────────────────

type hivesAddOptions struct {
	hub           string
	githubUser    string
	session       string
	backend       string
	model         string
	effort        string
	quotaReserve  hivectl.QuotaReserve
	contributorID string
	tokenStdin    bool
	activate      bool
	relay         string
	clientName    string
	clientVersion string
}

// addRegistrationClientFlags registers --client-name / --client-version on a
// command that registers with a hub (hivecommons/hive#24544).
func addRegistrationClientFlags(cmd *cobra.Command, name, version *string) {
	cmd.Flags().StringVar(name, "client-name", "", "client this registration is made through, recorded by the hub (default: $"+hivectl.ClientNameEnv+", else hivectl)")
	cmd.Flags().StringVar(version, "client-version", "", "version of that client (default: $"+hivectl.ClientVersionEnv+")")
}

func newHivesAddCommand(env *commandEnv) *cobra.Command {
	opts := &hivesAddOptions{}
	cmd := &cobra.Command{
		Use:   "add <name> --hub <url>",
		Short: "Register with a hive and save it as a named profile",
		Long: "Runs the registration half of 'just contribute-setup' — POST <hub>/api/contribute/register — " +
			"and appends the result to your profiles. It does not touch gh auth or the backend CLI preflight; " +
			"use 'just contribute-setup' for a first-time machine.\n\n" +
			"If you are already registered with this hive on another machine, the hub will not hand the token " +
			"back (register is unauthenticated, so it must not). On a profile-store machine, use " +
			"'hivectl hives reissue <name> --hub <url>' to rotate and save the shared credential, or move the " +
			"credential from the holding machine with 'hivectl hives export' and 'hivectl hives import'. " +
			"'just contribute-move' is unsafe with profiles because it rewrites contributor.env behind profiles.yml. " +
			"Pass --token-stdin --contributor-id <id> only when you already have the credential in hand.",
		Example: `  hivectl hives add acme --hub wss://acme.hive.hivecommons.dev/contribute
  hivectl hives add acme-2 --hub wss://acme.hive.hivecommons.dev/contribute --session review
  printf '%s' "$TOKEN" | hivectl hives add acme --hub wss://acme.example/contribute --token-stdin --contributor-id contrib_123
  hivectl hives add acme --relay acme-opus --backend claude --model claude-opus-4-6 --effort high`,
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesAdd(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.hub, "hub", "", "contributor hub URL, e.g. wss://<hive>/contribute (required)")
	cmd.Flags().StringVar(&opts.githubUser, "github-user", "", "GitHub login to register as (default: the account 'gh' is signed in as)")
	cmd.Flags().StringVar(&opts.session, "session", "", "session label, so two profiles for one hive run as two sessions")
	cmd.Flags().StringVar(&opts.backend, "backend", "", "backend default recorded on the profile")
	cmd.Flags().StringVar(&opts.model, "model", "", "model default recorded on the profile")
	cmd.Flags().StringVar(&opts.effort, "effort", "", "reasoning-effort default recorded on the profile, or on the --relay (AGENT_REASONING_EFFORT; default: the backend's own)")
	cmd.Flags().StringVar(&opts.quotaReserve.MinRemainingPct, "quota-reserve", "", "minimum remaining quota percent (0–100) for this profile or relay")
	cmd.Flags().StringVar(&opts.quotaReserve.ShortMinRemainingPct, "quota-reserve-short", "", "minimum remaining quota percent for the short window")
	cmd.Flags().StringVar(&opts.quotaReserve.WeeklyMinRemainingPct, "quota-reserve-weekly", "", "minimum remaining quota percent for the weekly window")
	cmd.Flags().StringVar(&opts.contributorID, "contributor-id", "", "existing contributor id, with --token-stdin")
	cmd.Flags().BoolVar(&opts.tokenStdin, "token-stdin", false, "read an existing registration token from stdin instead of registering")
	cmd.Flags().BoolVar(&opts.activate, "activate", false, "make the new hive the active one")
	cmd.Flags().StringVar(&opts.relay, "relay", "", "add a named relay to the existing hive <name> instead of a new hive (needs --backend, and --model unless the backend is bob)")
	addRegistrationClientFlags(cmd, &opts.clientName, &opts.clientVersion)
	return cmd
}

func (e *commandEnv) runHivesAdd(cmd *cobra.Command, name string, opts *hivesAddOptions) error {
	if err := opts.quotaReserve.Validate(); err != nil {
		return &usageError{message: err.Error()}
	}
	if opts.relay != "" {
		return e.runHivesAddRelay(cmd, name, opts)
	}
	if err := validateHiveRegistration(name, opts); err != nil {
		return &usageError{message: err.Error()}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}

	set, err := loadProfiles(cmd, deps, true)
	if err != nil {
		return err
	}
	if existing, _ := set.Find(name); existing != nil {
		return &usageError{message: fmt.Sprintf("a hive profile named %q already exists (%s); pick another name, or 'hivectl hives remove %s' first", existing.Name, existing.Hub, existing.Name)}
	}

	profile, err := e.registerHive(cmd, deps, name, opts)
	if err != nil {
		return err
	}
	if err := set.Add(profile, opts.activate); err != nil {
		return err
	}
	if err := commit(deps, set); err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "✓ Added hive %q (%s)\n", profile.Name, profile.Hub)
	if profile.ContributorID != "" {
		_, _ = fmt.Fprintf(out, "  contributor id: %s\n", profile.ContributorID)
	}
	if strings.EqualFold(set.Active, profile.Name) {
		_, _ = fmt.Fprintln(out, "  active: yes — the relay will solicit from this hive first")
	}
	_, _ = fmt.Fprintf(out, "  saved to %s; %s regenerated\n", deps.store.Path(), deps.store.EnvPath())
	return reloadHivesAfterEdit(cmd, deps)
}

func validateHiveRegistration(name string, opts *hivesAddOptions) error {
	if err := hivectl.ValidateProfileName(name); err != nil {
		return err
	}
	hub := strings.TrimSpace(opts.hub)
	if hub == "" {
		return errors.New("--hub is required: the contributor hub URL of the hive, e.g. wss://<hive>/contribute")
	}
	if err := hivectl.ValidateHubURL(hub); err != nil {
		return err
	}
	if opts.contributorID != "" && !opts.tokenStdin {
		return errors.New("--contributor-id applies only with --token-stdin; without it the hub assigns the id")
	}
	return nil
}

// registerHive contains the registration half of `hives add`, without
// mutating profiles.yml. Hub adoption uses the same endpoint and response
// handling, so a registry entry cannot accidentally get a more permissive
// registration path than a directly supplied --hub URL.
func (e *commandEnv) registerHive(cmd *cobra.Command, deps *hivesDeps, name string, opts *hivesAddOptions) (hivectl.Profile, error) {
	if err := validateHiveRegistration(name, opts); err != nil {
		return hivectl.Profile{}, err
	}
	hub := strings.TrimSpace(opts.hub)
	profile := hivectl.Profile{
		Name:          name,
		Hub:           hub,
		Session:       strings.TrimSpace(opts.session),
		Backend:       strings.TrimSpace(opts.backend),
		Model:         strings.TrimSpace(opts.model),
		Effort:        strings.TrimSpace(opts.effort),
		QuotaReserve:  opts.quotaReserve,
		ContributorID: strings.TrimSpace(opts.contributorID),
		AddedAt:       deps.now().UTC().Truncate(time.Second),
	}

	if opts.tokenStdin {
		token, err := readTokenFrom(cmd.InOrStdin())
		if err != nil {
			return hivectl.Profile{}, err
		}
		profile.RegistrationToken = token
		return profile, nil
	}

	user := strings.TrimSpace(opts.githubUser)
	var err error
	if user == "" {
		user, err = deps.githubUser(cmd.Context())
		if err != nil {
			return hivectl.Profile{}, err
		}
	}
	base, err := hivectl.HubHTTPBase(hub)
	if err != nil {
		return hivectl.Profile{}, &usageError{message: err.Error()}
	}
	client := hivectl.ResolveRegistrationClient(opts.clientName, opts.clientVersion, hivectl.ClientHivectl)
	reg, err := deps.registrar.Register(cmd.Context(), base, user, client)
	if err != nil {
		return hivectl.Profile{}, err
	}
	if strings.TrimSpace(reg.RegistrationToken) == "" {
		return hivectl.Profile{}, alreadyRegisteredError(user, base, reg.Message, name, hub)
	}
	profile.RegistrationToken = strings.TrimSpace(reg.RegistrationToken)
	if profile.ContributorID == "" {
		profile.ContributorID = strings.TrimSpace(reg.ContributorID)
	}
	return profile, nil
}

// alreadyRegisteredError turns the hub's "already registered, no token for
// you" answer into the supported way forward, rather than a bare failure.
//
// The refusal is correct and must stay: /api/contribute/register is
// unauthenticated, so handing an existing contributor's token to whoever POSTs
// their username would be an account-takeover primitive (#4408).
func alreadyRegisteredError(user, base, message, name, hub string) error {
	if message == "" {
		message = "the hub returned no registration token"
	}
	return fmt.Errorf(`%s on %s: %s

register is unauthenticated, so the hub will never hand an existing contributor's
token to whoever asks. If you already hold that credential, add it directly:

    printf '%%s' "$TOKEN" | hivectl hives add %s --hub %s \
      --token-stdin --contributor-id <your-contributor-id>

The token and id are the HIVE_REGISTRATION_TOKEN / CONTRIBUTOR_ID entries for
this hub in ~/.config/hive/contributor.env on the machine already registered.
On a profile-store machine, rotate and save the shared contributor credential with:

    hivectl hives reissue %s --hub %s

Or move the existing credential from the holding machine with:

    hivectl hives export %s --out %s.hive-profile
    hivectl hives import %s.hive-profile --name %s

Do not use 'just contribute-move' with profiles.yml unless you have explicitly
chosen the legacy path: it rewrites contributor.env behind profiles.yml, and the
next profile-store command will regenerate contributor.env from profiles.yml.`,
		user, base, message, name, hub, name, hub, name, name, name, name)
}

// ── reissue ────────────────────────────────────────────────────────────────

type hivesReissueOptions struct {
	hub string
}

func newHivesReissueCommand(env *commandEnv) *cobra.Command {
	opts := &hivesReissueOptions{}
	cmd := &cobra.Command{
		Use:   "reissue <name> [--hub <url>]",
		Short: "Reissue a contributor registration token for a hive",
		Long: "Calls the hive hub's authenticated POST /api/contribute/reissue-token endpoint with your gh identity, " +
			"then saves the new registration token through profiles.yml and regenerates contributor.env. " +
			"The token is updated for local profiles that share the same contributor identity on that hive.\n\n" +
			"--hub is required when the profile does not already exist locally. If the profile exists and has a hub, " +
			"the saved hub is used by default.",
		Example: `  hivectl hives reissue acme
  hivectl hives reissue acme --hub wss://acme.hive.hivecommons.dev/contribute`,
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesReissue(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.hub, "hub", "", "contributor hub URL, e.g. wss://<hive>/contribute (default: saved profile hub)")
	return cmd
}

func (e *commandEnv) runHivesReissue(cmd *cobra.Command, name string, opts *hivesReissueOptions) error {
	if err := hivectl.ValidateProfileName(name); err != nil {
		return &usageError{message: err.Error()}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, true)
	if err != nil {
		return err
	}
	existing, index := set.Find(name)

	hub := strings.TrimSpace(opts.hub)
	if hub == "" && existing != nil {
		hub = existing.Hub
	}
	if hub == "" {
		return &usageError{message: "--hub is required when the named profile does not already exist locally"}
	}
	if err := hivectl.ValidateHubURL(hub); err != nil {
		return &usageError{message: err.Error()}
	}
	base, err := hivectl.HubHTTPBase(hub)
	if err != nil {
		return &usageError{message: err.Error()}
	}
	token, err := deps.githubToken(cmd.Context())
	if err != nil {
		return err
	}
	reg, err := deps.reissuer.Reissue(cmd.Context(), base, token)
	if errors.Is(err, hivectl.ErrContributorNotRegistered) {
		return fmt.Errorf("%w\n\nThis GitHub account is not registered on %s. Run 'hivectl hives add %s --hub %s' instead.", err, base, name, hub)
	}
	if err != nil {
		return err
	}

	contributorID := strings.TrimSpace(reg.ContributorID)
	newToken := strings.TrimSpace(reg.RegistrationToken)
	if newToken == "" {
		return fmt.Errorf("hub %s returned no registration token while reissuing", base)
	}

	profile := hivectl.Profile{Name: name, ContributorID: contributorID}
	hiveKey := reissueHiveKey(hub)
	if existing == nil {
		profile.AddedAt = deps.now().UTC().Truncate(time.Second)
	} else {
		profile = *existing
		if contributorID != "" || hiveKey != reissueHiveKey(existing.Hub) {
			profile.ContributorID = contributorID
		}
	}
	profile.Hub = hub
	profile.RegistrationToken = newToken

	if contributorID != "" {
		// A saved ID links an old token to the authenticated contributor.
		// A conflicting ID makes the token ambiguous for legacy aliases.
		tokenMatchesContributor := make(map[string]bool)
		for _, sibling := range set.Profiles {
			if sibling.ContributorID == "" || sibling.RegistrationToken == "" || hiveKey != reissueHiveKey(sibling.Hub) {
				continue
			}
			previousMatch, seen := tokenMatchesContributor[sibling.RegistrationToken]
			tokenMatchesContributor[sibling.RegistrationToken] = sibling.ContributorID == contributorID && (!seen || previousMatch)
		}

		for i := range set.Profiles {
			sibling := &set.Profiles[i]
			if i == index || hiveKey != reissueHiveKey(sibling.Hub) {
				continue
			}
			if sibling.ContributorID == contributorID || (sibling.ContributorID == "" && tokenMatchesContributor[sibling.RegistrationToken]) {
				sibling.RegistrationToken = newToken
				sibling.ContributorID = contributorID
			}
		}
	}
	if existing == nil {
		if err := set.Add(profile, false); err != nil {
			return err
		}
	} else {
		set.Profiles[index] = profile
	}
	if err := commit(deps, set); err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	if existing == nil {
		_, _ = fmt.Fprintf(out, "✓ Reissued token and added hive %q (%s)\n", profile.Name, profile.Hub)
	} else {
		_, _ = fmt.Fprintf(out, "✓ Reissued token for hive %q (%s)\n", profile.Name, profile.Hub)
	}
	if profile.ContributorID != "" {
		_, _ = fmt.Fprintf(out, "  contributor id: %s\n", profile.ContributorID)
	}
	_, _ = fmt.Fprintf(out, "  saved to %s; %s regenerated\n", deps.store.Path(), deps.store.EnvPath())
	if active := set.ActiveProfile(); active != nil &&
		active.RegistrationToken != "" && active.RegistrationToken != newToken &&
		(contributorID == "" || active.ContributorID == "") && reissueHiveKey(active.Hub) == hiveKey {
		e.warn(cmd, "warning: cannot verify whether the active profile %q shares the rotated credential. "+
			"To switch to the refreshed profile, run 'hivectl hives use -- %s' while the relay is stopped.", active.Name, profile.Name)
		if profile.Disabled {
			e.warn(cmd, "The refreshed profile is disabled. To let it accept work, run 'hivectl hives enable -- %s'.", profile.Name)
		}
	}
	_, _ = fmt.Fprintln(out, "  restart the relay ('just contribute-stop' then 'just contribute-hive') to load the active profile's credential and session settings")
	return nil
}

// A host can serve separate reissue endpoints under different path prefixes.
func reissueHiveKey(hub string) string {
	base, _ := hivectl.HubHTTPBase(hub)
	endpoint, err := url.Parse(base)
	if err != nil {
		return base
	}
	if origin, err := hivectl.NormalizeHiveID(hub); err == nil {
		return origin + endpoint.EscapedPath()
	}
	// Internal hostnames can be valid hub URLs without meeting NormalizeHiveID's DNS rules.
	port := endpoint.Port()
	if endpoint.Scheme == "http" && port == "80" || endpoint.Scheme == "https" && port == "443" {
		endpoint.Host = strings.TrimSuffix(endpoint.Host, ":"+port)
		return endpoint.String()
	}
	return base
}

func readTokenFrom(in io.Reader) (string, error) {
	if in == nil {
		return "", &usageError{message: "--token-stdin was given but there is no stdin to read"}
	}
	data, err := io.ReadAll(io.LimitReader(in, 64*1024))
	if err != nil {
		return "", fmt.Errorf("read registration token from stdin: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", &usageError{message: "--token-stdin was given but stdin was empty"}
	}
	return token, nil
}

func readPassphrase(in io.Reader, promptOut io.Writer, fromStdin bool) ([]byte, error) {
	if promptOut != nil {
		_, _ = fmt.Fprint(promptOut, "Profile bundle passphrase: ")
	}
	if !fromStdin && in == nil {
		return nil, &usageError{message: "no input available for the profile bundle passphrase; pass --passphrase-stdin to read it from stdin"}
	}
	line, err := bufio.NewReader(io.LimitReader(in, 64*1024)).ReadString('\n')
	if err != nil {
		if !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read profile bundle passphrase: %w", err)
		}
	}
	pass := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(pass) == "" {
		return nil, &usageError{message: "profile bundle passphrase must not be empty"}
	}
	return []byte(pass), nil
}

// ── use ─────────────────────────────────────────────────────────────────────

func newHivesUseCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "use <name>",
		Aliases: []string{"switch"},
		Short:   "Make a hive the active one",
		Long: "Marks the named hive active and regenerates contributor.env with it first in the hub list. " +
			"If a contributor relay is already running, hivectl asks it to reload the projection with SIGUSR1 " +
			"(or docker/podman kill --signal USR1 for container mode) so the switch takes effect without a restart. " +
			"Any task already in flight finishes on the hub that assigned it; the next solicitation goes to the new active hive.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesUse(cmd, args[0])
		},
	}
}

func (e *commandEnv) runHivesUse(cmd *cobra.Command, name string) error {
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	target, already, err := set.Use(name)
	if err != nil {
		return unknownHiveError(name, set)
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	switchResult, err := signalHivesRelay(cmd, deps)
	if err != nil {
		return err
	}
	e.noteChanged(!already)
	out := cmd.OutOrStdout()
	if already {
		_, _ = fmt.Fprintf(out, "✓ %q was already active (%s)\n", target.Name, target.Hub)
	} else {
		_, _ = fmt.Fprintf(out, "✓ Active hive is now %q (%s)\n", target.Name, target.Hub)
	}
	_, _ = fmt.Fprintf(out, "  %s regenerated with %q first\n", deps.store.EnvPath(), target.Name)
	if switchResult.Running {
		_, _ = fmt.Fprintf(out, "  running relay signaled (%s); in-flight work finishes on its original hive, then the relay solicits from %q\n", switchResult.Target, target.Name)
	} else {
		_, _ = fmt.Fprintln(out, "  no running relay found; the next relay start will solicit from this hive first")
	}
	return nil
}

// runHivesAddRelay adds a relay to an already registered hive (#24315). It
// reuses the hive's registration, so it never calls the hub's register.
func (e *commandEnv) runHivesAddRelay(cmd *cobra.Command, hive string, opts *hivesAddOptions) error {
	if opts.hub != "" || opts.tokenStdin || opts.contributorID != "" || opts.session != "" || opts.githubUser != "" || opts.activate {
		return &usageError{message: "--relay adds a relay to an existing hive: --hub, --token-stdin, --contributor-id, --session, --github-user and --activate do not apply"}
	}
	relay := hivectl.Relay{
		Name:         opts.relay,
		Backend:      strings.TrimSpace(opts.backend),
		Model:        strings.TrimSpace(opts.model),
		Effort:       strings.TrimSpace(opts.effort),
		QuotaReserve: opts.quotaReserve,
	}
	if err := hivectl.ValidateRelay(relay); err != nil {
		return &usageError{message: err.Error()}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	if err := hivectl.RequireCheckedBackend(deps.store.CheckedBackends, relay.Backend); err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	profile, _ := set.Find(hive)
	if profile == nil {
		return unknownHiveError(hive, set)
	}
	note, err := hivectl.CheckRelayAdmission(cmd.Context(), profile, relay, deps.admission)
	if err != nil {
		return err
	}
	if note != "" {
		e.warn(cmd, "Note: %s", note)
	}
	if err := set.AddRelay(profile.Name, relay); err != nil {
		return &usageError{message: err.Error()}
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Added relay %q to hive %q (%s, %s, effort %s)\n  start it: just contribute-hive-instance %s\n",
		relay.Name, profile.Name, relay.Backend, dashIfEmpty(relay.Model), dashIfEmpty(relay.Effort), relay.Name)
	return nil
}

// ── instance ────────────────────────────────────────────────────────────────

func newHivesInstanceCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "instance <name>",
		Short: "Project a hive profile or named relay into an isolated config",
		Long: "Create or refresh ~/.config/hive/instances/<name, lowercased> with the hive's " +
			"credentials and the selected profile's or relay's model settings. " +
			"Run 'just contribute-hive-instance <name>' to project and launch the instance.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			deps, err := env.hivesDeps()
			if err != nil {
				return err
			}
			dir, err := deps.store.ProjectProfile(args[0])
			if err != nil {
				return err
			}
			if notice := hivectl.NewProfileStore(dir).LiteLLMEndpointNotice(); notice != "" {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), notice)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", dir)
			return err
		},
	}
}

func signalHivesRelay(cmd *cobra.Command, deps *hivesDeps) (hivectl.RelaySwitchResult, error) {
	if deps.signalRelay == nil {
		return hivectl.RelaySwitchResult{}, nil
	}
	return deps.signalRelay(cmd.Context(), deps.store)
}

// ── export/import/session ──────────────────────────────────────────────────

type hivesExportOptions struct {
	outFile         string
	passphraseStdin bool
}

func newHivesExportCommand(env *commandEnv) *cobra.Command {
	opts := &hivesExportOptions{}
	cmd := &cobra.Command{
		Use:   "export <name>",
		Short: "Export one hive profile as a passphrase-encrypted bundle",
		Long: "Writes one named profile as an AES-256-GCM encrypted bundle. The registration token is never printed in plaintext; " +
			"the bundle can be imported on another machine with 'hivectl hives import'.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesExport(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.outFile, "out", "", "write the encrypted bundle to a file instead of stdout")
	cmd.Flags().BoolVar(&opts.passphraseStdin, "passphrase-stdin", false, "read the bundle passphrase from stdin")
	return cmd
}

func (e *commandEnv) runHivesExport(cmd *cobra.Command, name string, opts *hivesExportOptions) error {
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	profile, _ := set.Find(name)
	if profile == nil {
		return unknownHiveError(name, set)
	}
	pass, err := readPassphrase(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.passphraseStdin)
	if err != nil {
		return err
	}
	bundle, err := hivectl.EncryptProfileBundle(*profile, pass)
	if err != nil {
		return err
	}
	if opts.outFile != "" {
		if err := os.WriteFile(opts.outFile, bundle, 0o600); err != nil {
			return fmt.Errorf("write encrypted hive profile bundle %s: %w", opts.outFile, err)
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Exported hive %q to %s (encrypted; token not printed)\n", profile.Name, opts.outFile)
		return nil
	}
	_, err = cmd.OutOrStdout().Write(bundle)
	return err
}

type hivesImportOptions struct {
	name            string
	activate        bool
	passphraseStdin bool
}

func newHivesImportCommand(env *commandEnv) *cobra.Command {
	opts := &hivesImportOptions{}
	cmd := &cobra.Command{
		Use:   "import <bundle-file>",
		Short: "Import a passphrase-encrypted hive profile bundle",
		Args:  argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesImport(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.name, "name", "", "save the imported profile under this name")
	cmd.Flags().BoolVar(&opts.activate, "activate", false, "make the imported hive active")
	cmd.Flags().BoolVar(&opts.passphraseStdin, "passphrase-stdin", false, "read the bundle passphrase from stdin")
	return cmd
}

func (e *commandEnv) runHivesImport(cmd *cobra.Command, bundleFile string, opts *hivesImportOptions) error {
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, true)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(bundleFile)
	if err != nil {
		return fmt.Errorf("read encrypted hive profile bundle %s: %w", bundleFile, err)
	}
	pass, err := readPassphrase(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.passphraseStdin)
	if err != nil {
		return err
	}
	profile, err := hivectl.DecryptProfileBundle(data, pass)
	if err != nil {
		return err
	}
	if opts.name != "" {
		if err := hivectl.ValidateProfileName(opts.name); err != nil {
			return &usageError{message: err.Error()}
		}
		profile.Name = opts.name
	}
	if existing, _ := set.Find(profile.Name); existing != nil {
		return &usageError{message: fmt.Sprintf("a hive profile named %q already exists (%s); pass --name to import it under a different name", existing.Name, existing.Hub)}
	}
	if err := set.Add(profile, opts.activate); err != nil {
		if errors.Is(err, hivectl.ErrProfileExists) {
			return &usageError{message: err.Error()}
		}
		return err
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Imported hive %q (%s)\n", profile.Name, profile.Hub)
	return nil
}

type hivesSessionOptions struct {
	label    string
	name     string
	backend  string
	model    string
	effort   string
	activate bool
}

func newHivesSessionCommand(env *commandEnv) *cobra.Command {
	opts := &hivesSessionOptions{}
	cmd := &cobra.Command{
		Use:   "session <name> --label <label>",
		Short: "Create a second named session profile for one hive",
		Long: "Copies an existing profile under a new name and sets its HIVE_SESSION label. " +
			"Two profiles for one hub with different session labels run as separate hub sessions.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesSession(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.label, "label", "", "session label to project as HIVE_SESSION (required)")
	cmd.Flags().StringVar(&opts.name, "name", "", "name for the copied profile (default: <name>-<label>)")
	cmd.Flags().StringVar(&opts.backend, "backend", "", "override the copied profile's backend (default: the source profile's)")
	cmd.Flags().StringVar(&opts.model, "model", "", "override the copied profile's model (default: the source profile's)")
	cmd.Flags().StringVar(&opts.effort, "effort", "", "override the copied profile's reasoning effort (default: the source profile's)")
	cmd.Flags().BoolVar(&opts.activate, "activate", false, "make the session profile active")
	return cmd
}

func (e *commandEnv) runHivesSession(cmd *cobra.Command, sourceName string, opts *hivesSessionOptions) error {
	label := strings.TrimSpace(opts.label)
	if label == "" {
		return &usageError{message: "--label is required"}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	source, _ := set.Find(sourceName)
	if source == nil {
		return unknownHiveError(sourceName, set)
	}
	name := strings.TrimSpace(opts.name)
	if name == "" {
		name = source.Name + "-" + label
	}
	if err := hivectl.ValidateProfileName(name); err != nil {
		return &usageError{message: err.Error()}
	}
	if existing, _ := set.Find(name); existing != nil {
		return &usageError{message: fmt.Sprintf("a hive profile named %q already exists (%s)", existing.Name, existing.Hub)}
	}
	copy := *source
	copy.Relays = nil
	copy.Name = name
	copy.Session = label
	if v := strings.TrimSpace(opts.backend); v != "" {
		copy.Backend = v
	}
	if v := strings.TrimSpace(opts.model); v != "" {
		copy.Model = v
	}
	if v := strings.TrimSpace(opts.effort); v != "" {
		copy.Effort = v
	}
	copy.AddedAt = deps.now().UTC().Truncate(time.Second)
	if err := set.Add(copy, opts.activate); err != nil {
		if errors.Is(err, hivectl.ErrProfileExists) {
			return &usageError{message: err.Error()}
		}
		return err
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Created hive session %q for %s with label %q\n", copy.Name, copy.Hub, copy.Session)
	return nil
}

// ── rank/strategy ──────────────────────────────────────────────────────────

func newHivesMoveCommand(env *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "move <name> up|down",
		Short: "Move a hive up or down in The Commons contribution rank",
		Long:  "Changes the rank order written to profiles.yml and contributor.env. The relay only applies the new order between tasks; in-flight work stays on the hive that assigned it.",
		Args:  argsExact(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesMove(cmd, args[0], args[1])
		},
	}
	return cmd
}

func (e *commandEnv) runHivesMove(cmd *cobra.Command, name, direction string) error {
	delta := 0
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "up":
		delta = -1
	case "down":
		delta = 1
	default:
		return &usageError{message: "direction must be up or down"}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	profile, moved, err := set.Move(name, delta)
	if err != nil {
		return unknownHiveError(name, set)
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	switchResult, err := signalHivesRelay(cmd, deps)
	if err != nil {
		return err
	}
	if !moved {
		e.noteChanged(false)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ %q is already at that edge of The Commons rank (%s)\n", profile.Name, profile.Hub)
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Moved %q %s in The Commons rank (%s)\n", profile.Name, direction, profile.Hub)
	if switchResult.Running {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  running relay signaled (%s); in-flight work finishes on its original hive\n", switchResult.Target)
	} else {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "  no running relay found; the next relay start will use this rank order")
	}
	return nil
}

func newHivesStrategyCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "strategy [ranked|spread|neediest|shares]",
		Short: "Show or set The Commons routing strategy",
		Long:  "Controls how the long-running contributor relay chooses the next hive between tasks: ranked (strict rank with fall-through), spread (rotation weighted by rank), neediest (prefer the hive reporting the most offerable work), or shares (rotation weighted by each hive's share number, see `hivectl hives set --shares`).",
		Args:  argsMax(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			strategy := ""
			if len(args) > 0 {
				strategy = args[0]
			}
			return env.runHivesStrategy(cmd, strategy)
		},
	}
}

func (e *commandEnv) runHivesStrategy(cmd *cobra.Command, strategy string) error {
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	if strings.TrimSpace(strategy) == "" {
		e.noteChanged(false)
		e.noteData(map[string]string{"strategy": set.EffectiveCommonsStrategy()})
		printCommonsStrategy(cmd.OutOrStdout(), set)
		return nil
	}
	if err := set.SetCommonsStrategy(strategy); err != nil {
		return &usageError{message: err.Error()}
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	switchResult, err := signalHivesRelay(cmd, deps)
	if err != nil {
		return err
	}
	e.noteData(map[string]string{"strategy": set.EffectiveCommonsStrategy()})
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ The Commons strategy is now %s\n", set.EffectiveCommonsStrategy())
	if switchResult.Running {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  running relay signaled (%s); in-flight work finishes on its original hive\n", switchResult.Target)
	} else {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "  no running relay found; the next relay start will use this strategy")
	}
	return nil
}

func newHivesEnabledCommand(env *commandEnv, disabled bool) *cobra.Command {
	verb := "enable"
	if disabled {
		verb = "disable"
	}
	return &cobra.Command{
		Use:   verb + " <name>",
		Short: verb + " new work for a saved hive without changing its credentials",
		Args:  argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			deps, err := env.hivesDeps()
			if err != nil {
				return err
			}
			set, err := loadProfiles(cmd, deps, false)
			if err != nil {
				return err
			}
			if err := set.SetDisabled(args[0], disabled); err != nil {
				return err
			}
			if err := commit(deps, set); err != nil {
				return err
			}
			result, err := signalHivesRelay(cmd, deps)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Hive %s %sd; credentials retained\n", args[0], verb)
			if result.Running {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "  running relay signaled; in-flight work finishes on its original hive")
			} else {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "  no running relay found; applies on next start")
			}
			return nil
		},
	}
}

// ── rename ──────────────────────────────────────────────────────────────────

func newHivesRenameCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <old> <new>",
		Short: "Rename a hive profile",
		Args:  argsExact(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesRename(cmd, args[0], args[1])
		},
	}
}

func (e *commandEnv) runHivesRename(cmd *cobra.Command, oldName, newName string) error {
	if err := hivectl.ValidateProfileName(newName); err != nil {
		return &usageError{message: err.Error()}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	if existing, _ := set.Find(oldName); existing == nil {
		return unknownHiveError(oldName, set)
	}
	target, err := set.Rename(oldName, newName)
	if err != nil {
		if clash, _ := set.Find(newName); errors.Is(err, hivectl.ErrProfileExists) && clash != nil {
			return &usageError{message: fmt.Sprintf("a hive profile named %q already exists (%s)", clash.Name, clash.Hub)}
		}
		return &usageError{message: err.Error()}
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Renamed hive %q to %q (%s)\n", oldName, newName, target.Hub)
	return nil
}

// ── remove ──────────────────────────────────────────────────────────────────

func newHivesRemoveCommand(env *commandEnv) *cobra.Command {
	yes := false
	cmd := &cobra.Command{
		Use:     "remove <name>",
		Aliases: []string{"rm"},
		Short:   "Forget a hive profile and its registration token",
		Long: "Removes the profile from profiles.yml and regenerates contributor.env without it.\n\n" +
			"This discards a live registration token that the hub will never reprint: re-adding the hive " +
			"means registering again, or moving the identity with 'just contribute-move'. The previous " +
			"contributor.env is kept at contributor.env.bak. Confirmation is required unless --yes is given.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runHivesRemove(cmd, args[0], yes)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the confirmation prompt")
	return cmd
}

func (e *commandEnv) runHivesRemove(cmd *cobra.Command, name string, yes bool) error {
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return err
	}
	target, _ := set.Find(name)
	if target == nil {
		if _, relay := set.FindRelay(name); relay != nil {
			return e.runHivesRemoveRelay(cmd, deps, set, relay.Name, yes)
		}
		return unknownHiveError(name, set)
	}
	resolved := target.Name
	hub := target.Hub
	if !yes {
		// The prompt comes BEFORE the mutation, so declining leaves the set
		// exactly as it was loaded and nothing is written.
		confirmed, err := confirmRemoval(cmd, resolved, hub)
		if err != nil {
			return err
		}
		if !confirmed {
			e.noteChanged(false)
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Left %q in place.\n", resolved)
			return nil
		}
	}
	_, wasActive, err := set.Remove(resolved)
	if err != nil {
		return unknownHiveError(name, set)
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "✓ Removed hive %q (%s)\n", resolved, hub)
	_, _ = fmt.Fprintf(out, "  previous credentials kept at %s.bak\n", deps.store.EnvPath())
	switch {
	case len(set.Profiles) == 0:
		_, _ = fmt.Fprintln(out, "  no hives left — the relay has nothing to solicit from until you add one")
	case wasActive:
		_, _ = fmt.Fprintf(out, "  active hive is now %q\n", set.Active)
	}
	return reloadHivesAfterEdit(cmd, deps)
}

// runHivesRemoveRelay forgets a stopped relay and the credential copies in
// its instance directory. Its hive and registration are untouched.
func (e *commandEnv) runHivesRemoveRelay(cmd *cobra.Command, deps *hivesDeps, set *hivectl.ProfileSet, name string, yes bool) error {
	// Copies are found through the saved relay, so once it is removed hivectl
	// could not stop them by name any more.
	copies, err := deps.store.RelayCopyNumbers(set, name)
	if err != nil {
		return err
	}
	instances := []string{name}
	for _, n := range copies {
		instances = append(instances, hivectl.RelayCopyName(name, n))
	}
	if deps.relayRunning != nil {
		for _, instance := range instances {
			running, err := deps.relayRunning(cmd.Context(), deps.store.InstanceStore(instance))
			if err != nil {
				return err
			}
			if running {
				return fmt.Errorf("relay %q is running; stop it first with 'just contribute-stop %s'", instance, instance)
			}
		}
	}
	if !yes {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Remove relay %q?\nType the relay name to confirm: ", name)
		line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read confirmation: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(line), name) {
			e.noteChanged(false)
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Left %q in place.\n", name)
			return nil
		}
	}
	removed, hive, err := set.RemoveRelay(name)
	if err != nil {
		return err
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	for _, instance := range instances {
		if err := deps.store.ForgetInstanceCredentials(instance); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Removed relay %q from hive %q; logs stay in %s\n", removed.Name, hive, deps.store.InstanceDir(removed.Name))
	return nil
}

func confirmRemoval(cmd *cobra.Command, name, hub string) (bool, error) {
	_, _ = fmt.Fprintf(cmd.OutOrStdout(),
		"Remove hive %q (%s)?\nThis discards its registration token, which the hub cannot reprint.\nType the hive name to confirm: ", name, hub)
	reader := bufio.NewReader(cmd.InOrStdin())
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	return strings.EqualFold(strings.TrimSpace(line), name), nil
}

// ── shared helpers ──────────────────────────────────────────────────────────

func unknownHiveError(name string, set *hivectl.ProfileSet) error {
	known := make([]string, 0, len(set.Profiles))
	for _, p := range set.Profiles {
		known = append(known, p.Name)
	}
	if len(known) == 0 {
		return fmt.Errorf("%w: %q (no hives are configured)", hivectl.ErrProfileNotFound, name)
	}
	return fmt.Errorf("%w: %q (configured: %s)", hivectl.ErrProfileNotFound, name, strings.Join(known, ", "))
}

// httpRegistrar is the production hubRegistrar: the timeout this command run
// was given, bound to the shared registration call.
type httpRegistrar struct {
	timeout time.Duration
}

func (r httpRegistrar) Register(ctx context.Context, base, githubUser string, client hivectl.RegistrationClient) (hubRegistration, error) {
	return hivectl.Register(ctx, base, githubUser, client, r.timeout)
}

// httpReissuer is the production hubReissuer: the timeout this command run
// was given, bound to the shared authenticated reissue call.
type httpReissuer struct {
	timeout time.Duration
}

func (r httpReissuer) Reissue(ctx context.Context, base, githubToken string) (hubRegistration, error) {
	return hivectl.Reissue(ctx, base, githubToken, r.timeout)
}
