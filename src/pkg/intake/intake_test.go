package intake

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeFiler struct {
	mu     sync.Mutex
	drafts []Draft
	err    error
	next   int
}

func (f *fakeFiler) FileIssue(_ context.Context, d Draft) (Filed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return Filed{}, f.err
	}
	f.drafts = append(f.drafts, d)
	f.next++
	return Filed{Number: f.next, URL: "https://example.test/issues/" + strings.Repeat("1", f.next)}, nil
}

func newTestService(t *testing.T, filer Filer) *Service {
	t.Helper()
	s, err := NewService(Config{
		Bindings:  map[string]Binding{"chan-1": {Repo: "acme/widgets", Labels: []string{"triage/accepted"}}},
		Authorize: func(id string) bool { return id == "owner-1" },
		Filer:     filer,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:       func() time.Time { return time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return s
}

func ownerMessage(id, text string) Message {
	return Message{Transport: "discord", ChannelID: "chan-1", ID: id, SenderID: "owner-1", SenderName: "andy", Text: text,
		Timestamp: time.Date(2026, 12, 18, 15, 59, 0, 0, time.UTC)}
}

func TestHandle_OperatorMessageFilesOneIssue(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)

	res := s.Handle(context.Background(), ownerMessage("m1", "fix: the dashboard badge is stale\n\nIt shows 0% after a token refresh."))
	if res.Outcome != OutcomeFiled {
		t.Fatalf("outcome = %s, want filed (%v)", res.Outcome, res.Err)
	}
	if len(filer.drafts) != 1 {
		t.Fatalf("filed %d issues, want 1", len(filer.drafts))
	}
	d := filer.drafts[0]
	if d.Repo != "acme/widgets" {
		t.Errorf("repo = %q", d.Repo)
	}
	if d.Title != "🐛 the dashboard badge is stale" {
		t.Errorf("title = %q", d.Title)
	}
	if !strings.HasPrefix(d.Body, "It shows 0% after a token refresh.") {
		t.Errorf("body does not start with the message body: %q", d.Body)
	}
	for _, want := range []string{"Filed from discord by andy (owner-1) at 2026-12-18T15:59:00Z", "channel chan-1, message m1", ProvenanceMarkerPrefix + "transport=discord channel=chan-1 message=m1 -->"} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("body lacks provenance %q:\n%s", want, d.Body)
		}
	}
	if len(d.Labels) != 1 || d.Labels[0] != "triage/accepted" {
		t.Errorf("labels = %v", d.Labels)
	}
	if !strings.Contains(res.Reply, "https://example.test/issues/1") {
		t.Errorf("reply = %q, want the issue link", res.Reply)
	}
}

func TestHandle_NonOperatorFilesNothingAndGetsNoReply(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("m2", "feat: something")
	msg.SenderID = "stranger"

	res := s.Handle(context.Background(), msg)
	if res.Outcome != OutcomeRefused {
		t.Fatalf("outcome = %s, want refused", res.Outcome)
	}
	if res.Reply != "" {
		t.Errorf("reply = %q, want silence for a refused sender", res.Reply)
	}
	if len(filer.drafts) != 0 {
		t.Fatalf("filed %d issues for a non-operator", len(filer.drafts))
	}
}

func TestHandle_NilAuthorizeFailsClosed(t *testing.T) {
	filer := &fakeFiler{}
	s, err := NewService(Config{Bindings: map[string]Binding{"chan-1": {Repo: "acme/widgets"}}, Filer: filer, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if res := s.Handle(context.Background(), ownerMessage("m3", "feat: x")); res.Outcome != OutcomeRefused || len(filer.drafts) != 0 {
		t.Fatalf("nil Authorize must refuse everyone; got %s with %d filed", res.Outcome, len(filer.drafts))
	}
}

func TestHandle_EmptyOrMalformedIsRejectedWithoutFiling(t *testing.T) {
	for name, text := range map[string]string{
		"empty":       "",
		"whitespace":  " \n\n\t",
		"prefix only": "fix:",
		"too long":    strings.Repeat("x", TitleMaxRunes+1),
	} {
		t.Run(name, func(t *testing.T) {
			filer := &fakeFiler{}
			s := newTestService(t, filer)
			res := s.Handle(context.Background(), ownerMessage("m-"+name, text))
			if res.Outcome != OutcomeRejected {
				t.Fatalf("outcome = %s, want rejected", res.Outcome)
			}
			if len(filer.drafts) != 0 {
				t.Fatalf("filed %d issues for %q", len(filer.drafts), text)
			}
			if !strings.HasPrefix(res.Reply, "Not filed:") {
				t.Errorf("reply = %q, want a reason for the operator", res.Reply)
			}
		})
	}
}

func TestHandle_UnboundChannelIsIgnored(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("m4", "feat: x")
	msg.ChannelID = "chan-other"
	if res := s.Handle(context.Background(), msg); res.Outcome != OutcomeRejected || res.Reply != "" || len(filer.drafts) != 0 {
		t.Fatalf("unbound channel: outcome=%s reply=%q filed=%d", res.Outcome, res.Reply, len(filer.drafts))
	}
}

func TestHandle_ReplayedDeliveryIsNoOp(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("m5", "feat: once")

	first := s.Handle(context.Background(), msg)
	second := s.Handle(context.Background(), msg)
	if first.Outcome != OutcomeFiled || second.Outcome != OutcomeReplayed {
		t.Fatalf("outcomes = %s, %s; want filed then replayed", first.Outcome, second.Outcome)
	}
	if len(filer.drafts) != 1 {
		t.Fatalf("filed %d issues for one message id, want 1", len(filer.drafts))
	}
	if second.Issue.Number != first.Issue.Number {
		t.Errorf("replay reports issue %d, first filing was %d", second.Issue.Number, first.Issue.Number)
	}
	if !strings.Contains(second.Reply, first.Issue.URL) {
		t.Errorf("replay reply = %q, want the original link", second.Reply)
	}
}

func TestHandle_ConcurrentRedeliveryFilesOnce(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("m6", "feat: race")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Handle(context.Background(), msg)
		}()
	}
	wg.Wait()
	if len(filer.drafts) != 1 {
		t.Fatalf("filed %d issues under concurrent redelivery, want 1", len(filer.drafts))
	}
}

func TestHandle_FilerErrorIsRetriable(t *testing.T) {
	filer := &fakeFiler{err: errors.New("github: 502\nsecond line")}
	s := newTestService(t, filer)
	msg := ownerMessage("m7", "feat: retry")

	res := s.Handle(context.Background(), msg)
	if res.Outcome != OutcomeFailed {
		t.Fatalf("outcome = %s, want failed", res.Outcome)
	}
	if strings.Contains(res.Reply, "second line") {
		t.Errorf("reply leaked the wrapped error lines: %q", res.Reply)
	}
	filer.err = nil
	if res := s.Handle(context.Background(), msg); res.Outcome != OutcomeFiled {
		t.Fatalf("after the filer recovers the same message must file; got %s", res.Outcome)
	}
}

func TestParseMessage_TypeIndicator(t *testing.T) {
	cases := []struct{ in, title, body string }{
		{"feat: add intake", "✨ add intake", ""},
		{"Fix(dashboard): badge\nmore", "🐛 badge", "more"},
		{"feat(api)!: drop v1", "⚠️ drop v1", ""},
		{"docs: explain", "📖 explain", ""},
		{"chore: tidy", "🌱 tidy", ""},
		{"security: rotate", "🔒 rotate", ""},
		{"Just an idea\n\nwith a body\nover two lines", "✨ Just an idea", "with a body\nover two lines"},
		{"🐛 already marked", "🐛 already marked", ""},
		{"🐛 fix: marked and prefixed", "🐛 marked and prefixed", ""},
		{"\n\n  leading blanks\nbody", "✨ leading blanks", "body"},
		{"note: colon but not a type", "✨ note: colon but not a type", ""},
	}
	for _, c := range cases {
		title, body, err := ParseMessage(c.in)
		if err != nil {
			t.Errorf("%q: unexpected error %v", c.in, err)
			continue
		}
		if title != c.title || body != c.body {
			t.Errorf("%q: got (%q, %q), want (%q, %q)", c.in, title, body, c.title, c.body)
		}
	}
}

func TestParseMessage_Errors(t *testing.T) {
	for name, text := range map[string]string{
		"empty":        "",
		"blank lines":  "\n \n",
		"prefix only":  "feat(scope)!:",
		"mark only":    "🐛",
		"over the cap": strings.Repeat("é", TitleMaxRunes+1),
	} {
		if _, _, err := ParseMessage(text); err == nil {
			t.Errorf("%s: ParseMessage(%q) = nil error", name, text)
		}
	}
	if _, _, err := ParseMessage(strings.Repeat("é", TitleMaxRunes)); err != nil {
		t.Errorf("a title of exactly %d runes must parse; got %v", TitleMaxRunes, err)
	}
}

func TestHandle_MessageWithoutIDIsRejected(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("  ", "feat: no id")
	res := s.Handle(context.Background(), msg)
	if res.Outcome != OutcomeRejected || len(filer.drafts) != 0 {
		t.Fatalf("outcome=%s filed=%d; a message without an id must be rejected unfiled", res.Outcome, len(filer.drafts))
	}
	if !strings.Contains(res.Reply, "no id") {
		t.Errorf("reply = %q, want the missing-id reason", res.Reply)
	}
}

func TestHandle_ProvenanceFallsBackToReceiveTimeAndBareSender(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := Message{Transport: " Discord ", ChannelID: "chan-1", ID: "m8", SenderID: "owner-1", Text: "feat: bare"}
	if res := s.Handle(context.Background(), msg); res.Outcome != OutcomeFiled {
		t.Fatalf("outcome = %s (%v)", res.Outcome, res.Err)
	}
	body := filer.drafts[0].Body
	if !strings.Contains(body, "Filed from discord by owner-1 at 2026-12-18T16:00:00Z") {
		t.Errorf("body lacks the receive-time, bare-sender provenance:\n%s", body)
	}
}

func TestHandle_EmptyTransportKeysAsUnknown(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("m9", "feat: x")
	msg.Transport = ""
	if res := s.Handle(context.Background(), msg); res.Outcome != OutcomeFiled {
		t.Fatalf("outcome = %s (%v)", res.Outcome, res.Err)
	}
	if !strings.Contains(filer.drafts[0].Body, ProvenanceMarkerPrefix+"transport=unknown ") {
		t.Errorf("body = %q, want transport=unknown", filer.drafts[0].Body)
	}
}

func TestHandle_ReplyUsesNumberWhenFilerHasNoURL(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	msg := ownerMessage("m10", "feat: x")
	s.seen.Record("discord:m10", Filed{Number: 12})
	res := s.Handle(context.Background(), msg)
	if res.Outcome != OutcomeReplayed || res.Reply != "Already filed as #12" {
		t.Fatalf("outcome=%s reply=%q", res.Outcome, res.Reply)
	}
	if replyFor(Filed{Number: 3}, false) != "Filed #3" {
		t.Errorf("replyFor = %q", replyFor(Filed{Number: 3}, false))
	}
}

func TestHandle_InflightClaimReportsReplayed(t *testing.T) {
	filer := &fakeFiler{}
	s := newTestService(t, filer)
	if !s.claim("discord:m11") {
		t.Fatal("first claim must succeed")
	}
	res := s.Handle(context.Background(), ownerMessage("m11", "feat: busy"))
	if res.Outcome != OutcomeReplayed || len(filer.drafts) != 0 {
		t.Fatalf("outcome=%s filed=%d; an in-flight id must not file again", res.Outcome, len(filer.drafts))
	}
	s.release("discord:m11")
	if res := s.Handle(context.Background(), ownerMessage("m11", "feat: busy")); res.Outcome != OutcomeFiled {
		t.Fatalf("after release the message must file; got %s", res.Outcome)
	}
}

func TestNewService_NormalizesBindingsAndChannels(t *testing.T) {
	s, err := NewService(Config{
		Bindings: map[string]Binding{" chan-1 ": {Repo: " acme/widgets "}, "": {Repo: "dropped/empty"}},
		Filer:    &fakeFiler{},
	})
	if err != nil {
		t.Fatal(err)
	}
	chans := s.Channels()
	if len(chans) != 1 || chans[0] != "chan-1" {
		t.Fatalf("Channels() = %v, want [chan-1]", chans)
	}
	if s.bindings["chan-1"].Repo != "acme/widgets" {
		t.Errorf("repo = %q, want trimmed", s.bindings["chan-1"].Repo)
	}
	if s.seen == nil || s.logger == nil || s.now == nil {
		t.Error("nil Seen/Logger/Now must get defaults")
	}
}

func TestOutcome_String(t *testing.T) {
	for o, want := range map[Outcome]string{OutcomeFiled: "filed", OutcomeReplayed: "replayed", OutcomeRefused: "refused", OutcomeRejected: "rejected", OutcomeFailed: "failed", Outcome(99): "outcome(99)"} {
		if got := o.String(); got != want {
			t.Errorf("Outcome(%d).String() = %q, want %q", int(o), got, want)
		}
	}
}

func TestOneLine_AppendsPeriod(t *testing.T) {
	if got := oneLine(errors.New("already ends.")); got != "already ends." {
		t.Errorf("oneLine = %q", got)
	}
	if got := oneLine(errors.New("  bare \nrest")); got != "bare." {
		t.Errorf("oneLine = %q", got)
	}
}

func TestNewService_RequiresFiler(t *testing.T) {
	if _, err := NewService(Config{}); !errors.Is(err, ErrNoFiler) {
		t.Fatalf("err = %v, want ErrNoFiler", err)
	}
}
