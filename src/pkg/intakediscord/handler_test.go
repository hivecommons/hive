package intakediscord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueintake"
)

const (
	botID     = "100000000000000001"
	watched   = "200000000000000001"
	unwatched = "200000000000000002"
	guild     = "500000000000000001"
	opID      = "600000000000000001"
	stranger  = "600000000000000002"
	msgID     = "700000000000000001"
)

// posted is one message the fake Discord delivered.
type posted struct {
	thread, channel, replyTo, content string
}

// fakeDiscord records what the handler sends. The failure knobs let a
// test take out one REST call at a time.
type fakeDiscord struct {
	mu      sync.Mutex
	threads []struct{ channel, message, name string }
	sent    []posted
	replies []posted
	self    string
	// failThread makes StartThreadFromMessage fail, so the announcement
	// falls back to a plain reply.
	failThread bool
	// sendErr and replyErr fail the two send calls.
	sendErr  error
	replyErr error
}

func (f *fakeDiscord) StartThreadFromMessage(channelID, messageID, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failThread {
		return "", errors.New("discord thread: no permission")
	}
	f.threads = append(f.threads, struct{ channel, message, name string }{channelID, messageID, name})
	return "900000000000000001", nil
}

func (f *fakeDiscord) SendMessageTo(channelID, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, posted{thread: channelID, content: content})
	return f.sendErr
}

func (f *fakeDiscord) ReplyTo(channelID, messageID, content string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, posted{channel: channelID, replyTo: messageID, content: content})
	return "900000000000000002", f.replyErr
}

// counts returns how many threads, thread messages and replies landed.
func (f *fakeDiscord) counts() (threads, sent, replies int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.threads), len(f.sent), len(f.replies)
}

func (f *fakeDiscord) threadAt(i int) struct{ channel, message, name string } {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.threads[i]
}

func (f *fakeDiscord) sentAt(i int) posted {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent[i]
}

func (f *fakeDiscord) plainRepliesAt(i int) posted {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.replies[i]
}

func (f *fakeDiscord) SelfID() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.self, nil
}

// fakeFiler records CreateIssue requests.
type fakeFiler struct {
	mu   sync.Mutex
	reqs []github.CreateIssueRequest
}

func (f *fakeFiler) CreateIssue(_ context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return github.CreateIssueResult{Number: 42, URL: "https://github.com/example/hive/issues/42"}, nil
}

func (f *fakeFiler) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakeFiler) last() github.CreateIssueRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

// newHandler wires the Discord handler on the real intake core with a fake
// filer and a memory-only ledger.
func newHandler(t *testing.T, allMessages bool) (*Handler, *fakeDiscord, *fakeFiler) {
	t.Helper()
	fd := &fakeDiscord{self: botID}
	filer := &fakeFiler{}
	bindings := map[string]issueintake.Binding{watched: {Repo: "example/hive", ProjectName: "example", AllMessages: allMessages}}
	ledger, err := issueintake.OpenLedger("")
	if err != nil {
		t.Fatal(err)
	}
	service := issueintake.NewService(issueintake.Options{
		Filer:         func() issueintake.Filer { return filer },
		Operators:     []string{opID},
		Bindings:      bindings,
		DefaultLabels: []string{"triage/accepted", "help wanted", "stage/010-actionable"},
		Ledger:        ledger,
		Logger:        slog.New(slog.DiscardHandler),
	})
	return NewHandler(Options{
		Discord:  fd,
		File:     service.File,
		Bindings: bindings,
		Logger:   slog.New(slog.DiscardHandler),
		Now:      func() time.Time { return time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC) },
	}, botID), fd, filer
}

// messageEvent builds a MESSAGE_CREATE gateway event.
func messageEvent(t *testing.T, m Message) discord.GatewayEvent {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return discord.GatewayEvent{Type: "MESSAGE_CREATE", Data: data}
}

// ownerMsg is a message from the operator in the bound channel. Like
// Discord, a <@id> token in the content also lists that user in mentions.
func ownerMsg(content string, mentions ...string) Message {
	m := Message{ID: msgID, ChannelID: watched, GuildID: guild, Content: content}
	m.Author.ID = opID
	if strings.Contains(content, "<@"+botID+">") {
		mentions = append(mentions, botID)
	}
	for _, id := range mentions {
		m.Mentions = append(m.Mentions, struct {
			ID string `json:"id"`
		}{ID: id})
	}
	return m
}

// A mention from the operator in a bound channel files exactly one issue
// and the announcement lands in a thread started from the message.
func TestOwnerMentionFilesIssueAndAnnouncesInThread(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+"> Add a bulb mode\nDims every light at night.")))
	waitFor(t, func() bool { return filer.count() == 1 })
	if got := filer.last(); got.Repo != "example/hive" || got.Title != "✨ Add a bulb mode" {
		t.Errorf("filed %+v", got)
	}
	waitFor(t, func() bool { _, sent, _ := fd.counts(); return sent == 1 })
	settle(t, h)
	threads, sent, replies := fd.counts()
	if threads != 1 || fd.threadAt(0).message != msgID {
		t.Fatalf("threads = %d, want one started from the message", threads)
	}
	if name := fd.threadAt(0).name; name != "Add a bulb mode" {
		t.Errorf("thread name = %q", name)
	}
	if sent != 1 || !strings.Contains(fd.sentAt(0).content, "https://github.com/example/hive/issues/42") {
		t.Errorf("thread reply does not carry the issue link (sent=%d)", sent)
	}
	if replies != 0 {
		t.Errorf("unexpected in-channel replies: %d", replies)
	}
}

// A message from anyone but a configured operator files nothing and the
// channel stays quiet.
func TestNonOperatorIsSilentAndFilesNothing(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	m := ownerMsg("<@" + botID + "> Add a bulb mode")
	m.Author.ID = stranger
	h.OnEvent(context.Background(), messageEvent(t, m))
	settle(t, h)
	if filer.count() != 0 {
		t.Fatalf("filed %d issues, want 0", filer.count())
	}
	if threads, sent, replies := fd.counts(); threads+sent+replies != 0 {
		t.Errorf("the channel was not quiet: threads=%d sent=%d replies=%d", threads, sent, replies)
	}
}

// An unbound channel, a bot author and the bot itself are never read.
func TestIgnoresUnwatchedBotAndSelf(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	h.OnEvent(context.Background(), messageEvent(t, func() Message {
		m := ownerMsg("<@" + botID + "> Add a bulb mode")
		m.ChannelID = unwatched
		return m
	}()))
	bot := ownerMsg("<@" + botID + "> Add a bulb mode")
	bot.Author.ID = botID
	bot.Author.Bot = true
	h.OnEvent(context.Background(), messageEvent(t, bot))
	self := ownerMsg("<@" + botID + "> Add a bulb mode")
	self.Author.ID = botID
	h.OnEvent(context.Background(), messageEvent(t, self))
	settle(t, h)
	if filer.count() != 0 {
		t.Fatalf("filed %d issues, want 0", filer.count())
	}
	if _, sent, replies := fd.counts(); sent+replies != 0 {
		t.Errorf("unexpected output: sent=%d replies=%d", sent, replies)
	}
}

// Without the mention trigger nothing files: the default mode works with
// the unprivileged intents alone.
func TestMentionRequiredByDefault(t *testing.T) {
	h, _, filer := newHandler(t, false)
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("Add a bulb mode")))
	settle(t, h)
	if filer.count() != 0 {
		t.Fatalf("filed %d issues without a mention, want 0", filer.count())
	}
}

// In all_messages mode every operator message files, mention or not.
func TestAllMessagesModeFilesWithoutMention(t *testing.T) {
	h, _, filer := newHandler(t, true)
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("Add a bulb mode")))
	waitFor(t, func() bool { return filer.count() == 1 })
	if got := filer.last(); got.Title != "✨ Add a bulb mode" {
		t.Errorf("title = %q", got.Title)
	}
}

// A replayed delivery (the same message id again) files nothing new and
// announces the first issue.
func TestReplayAnnouncesExistingIssue(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+"> Add a bulb mode")))
	waitFor(t, func() bool { return filer.count() == 1 })
	replay := ownerMsg("<@" + botID + "> Add a bulb mode")
	replay.ID = msgID
	h.OnEvent(context.Background(), messageEvent(t, replay))
	waitFor(t, func() bool { _, sent, _ := fd.counts(); return sent == 2 })
	if filer.count() != 1 {
		t.Fatalf("filed %d issues after a replay, want 1", filer.count())
	}
	if got := fd.sentAt(1).content; !strings.Contains(got, "Already filed") {
		t.Errorf("replay announcement = %q", got)
	}
}

// An empty mention gets the usage reply without filing.
func TestEmptyMentionRepliedWithoutFiling(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+">")))
	waitFor(t, func() bool { _, sent, replies := fd.counts(); return sent+replies == 1 })
	if filer.count() != 0 {
		t.Fatalf("filed %d issues, want 0", filer.count())
	}
	var reply string
	if _, sent, _ := fd.counts(); sent == 1 {
		reply = fd.sentAt(0).content
	} else {
		fd.mu.Lock()
		reply = fd.replies[0].content
		fd.mu.Unlock()
	}
	if !strings.Contains(reply, "no issue text") {
		t.Errorf("reply = %q, want the usage hint", reply)
	}
}

// The provenance carries the message's own snowflake timestamp and link.
func TestProvenanceCarriesSnowflakeTimeAndLink(t *testing.T) {
	h, _, filer := newHandler(t, true)
	m := ownerMsg("Add a bulb mode")
	m.ID = "1300000000000000001" // a fixed snowflake
	h.OnEvent(context.Background(), messageEvent(t, m))
	waitFor(t, func() bool { return filer.count() == 1 })
	body := filer.last().Body
	if !strings.Contains(body, "Message: 1300000000000000001") {
		t.Errorf("body missing the message id: %q", body)
	}
	if !strings.Contains(body, fmt.Sprintf("Link: https://discord.com/channels/%s/%s/%s", guild, watched, m.ID)) {
		t.Errorf("body missing the message link: %q", body)
	}
	if !strings.Contains(body, "Sent: ") {
		t.Errorf("body missing the timestamp: %q", body)
	}
}

// waitFor blocks until cond is true or the deadline passes.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	testutil.Eventually(t, 2*time.Second, cond, "timed out waiting for the handler")
}

// settle waits until every filing goroutine OnEvent started has finished,
// so a "nothing happened" assertion is deterministic rather than a timed
// guess: each goroutine holds a slot in h.sem for its whole run.
func settle(t *testing.T, h *Handler) {
	t.Helper()
	testutil.Eventually(t, 2*time.Second, func() bool { return len(h.sem) == 0 }, "handler goroutines did not finish")
}

// A READY dispatch sets the bot's own id, and a message authored by that
// id is then ignored even when it mentions the bot.
func TestReadyEventSetsSelfAndSelfMessagesAreIgnored(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	h.mu.Lock()
	h.self = ""
	h.mu.Unlock()
	ready, err := json.Marshal(map[string]any{"user": map[string]string{"id": botID}})
	if err != nil {
		t.Fatal(err)
	}
	h.OnEvent(context.Background(), discord.GatewayEvent{Type: "READY", Data: ready})
	self := ownerMsg("<@" + botID + "> Add a bulb mode")
	self.Author.ID = botID
	h.HandleMessage(context.Background(), self)
	if filer.count() != 0 {
		t.Fatalf("filed %d issues, want 0 from the bot's own message", filer.count())
	}
	if _, sent, replies := fd.counts(); sent+replies != 0 {
		t.Errorf("the bot answered itself: sent=%d replies=%d", sent, replies)
	}
}

// When starting a thread fails, the announcement falls back to a plain
// reply in the channel.
func TestThreadStartFailureFallsBackToReply(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	fd.failThread = true
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+"> Add a bulb mode")))
	waitFor(t, func() bool { _, _, replies := fd.counts(); return replies == 1 })
	if filer.count() != 1 {
		t.Fatalf("filed %d issues, want 1", filer.count())
	}
	if got := fd.plainRepliesAt(0).content; !strings.Contains(got, "https://github.com/example/hive/issues/42") {
		t.Errorf("fallback reply does not carry the issue link: %q", got)
	}
}

// A failed thread message is logged, not fatal: the issue exists either
// way, so nothing else is sent.
func TestThreadReplyFailureIsQuiet(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	fd.sendErr = errors.New("discord send: rate limited")
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+"> Add a bulb mode")))
	waitFor(t, func() bool { threads, _, _ := fd.counts(); return threads == 1 })
	if filer.count() != 1 {
		t.Fatalf("filed %d issues, want 1", filer.count())
	}
}

// A failed plain reply (the last fallback) is logged, not fatal.
func TestPlainReplyFailureIsQuiet(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	fd.failThread = true
	fd.replyErr = errors.New("discord reply: rate limited")
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+"> Add a bulb mode")))
	waitFor(t, func() bool { return filer.count() == 1 })
	if _, sent, replies := fd.counts(); sent+replies != 1 {
		t.Errorf("sent=%d replies=%d, want one attempted reply", sent, replies)
	}
}

// Without a guild id there is no permalink, so the provenance omits the
// link line; a message id that is not a snowflake falls back to the
// handler's clock for the timestamp.
func TestProvenanceOmitsLinkWithoutGuildAndFallsBackOnBadSnowflake(t *testing.T) {
	h, _, filer := newHandler(t, true)
	m := ownerMsg("Add a bulb mode")
	m.ID = "not-a-snowflake"
	m.GuildID = ""
	h.OnEvent(context.Background(), messageEvent(t, m))
	waitFor(t, func() bool { return filer.count() == 1 })
	body := filer.last().Body
	if strings.Contains(body, "Link: ") {
		t.Errorf("body has a link without a guild: %q", body)
	}
	if !strings.Contains(body, "Sent: 2026-12-18T09:30:00Z") {
		t.Errorf("body missing the fallback timestamp: %q", body)
	}
}

// A first line longer than Discord's thread-name cap is truncated.
func TestThreadNameTruncates(t *testing.T) {
	h, fd, filer := newHandler(t, false)
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("<@"+botID+"> "+strings.Repeat("b", 300))))
	waitFor(t, func() bool { threads, _, _ := fd.counts(); return threads == 1 })
	if filer.count() != 1 {
		t.Fatalf("filed %d issues, want 1", filer.count())
	}
	if got := fd.threadAt(0).name; len(got) != 100 {
		t.Errorf("thread name length = %d, want 100", len(got))
	}
}

// A dispatch whose payload does not decode is ignored.
func TestOnEventIgnoresUndecodableMessage(t *testing.T) {
	h, _, filer := newHandler(t, true)
	h.OnEvent(context.Background(), discord.GatewayEvent{Type: "MESSAGE_CREATE", Data: []byte("{not json")})
	if filer.count() != 0 {
		t.Fatalf("filed %d issues from an undecodable message", filer.count())
	}
}

// Past the in-flight bound the handler drops the message and logs,
// rather than queueing without limit.
func TestBusyMessagesAreDropped(t *testing.T) {
	h, _, filer := newHandler(t, true)
	for i := 0; i < maxInFlight; i++ {
		h.sem <- struct{}{}
	}
	h.OnEvent(context.Background(), messageEvent(t, ownerMsg("Add a bulb mode")))
	if filer.count() != 0 {
		t.Fatalf("filed %d issues while busy, want 0", filer.count())
	}
	for i := 0; i < maxInFlight; i++ {
		<-h.sem
	}
}
