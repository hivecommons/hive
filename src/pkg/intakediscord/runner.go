package intakediscord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/issueintake"
)

const (
	// DefaultCheckInterval is how often the runner re-reads the settings,
	// so a Settings change or a new token applies without a restart.
	DefaultCheckInterval = 30 * time.Second
)

// Client is the REST surface the runner needs; the handler's calls plus
// nothing else. *discord.Bot implements it.
type Client = Discord

// RunnerOptions configure a Runner. Every func has a production default.
type RunnerOptions struct {
	// Settings returns the resolved intake.discord block.
	Settings func() config.IntakeDiscordSettings
	// Filer returns the live GitHub writer, nil while none exists.
	Filer      func() issueintake.Filer
	LoadToken  func(ctx context.Context, path string) (string, error)
	OpenLedger func(path string) (*issueintake.Ledger, error)
	NewClient  func(token string) Client
	// Connect runs the gateway until ctx ends (discord.RunGateway).
	Connect  func(ctx context.Context, token string, intents int, handle func(discord.GatewayEvent)) error
	Interval time.Duration
	Logger   *slog.Logger
}

// Runner starts the Discord intake when intake.discord is on and a GitHub
// writer exists, and stops it (closing the gateway) when either goes off.
// With it off nothing connects to Discord and nothing is read.
type Runner struct {
	opts RunnerOptions

	mu          sync.Mutex
	fingerprint string
	ledger      *issueintake.Ledger
	ledgerPath  string
	// failed is the fingerprint the gateway refused for good.
	failed    string
	cancel    context.CancelFunc
	done      chan struct{}
	lastState string
}

// NewRunner fills in the production defaults.
func NewRunner(o RunnerOptions) *Runner {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Interval <= 0 {
		o.Interval = DefaultCheckInterval
	}
	if o.LoadToken == nil {
		o.LoadToken = config.LoadIntakeDiscordBotToken
	}
	if o.OpenLedger == nil {
		o.OpenLedger = issueintake.OpenLedger
	}
	if o.NewClient == nil {
		logger := o.Logger
		o.NewClient = func(token string) Client {
			return discord.NewBot(discord.Config{Token: token}, logger)
		}
	}
	if o.Connect == nil {
		logger := o.Logger
		o.Connect = func(ctx context.Context, token string, intents int, handle func(discord.GatewayEvent)) error {
			return discord.RunGateway(ctx, token, intents, handle, logger)
		}
	}
	return &Runner{opts: o}
}

// Run reconciles until ctx ends, then stops the intake.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(r.opts.Interval)
	defer t.Stop()
	for {
		r.Reconcile(ctx)
		select {
		case <-ctx.Done():
			r.stop()
			return
		case <-t.C:
		}
	}
}

// Reconcile starts, restarts or stops the intake to match the settings.
func (r *Runner) Reconcile(ctx context.Context) {
	st := r.opts.Settings()
	if !st.Enabled {
		state := "off"
		if st.Requested {
			state = "off: " + st.Problem
		}
		r.stopWithState(state)
		return
	}
	if r.opts.Filer == nil || r.opts.Filer() == nil {
		r.stopWithState("off: no GitHub writer; the hive needs its GitHub App credentials first")
		return
	}
	token, err := r.opts.LoadToken(ctx, st.BotTokenFile)
	if err != nil {
		r.stopWithState("off: " + err.Error())
		return
	}
	// Any change to the bindings, operators, ledger, intents or the token
	// itself reconnects with the new shape.
	sum := sha256.Sum256([]byte(token))
	fp := settingsFingerprint(st) + "|" + hex.EncodeToString(sum[:8])
	r.mu.Lock()
	same, failed := fp == r.fingerprint, fp == r.failed
	r.mu.Unlock()
	if same || failed {
		return
	}
	r.stop()
	ledger, err := r.openLedger(st.StoreFile)
	if err != nil {
		r.stopWithState("off: " + err.Error())
		return
	}
	service := issueintake.NewService(issueintake.Options{
		Filer:         r.opts.Filer,
		Operators:     st.Operators,
		Bindings:      bindings(st),
		DefaultLabels: st.Labels,
		TitlePrefix:   st.TitlePrefix,
		Ledger:        ledger,
		Logger:        r.opts.Logger,
	})
	client := r.opts.NewClient(token)
	self := ""
	if id, err := client.SelfID(); err == nil {
		self = id
	}
	handler := NewHandler(Options{
		Discord:  client,
		File:     service.File,
		Bindings: bindings(st),
		Logger:   r.opts.Logger,
	}, self)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.mu.Lock()
	r.fingerprint = fp
	r.ledger = ledger
	r.ledgerPath = st.StoreFile
	r.cancel = cancel
	r.done = done
	r.failed = ""
	r.mu.Unlock()
	r.state("on: " + fmt.Sprintf("%d channel(s)", len(st.Channels)))
	// Started after the running state is recorded, so a refusal that comes
	// back at once is not overwritten by it.
	go func() {
		defer close(done)
		intents := discord.IntentGuilds | discord.IntentGuildMessages
		for _, b := range bindings(st) {
			if b.AllMessages {
				intents |= discord.IntentMessageContent
				break
			}
		}
		err := r.opts.Connect(runCtx, token, intents, func(ev discord.GatewayEvent) { handler.OnEvent(runCtx, ev) })
		var fatal *discord.GatewayFatalError
		switch {
		case errors.As(err, &fatal):
			r.opts.Logger.Warn("intake discord: gateway refused the bot; fix the token or intents, then change the token or the settings to retry",
				"close_code", fatal.Code)
			r.mu.Lock()
			r.failed, r.cancel, r.done, r.fingerprint = fp, nil, nil, ""
			r.mu.Unlock()
			r.state("off: " + fatal.Error())
			cancel()
		case err != nil && runCtx.Err() == nil:
			r.opts.Logger.Error("intake discord: gateway ended", "error", err)
		}
	}()
}

// openLedger reuses the open ledger while the path is unchanged.
func (r *Runner) openLedger(path string) (*issueintake.Ledger, error) {
	r.mu.Lock()
	same := r.ledger != nil && r.ledgerPath == path
	ledger := r.ledger
	r.mu.Unlock()
	if same {
		return ledger, nil
	}
	return r.opts.OpenLedger(path)
}

// stop closes the gateway, if any.
// The lock is not held while waiting: the gateway goroutine takes it when
// Discord refuses the bot.
func (r *Runner) stop() {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.cancel, r.done, r.fingerprint = nil, nil, ""
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// stopWithState stops and records why.
func (r *Runner) stopWithState(state string) {
	r.stop()
	r.mu.Lock()
	r.failed = ""
	r.mu.Unlock()
	r.state(state)
}

func (r *Runner) state(state string) {
	r.mu.Lock()
	changed := r.lastState != state
	r.lastState = state
	r.mu.Unlock()
	// Like the Ask front-end's runner, the plain "off" state is never
	// logged: the runner's goroutine outlives the boot call, and anything
	// reading the log buffer right after boot (a test, a CLI subcommand)
	// would race a background "off" line. Every other transition, including
	// "off: <problem>", is logged.
	if changed && state != "off" {
		r.opts.Logger.Info("intake discord: " + state)
	}
}

// State reports the runner's last state, for tests and the dashboard.
func (r *Runner) State() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastState
}

// settingsFingerprint digests the resolved settings so any change restarts
// the front-end with the new shape.
func settingsFingerprint(st config.IntakeDiscordSettings) string {
	data, err := json.Marshal(st)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// bindings maps the resolved channels to core bindings.
func bindings(st config.IntakeDiscordSettings) map[string]issueintake.Binding {
	out := make(map[string]issueintake.Binding, len(st.Channels))
	for _, ch := range st.Channels {
		b := issueintake.Binding{
			Repo:        ch.Repo,
			ProjectName: ch.ProjectName,
			Labels:      ch.Labels,
		}
		if ch.AllMessages != nil && *ch.AllMessages {
			b.AllMessages = true
		}
		out[ch.ChannelID] = b
	}
	return out
}
