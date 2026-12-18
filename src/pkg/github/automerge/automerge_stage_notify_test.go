package automerge

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// fakeStageEmitter is the dispatcher stand-in for the stage-pass notification
// tests: it records every emitted stage change in order.
type fakeStageEmitter struct {
	mu     sync.Mutex
	events []hooks.StageChange
}

func (f *fakeStageEmitter) emit(change hooks.StageChange) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, change)
}

func (f *fakeStageEmitter) take() []hooks.StageChange {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.events
	f.events = nil
	return out
}

// notifyPR is a stage fixture PR carrying the identity the emitted event
// reports (title, URL, author) so the tests assert those too.
func notifyPR(number int, labels ...string) *gh.PullRequest {
	pr := stagePR(number, labels...)
	pr.Title = gh.Ptr("Emit stage changes")
	pr.HTMLURL = gh.Ptr(fmt.Sprintf("https://github.com/acme/widget/pull/%d", number))
	pr.User = &gh.User{Login: gh.Ptr("octo")}
	return pr
}

type notifyHarness struct {
	t       *testing.T
	e       *Engine
	clock   *contributorLaneClock
	api     *stageAPI
	store   *stagelabels.Store
	emitter *fakeStageEmitter
}

const notifyPRNumber = 9

func newNotifyHarness(t *testing.T) *notifyHarness {
	t.Helper()
	api := &stageAPI{labels: map[string]string{}}
	for _, d := range stagelabels.AllLabelDefs() {
		api.labels[d.Name] = d.Color
	}
	srv := newStageAPI(t, api)
	t.Cleanup(srv.Close)
	clock := &contributorLaneClock{at: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)}
	e, _, store := newStageEngine(t, srv.URL, clock)
	// Fresh stall tracker per case: production shares it process-wide, but a
	// test that shared it with its neighbours could not pin a first pass.
	e.stallSeen = newStageStallSeen()
	emitter := &fakeStageEmitter{}
	e.stageChangeEmitter = emitter.emit
	return &notifyHarness{t: t, e: e, clock: clock, api: api, store: store, emitter: emitter}
}

// observe feeds one self-lane observation through ApplyStageLabels, as the
// sweep lanes do.
func (h *notifyHarness) observe(reason string, labels ...string) {
	h.t.Helper()
	pr := notifyPR(notifyPRNumber, labels...)
	h.e.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", pr, reason, false, nil)
	h.e.noteStageRole("acme", "widget", notifyPRNumber, stagelabels.RoleTrusted)
	if _, err := h.e.ApplyStageLabels(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *notifyHarness) key() string { return stageKey("acme", "widget", notifyPRNumber) }

// TestApplyStageLabelsEmitsPRStageChanged is the #25211 contract for the stage
// pass: one event per observed move, none for a repeat, a stalled flip each
// way, silence on the first pass after a restart, and events independent of
// the gated GitHub label write.
func TestApplyStageLabelsEmitsPRStageChanged(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, h *notifyHarness)
	}{
		{
			name: "a stage change fires once with from and to",
			run: func(t *testing.T, h *notifyHarness) {
				// No record yet: the PR enters the pipeline.
				h.observe("head-changed-since-eval")
				events := h.emitter.take()
				if len(events) != 1 {
					t.Fatalf("first observation emitted %d events, want 1: %+v", len(events), events)
				}
				got := events[0]
				if got.From != "" || got.To != stagelabels.MergeQueue.Slug() {
					t.Fatalf("from/to = %q/%q, want \"\"/%q", got.From, got.To, stagelabels.MergeQueue.Slug())
				}
				if got.Repo != "acme/widget" || got.Number != notifyPRNumber {
					t.Fatalf("identity = %s#%d, want acme/widget#%d", got.Repo, got.Number, notifyPRNumber)
				}
				if got.Title != "Emit stage changes" || got.URL == "" || got.Author != "octo" {
					t.Fatalf("PR attrs not carried: %+v", got)
				}
				if got.EnteredAt.IsZero() || !got.EnteredAt.Equal(h.clock.at) {
					t.Fatalf("entered_at = %v, want the pass clock %v", got.EnteredAt, h.clock.at)
				}
				if !got.ObservedAt.Equal(h.clock.at) {
					t.Fatalf("observed_at = %v, want %v", got.ObservedAt, h.clock.at)
				}

				// A real move fires one event carrying the old and new stages.
				h.clock.advance(time.Minute)
				h.observe("check-failing:unit", "stage/100-merge-queue", "role/trusted", "author/human")
				events = h.emitter.take()
				var move *hooks.StageChange
				for i := range events {
					if events[i].From != stageStalledSlug && events[i].To != stageStalledSlug {
						move = &events[i]
					}
				}
				if move == nil || move.From != stagelabels.MergeQueue.Slug() || move.To != stagelabels.Fixing.Slug() {
					t.Fatalf("stage move event missing: %+v", events)
				}
			},
		},
		{
			name: "a repeat observation fires nothing",
			run: func(t *testing.T, h *notifyHarness) {
				h.observe("head-changed-since-eval")
				h.emitter.take()
				labels := []string{"stage/100-merge-queue", "role/trusted", "author/human"}
				h.observe("head-changed-since-eval", labels...)
				h.observe("head-changed-since-eval", labels...)
				if events := h.emitter.take(); len(events) != 0 {
					t.Fatalf("repeat observations emitted %+v, want none", events)
				}
			},
		},
		{
			name: "entering stalled fires once and staying stalled fires none",
			run: func(t *testing.T, h *notifyHarness) {
				h.observe("head-changed-since-eval")
				h.emitter.take()
				labels := []string{"stage/100-merge-queue", "role/trusted", "author/human"}

				h.clock.advance(2 * time.Hour)
				h.observe("head-changed-since-eval", labels...)
				if events := h.emitter.take(); len(events) != 0 {
					t.Fatalf("stalled before the dwell: %+v", events)
				}

				h.clock.advance(2 * time.Hour)
				h.observe("head-changed-since-eval", labels...)
				events := h.emitter.take()
				if len(events) != 1 || events[0].From != stagelabels.MergeQueue.Slug() || events[0].To != stageStalledSlug {
					t.Fatalf("entering stalled = %+v, want one merge-queue→stalled", events)
				}

				h.clock.advance(time.Hour)
				h.observe("head-changed-since-eval", append(labels, "stage/stalled")...)
				if events := h.emitter.take(); len(events) != 0 {
					t.Fatalf("still stalled emitted %+v, want none", events)
				}
			},
		},
		{
			name: "leaving stalled fires once",
			run: func(t *testing.T, h *notifyHarness) {
				h.observe("head-changed-since-eval")
				h.emitter.take()
				h.clock.advance(4 * time.Hour)
				h.observe("head-changed-since-eval", "stage/100-merge-queue", "role/trusted", "author/human")
				if events := h.emitter.take(); len(events) != 1 || events[0].To != stageStalledSlug {
					t.Fatalf("entering stalled = %+v, want one stalled event", events)
				}

				h.clock.advance(time.Minute)
				h.observe("check-failing:unit", "stage/100-merge-queue", "stage/stalled", "role/trusted", "author/human")
				events := h.emitter.take()
				var leave *hooks.StageChange
				for i := range events {
					if events[i].From == stageStalledSlug {
						leave = &events[i]
					}
				}
				if leave == nil || leave.To != stagelabels.Fixing.Slug() {
					t.Fatalf("leaving stalled missing: %+v", events)
				}
			},
		},
		{
			name: "the first pass after a restart fires nothing for an already stalled PR",
			run: func(t *testing.T, h *notifyHarness) {
				// The process starts with a durable record already past its
				// dwell: the first pass seeds the tracker silently.
				h.store.ObserveHead(h.key(), "sha", stagelabels.MergeQueue, "head-changed-since-eval")
				h.clock.advance(4 * time.Hour)
				h.observe("head-changed-since-eval", "stage/100-merge-queue", "stage/stalled", "role/trusted", "author/human")
				if events := h.emitter.take(); len(events) != 0 {
					t.Fatalf("first pass emitted %+v, want none", events)
				}
				// A later pass that sees the flag clear still reports the flip.
				h.clock.advance(time.Minute)
				h.observe("check-failing:unit", "stage/100-merge-queue", "stage/stalled", "role/trusted", "author/human")
				events := h.emitter.take()
				if len(events) == 0 {
					t.Fatal("leaving stalled after the seeded first pass fired nothing")
				}
			},
		},
		{
			name: "events fire with stage write-back disabled",
			run: func(t *testing.T, h *notifyHarness) {
				// Shadow mode derives but writes nothing to GitHub.
				h.e.stageEngine = &stageengine.Options{Mode: stageengine.ModeShadow}
				h.observe("head-changed-since-eval")
				events := h.emitter.take()
				if len(events) != 1 || events[0].To != stagelabels.MergeQueue.Slug() {
					t.Fatalf("shadow-mode events = %+v, want one stage event", events)
				}
				if len(h.api.added) != 0 || len(h.api.removed) != 0 {
					t.Fatalf("shadow mode wrote stage labels: added=%v removed=%v, want none", h.api.added, h.api.removed)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, newNotifyHarness(t))
		})
	}
}
