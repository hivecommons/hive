package askdiscord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
)

const (
	// DefaultCheckInterval is how often the runner re-reads the settings,
	// so a Settings change or a new token applies without a restart.
	DefaultCheckInterval = 30 * time.Second
	// noticeHistory is how far back the runner looks for its own notice.
	noticeHistory = 50
)

// Client is the REST surface the runner needs: the handler's calls plus the
// notice posting. *discord.Bot implements it.
type Client interface {
	Discord
	PostMessageNonce(channelID, content, nonce string) (string, error)
	PinMessage(channelID, messageID string) error
	RecentMessages(channelID string, limit int) ([]discord.ChannelMessage, error)
	SelfID() (string, error)
}

// RunnerOptions configure a Runner. Every func has a production default.
type RunnerOptions struct {
	// Settings returns the resolved ask.discord block.
	Settings func() config.AskDiscordSettings
	// Asker returns the live asker, nil while Ask is off.
	Asker     func() askai.Asker
	LoadToken func(ctx context.Context, path string) (string, error)
	NewClient func(token string) Client
	// Connect runs the gateway until ctx ends (discord.RunGateway).
	Connect  func(ctx context.Context, token string, handle func(discord.GatewayEvent)) error
	Interval time.Duration
	Logger   *slog.Logger
}

// Runner starts the front-end when ask.discord and Ask are both on, and
// stops it (closing the gateway) when either goes off. With it off nothing
// connects to Discord and nothing is read.
type Runner struct {
	opts RunnerOptions

	mu          sync.Mutex
	fingerprint string
	failed      string
	cancel      context.CancelFunc
	done        chan struct{}
	lastState   string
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
		o.LoadToken = config.LoadAskDiscordBotToken
	}
	if o.NewClient == nil {
		logger := o.Logger
		o.NewClient = func(token string) Client { return discord.NewBot(discord.Config{Token: token}, logger) }
	}
	if o.Connect == nil {
		logger := o.Logger
		o.Connect = func(ctx context.Context, token string, handle func(discord.GatewayEvent)) error {
			return discord.RunGateway(ctx, token, discord.IntentGuilds|discord.IntentGuildMessages, handle, logger)
		}
	}
	return &Runner{opts: o}
}

// Run reconciles until ctx ends, then stops the front-end.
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

// Reconcile starts, restarts or stops the front-end to match the settings.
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
	if r.opts.Asker() == nil {
		r.stopWithState("off: Ask itself is off; turn ask.enabled on first")
		return
	}
	token, err := r.opts.LoadToken(ctx, st.BotTokenFile)
	if err != nil {
		r.stopWithState("off: ask.discord.bot_token_file could not be read or is empty")
		return
	}
	sum := sha256.Sum256([]byte(token))
	fp := fmt.Sprintf("%s|%s|%d|%s", strings.Join(st.ChannelIDs, ","), st.EscalationChannelID, st.ChannelPerHour,
		hex.EncodeToString(sum[:8]))
	r.mu.Lock()
	same, failed := r.fingerprint == fp && r.cancel != nil, r.failed == fp
	r.mu.Unlock()
	if same || failed {
		return
	}
	r.stop()
	r.start(ctx, st, token, fp)
}

func (r *Runner) start(parent context.Context, st config.AskDiscordSettings, token, fp string) {
	client := r.opts.NewClient(token)
	self, err := client.SelfID()
	if err != nil {
		r.logState("off: the bot token was refused by Discord")
		r.mu.Lock()
		r.failed = fp
		r.mu.Unlock()
		return
	}
	h := NewHandler(Options{
		Discord: client, Asker: r.opts.Asker, ChannelIDs: st.ChannelIDs,
		EscalationChannelID: st.EscalationChannelID, ChannelPerHour: st.ChannelPerHour, Logger: r.opts.Logger,
	}, self)
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	r.mu.Lock()
	r.fingerprint, r.failed, r.cancel, r.done = fp, "", cancel, done
	r.mu.Unlock()
	r.logState(fmt.Sprintf("on: %d channel(s)", len(st.ChannelIDs)))
	go func() {
		defer close(done)
		for _, ch := range st.ChannelIDs {
			r.ensureNotice(client, ch)
		}
		err := r.opts.Connect(ctx, token, func(ev discord.GatewayEvent) { h.OnEvent(ctx, ev) })
		var fatal *discord.GatewayFatalError
		if errors.As(err, &fatal) {
			r.opts.Logger.Warn("ask discord: gateway refused the bot; fix the token or intents, then change the settings to retry",
				"close_code", fatal.Code)
			r.mu.Lock()
			r.failed, r.cancel, r.done, r.fingerprint = fp, nil, nil, ""
			r.mu.Unlock()
			cancel()
		}
	}()
}

// ensureNotice posts and pins the notice in a text channel unless the bot
// already posted it. A forum channel takes no messages: the operator copies
// the notice into the forum's guidelines.
func (r *Runner) ensureNotice(client Client, channelID string) {
	recent, err := client.RecentMessages(channelID, noticeHistory)
	if err != nil {
		r.opts.Logger.Info("ask discord: notice not posted; for a forum channel put it in the guidelines", "channel", channelID)
		return
	}
	for _, m := range recent {
		if m.Self && m.Content == Notice {
			return
		}
	}
	id, err := client.PostMessageNonce(channelID, Notice, "")
	if err != nil {
		r.opts.Logger.Info("ask discord: notice not posted", "channel", channelID, "error", err)
		return
	}
	if err := client.PinMessage(channelID, id); err != nil {
		r.opts.Logger.Info("ask discord: notice not pinned; give the bot the Pin Messages permission", "channel", channelID)
	}
}

func (r *Runner) stopWithState(state string) {
	r.stop()
	r.mu.Lock()
	r.fingerprint, r.failed = "", ""
	r.mu.Unlock()
	r.logState(state)
}

// stop closes the gateway and waits for it.
func (r *Runner) stop() {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.cancel, r.done = nil, nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// logState logs once per change; no value in it is a secret.
func (r *Runner) logState(state string) {
	r.mu.Lock()
	changed := r.lastState != state
	r.lastState = state
	r.mu.Unlock()
	if changed && state != "off" {
		r.opts.Logger.Info("ask discord: " + state)
	}
}

// Active reports whether the gateway is running.
func (r *Runner) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancel != nil
}
