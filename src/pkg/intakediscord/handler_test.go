package intakediscord

import (
	"context"
	"encoding/json"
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

// fakeDiscord records what the handler sends.
type fakeDiscord struct {
	mu      sync.Mutex
	threads []struct{ channel, message, name string }
	sent    []posted
	replies []posted
	self    string
}

func (f *fakeDiscord) StartThreadFromMessage(channelID, messageID, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threads = append(f.threads, struct{ channel, message, name string }{channelID, messageID, name})
	return "900000000000000001", nil
}

func (f *fakeDiscord) SendMessageTo(channelID, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, posted{thread: channelID, content: content})
	return nil
}

func (f *fakeDiscord) ReplyTo(channelID, messageID, content string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, posted{channel: channelID, replyTo: messageID, content: content})
	return "900000000000000002", nil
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
