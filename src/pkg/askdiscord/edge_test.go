package askdiscord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
)

var errBoom = errors.New("boom")

// failingDiscord fails every REST call.
type failingDiscord struct{ fakeDiscord }

func (f *failingDiscord) ReplyTo(channelID, messageID, content string) (string, error) {
	_, _ = f.fakeDiscord.ReplyTo(channelID, messageID, content)
	return "", errBoom
}
func (f *failingDiscord) AddReaction(string, string, string) error { return errBoom }
func (f *failingDiscord) SendMessageTo(string, string) error       { return errBoom }
func (f *failingDiscord) ChannelRoot(string) (string, error)       { return "", errBoom }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestHandlerOutcomesAndFailures(t *testing.T) {
	ctx := context.Background()
	q := mentionMe + "how do I pause an agent?"

	d := &fakeDiscord{}
	h := NewHandler(Options{Discord: d, Asker: func() askai.Asker { return nil }, ChannelIDs: []string{watched}}, botID)
	h.HandleMessage(ctx, msg("1", watched, aliceID, q, botID))
	h.HandleMessage(ctx, msg("2", watched, aliceID, mentionMe+strings.Repeat("ab ", askai.MaxQuestionRunes), botID))
	got := d.all()
	if len(got) != 2 || !strings.HasPrefix(got[0].content, msgUnavailable) || !strings.Contains(got[1].content, "1000") {
		t.Fatalf("sent %v", got)
	}

	for _, res := range []askai.Result{{Outcome: askai.OutcomeUpstreamError}, {Outcome: askai.OutcomeRateLimited, Message: "slow down"}} {
		d := &fakeDiscord{}
		newTestHandler(d, &fakeAsker{result: res}, 10).HandleMessage(ctx, msg("3", watched, aliceID, q, botID))
		want := res.Message
		if want == "" {
			want = msgUnavailable
		}
		if got := d.all(); len(got) != 1 || !strings.HasPrefix(got[0].content, want) {
			t.Fatalf("%s: sent %v", res.Outcome, got)
		}
	}

	// Every REST failure is logged, never fatal; an unknown channel is
	// looked up, fails, and is not watched.
	fd := &failingDiscord{}
	fh := NewHandler(Options{Discord: fd, Asker: func() askai.Asker {
		return &fakeAsker{result: askai.Result{Outcome: askai.OutcomeNoCitedAnswer, Message: "no"}}
	}, ChannelIDs: []string{watched}, EscalationChannelID: escalate, Logger: quiet()}, botID)
	fh.HandleMessage(ctx, msg("4", watched, aliceID, q, botID))
	fh.HandleMessage(ctx, msg("5", other, aliceID, q, botID))
	if got := fd.all(); len(got) != 1 {
		t.Fatalf("failing discord sent %v", got)
	}
	m := msg("6", watched, aliceID, q, botID)
	m.GuildID = ""
	fh.escalate(m)
}

func TestHandlerOnEventReadyBadDataAndBusy(t *testing.T) {
	d := &fakeDiscord{}
	h := NewHandler(Options{Discord: d, Asker: func() askai.Asker { return &fakeAsker{result: okResult("")} },
		ChannelIDs: []string{watched}, Logger: quiet()}, "")
	ctx := context.Background()
	data, _ := json.Marshal(msg("1", watched, aliceID, mentionMe+"how do I pause?", botID))
	h.OnEvent(ctx, discord.GatewayEvent{Type: "MESSAGE_CREATE", Data: data})
	h.OnEvent(ctx, discord.GatewayEvent{Type: "MESSAGE_CREATE", Data: json.RawMessage(`{`)})
	h.OnEvent(ctx, discord.GatewayEvent{Type: "READY", Data: json.RawMessage(`{"user":{"id":"` + botID + `"}}`)})
	for i := 0; i < maxInFlight; i++ {
		h.sem <- struct{}{}
	}
	h.OnEvent(ctx, discord.GatewayEvent{Type: "MESSAGE_CREATE", Data: data})
	if got := d.all(); len(got) != 0 {
		t.Fatalf("unaddressed or dropped messages answered: %v", got)
	}
	h.mu.Lock()
	self := h.self
	h.mu.Unlock()
	if self != botID {
		t.Fatalf("READY did not set self: %q", self)
	}
}

func TestHandlerTrackingMapsStayBounded(t *testing.T) {
	now := time.Now()
	h := NewHandler(Options{Discord: &fakeDiscord{}, Now: func() time.Time { return now }}, botID)
	for i := 0; i < maxTracked; i++ {
		h.parents[string(rune(i))] = watched
		h.answers[string(rune(i))] = answerRef{expires: now.Add(time.Hour)}
	}
	h.rememberParent("new", watched)
	h.rememberAnswer("new", "p", "c")
	h.rememberAnswer("", "p", "c")
	if len(h.parents) != 1 || len(h.answers) != 1 {
		t.Fatalf("parents %d answers %d", len(h.parents), len(h.answers))
	}
	if c := h.conversation("new", "p"); c != "c" {
		t.Fatalf("conversation %q", c)
	}
	if out := FormatAnswer(askai.Result{Answer: "a", Sources: []askai.Source{{URL: "https://x"}}}); !strings.Contains(out, "https://x: <https://x>") {
		t.Fatalf("untitled source: %q", out)
	}
}

// scriptedClient is a runner client whose calls can fail.
type scriptedClient struct {
	fakeDiscord
	selfErr, recentErr, postErr, pinErr error
}

func (c *scriptedClient) PostMessageNonce(string, string, string) (string, error) {
	return "n", c.postErr
}
func (c *scriptedClient) PinMessage(string, string) error { return c.pinErr }
func (c *scriptedClient) RecentMessages(string, int) ([]discord.ChannelMessage, error) {
	return nil, c.recentErr
}
func (c *scriptedClient) SelfID() (string, error) { return botID, c.selfErr }

func TestRunnerFailurePaths(t *testing.T) {
	ctx := context.Background()
	settings := on()
	var tokenErr error
	client := &scriptedClient{selfErr: errBoom}
	connectErr := make(chan error, 4)
	connects := 0
	r := NewRunner(RunnerOptions{
		Settings:  func() config.AskDiscordSettings { return settings },
		Asker:     func() askai.Asker { return &fakeAsker{} },
		LoadToken: func(context.Context, string) (string, error) { return "tok", tokenErr },
		NewClient: func(string) Client { return client },
		Connect: func(ctx context.Context, _ string, _ func(discord.GatewayEvent)) error {
			connects++
			select {
			case err := <-connectErr:
				return err
			case <-ctx.Done():
				return nil
			}
		},
		Logger: quiet(),
	})

	r.Reconcile(ctx) // token refused
	r.Reconcile(ctx) // same failed fingerprint: no retry
	if r.Active() {
		t.Fatal("active after the token was refused")
	}

	tokenErr = errBoom
	r.Reconcile(ctx)
	settings = config.AskDiscordSettings{Requested: true, Problem: "no channels"}
	r.Reconcile(ctx)

	// Notice failures are logged; a fatal gateway close stops the runner.
	tokenErr, settings = nil, on()
	for _, c := range []*scriptedClient{{recentErr: errBoom}, {postErr: errBoom}, {pinErr: errBoom}} {
		client = c
		connectErr <- &discord.GatewayFatalError{Code: 4004}
		r.Reconcile(ctx)
		testutil.Eventually(t, 5*time.Second, func() bool { return !r.Active() }, "fatal gateway close left the runner active")
		settings.ChannelPerHour++ // new fingerprint so the next pass retries
	}
	if connects != 3 {
		t.Fatalf("connects %d", connects)
	}
}

func TestRunnerRunStopsOnCancel(t *testing.T) {
	r := NewRunner(RunnerOptions{
		Settings: func() config.AskDiscordSettings { return config.AskDiscordSettings{} },
		Asker:    func() askai.Asker { return nil },
		Interval: time.Millisecond,
	})
	if r.opts.LoadToken == nil || r.opts.NewClient == nil || r.opts.Connect == nil {
		t.Fatal("production defaults not filled in")
	}
	if _, ok := r.opts.NewClient("tok").(*discord.Bot); !ok {
		t.Fatal("default client is not a discord.Bot")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return on cancel")
	}
	// The default Connect refuses an empty token without dialing.
	if err := r.opts.Connect(context.Background(), "", func(discord.GatewayEvent) {}); err == nil {
		t.Fatal("default connect accepted an empty token")
	}
}
