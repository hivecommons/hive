package prnotice

import (
	"io"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Deterministic fixtures: a pinned clock, a sender that records what it
// was asked to send, and an audit sink. No test in this package sleeps or
// reads the wall clock.

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{now: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type sentMsg struct {
	Ref   ChannelRef
	Title string
	Body  string
	Prio  int
}

type fakeSender struct {
	mu       sync.Mutex
	msgs     []sentMsg
	attempts int
	// fail decides the outcome of each attempt (1-based). Nil means the
	// channel always accepts.
	fail func(attempt int, ref ChannelRef) error
}

func (s *fakeSender) Send(ref ChannelRef, title, body string, prio int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	if s.fail != nil {
		if err := s.fail(s.attempts, ref); err != nil {
			return err
		}
	}
	s.msgs = append(s.msgs, sentMsg{Ref: ref, Title: title, Body: body, Prio: prio})
	return nil
}

func (s *fakeSender) sent() []sentMsg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentMsg(nil), s.msgs...)
}

func (s *fakeSender) count() int { return len(s.sent()) }

type auditLog struct {
	mu   sync.Mutex
	rows []AuditRow
}

func (a *auditLog) add(r AuditRow) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, r)
}

func (a *auditLog) all() []AuditRow {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]AuditRow(nil), a.rows...)
}

func (a *auditLog) withAction(action string) []AuditRow {
	var out []AuditRow
	for _, r := range a.all() {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

func (a *auditLog) withReason(reason Reason) []AuditRow {
	var out []AuditRow
	for _, r := range a.all() {
		if r.Action == ActionSuppressed && r.Reason == reason {
			out = append(out, r)
		}
	}
	return out
}

type testOptions struct {
	path           string
	settle         time.Duration
	burstThreshold int
	burstPeriod    time.Duration
	enabled        func() bool
	channelOK      func(ChannelRef) bool
}

type harness struct {
	t      *testing.T
	clock  *fakeClock
	sender *fakeSender
	audit  *auditLog
	eng    *Engine
}

func newHarness(t *testing.T, o testOptions) *harness {
	t.Helper()
	h := &harness{
		t:      t,
		clock:  newFakeClock(time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)),
		sender: &fakeSender{},
		audit:  &auditLog{},
	}
	opts := Options{
		Path:           o.path,
		Clock:          h.clock,
		Sender:         h.sender,
		Audit:          h.audit.add,
		SettleWindow:   o.settle,
		BurstThreshold: o.burstThreshold,
		BurstPeriod:    o.burstPeriod,
		Enabled:        o.enabled,
		ChannelEnabled: o.channelOK,
		Logger:         testLogger(),
	}
	eng, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.eng = eng
	return h
}

// reload returns a second engine over the same file, as a restart would.
func (h *harness) reload(o testOptions) *harness {
	h.t.Helper()
	o.path = h.eng.Store().Path()
	return newHarness(h.t, o)
}

func (h *harness) setPrefs(p UserPrefs) {
	h.t.Helper()
	if err := h.eng.Store().SetPrefs(p); err != nil {
		h.t.Fatalf("SetPrefs(%s): %v", p.User, err)
	}
}

func (h *harness) mustHandle(transition Transition, a Attrs) int {
	h.t.Helper()
	sends, err := h.eng.Handle(transition, a)
	if err != nil {
		h.t.Fatalf("Handle(%s, %+v): %v", transition, a, err)
	}
	return sends
}

func (h *harness) flush(v visits) FlushResult {
	h.t.Helper()
	res, err := h.eng.Flush(h.clock.Now(), v.lookup)
	if err != nil {
		h.t.Fatalf("Flush: %v", err)
	}
	return res
}

type visits map[string]StageVisit

func (v visits) lookup(k Key) (StageVisit, bool) {
	s, ok := v[PRKey(k.Repo, k.Number)]
	return s, ok
}

func userPrefs(user string, watches []string, events map[string]EventPref) UserPrefs {
	p := UserPrefs{User: user, Watches: append([]string(nil), watches...)}
	if len(events) > 0 {
		p.Events = map[string]*EventPref{}
		for name, pref := range events {
			cp := pref
			cp.Channels = append([]ChannelRef(nil), pref.Channels...)
			cp.Repos = append([]string(nil), pref.Repos...)
			cp.Stages = append([]string(nil), pref.Stages...)
			cp.Authors = append([]string(nil), pref.Authors...)
			cp.AuthorKinds = append([]string(nil), pref.AuthorKinds...)
			p.Events[name] = &cp
		}
	}
	return p
}

func ntfyPref() EventPref {
	return EventPref{Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}}
}

func slackPref() EventPref {
	return EventPref{Enabled: true, Channels: []ChannelRef{{Kind: ChannelSlack}}}
}

func mergeAttrs(number int) Attrs {
	return Attrs{
		Repo:       "acme/hive",
		Number:     number,
		Title:      "Do the thing",
		URL:        "https://github.com/acme/hive/pull/" + strconv.Itoa(number),
		Author:     "alice",
		AuthorKind: "person",
		MergedBy:   "clubanderson",
		MergePath:  "sweep",
	}
}

func stageAttrs(from, to string, entered time.Time) Attrs {
	return Attrs{
		Repo:       "acme/hive",
		Number:     7,
		Title:      "Build the notice store",
		URL:        "https://github.com/acme/hive/pull/7",
		Author:     "bob",
		AuthorKind: "clanker",
		FromStage:  from,
		ToStage:    to,
		EnteredAt:  entered,
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
