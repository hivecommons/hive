package hooks

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/prnotice"
)

// prNoticeSend is one notice the fake channel accepted.
type prNoticeSend struct {
	ref   prnotice.ChannelRef
	title string
	body  string
}

// fakePRChannel is the test Sender: it records every notice instead of
// talking to a real channel.
type fakePRChannel struct {
	mu    sync.Mutex
	sends []prNoticeSend
	err   error
}

func (f *fakePRChannel) Send(ref prnotice.ChannelRef, title, body string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sends = append(f.sends, prNoticeSend{ref: ref, title: title, body: body})
	return nil
}

func (f *fakePRChannel) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sends)
}

func (f *fakePRChannel) snapshot() []prNoticeSend {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]prNoticeSend(nil), f.sends...)
}

// fakeHookNotifier records fan-out notifications, so a test can prove a plain
// notify hook still uses the old path.
type fakeHookNotifier struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeHookNotifier) Send(title, _ string, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, title)
}

func (f *fakeHookNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func routeTestLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// watchedOperator seeds one operator who watches the test PR and enabled
// every event on one channel.
func watchedOperator(t *testing.T, engine *prnotice.Engine, repo string, number int, channels ...prnotice.ChannelRef) {
	t.Helper()
	if len(channels) == 0 {
		channels = []prnotice.ChannelRef{{Kind: prnotice.ChannelNtfy}}
	}
	events := map[string]*prnotice.EventPref{}
	for _, ev := range prnotice.AllEvents {
		events[ev] = &prnotice.EventPref{Enabled: true, Channels: channels}
	}
	if err := engine.Store().SetPrefs(prnotice.UserPrefs{
		User:    "ops",
		Watches: []string{prnoticeOccurrenceKey(repo, number)},
		Events:  events,
	}); err != nil {
		t.Fatalf("seed prefs: %v", err)
	}
}

func prnoticeOccurrenceKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + itoa(number)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// routeDispatcher compiles one notify hook and installs the engine.
func routeDispatcher(t *testing.T, engine *prnotice.Engine, notifier Notifier, hook Hook) *Dispatcher {
	t.Helper()
	reg, err := Compile([]Hook{hook})
	if err != nil {
		t.Fatalf("compile hook: %v", err)
	}
	opts := []Option{}
	if engine != nil {
		opts = append(opts, WithPRNotifier(engine))
	}
	if notifier != nil {
		opts = append(opts, WithNotifier(notifier))
	}
	return NewDispatcher(reg, routeTestLogger(), opts...)
}

func mergePayload() Payload {
	return Payload{
		Transition: TransitionPRMerged,
		Repo:       "acme/widget",
		Attrs: map[string]string{
			"number":      "7",
			"title":       "Fix the widget",
			"url":         "https://example.test/acme/widget/pull/7",
			"author":      "alice",
			"author_kind": "human",
			"merged_by":   "bob",
			"merge_path":  "queue",
		},
	}
}

// TestNotifyRouteOperatorsPerTransition proves each PR transition reaches the
// watched operator's channel exactly once through the real engine.
func TestNotifyRouteOperatorsPerTransition(t *testing.T) {
	newEngine := func(enabled bool) (*prnotice.Engine, *fakePRChannel, *time.Time) {
		now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
		ch := &fakePRChannel{}
		engine, err := prnotice.New(prnotice.Options{
			Clock:          prnotice.ClockFunc(func() time.Time { return now }),
			Sender:         ch,
			Enabled:        func() bool { return enabled },
			SettleWindow:   time.Minute,
			BurstThreshold: -1, // coalescing off for the test
		})
		if err != nil {
			t.Fatalf("engine: %v", err)
		}
		return engine, ch, &now
	}

	t.Run("merged", func(t *testing.T) {
		engine, ch, _ := newEngine(true)
		watchedOperator(t, engine, "acme/widget", 7)
		d := routeDispatcher(t, engine, nil, Hook{
			Name: "pr-merged", On: TransitionPRMerged, Action: ActionNotify,
			Params: map[string]string{NotifyParamRoute: NotifyRouteOperators},
		})
		d.Fire(context.Background(), mergePayload())
		d.Wait()
		if got := ch.count(); got != 1 {
			t.Fatalf("merged should send exactly once, got %d", got)
		}
		if s := ch.snapshot()[0]; s.ref.Kind != prnotice.ChannelNtfy ||
			!strings.Contains(s.title, "#7") || !strings.Contains(s.body, "acme/widget") {
			t.Errorf("unexpected send: %+v", s)
		}
	})

	t.Run("closed", func(t *testing.T) {
		engine, ch, _ := newEngine(true)
		watchedOperator(t, engine, "acme/widget", 7)
		d := routeDispatcher(t, engine, nil, Hook{
			Name: "pr-closed", On: TransitionPRClosed, Action: ActionNotify,
			Params: map[string]string{NotifyParamRoute: NotifyRouteOperators},
		})
		d.Fire(context.Background(), Payload{
			Transition: TransitionPRClosed,
			Repo:       "acme/widget",
			Attrs: map[string]string{
				"number": "7", "title": "Fix the widget", "author": "alice",
				"author_kind": "human", "closed_by": "carol",
			},
		})
		d.Wait()
		if got := ch.count(); got != 1 {
			t.Fatalf("closed should send exactly once, got %d", got)
		}
	})

	t.Run("stage settled", func(t *testing.T) {
		engine, ch, now := newEngine(true)
		watchedOperator(t, engine, "acme/widget", 7)
		d := routeDispatcher(t, engine, nil, Hook{
			Name: "pr-stage", On: TransitionPRStageChanged, Action: ActionNotify,
			Params: map[string]string{NotifyParamRoute: NotifyRouteOperators},
		})
		entered := now.Add(-time.Second)
		d.Fire(context.Background(), Payload{
			Transition: TransitionPRStageChanged,
			Repo:       "acme/widget",
			Attrs: map[string]string{
				"number": "7", "title": "Fix the widget", "author": "alice",
				"author_kind": "human", "from_stage": "review-pending",
				"to_stage": "needs-author", "entered_at": entered.Format(time.RFC3339),
				"observed_at": now.Format(time.RFC3339),
			},
		})
		d.Wait()
		if got := ch.count(); got != 0 {
			t.Fatalf("a stage notice must wait for its settle window, got %d sends", got)
		}
		engine.MarkStagePass(now.Add(time.Second))
		if _, err := engine.Flush(now.Add(2*time.Minute), func(prnotice.Key) (prnotice.StageVisit, bool) {
			return prnotice.StageVisit{Stage: "needs-author", EnteredAt: entered}, true
		}); err != nil {
			t.Fatalf("flush: %v", err)
		}
		if got := ch.count(); got != 1 {
			t.Fatalf("a settled stage notice should send exactly once, got %d", got)
		}
	})

	t.Run("stalled settled", func(t *testing.T) {
		engine, ch, now := newEngine(true)
		watchedOperator(t, engine, "acme/widget", 7)
		d := routeDispatcher(t, engine, nil, Hook{
			Name: "pr-stalled", On: TransitionPRStageChanged, Action: ActionNotify,
			Params: map[string]string{NotifyParamRoute: NotifyRouteOperators},
		})
		entered := now.Add(-time.Second)
		d.Fire(context.Background(), Payload{
			Transition: TransitionPRStageChanged,
			Repo:       "acme/widget",
			Attrs: map[string]string{
				"number": "7", "title": "Fix the widget", "author": "alice",
				"author_kind": "human", "from_stage": "review-pending",
				"to_stage": prnotice.StalledStage, "entered_at": entered.Format(time.RFC3339),
				"observed_at": now.Format(time.RFC3339),
			},
		})
		d.Wait()
		engine.MarkStagePass(now.Add(time.Second))
		if _, err := engine.Flush(now.Add(2*time.Minute), func(prnotice.Key) (prnotice.StageVisit, bool) {
			return prnotice.StageVisit{Stage: "review-pending", EnteredAt: entered, Stalled: true}, true
		}); err != nil {
			t.Fatalf("flush: %v", err)
		}
		if got := ch.count(); got != 1 {
			t.Fatalf("a settled stalled notice should send exactly once, got %d", got)
		}
	})
}

// TestNotifyRouteOperatorsDisabledSendsNothing: an off hive resolves nobody
// and delivers nothing, even for a watched PR.
func TestNotifyRouteOperatorsDisabledSendsNothing(t *testing.T) {
	ch := &fakePRChannel{}
	engine, err := prnotice.New(prnotice.Options{
		Clock:   prnotice.ClockFunc(func() time.Time { return time.Now() }),
		Sender:  ch,
		Enabled: func() bool { return false },
	})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	watchedOperator(t, engine, "acme/widget", 7)
	d := routeDispatcher(t, engine, nil, Hook{
		Name: "pr-merged", On: TransitionPRMerged, Action: ActionNotify,
		Params: map[string]string{NotifyParamRoute: NotifyRouteOperators},
	})
	d.Fire(context.Background(), mergePayload())
	d.Wait()
	if got := ch.count(); got != 0 {
		t.Fatalf("a disabled hive must send nothing, got %d", got)
	}
}

// TestNotifyRouteOperatorsChannelsScopeDelivery proves params.channels is
// applied, not only validated: an operator on ntfy and slack hears a
// channels: "slack" hook on slack alone, and the same notice without the
// parameter reaches both.
func TestNotifyRouteOperatorsChannelsScopeDelivery(t *testing.T) {
	newEngine := func() (*prnotice.Engine, *fakePRChannel) {
		ch := &fakePRChannel{}
		engine, err := prnotice.New(prnotice.Options{
			Clock:          prnotice.ClockFunc(func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) }),
			Sender:         ch,
			Enabled:        func() bool { return true },
			BurstThreshold: -1,
		})
		if err != nil {
			t.Fatalf("engine: %v", err)
		}
		watchedOperator(t, engine, "acme/widget", 7,
			prnotice.ChannelRef{Kind: prnotice.ChannelNtfy},
			prnotice.ChannelRef{Kind: prnotice.ChannelSlack, Name: "ops-room"})
		return engine, ch
	}

	engine, ch := newEngine()
	d := routeDispatcher(t, engine, nil, Hook{
		Name: "pr-merged-slack", On: TransitionPRMerged, Action: ActionNotify,
		Params: map[string]string{NotifyParamRoute: NotifyRouteOperators, NotifyParamChannels: "Slack"},
	})
	d.Fire(context.Background(), mergePayload())
	d.Wait()
	sends := ch.snapshot()
	if len(sends) != 1 || sends[0].ref.Kind != prnotice.ChannelSlack || sends[0].ref.Name != "ops-room" {
		t.Fatalf("channels: slack should deliver on the operator's slack channel only, got %+v", sends)
	}

	engine, ch = newEngine()
	d = routeDispatcher(t, engine, nil, Hook{
		Name: "pr-merged", On: TransitionPRMerged, Action: ActionNotify,
		Params: map[string]string{NotifyParamRoute: NotifyRouteOperators},
	})
	d.Fire(context.Background(), mergePayload())
	d.Wait()
	if got := ch.count(); got != 2 {
		t.Fatalf("without channels the same operator hears it on both channels, got %d", got)
	}
}

// TestNotifyWithoutRouteKeepsFanOut: a notify hook without the new parameters
// behaves exactly as before and never touches the notice engine.
func TestNotifyWithoutRouteKeepsFanOut(t *testing.T) {
	ch := &fakePRChannel{}
	engine, err := prnotice.New(prnotice.Options{
		Clock:   prnotice.ClockFunc(func() time.Time { return time.Now() }),
		Sender:  ch,
		Enabled: func() bool { return true },
	})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	watchedOperator(t, engine, "acme/widget", 7)
	fan := &fakeHookNotifier{}
	d := routeDispatcher(t, engine, fan, Hook{
		Name: "plain", On: TransitionPRMerged, Action: ActionNotify,
	})
	d.Fire(context.Background(), mergePayload())
	d.Wait()
	if got := fan.count(); got != 1 {
		t.Fatalf("a plain notify hook should fan out once, got %d", got)
	}
	if got := ch.count(); got != 0 {
		t.Fatalf("a plain notify hook must not reach the notice engine, got %d", got)
	}
}

// TestNotifyRateLimitAuditsNotice proves a rate-limited operator hook writes
// both the hook rate-limit row and a notice rate_limit suppression row.
func TestNotifyRateLimitAuditsNotice(t *testing.T) {
	ch := &fakePRChannel{}
	var rateLimitRows int
	engine, err := prnotice.New(prnotice.Options{
		Clock:   prnotice.ClockFunc(func() time.Time { return time.Now() }),
		Sender:  ch,
		Enabled: func() bool { return true },
		Audit: func(row prnotice.AuditRow) {
			if row.Reason == prnotice.ReasonRateLimit {
				rateLimitRows++
			}
		},
	})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	watchedOperator(t, engine, "acme/widget", 7)
	d := routeDispatcher(t, engine, nil, Hook{
		Name: "pr-merged", On: TransitionPRMerged, Action: ActionNotify,
		RateLimitPerMinute: 1,
		Params:             map[string]string{NotifyParamRoute: NotifyRouteOperators},
	})
	d.Fire(context.Background(), mergePayload())
	d.Wait()
	d.Fire(context.Background(), mergePayload())
	d.Wait()
	if got := ch.count(); got != 1 {
		t.Fatalf("only the first firing may deliver, got %d", got)
	}
	if rateLimitRows == 0 {
		t.Fatal("a rate-limited operator notice must write a notify_pr_suppressed rate_limit row")
	}
}

// TestNotifyRouteValidation pins the load-time parameter contract.
func TestNotifyRouteValidation(t *testing.T) {
	base := Hook{Name: "h", On: TransitionPRMerged, Action: ActionNotify}
	with := func(params map[string]string) Hook {
		h := base
		h.Params = params
		return h
	}
	cases := []struct {
		name    string
		params  map[string]string
		wantErr bool
	}{
		{"operators route", map[string]string{NotifyParamRoute: "operators"}, false},
		{"operators with channels", map[string]string{NotifyParamRoute: "operators", NotifyParamChannels: "ntfy,slack"}, false},
		{"unknown route", map[string]string{NotifyParamRoute: "everyone"}, true},
		{"unknown channel", map[string]string{NotifyParamRoute: "operators", NotifyParamChannels: "carrier-pigeon"}, true},
		{"channels without route", map[string]string{NotifyParamChannels: "ntfy"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile([]Hook{with(tc.params)})
			if tc.wantErr && err == nil {
				t.Fatalf("expected a validation error for %v", tc.params)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}
