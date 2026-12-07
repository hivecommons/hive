package askdiscord

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
)

// fakeClient is the runner's REST surface.
type fakeClient struct {
	fakeDiscord
	posted []string
	pinned []string
	recent []discord.ChannelMessage
}

func (c *fakeClient) PostMessageNonce(channelID, content, _ string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.posted = append(c.posted, channelID)
	return "notice-" + channelID, nil
}

func (c *fakeClient) PinMessage(channelID, messageID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pinned = append(c.pinned, channelID+"/"+messageID)
	return nil
}

func (c *fakeClient) RecentMessages(string, int) ([]discord.ChannelMessage, error) {
	return c.recent, nil
}

func (c *fakeClient) SelfID() (string, error) { return botID, nil }

type runnerHarness struct {
	mu        sync.Mutex
	settings  config.AskDiscordSettings
	asker     askai.Asker
	connects  int
	stopped   int
	connected chan struct{}
	client    *fakeClient
}

func newRunnerHarness() (*runnerHarness, *Runner) {
	h := &runnerHarness{asker: &fakeAsker{}, connected: make(chan struct{}, 4), client: &fakeClient{}}
	r := NewRunner(RunnerOptions{
		Settings: func() config.AskDiscordSettings {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.settings
		},
		Asker: func() askai.Asker {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.asker
		},
		LoadToken: func(context.Context, string) (string, error) { return "token", nil },
		NewClient: func(string) Client { return h.client },
		Connect: func(ctx context.Context, _ string, _ func(discord.GatewayEvent)) error {
			h.mu.Lock()
			h.connects++
			h.mu.Unlock()
			h.connected <- struct{}{}
			<-ctx.Done()
			h.mu.Lock()
			h.stopped++
			h.mu.Unlock()
			return ctx.Err()
		},
	})
	return h, r
}

func (h *runnerHarness) set(f func(h *runnerHarness)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *runnerHarness) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connects, h.stopped
}

func on() config.AskDiscordSettings {
	return config.AskDiscordSettings{Requested: true, Enabled: true, ChannelIDs: []string{watched}, ChannelPerHour: 5}
}

func TestRunnerConnectsOnlyWhileEnabledAndAskIsOn(t *testing.T) {
	h, r := newRunnerHarness()
	ctx := context.Background()

	r.Reconcile(ctx)
	if c, _ := h.counts(); c != 0 || r.Active() {
		t.Fatal("off by default must never connect")
	}

	h.set(func(h *runnerHarness) { h.settings = on(); h.asker = nil })
	r.Reconcile(ctx)
	if r.Active() {
		t.Fatal("connected while Ask itself is off")
	}

	h.set(func(h *runnerHarness) { h.asker = &fakeAsker{} })
	r.Reconcile(ctx)
	select {
	case <-h.connected:
	case <-time.After(5 * time.Second):
		t.Fatal("never connected once enabled")
	}
	r.Reconcile(ctx) // unchanged settings: no reconnect
	if c, _ := h.counts(); c != 1 || !r.Active() {
		t.Fatalf("connects %d", c)
	}
	h.client.mu.Lock()
	posted, pinned := len(h.client.posted), len(h.client.pinned)
	h.client.mu.Unlock()
	if posted != 1 || pinned != 1 {
		t.Fatalf("notice posted %d pinned %d", posted, pinned)
	}

	h.set(func(h *runnerHarness) { h.settings = config.AskDiscordSettings{} })
	r.Reconcile(ctx)
	if _, s := h.counts(); s != 1 || r.Active() {
		t.Fatalf("turning it off must close the gateway, stopped %d", s)
	}
}

func TestRunnerDoesNotRepostAnExistingNotice(t *testing.T) {
	h, r := newRunnerHarness()
	h.client.recent = []discord.ChannelMessage{{ID: "n", Content: Notice, Self: true}}
	h.set(func(h *runnerHarness) { h.settings = on() })
	r.Reconcile(context.Background())
	<-h.connected
	defer r.stop()
	h.client.mu.Lock()
	defer h.client.mu.Unlock()
	if len(h.client.posted) != 0 {
		t.Fatalf("notice reposted: %v", h.client.posted)
	}
}
