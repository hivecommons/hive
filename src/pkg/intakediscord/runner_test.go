package intakediscord

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueintake"
)

// runnerClient is the runner's REST surface with a fixed self id.
type runnerClient struct {
	fakeDiscord
}

func (c *runnerClient) SelfID() (string, error) { return botID, nil }

// runnerFiler is a GitHub writer that always exists.
type runnerFiler struct{}

func (runnerFiler) CreateIssue(context.Context, github.CreateIssueRequest) (github.CreateIssueResult, error) {
	return github.CreateIssueResult{}, nil
}

type runnerHarness struct {
	mu        sync.Mutex
	settings  config.IntakeDiscordSettings
	filer     issueintake.Filer
	tokenErr  error
	token     string
	fatal     bool
	connects  int
	stopped   int
	intents   int
	connected chan struct{}
}

func newRunnerHarness() (*runnerHarness, *Runner) {
	h := &runnerHarness{token: "token", connected: make(chan struct{}, 4)}
	r := NewRunner(RunnerOptions{
		Settings: func() config.IntakeDiscordSettings {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.settings
		},
		Filer: func() issueintake.Filer {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.filer
		},
		LoadToken: func(context.Context, string) (string, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.tokenErr != nil {
				return "", h.tokenErr
			}
			return h.token, nil
		},
		OpenLedger: func(path string) (*issueintake.Ledger, error) { return issueintake.OpenLedger("") },
		NewClient:  func(string) Client { return &runnerClient{} },
		Connect: func(ctx context.Context, _ string, intents int, _ func(discord.GatewayEvent)) error {
			h.mu.Lock()
			h.connects++
			h.intents = intents
			fatal := h.fatal
			h.mu.Unlock()
			h.connected <- struct{}{}
			if fatal {
				return &discord.GatewayFatalError{Code: 4014}
			}
			<-ctx.Done()
			h.mu.Lock()
			h.stopped++
			h.mu.Unlock()
			return ctx.Err()
		},
	})
	return h, r
}

func (h *runnerHarness) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connects, h.stopped
}

func intakeOn(allMessages bool) config.IntakeDiscordSettings {
	ch := config.IntakeChannelBinding{
		ChannelID: watched,
		Repo:      "example/hive",
	}
	if allMessages {
		ch.AllMessages = new(bool)
		*ch.AllMessages = true
	}
	return config.IntakeDiscordSettings{
		Requested: true, Enabled: true,
		Operators: []string{opID}, Channels: []config.IntakeChannelBinding{ch},
		Labels: []string{"triage/accepted"}, StoreFile: "",
	}
}

// The runner connects only while the intake is enabled and a GitHub writer
// exists, and it stops when either goes away.
func TestRunnerConnectsOnlyWhileEnabledAndWriterExists(t *testing.T) {
	h, r := newRunnerHarness()
	ctx := context.Background()

	r.Reconcile(ctx)
	if c, _ := h.counts(); c != 0 {
		t.Fatal("off by default must never connect")
	}

	h.mu.Lock()
	h.settings = intakeOn(false)
	h.mu.Unlock()
	r.Reconcile(ctx)
	if c, _ := h.counts(); c != 0 {
		t.Fatal("connected without a GitHub writer")
	}

	h.mu.Lock()
	h.filer = runnerFiler{}
	h.mu.Unlock()
	r.Reconcile(ctx)
	select {
	case <-h.connected:
	case <-time.After(2 * time.Second):
		t.Fatal("did not connect with the intake on and a writer present")
	}

	h.mu.Lock()
	h.settings = config.IntakeDiscordSettings{}
	h.mu.Unlock()
	r.Reconcile(ctx)
	if c, stopped := h.counts(); stopped != 1 || c != 1 {
		t.Fatalf("connects=%d stopped=%d, want the gateway closed when off", c, stopped)
	}
}

// A token that cannot be read keeps the intake off without connecting.
func TestRunnerStaysOffWhenTokenUnreadable(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(false)
	h.filer = runnerFiler{}
	h.tokenErr = errors.New("intake discord bot token unavailable: read failed")
	h.mu.Unlock()
	r.Reconcile(context.Background())
	if c, _ := h.counts(); c != 0 {
		t.Fatal("connected although the token was unreadable")
	}
	if state := r.State(); state == "" || state == "on" {
		t.Fatalf("state = %q, want the failure", state)
	}
}

// The unprivileged intents are used for mention mode; all_messages adds
// the Message Content intent.
func TestRunnerIntentsFollowAllMessages(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(true)
	h.filer = runnerFiler{}
	h.mu.Unlock()
	r.Reconcile(context.Background())
	select {
	case <-h.connected:
	case <-time.After(2 * time.Second):
		t.Fatal("did not connect")
	}
	h.mu.Lock()
	intents := h.intents
	h.mu.Unlock()
	if intents&discord.IntentMessageContent == 0 {
		t.Fatalf("intents = %d, want Message Content for all_messages", intents)
	}
	if intents&discord.IntentGuildMessages == 0 {
		t.Fatalf("intents = %d, want the guild messages intent", intents)
	}
}

// A settings change reconnects with the new shape.
func TestRunnerReconnectsOnSettingsChange(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(false)
	h.filer = runnerFiler{}
	h.mu.Unlock()
	r.Reconcile(context.Background())
	<-h.connected
	h.mu.Lock()
	h.settings = intakeOn(true)
	h.mu.Unlock()
	r.Reconcile(context.Background())
	<-h.connected
	if c, _ := h.counts(); c != 2 {
		t.Fatalf("connects = %d, want a reconnect on a settings change", c)
	}
}

// The ticker loop exits with the context.
func TestRunnerRunStopsWithContext(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(false)
	h.filer = runnerFiler{}
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	<-h.connected
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop with the context")
	}
}

// A ledger that cannot be opened keeps the intake off, with the failure
// in State().
func TestRunnerStaysOffWhenLedgerUnopenable(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(false)
	h.filer = runnerFiler{}
	h.mu.Unlock()
	ledgerErr := errors.New("intake ledger: parse: bad json")
	r.opts.OpenLedger = func(string) (*issueintake.Ledger, error) { return nil, ledgerErr }
	r.Reconcile(context.Background())
	if c, _ := h.counts(); c != 0 {
		t.Fatal("connected although the ledger was unopenable")
	}
	if state := r.State(); !strings.Contains(state, "intake ledger") {
		t.Fatalf("state = %q, want the ledger failure", state)
	}
}

// Reconciling twice on unchanged settings reconnects nothing.
func TestRunnerReconcileIsIdempotentForSameSettings(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(false)
	h.filer = runnerFiler{}
	h.mu.Unlock()
	r.Reconcile(context.Background())
	<-h.connected
	r.Reconcile(context.Background())
	if c, _ := h.counts(); c != 1 {
		t.Fatalf("connects = %d after a redundant reconcile, want 1", c)
	}
}

// A new token in the same file reconnects with unchanged settings.
func TestRunnerReconnectsOnTokenRotation(t *testing.T) {
	h, r := newRunnerHarness()
	h.mu.Lock()
	h.settings = intakeOn(false)
	h.filer = runnerFiler{}
	h.mu.Unlock()
	r.Reconcile(context.Background())
	<-h.connected
	h.mu.Lock()
	h.token = "rotated"
	h.mu.Unlock()
	r.Reconcile(context.Background())
	<-h.connected
	defer r.stop()
	if c, stopped := h.counts(); c != 2 || stopped != 1 {
		t.Fatalf("connects=%d stopped=%d, want a reconnect on a token rotation", c, stopped)
	}
}

// A fatal gateway close reports off and is not retried until the token or
// the settings change.
func TestRunnerStaysOffAfterFatalGatewayClose(t *testing.T) {
	for name, change := range map[string]func(h *runnerHarness){
		"token":    func(h *runnerHarness) { h.token = "rotated" },
		"settings": func(h *runnerHarness) { h.settings = intakeOn(true) },
	} {
		t.Run(name, func(t *testing.T) {
			h, r := newRunnerHarness()
			h.mu.Lock()
			h.settings = intakeOn(false)
			h.filer = runnerFiler{}
			h.fatal = true
			h.mu.Unlock()
			r.Reconcile(context.Background())
			<-h.connected
			testutil.EventuallyEveryFunc(t, 2*time.Second, 10*time.Millisecond, func() bool {
				return strings.HasPrefix(r.State(), "off: ")
			}, func() string {
				return "state = " + r.State() + ", want off after a fatal close"
			})
			r.Reconcile(context.Background())
			if c, _ := h.counts(); c != 1 {
				t.Fatalf("connects = %d, want no retry of a refused bot", c)
			}
			h.mu.Lock()
			h.fatal = false
			change(h)
			h.mu.Unlock()
			r.Reconcile(context.Background())
			<-h.connected
			defer r.stop()
			if state := r.State(); !strings.HasPrefix(state, "on: ") {
				t.Fatalf("state = %q, want on after a change", state)
			}
		})
	}
}
