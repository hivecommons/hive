package prnotice

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Coverage of the small accessors, adapters and failure branches the
// scenario tests do not reach.

func TestNewRequiresASender(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New accepted Options without a Sender")
	}
}

func TestNilAuditAndLoggerDefaults(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	sent := 0
	eng, err := New(Options{
		Clock:  ClockFunc(func() time.Time { return now }),
		Sender: SenderFunc(func(ChannelRef, string, string, int) error { sent++; return nil }),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := eng.Store().SetPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()})); err != nil {
		t.Fatalf("SetPrefs: %v", err)
	}
	if _, err := eng.Handle(TransitionMerged, mergeAttrs(3)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if sent != 1 {
		t.Fatalf("SenderFunc calls = %d; want 1", sent)
	}
}

func TestAuditRowString(t *testing.T) {
	row := AuditRow{Action: ActionSuppressed, User: "ops", Channel: "ntfy", Reason: ReasonScope, Detail: "d"}
	got := row.String()
	for _, want := range []string{ActionSuppressed, "ops", "ntfy", string(ReasonScope)} {
		if !strings.Contains(got, want) {
			t.Fatalf("AuditRow.String() = %q; missing %q", got, want)
		}
	}
}

func TestChannelRefHelpers(t *testing.T) {
	if !(ChannelRef{Kind: "ntfy"}).Valid() {
		t.Fatal("a kind-only ref should be valid")
	}
	if (ChannelRef{Kind: "  "}).Valid() {
		t.Fatal("a blank kind should be invalid")
	}
	if got := (ChannelRef{Kind: "slack", Name: "eng"}).Key(); got != "slack:eng" {
		t.Fatalf("Key = %q", got)
	}
	if got := (ChannelRef{Kind: "slack", Name: "eng"}).String(); got != "slack:eng" {
		t.Fatalf("String = %q", got)
	}
	if got := ChannelRefFromKey("ntfy"); got.Kind != "ntfy" || got.Name != "" {
		t.Fatalf("ChannelRefFromKey(ntfy) = %+v", got)
	}
	occ, channel := LedgerKeyParts("no-pipe")
	if occ != "no-pipe" || channel != "" {
		t.Fatalf("LedgerKeyParts without a pipe = (%q, %q)", occ, channel)
	}
}

func TestUserPrefsCopyIsDeep(t *testing.T) {
	orig := userPrefs("ops", []string{"acme/hive#1"}, map[string]EventPref{
		EventMerged: {Enabled: true, Channels: []ChannelRef{{Kind: ChannelNtfy}}, Repos: []string{"acme/hive"}},
	})
	cp := orig.Copy()
	cp.Watches[0] = "changed"
	cp.Events[EventMerged].Channels[0].Kind = "changed"
	cp.Events[EventMerged].Repos[0] = "changed"
	if orig.Watches[0] != "acme/hive#1" ||
		orig.Events[EventMerged].Channels[0].Kind != ChannelNtfy ||
		orig.Events[EventMerged].Repos[0] != "acme/hive" {
		t.Fatal("Copy shared its slices with the original")
	}
	if !orig.WatchesPR("ACME/HIVE#1") {
		t.Fatal("WatchesPR should compare case-insensitively")
	}
	if (UserPrefs{User: "bare"}).Copy().Events != nil {
		t.Fatal("Copy of an event-less prefs invented events")
	}
}

func TestStoreAccessorEdges(t *testing.T) {
	st := OpenStore("", testLogger())
	if err := st.SetPrefs(UserPrefs{}); err != nil {
		t.Fatalf("SetPrefs empty user: %v", err)
	}
	if err := st.SetPrefs(UserPrefs{User: "ops", Events: map[string]*EventPref{EventMerged: {Enabled: true}}}); err != nil {
		t.Fatalf("SetPrefs: %v", err)
	}
	if p, ok := st.Prefs("ops"); !ok || p.User != "ops" {
		t.Fatalf("Prefs(ops) = %+v, %v", p, ok)
	}
	if _, ok := st.Prefs("nobody"); ok {
		t.Fatal("Prefs(nobody) reported a value")
	}
	if p, ok := st.Prefs(""); ok || p.User != "" {
		t.Fatal("Prefs(\"\") reported a value")
	}
	if err := st.Watch("", "acme/hive#1"); err != nil {
		t.Fatalf("Watch empty user: %v", err)
	}
	if err := st.Watch("ops", ""); err != nil {
		t.Fatalf("Watch empty PR: %v", err)
	}
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if err := st.Unwatch("nobody", "acme/hive#1"); err != nil {
		t.Fatalf("Unwatch unknown user: %v", err)
	}
	if err := st.Unwatch("ops", "acme/hive#9"); err != nil {
		t.Fatalf("Unwatch a PR not watched: %v", err)
	}
	if got := st.Watches("nobody"); got != nil {
		t.Fatalf("Watches(nobody) = %v", got)
	}
	if err := st.DeleteLedger("missing"); err != nil {
		t.Fatalf("DeleteLedger missing: %v", err)
	}
	if err := st.DeleteBurst("missing"); err != nil {
		t.Fatalf("DeleteBurst missing: %v", err)
	}
	if err := st.DeletePending("missing"); err != nil {
		t.Fatalf("DeletePending missing: %v", err)
	}
	if err := st.PutPending(PendingItem{}); err != nil {
		t.Fatalf("PutPending invalid: %v", err)
	}
	if err := st.PutBurst(BurstWindow{}); err != nil {
		t.Fatalf("PutBurst empty channel: %v", err)
	}
	if err := st.PutLedger("k", LedgerEntry{}); err != nil {
		t.Fatalf("PutLedger: %v", err)
	}
	if _, ok := st.Ledger("missing"); ok {
		t.Fatal("Ledger(missing) reported a value")
	}
	if err := st.DeleteLedger("k"); err != nil {
		t.Fatalf("DeleteLedger: %v", err)
	}
	if _, ok := st.Burst("missing"); ok {
		t.Fatal("Burst(missing) reported a value")
	}
	if err := st.AddDigest("", DigestItem{Occurrence: "x"}); err != nil {
		t.Fatalf("AddDigest empty user: %v", err)
	}
	if err := st.AddDigest("ops", DigestItem{}); err != nil {
		t.Fatalf("AddDigest empty occurrence: %v", err)
	}
	if err := st.ClearDigest("nobody"); err != nil {
		t.Fatalf("ClearDigest missing: %v", err)
	}
	if err := st.MarkTerminal(TerminalRecord{}); err != nil {
		t.Fatalf("MarkTerminal invalid: %v", err)
	}
	if _, ok := st.Terminal("acme/hive#404"); ok {
		t.Fatal("Terminal reported an unknown PR")
	}
	if got := st.Path(); got != "" {
		t.Fatalf("in-memory Path = %q", got)
	}
}

func TestOpenStoreNewerVersionIsLeftUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	original := []byte(`{"version":99,"users":{"ops":{"user":"ops"}}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	st := OpenStore(path, testLogger())
	if got := len(st.Users()); got != 0 {
		t.Fatalf("users = %d; a newer version must load empty", got)
	}
	if !st.ReadOnly() {
		t.Fatal("ReadOnly = false over a newer-version file")
	}
	// The first mutation is what used to clobber the file: every mutator
	// must refuse to persist, not just the load.
	if err := st.Watch("ops", "acme/hive#1"); !errors.Is(err, ErrStoreReadOnly) {
		t.Fatalf("Watch over a newer-version file: err = %v; want ErrStoreReadOnly", err)
	}
	if err := st.SetPrefs(UserPrefs{User: "ops"}); !errors.Is(err, ErrStoreReadOnly) {
		t.Fatalf("SetPrefs over a newer-version file: err = %v; want ErrStoreReadOnly", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != string(original) {
		t.Fatalf("a newer-version file was rewritten:\n%s", data)
	}
}

func TestOpenStoreCurrentVersionIsWritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	st := OpenStore(path, testLogger())
	if st.ReadOnly() {
		t.Fatal("ReadOnly = true for a fresh store")
	}
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Watch: %v", err)
	}
}

func TestOpenStoreNormalizesAHandWrittenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	doc := `{"pending":[{"occurrence":"","repo":"acme/hive","number":1},{"occurrence":"ok","repo":"acme/hive","number":2}]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	st := OpenStore(path, testLogger())
	pending := st.Pendings()
	if len(pending) != 1 || pending[0].Occurrence != "ok" {
		t.Fatalf("pending = %+v; want only the addressable row", pending)
	}
	if len(st.Users()) != 0 || len(st.LedgerEntries(StateSent)) != 0 {
		t.Fatal("normalize did not leave the missing maps empty")
	}
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Watch on a normalized store: %v", err)
	}
}

func TestHandleValidation(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	if _, err := h.eng.Handle(TransitionMerged, Attrs{}); err == nil {
		t.Fatal("Handle accepted an attrs with no repo or number")
	}
	if _, err := h.eng.Handle(TransitionStageChanged, Attrs{Repo: "acme/hive", Number: 0}); err == nil {
		t.Fatal("Handle accepted a stage event with no PR number")
	}
	sends, err := h.eng.Handle(TransitionStageChanged, Attrs{Repo: "acme/hive", Number: 1, ToStage: "070-fixing"})
	if err != nil || sends != 0 {
		t.Fatalf("a stage move with no event = (%d, %v); want (0, nil)", sends, err)
	}
	sends, err = h.eng.Handle(Transition("pr_comment"), Attrs{Repo: "acme/hive", Number: 1})
	if err != nil || sends != 0 {
		t.Fatalf("an unknown transition = (%d, %v); want (0, nil)", sends, err)
	}
}

func TestFlushWithoutALookupDropsTheUnknownVisit(t *testing.T) {
	h := newHarness(t, testOptions{settle: 5 * time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()}))
	t0 := h.clock.Now()
	h.mustHandle(TransitionStageChanged, stageAttrs("070-fixing", "071-needs-author", t0))
	h.eng.MarkStagePass(t0.Add(time.Minute))
	h.clock.Advance(10 * time.Minute)
	if _, err := h.eng.Flush(h.clock.Now(), nil); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	rows := h.audit.withReason(ReasonSettle)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "could not be confirmed") {
		t.Fatalf("settle rows = %+v; want the unconfirmed-visit row", rows)
	}
	if got := h.sender.count(); got != 0 {
		t.Fatalf("an unconfirmed visit sent %d notices; want 0", got)
	}
}

func TestRetryGivesUpAfterMaxAttempts(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.sender.fail = func(int, ChannelRef) error { return errors.New("down") }
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	for i := 0; i < maxSendAttempts; i++ {
		h.flush(visits{})
	}
	occ := Occurrence(string(TransitionMerged), "acme/hive", 3, "", time.Time{})
	entry, ok := h.eng.Store().Ledger(LedgerKey(occ, ChannelRef{Kind: ChannelNtfy}))
	if !ok || entry.State != StateUnknown {
		t.Fatalf("ledger = %+v, ok=%v; want unknown after giving up", entry, ok)
	}
	if got := len(h.audit.withReason(ReasonDeliveryUnknown)); got != 1 {
		t.Fatalf("delivery_unknown rows = %d; want 1", got)
	}
	before := h.sender.attempts
	h.flush(visits{})
	if h.sender.attempts != before {
		t.Fatal("a given-up entry was attempted again")
	}
}

func TestFlushDisabledDropsQueuedBurstItems(t *testing.T) {
	on := true
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute, enabled: func() bool { return on }})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))
	if got := len(h.eng.Store().Bursts()); got != 1 {
		t.Fatalf("burst windows = %d; want 1", got)
	}
	on = false
	h.flush(visits{})
	if got := len(h.eng.Store().Bursts()); got != 0 {
		t.Fatalf("burst windows after disabling = %d; want 0", got)
	}
	if got := len(h.audit.withReason(ReasonScope)); got == 0 {
		t.Fatal("the dropped burst was not audited as scope")
	}
	if got := h.sender.count(); got != 1 {
		t.Fatalf("sends = %d; want only the individual notice before disabling", got)
	}
}

func TestPruneDropsBurstAndDigestRows(t *testing.T) {
	st := OpenStore("", testLogger())
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	old := now.Add(-31 * 24 * time.Hour)
	if err := st.MarkTerminal(TerminalRecord{Repo: "acme/hive", Number: 1, At: old}); err != nil {
		t.Fatalf("MarkTerminal: %v", err)
	}
	if err := st.PutBurst(BurstWindow{Channel: ChannelNtfy, StartedAt: old, Summary: true, Items: []BurstItem{
		{Occurrence: "old", Repo: "acme/hive", Number: 1},
		{Occurrence: "new", Repo: "acme/hive", Number: 2},
	}}); err != nil {
		t.Fatalf("PutBurst: %v", err)
	}
	for _, item := range []DigestItem{
		{Occurrence: "old", Repo: "acme/hive", Number: 1},
		{Occurrence: "new", Repo: "acme/hive", Number: 2},
	} {
		if err := st.AddDigest("ops", item); err != nil {
			t.Fatalf("AddDigest: %v", err)
		}
	}
	st.Prune(now)

	w, ok := st.Burst(ChannelNtfy)
	if !ok || len(w.Items) != 1 || w.Items[0].Occurrence != "new" {
		t.Fatalf("burst after prune = %+v; want only the recent item", w)
	}
	items := st.DigestItems("ops")
	if len(items) != 1 || items[0].Occurrence != "new" {
		t.Fatalf("digest after prune = %+v; want only the recent item", items)
	}
}

func TestSummaryBodyCapsItsLines(t *testing.T) {
	items := make([]BurstItem, 0, maxSummaryLines+5)
	for i := 0; i < maxSummaryLines+5; i++ {
		items = append(items, BurstItem{Occurrence: "o", Line: "line", Users: []string{"ops"}})
	}
	body := SummaryBody(items)
	if !strings.Contains(body, "and 5 more") {
		t.Fatalf("summary did not cap its lines:\n%s", body)
	}
}

func TestRenderLineCarriesTheURL(t *testing.T) {
	n := Notice{Event: EventMerged, Repo: "acme/hive", Number: 3, URL: "https://example/pull/3"}
	if got := RenderLine(n); !strings.Contains(got, "https://example/pull/3") || !strings.Contains(got, "#3") {
		t.Fatalf("RenderLine = %q", got)
	}
	if got := RenderLine(Notice{Event: EventMerged, Repo: "acme/hive", Number: 3}); strings.Contains(got, "  ") {
		t.Fatalf("RenderLine with no URL = %q", got)
	}
}

func TestAudienceDigestDoesNotDuplicateTheChannel(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{
		EventSentBack: {Enabled: true, Digest: true, Channels: []ChannelRef{{Kind: ChannelEmailDigest}}},
	})}
	got, _ := Audience(users, n, nil)
	if len(got) != 1 || len(got[0].Channels) != 1 {
		t.Fatalf("recipients = %+v; want one digest channel", got)
	}
	if !got[0].Digest {
		t.Fatal("the digest flag was not carried to the recipient")
	}
}

func TestAudienceSkipsAnEmptyUser(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("", []string{"acme/hive#7"}, map[string]EventPref{EventSentBack: ntfyPref()})}
	if got, _ := Audience(users, n, nil); len(got) != 0 {
		t.Fatalf("recipients = %+v; want none for an unnamed operator", got)
	}
}

func TestAudienceSkipsAnInvalidChannelRef(t *testing.T) {
	n := stageNotice()
	users := []UserPrefs{userPrefs("ops", []string{"acme/hive#7"}, map[string]EventPref{
		EventSentBack: {Enabled: true, Channels: []ChannelRef{{Kind: "  "}}},
	})}
	got, suppressed := Audience(users, n, nil)
	if len(got) != 0 || len(suppressed) != 0 {
		t.Fatalf("recipients=%+v suppressed=%+v; an invalid ref is neither", got, suppressed)
	}
}

func TestEngineStoreExposesItsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	h := newHarness(t, testOptions{path: path, settle: -1})
	if got := h.eng.Store().Path(); got != path {
		t.Fatalf("Store().Path() = %q; want %q", got, path)
	}
}

func TestMergeWithNoConfiguredAudienceSendsNothing(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	if sends := h.mustHandle(TransitionMerged, mergeAttrs(3)); sends != 0 {
		t.Fatalf("sends = %d with nobody configured; want 0", sends)
	}
	if got := len(h.audit.all()); got != 0 {
		t.Fatalf("audit rows = %d with nobody configured; want 0", got)
	}
}
