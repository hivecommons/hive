package askdiscord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/discord"
)

const (
	botID     = "100000000000000001"
	watched   = "200000000000000001"
	other     = "200000000000000002"
	thread    = "300000000000000001"
	escalate  = "400000000000000001"
	guild     = "500000000000000001"
	aliceID   = "600000000000000001"
	bobID     = "600000000000000002"
	mentionMe = "<@" + botID + "> "
)

type sent struct{ channel, replyTo, content string }

// fakeDiscord records what the handler sends.
type fakeDiscord struct {
	mu        sync.Mutex
	sent      []sent
	reactions []string
	parents   map[string]string
	lookups   int
	next      int
}

func (f *fakeDiscord) ReplyTo(channelID, messageID, content string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.sent = append(f.sent, sent{channelID, messageID, content})
	return fmt.Sprintf("answer-%d", f.next), nil
}

func (f *fakeDiscord) AddReaction(channelID, messageID, emoji string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, channelID+"/"+messageID+"/"+emoji)
	return nil
}

func (f *fakeDiscord) SendMessageTo(channelID, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sent{channel: channelID, content: content})
	return nil
}

func (f *fakeDiscord) ChannelRoot(channelID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if p, ok := f.parents[channelID]; ok {
		return p, nil
	}
	return channelID, nil
}

func (f *fakeDiscord) all() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sent(nil), f.sent...)
}

// fakeAsker records requests and answers with a fixed result.
type fakeAsker struct {
	mu     sync.Mutex
	reqs   []askai.Request
	result askai.Result
}

func (a *fakeAsker) Ask(_ context.Context, req askai.Request) askai.Result {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, req)
	return a.result
}

func okResult(conv string) askai.Result {
	return askai.Result{Outcome: askai.OutcomeOK, Answer: "Open Settings.", Conversation: conv, AIGenerated: true,
		Sources: []askai.Source{{Title: "Settings", URL: "https://docs.hivecommons.dev/settings/"}}}
}

func newTestHandler(d *fakeDiscord, a askai.Asker, perHour int) *Handler {
	return NewHandler(Options{
		Discord: d, Asker: func() askai.Asker { return a }, ChannelIDs: []string{watched},
		EscalationChannelID: escalate, ChannelPerHour: perHour,
	}, botID)
}

func msg(id, channel, author, content string, mentions ...string) Message {
	m := Message{ID: id, ChannelID: channel, GuildID: guild, Content: content}
	m.Author.ID = author
	for _, u := range mentions {
		m.Mentions = append(m.Mentions, struct {
			ID string `json:"id"`
		}{u})
	}
	return m
}

func TestHandlerAnswersOnlyAddressedQuestionsInWatchedChannels(t *testing.T) {
	d := &fakeDiscord{parents: map[string]string{thread: watched}}
	a := &fakeAsker{result: okResult("c1")}
	h := newTestHandler(d, a, 10)
	ctx := context.Background()

	h.HandleMessage(ctx, msg("1", watched, aliceID, "how do I pause an agent?"))                // no mention
	h.HandleMessage(ctx, msg("2", other, aliceID, mentionMe+"how do I pause an agent?", botID)) // unwatched
	bot := msg("3", watched, "700000000000000001", mentionMe+"how do I pause an agent?", botID) // another bot
	bot.Author.Bot = true
	h.HandleMessage(ctx, bot)
	h.HandleMessage(ctx, msg("4", watched, botID, mentionMe+"how do I pause an agent?", botID)) // itself
	if len(a.reqs) != 0 || len(d.all()) != 0 {
		t.Fatalf("unaddressed or unwatched messages were handled: %d asks, %v", len(a.reqs), d.all())
	}

	h.HandleMessage(ctx, msg("5", watched, aliceID, mentionMe, botID))
	if got := d.all(); len(got) != 1 || got[0].content != Notice || len(a.reqs) != 0 {
		t.Fatalf("a bare mention should get the notice, got %v", got)
	}

	h.HandleMessage(ctx, msg("6", thread, aliceID, mentionMe+"how do I pause an agent?", botID))
	if len(a.reqs) != 1 || a.reqs[0].Question != "how do I pause an agent?" || !a.reqs[0].TriggerConsent {
		t.Fatalf("thread question under a watched channel: %+v", a.reqs)
	}
	if p := a.reqs[0].Person; p == "" || strings.Contains(p, aliceID) {
		t.Fatalf("person key must be a hash, not the Discord id: %q", p)
	}
	got := d.all()[1]
	if got.channel != thread || got.replyTo != "6" || !strings.Contains(got.content, "<https://docs.hivecommons.dev/settings/>") ||
		!strings.Contains(got.content, AILabel) {
		t.Fatalf("answer reply %+v", got)
	}
}

func TestHandlerRefusesCredentialsBeforeTheAsker(t *testing.T) {
	d := &fakeDiscord{}
	a := &fakeAsker{result: okResult("")}
	h := newTestHandler(d, a, 10)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	h.HandleMessage(context.Background(), msg("1", watched, aliceID, mentionMe+"my token "+token+" fails, why?", botID))
	if len(a.reqs) != 0 {
		t.Fatalf("a credential-shaped question reached the asker")
	}
	got := d.all()
	if len(got) != 1 || got[0].content != msgRefused || strings.Contains(got[0].content, token) {
		t.Fatalf("refusal reply %v", got)
	}
}

func TestHandlerChannelHourlyCapCountsThreadsAgainstTheParent(t *testing.T) {
	d := &fakeDiscord{parents: map[string]string{thread: watched}}
	a := &fakeAsker{result: okResult("")}
	h := newTestHandler(d, a, 2)
	now := time.Date(2025, 1, 1, 10, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	ctx := context.Background()
	h.HandleMessage(ctx, msg("1", watched, aliceID, mentionMe+"first question here", botID))
	h.HandleMessage(ctx, msg("2", thread, bobID, mentionMe+"second question here", botID))
	h.HandleMessage(ctx, msg("3", watched, bobID, mentionMe+"third question here", botID))
	if len(a.reqs) != 2 {
		t.Fatalf("cap of 2 per hour allowed %d", len(a.reqs))
	}
	if last := d.all()[2].content; !strings.Contains(last, "lot of questions") {
		t.Fatalf("busy reply %q", last)
	}
	h.HandleMessage(ctx, msg("3b", watched, bobID, mentionMe, botID))
	if n := len(d.all()); n != 3 {
		t.Fatalf("past the cap the channel should be told once, got %d replies", n)
	}
	now = now.Add(time.Hour)
	h.HandleMessage(ctx, msg("4", watched, bobID, mentionMe+"fourth question here", botID))
	if len(a.reqs) != 3 {
		t.Fatalf("the window did not reset after an hour")
	}
}

func TestHandlerNoticeRepliesCountAgainstTheChannelCap(t *testing.T) {
	d := &fakeDiscord{}
	a := &fakeAsker{result: okResult("")}
	h := newTestHandler(d, a, 2)
	ctx := context.Background()
	for i := range 5 {
		h.HandleMessage(ctx, msg(fmt.Sprint(i), watched, aliceID, mentionMe+"hi", botID))
	}
	got := d.all()
	if len(got) != 3 || got[0].content != Notice || got[1].content != Notice || !strings.Contains(got[2].content, "lot of questions") {
		t.Fatalf("repeated bare mentions should be capped: %v", got)
	}
}

func TestHandlerFollowUpIsBoundToTheAsker(t *testing.T) {
	d := &fakeDiscord{}
	a := &fakeAsker{result: okResult("conv-1")}
	h := newTestHandler(d, a, 10)
	ctx := context.Background()
	h.HandleMessage(ctx, msg("1", watched, aliceID, mentionMe+"how do I pause?", botID))
	reply := func(id, author string) Message {
		m := msg(id, watched, author, mentionMe+"and how do I resume?", botID)
		m.MessageReference = &struct {
			MessageID string `json:"message_id"`
		}{"answer-1"}
		return m
	}
	h.HandleMessage(ctx, reply("2", aliceID))
	h.HandleMessage(ctx, reply("3", bobID))
	if a.reqs[1].Conversation != "conv-1" || a.reqs[2].Conversation != "" {
		t.Fatalf("conversations: alice %q, bob %q", a.reqs[1].Conversation, a.reqs[2].Conversation)
	}
}

func TestHandlerEscalatesUnansweredQuestionsByLink(t *testing.T) {
	d := &fakeDiscord{}
	a := &fakeAsker{result: askai.Result{Outcome: askai.OutcomeNoCitedAnswer, Message: "The docs do not cover that."}}
	h := newTestHandler(d, a, 10)
	h.HandleMessage(context.Background(), msg("9", watched, aliceID, mentionMe+"what is the secret roadmap?", botID))
	if len(d.reactions) != 1 || d.reactions[0] != watched+"/9/"+escalationEmoji {
		t.Fatalf("reactions %v", d.reactions)
	}
	got := d.all()
	if len(got) != 2 || !strings.Contains(got[0].content, msgEscalated) {
		t.Fatalf("sent %v", got)
	}
	link := "https://discord.com/channels/" + guild + "/" + watched + "/9"
	if got[1].channel != escalate || !strings.Contains(got[1].content, link) || strings.Contains(got[1].content, "roadmap") {
		t.Fatalf("escalation must link the message without copying it: %+v", got[1])
	}
}

func TestHandlerOnEventGatesBeforeReadingAndLearnsThreads(t *testing.T) {
	d := &fakeDiscord{}
	a := &fakeAsker{result: okResult("")}
	h := newTestHandler(d, a, 10)
	h.OnEvent(context.Background(), discord.GatewayEvent{Type: "THREAD_CREATE",
		Data: json.RawMessage(`{"id":"` + thread + `","parent_id":"` + watched + `"}`)})
	data, _ := json.Marshal(msg("1", thread, aliceID, mentionMe+"how do I pause?", botID))
	h.OnEvent(context.Background(), discord.GatewayEvent{Type: "MESSAGE_CREATE", Data: data})
	testutil.Eventually(t, 5*time.Second, func() bool { return len(d.all()) > 0 }, "no reply sent")
	d.mu.Lock()
	lookups := d.lookups
	d.mu.Unlock()
	if len(d.all()) != 1 || lookups != 0 {
		t.Fatalf("thread from THREAD_CREATE: sent %v, REST lookups %d", d.all(), lookups)
	}
}

func TestFormatAnswerKeepsLabelAndSourcesWithinTheCap(t *testing.T) {
	r := okResult("")
	r.Answer = strings.Repeat("word ", 1000)
	r.Uncertain = true
	out := FormatAnswer(r)
	if n := len([]rune(out)); n > messageLimit {
		t.Fatalf("message is %d runes, cap %d", n, messageLimit)
	}
	if !strings.HasSuffix(out, AILabel) || !strings.Contains(out, "**Sources**") || !strings.Contains(out, msgUncertain) {
		t.Fatalf("label, sources or uncertainty lost when truncating: %q", out[len(out)-300:])
	}
}

// TestHandlerThroughTheHubRelay drives the real relay asker: no consent store
// is needed for a Discord mention, and the hub sees the question only.
func TestHandlerThroughTheHubRelay(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"outcome":"ok","answer":"Open Settings.","sources":[{"title":"Settings","url":"https://docs.hivecommons.dev/settings/"}]}`)
	}))
	defer hub.Close()
	relay, err := askai.NewRelayAsker(askai.RelayOptions{
		HubURL: hub.URL, HiveID: "hive-1", Bearer: func() string { return "b" }, HTTP: hub.Client(),
		Limits: askai.Limits{PersonPerMinute: 10, PersonPerHour: 10, GlobalPerMinute: 10, InFlight: 4, Daily: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDiscord{}
	h := newTestHandler(d, relay, 10)
	h.HandleMessage(context.Background(), msg("1", watched, aliceID, mentionMe+"how do I pause?", botID))
	got := d.all()
	if len(got) != 1 || !strings.Contains(got[0].content, "Open Settings.") || !strings.Contains(got[0].content, AILabel) {
		t.Fatalf("relay answer %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || len(bodies[0]) != 1 || bodies[0]["question"] != "how do I pause?" {
		t.Fatalf("the hub must see the question only, got %v", bodies)
	}
}
