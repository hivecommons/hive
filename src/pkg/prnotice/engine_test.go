package prnotice

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettleFlapSendsNothingAndSettledStageSendsOnce(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{
		EventSentBack: ntfyPref(),
	}))
	t0 := h.clock.Now()

	// Enter needs-author: parked, nothing sent.
	if sends := h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0)); sends != 0 {
		t.Fatalf("a stage event sent %d notices immediately; want 0", sends)
	}
	if got := h.sender.count(); got != 0 {
		t.Fatalf("sender saw %d notices before the settle window; want 0", got)
	}
	if got := len(h.eng.Store().Pendings()); got != 1 {
		t.Fatalf("pending items = %d; want 1", got)
	}

	// Flap away and back inside the window: the PR is in needs-author
	// again, but at a newer entered_at.
	h.clock.Advance(2 * time.Minute)
	h.mustHandle(TransitionStageChanged, stageAttrs("071-needs-author", "070-fixing", t0.Add(2*time.Minute)))
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0.Add(3*time.Minute)))

	h.eng.MarkStagePass(t0.Add(time.Minute))
	visits := visits{"acme/hive#7": {Stage: "071-needs-author", EnteredAt: t0.Add(3 * time.Minute)}}

	// The first visit is due at t0+5m but its entered_at no longer
	// matches: the flap sends nothing.
	h.clock.Advance(3 * time.Minute)
	res := h.flush(visits)
	if got := h.sender.count(); got != 0 {
		t.Fatalf("the flap sent %d notices; want 0", got)
	}
	if got := len(h.audit.withReason(ReasonSettle)); got != 1 {
		t.Fatalf("settle suppression rows = %d; want 1", got)
	}
	if res.Pending != 1 {
		t.Fatalf("flush left pending = %d; want 1", res.Pending)
	}

	// The second visit settles and is sent exactly once.
	h.clock.Advance(4 * time.Minute)
	res = h.flush(visits)
	if res.Delivered != 1 {
		t.Fatalf("settled flush delivered %d channel sends; want 1", res.Delivered)
	}
	msgs := h.sender.sent()
	if len(msgs) != 1 {
		t.Fatalf("sender saw %d notices; want 1", len(msgs))
	}
	body := msgs[0].Body
	for _, want := range []string{
		"repo: acme/hive",
		"pr: #7 Build the notice store",
		"url: https://github.com/acme/hive/pull/7",
		"author: bob (contributor clanker)",
		"stage: 070-fixing -> 071-needs-author",
		"for: @ops",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("stage notice body missing %q:\n%s", want, body)
		}
	}
	if got := len(h.audit.withAction(ActionSent)); got != 1 {
		t.Fatalf("sent audit rows = %d; want 1", got)
	}

	// Another flush sends nothing: the occurrence is spent.
	h.clock.Advance(time.Minute)
	h.flush(visits)
	if got := h.sender.count(); got != 1 {
		t.Fatalf("a second flush sent again; total %d, want 1", got)
	}
}

func TestFlushWaitsForAStagePassSinceStart(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0))
	visits := visits{"acme/hive#7": {Stage: "071-needs-author", EnteredAt: t0}}

	h.clock.Advance(10 * time.Minute)
	res := h.flush(visits)
	if got := h.sender.count(); got != 0 {
		t.Fatalf("flush sent %d notices before any stage pass; want 0", got)
	}
	if res.Pending != 1 {
		t.Fatalf("pending = %d; want 1 (waiting for a stage pass)", res.Pending)
	}

	h.eng.MarkStagePass(h.clock.Now())
	res = h.flush(visits)
	if got := h.sender.count(); got != 1 {
		t.Fatalf("flush after a stage pass sent %d notices; want 1", got)
	}
	if res.Pending != 0 {
		t.Fatalf("pending after delivery = %d; want 0", res.Pending)
	}
}

func TestMergeSkipsSettleAndRendersMergerPath(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))

	if sends := h.mustHandle(TransitionMerged, mergeAttrs(3)); sends != 1 {
		t.Fatalf("merge delivered %d sends; want 1 immediately", sends)
	}
	if got := len(h.eng.Store().Pendings()); got != 0 {
		t.Fatalf("a merge parked %d pending items; want 0", got)
	}
	msgs := h.sender.sent()
	if len(msgs) != 1 {
		t.Fatalf("sender saw %d notices; want 1", len(msgs))
	}
	if !strings.Contains(msgs[0].Title, "PR #3 merged") {
		t.Errorf("merge title = %q; want it to name the merge", msgs[0].Title)
	}
	for _, want := range []string{
		"repo: acme/hive",
		"pr: #3 Do the thing",
		"url: https://github.com/acme/hive/pull/3",
		"author: alice (person)",
		"merged by: clubanderson",
		"merge path: sweep",
		"for: @ops",
	} {
		if !strings.Contains(msgs[0].Body, want) {
			t.Errorf("merge body missing %q:\n%s", want, msgs[0].Body)
		}
	}
	if msgs[0].Prio != PriorityHigh {
		t.Errorf("merge priority = %d; want %d", msgs[0].Prio, PriorityHigh)
	}
}

func TestCloseRendersCloser(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#4"}, map[string]EventPref{EventClosed: ntfyPref()}))
	a := mergeAttrs(4)
	a.ClosedBy = "alice"
	h.mustHandle(TransitionClosed, a)
	msgs := h.sender.sent()
	if len(msgs) != 1 {
		t.Fatalf("sender saw %d notices; want 1", len(msgs))
	}
	if !strings.Contains(msgs[0].Body, "closed by: alice") {
		t.Errorf("close body missing the closer:\n%s", msgs[0].Body)
	}
	if !strings.Contains(msgs[0].Title, "closed without merging") {
		t.Errorf("close title = %q", msgs[0].Title)
	}
}

func TestDedupeAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	h := newHarness(t, testOptions{path: path, settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h.sender.count(); got != 1 {
		t.Fatalf("first delivery sent %d; want 1", got)
	}

	h2 := h.reload(testOptions{settle: -1})
	h2.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h2.sender.count(); got != 0 {
		t.Fatalf("after reload the same occurrence sent %d again; want 0", got)
	}
	rows := h2.audit.withReason(ReasonDedupe)
	if len(rows) == 0 {
		t.Fatal("no dedupe suppression was audited after the reload")
	}
	if rows[0].User != "ops" || rows[0].Channel != ChannelNtfy {
		t.Fatalf("dedupe row = %+v; want user ops on ntfy", rows[0])
	}
}

func TestPendingSurvivesRestartAndSendsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	h := newHarness(t, testOptions{path: path, settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0))

	h2 := h.reload(testOptions{settle: 5 * time.Minute})
	h2.clock.Advance(6 * time.Minute)
	h2.eng.MarkStagePass(h2.clock.Now())
	visits := visits{"acme/hive#7": {Stage: "071-needs-author", EnteredAt: t0}}
	h2.flush(visits)
	if got := h2.sender.count(); got != 1 {
		t.Fatalf("the pending notice sent %d times after a restart; want 1", got)
	}
	h2.flush(visits)
	if got := h2.sender.count(); got != 1 {
		t.Fatalf("the pending notice sent again; total %d, want 1", got)
	}
}

func TestInFlightEntryBecomesDeliveryUnknownOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	st := OpenStore(path, testLogger())
	occ := Occurrence(string(TransitionMerged), "acme/hive", 3, "", now)
	key := LedgerKey(occ, ChannelRef{Kind: ChannelNtfy})
	if err := st.PutLedger(key, LedgerEntry{
		State:      StateInFlight,
		Occurrence: occ,
		Channel:    ChannelNtfy,
		Event:      EventMerged,
		Repo:       "acme/hive",
		Number:     3,
		Transition: string(TransitionMerged),
		Users:      []string{"ops"},
		Title:      "in flight",
		At:         now,
	}); err != nil {
		t.Fatalf("PutLedger: %v", err)
	}

	h := newHarness(t, testOptions{path: path, settle: -1})
	rows := h.audit.withReason(ReasonDeliveryUnknown)
	if len(rows) != 1 || rows[0].User != "ops" {
		t.Fatalf("in-flight promotion audited %d rows (%+v); want one for ops", len(rows), rows)
	}
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h.sender.count(); got != 0 {
		t.Fatalf("an unknown outcome was resent %d times; want 0", got)
	}
	if got := len(h.audit.withReason(ReasonDeliveryUnknown)); got < 2 {
		t.Fatalf("delivery_unknown rows = %d; want the load row and a suppression", got)
	}
}

func TestDefiniteFailureIsRetried(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt == 1 {
			return errors.New("connection refused")
		}
		return nil
	}

	h.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h.sender.count(); got != 0 {
		t.Fatalf("a failed send recorded %d messages; want 0", got)
	}
	if got := len(h.audit.withReason(ReasonSendFailed)); got != 1 {
		t.Fatalf("send_failed rows = %d; want 1", got)
	}

	h.flush(visits{})
	if got := h.sender.count(); got != 1 {
		t.Fatalf("retry delivered %d notices; want 1", got)
	}
	if got := len(h.audit.withAction(ActionSent)); got != 1 {
		t.Fatalf("sent rows after retry = %d; want 1", got)
	}

	h.flush(visits{})
	if got := h.sender.attempts; got != 2 {
		t.Fatalf("sender attempts = %d after a successful retry; want 2", got)
	}
}

func TestRateLimitIsAuditedAndLeftRetryable(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt == 1 {
			return ErrRateLimited
		}
		return nil
	}
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	rows := h.audit.withReason(ReasonRateLimit)
	if len(rows) != 1 || rows[0].User != "ops" {
		t.Fatalf("rate_limit rows = %d (%+v); want one for ops", len(rows), rows)
	}
	h.flush(visits{})
	if got := h.sender.count(); got != 1 {
		t.Fatalf("the held notice was not retried: sent %d; want 1", got)
	}
}

func TestDeliveryUnknownOutcomeIsNotResent(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.sender.fail = func(_ int, _ ChannelRef) error { return ErrDeliveryUnknown }
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	h.flush(visits{})
	if got := h.sender.attempts; got != 1 {
		t.Fatalf("an unknown outcome was attempted %d times; want 1", got)
	}
	if got := len(h.audit.withReason(ReasonDeliveryUnknown)); got != 1 {
		t.Fatalf("delivery_unknown rows = %d; want 1", got)
	}
}

func TestDisabledEngineSendsAndParksNothing(t *testing.T) {
	on := false
	h := newHarness(t, testOptions{settle: -1, enabled: func() bool { return on }})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h.sender.count(); got != 0 {
		t.Fatalf("a disabled engine sent %d notices; want 0", got)
	}
	if got := len(h.audit.all()); got != 0 {
		t.Fatalf("a disabled engine audited %d rows; want 0", got)
	}
}

func TestFlushDropsPendingWhenDisabledMidFlight(t *testing.T) {
	on := true
	h := newHarness(t, testOptions{settle: 5 * time.Minute, enabled: func() bool { return on }})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0))
	h.eng.MarkStagePass(t0.Add(time.Minute))

	on = false
	h.clock.Advance(10 * time.Minute)
	h.flush(visits{"acme/hive#7": {Stage: "071-needs-author", EnteredAt: t0}})
	if got := len(h.eng.Store().Pendings()); got != 0 {
		t.Fatalf("pending items after disabling = %d; want 0", got)
	}
	if got := len(h.audit.withReason(ReasonScope)); got != 1 {
		t.Fatalf("scope rows for the dropped pending = %d; want 1", got)
	}
	if got := h.sender.count(); got != 0 {
		t.Fatalf("a disabled hive sent %d notices; want 0", got)
	}
}

func TestOneNoticePerChannelNamesEveryOperator(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	for _, user := range []string{"ana", "bo"} {
		h.setPrefs(userPrefs(user, []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	}
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	msgs := h.sender.sent()
	if len(msgs) != 1 {
		t.Fatalf("two operators on one channel got %d sends; want 1", len(msgs))
	}
	for _, want := range []string{"@ana", "@bo"} {
		if !strings.Contains(msgs[0].Body, want) {
			t.Errorf("shared notice body missing %q:\n%s", want, msgs[0].Body)
		}
	}
	if got := len(h.audit.withAction(ActionSent)); got != 2 {
		t.Fatalf("sent audit rows = %d; want one per operator (2)", got)
	}
}

func TestWatchedPRBeatsFiltersAndUnwatchedNeedsAFilter(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	// watched, with a filter that does not match: still notified.
	h.setPrefs(userPrefs("watcher", []string{"acme/hive#3"}, map[string]EventPref{
		EventMerged: {
			Enabled:  true,
			Channels: []ChannelRef{{Kind: ChannelNtfy}},
			Repos:    []string{"other/repo"},
		},
	}))
	// unwatched, no filters: not notified.
	h.setPrefs(userPrefs("nofilter", nil, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	msgs := h.sender.sent()
	if len(msgs) != 1 {
		t.Fatalf("sends = %d; want 1 (only the watcher)", len(msgs))
	}
	if !strings.Contains(msgs[0].Body, "@watcher") || strings.Contains(msgs[0].Body, "@nofilter") {
		t.Fatalf("wrong audience: %s", msgs[0].Body)
	}
	scope := h.audit.withReason(ReasonScope)
	if len(scope) != 1 || scope[0].User != "nofilter" {
		t.Fatalf("scope rows = %+v; want one for nofilter", scope)
	}
}

func TestNoEventsConfiguredSendsNothing(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, nil))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", h.clock.Now()))
	if got := h.sender.count(); got != 0 {
		t.Fatalf("sends = %d with no event enabled; want 0", got)
	}
	if got := len(h.eng.Store().Pendings()); got != 0 {
		t.Fatalf("pending = %d with no event enabled; want 0", got)
	}
}

func TestStalledPendingUsesHealthIdentity(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventStalled: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStalled, Attrs{
		Repo: "acme/hive", Number: 7, Title: "Stuck", URL: "https://example/pull/7",
		Author: "bob", AuthorKind: "hive", ToStage: StalledStage, EnteredAt: t0,
	})
	h.eng.MarkStagePass(t0.Add(time.Minute))
	h.clock.Advance(6 * time.Minute)
	// Still stalled: delivered.
	h.flush(visits{"acme/hive#7": {Stage: "070-fixing", EnteredAt: t0, Stalled: true}})
	if got := h.sender.count(); got != 1 {
		t.Fatalf("still-stalled notice sent %d times; want 1", got)
	}
	if !strings.Contains(h.sender.sent()[0].Title, "stalled") {
		t.Errorf("stalled title = %q", h.sender.sent()[0].Title)
	}
}

func TestStalledPendingDroppedWhenNoLongerStalled(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventStalled: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStalled, Attrs{
		Repo: "acme/hive", Number: 7, ToStage: StalledStage, EnteredAt: t0,
		Author: "bob", AuthorKind: "hive",
	})
	h.eng.MarkStagePass(t0.Add(time.Minute))
	h.clock.Advance(6 * time.Minute)
	h.flush(visits{"acme/hive#7": {Stage: "070-fixing", EnteredAt: t0, Stalled: false}})
	if got := h.sender.count(); got != 0 {
		t.Fatalf("a recovered stall sent %d notices; want 0", got)
	}
	if got := len(h.audit.withReason(ReasonSettle)); got != 1 {
		t.Fatalf("settle rows = %d; want 1", got)
	}
}

func TestDigestChannelQueuesPerOperator(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{
		EventMerged: {Enabled: true, Digest: true},
	}))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h.sender.count(); got != 0 {
		t.Fatalf("digest-only preference sent %d immediate notices; want 0", got)
	}
	items := h.eng.Store().DigestItems("ops")
	if len(items) != 1 {
		t.Fatalf("digest items = %d; want 1", len(items))
	}
	if items[0].Number != 3 || items[0].Title == "" {
		t.Fatalf("digest item = %+v", items[0])
	}
	if err := h.eng.Store().ClearDigest("ops"); err != nil {
		t.Fatalf("ClearDigest: %v", err)
	}
	if got := len(h.eng.Store().DigestItems("ops")); got != 0 {
		t.Fatalf("digest items after clear = %d; want 0", got)
	}
}

func TestPendingRechecksWatchesAndPreferencesAtFlush(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0))
	h.eng.MarkStagePass(t0.Add(time.Minute))

	// The operator unwatches before the window closes: the PR no longer
	// reaches them, so the settled notice is not sent.
	if err := h.eng.Store().Unwatch("ops", "acme/hive#7"); err != nil {
		t.Fatalf("Unwatch: %v", err)
	}
	h.clock.Advance(6 * time.Minute)
	res := h.flush(visits{"acme/hive#7": {Stage: "071-needs-author", EnteredAt: t0}})
	if got := h.sender.count(); got != 0 {
		t.Fatalf("an unwatched PR sent %d notices; want 0", got)
	}
	if res.Pending != 0 {
		t.Fatalf("pending after the flush = %d; want 0", res.Pending)
	}

	// Turning the event off before the window closes is the same story.
	h2 := newHarness(t, testOptions{settle: 5 * time.Minute})
	h2.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t1 := h2.clock.Now()
	h2.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t1))
	h2.eng.MarkStagePass(t1.Add(time.Minute))
	h2.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{
		EventSentBack: {Enabled: false, Channels: []ChannelRef{{Kind: ChannelNtfy}}},
	}))
	h2.clock.Advance(6 * time.Minute)
	h2.flush(visits{"acme/hive#7": {Stage: "071-needs-author", EnteredAt: t1}})
	if got := h2.sender.count(); got != 0 {
		t.Fatalf("a disabled event sent %d notices; want 0", got)
	}
}

func TestParkedEventWithNoAudienceAuditsTheSuppressions(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	// ops has the event on but watches a different PR with no repo
	// filter, so the audience turns them away on scope.
	h.setPrefs(userPrefs("ops", []string{"acme/hive#99"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0))

	if got := len(h.eng.Store().Pendings()); got != 0 {
		t.Fatalf("pending items = %d; nothing should park for an empty audience", got)
	}
	rows := h.audit.withReason(ReasonScope)
	if len(rows) != 1 {
		t.Fatalf("scope rows = %d; want 1 (the same row a merge would write):\n%v", len(rows), h.audit.all())
	}
	if rows[0].User != "ops" || rows[0].Event != EventSentBack {
		t.Fatalf("scope row = %s; want ops / %s", rows[0], EventSentBack)
	}
}
