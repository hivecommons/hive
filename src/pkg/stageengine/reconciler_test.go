package stageengine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// fakeWriter is an in-memory StageWriter: it keeps each item's labels and
// applies stagelabels.Enforce against them, the same plan the real writer
// will run. Writes counts every Apply that changed a label.
type fakeWriter struct {
	mu     sync.Mutex
	labels map[string][]string
	Writes int
	Err    error
}

type recordingFollowUps struct {
	labels *fakeWriter
	seen   []FollowUpRequest
}

func (r *recordingFollowUps) ApplyWorkflowFollowUp(_ context.Context, req FollowUpRequest) (FollowUpResult, error) {
	r.seen = append(r.seen, req)
	if !req.Run {
		return FollowUpResult{}, nil
	}
	changed := false
	switch req.Effect.Action {
	case workflowmodel.EffectAddLabel:
		r.labels.mu.Lock()
		labels := r.labels.labels[req.Ref.Key()]
		label := req.Effect.Params["label"]
		if !slices.Contains(labels, label) {
			r.labels.labels[req.Ref.Key()] = append(labels, label)
			changed = true
		}
		r.labels.mu.Unlock()
	case workflowmodel.EffectRemoveLabel:
		r.labels.mu.Lock()
		changed = slices.Contains(r.labels.labels[req.Ref.Key()], req.Effect.Params["label"])
		r.labels.labels[req.Ref.Key()] = slices.DeleteFunc(r.labels.labels[req.Ref.Key()], func(label string) bool {
			return label == req.Effect.Params["label"]
		})
		r.labels.mu.Unlock()
	}
	return FollowUpResult{Changed: changed}, nil
}

func followUpProfile(t *testing.T, extra ...workflowmodel.Effect) *workflowmodel.Profile {
	t.Helper()
	data, err := os.ReadFile("../workflowmodel/testdata/models/techdocs.json")
	if err != nil {
		t.Fatal(err)
	}
	var model workflowmodel.Model
	if err := json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	model.Spec.Labels.Entries = append(model.Spec.Labels.Entries, workflowmodel.LabelEntry{Name: "techdocs/analysis"})
	bookkeeping := []workflowmodel.Effect{
		{On: "accepted", Action: workflowmodel.EffectAddLabel, Params: map[string]string{"label": "techdocs/analysis"}},
		{On: "analysis-posted", Action: workflowmodel.EffectComment, Params: map[string]string{"body": "do not start from another action"}},
	}
	model.Spec.Bookkeeping = append(bookkeeping, extra...)
	p, diags, err := workflowmodel.Compile(&model)
	if err != nil {
		t.Fatalf("compile: %v (%+v)", err, diags)
	}
	return p
}

func followUpFacts(ref Ref, labels []string) Facts {
	return Facts{
		Ref: ref, Open: true, Labels: labels,
		Author: AuthorFacts{Kind: authorkind.Human, Role: stagelabels.RoleTrusted},
		Issue:  &IssueFacts{Bucket: BucketActionable},
	}
}

func TestWorkflowFollowUpsJournaledPerStateVisit(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "stages.json")
	now := time.Unix(1000, 0).UTC()
	store := stagelabels.NewStore(path, func() time.Time { return now })
	writer := newFakeWriter()
	followUps := &recordingFollowUps{labels: writer}
	p := followUpProfile(t)
	newReconciler := func(s *stagelabels.Store) Reconciler {
		return New(Options{
			Mode: ModeEnforce, Store: s, Writer: writer,
			Workflow: p, FollowUps: followUps,
			Now:    func() time.Time { return now },
			Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
		})
	}

	ref := Ref{Owner: "acme", Repo: "widgets", Number: 7, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request"}
	reconcile := func(r Reconciler) {
		t.Helper()
		now = now.Add(time.Minute)
		labels, err := writer.Labels(ctx, ref.Owner, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(ctx, followUpFacts(ref, labels)); err != nil {
			t.Fatal(err)
		}
	}

	r := newReconciler(store)
	reconcile(r)
	writer.labels[key] = append(writer.labels[key], "techdocs/accepted")
	reconcile(r)
	if len(followUps.seen) != 1 || followUps.seen[0].Effect.Action != workflowmodel.EffectAddLabel {
		t.Fatalf("first entry actions = %+v", followUps.seen)
	}

	// The add-label changed the workflow state. Even though the new state has
	// a follow-up on its entry event, it is not an action source.
	reconcile(r)
	if len(followUps.seen) != 1 {
		t.Fatalf("action caused another action: %+v", followUps.seen)
	}
	reconcile(r)
	if len(followUps.seen) != 1 {
		t.Fatalf("duplicate observation repeated action: %+v", followUps.seen)
	}

	restarted := stagelabels.NewStore(path, func() time.Time { return now })
	if err := restarted.Load(); err != nil {
		t.Fatal(err)
	}
	reconcile(newReconciler(restarted))
	if len(followUps.seen) != 1 {
		t.Fatalf("restart repeated action: %+v", followUps.seen)
	}

	writer.mu.Lock()
	writer.labels[key] = slices.DeleteFunc(writer.labels[key], func(label string) bool {
		return label == "techdocs/accepted" || label == "techdocs/analysis"
	})
	writer.mu.Unlock()
	r = newReconciler(restarted)
	reconcile(r)
	writer.labels[key] = append(writer.labels[key], "techdocs/accepted")
	reconcile(r)
	if len(followUps.seen) != 2 {
		t.Fatalf("re-entry did not run a new visit: %+v", followUps.seen)
	}
}

// An observer with a pre-pass snapshot can arrive after another reconciler
// has already advanced the item. It must select effects from that newer
// transition base and book the next visit, not skip the intermediate state's
// follow-ups or reuse its journal keys (#28727).
func TestWorkflowFollowUpsStaleObserverUsesAheadBase(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	store := stagelabels.NewStore("", nil)
	writer := newFakeWriter()
	followUps := &recordingFollowUps{labels: writer}
	p := followUpProfile(t)
	r := &reconciler{opts: Options{
		Store: store, FollowUps: followUps,
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	}}
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 12, Kind: stagelabels.IssueItem}
	key := ref.Key()

	previous, _ := store.Get(key)
	store.ObserveWorkflowState(key, p.Name, p.Hash, "requested", previous, now)
	snapshot, _ := store.Get(key)
	visit, changed, _ := store.ObserveWorkflowState(key, p.Name, p.Hash, "analysing", snapshot, now.Add(time.Minute))
	if visit != 2 || !changed {
		t.Fatalf("first observer: visit %d changed %v, want 2 and true", visit, changed)
	}
	if _, err := store.BeginWorkflowFollowUps(key, []stagelabels.WorkflowFollowUp{{
		Key:   p.Name + "@" + p.Hash + "#2:0:" + workflowmodel.EffectAddLabel,
		Event: "accepted", Action: workflowmodel.EffectAddLabel,
		Params: map[string]string{"label": "techdocs/analysis"}, At: now.Add(time.Minute),
	}}); err != nil {
		t.Fatalf("first observer journal: %v", err)
	}

	// The stale observer's snapshot is still requested, while its facts
	// derive analysis-review after the first observer reached analysing.
	writer.labels[key] = []string{"techdocs/accepted", "techdocs/analysis"}
	f := followUpFacts(ref, writer.labels[key])
	f.ObservedAt = now.Add(2 * time.Minute)
	if err := r.runFollowUps(ctx, f, snapshot, Decision{ModelProfile: p, ModelState: "analysis-review"}); err != nil {
		t.Fatalf("stale observer: %v", err)
	}
	if len(followUps.seen) != 1 || followUps.seen[0].Effect.Action != workflowmodel.EffectComment ||
		followUps.seen[0].From != "analysing" || followUps.seen[0].To != "analysis-review" {
		t.Fatalf("stale observer follow-ups = %+v, want analysing -> analysis-review comment", followUps.seen)
	}
	rec, _ := store.Get(key)
	if rec.WorkflowVisit != 3 || len(rec.FollowUps) != 1 || !strings.HasSuffix(rec.FollowUps[0].Key, "#3:0:comment") {
		t.Fatalf("stale observer journal = visit %d entries %+v, want visit 3 and its comment", rec.WorkflowVisit, rec.FollowUps)
	}
}

func TestWorkflowFollowUpsRollbackOnlyJournals(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	writer := newFakeWriter()
	followUps := &recordingFollowUps{labels: writer}
	p := followUpProfile(t)
	r := New(Options{
		Mode: ModeEnforce, Store: stagelabels.NewStore("", nil), Writer: writer,
		Workflow: p, FollowUps: followUps,
		FollowUpsEnabledFor: func(string) bool { return false },
		Now:                 func() time.Time { return now },
		Logger:              slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 8, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request"}
	if _, err := r.Reconcile(ctx, followUpFacts(ref, writer.labels[key])); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	writer.labels[key] = append(writer.labels[key], "techdocs/accepted")
	if _, err := r.Reconcile(ctx, followUpFacts(ref, writer.labels[key])); err != nil {
		t.Fatal(err)
	}
	if len(followUps.seen) != 1 || followUps.seen[0].Run {
		t.Fatalf("rollback request = %+v", followUps.seen)
	}
	if slices.Contains(writer.labels[key], "techdocs/analysis") {
		t.Fatal("rollback wrote the follow-up label")
	}
}

// flakyFollowUps fails every request while fail is set, the way a transient
// forge error does, and otherwise behaves like recordingFollowUps.
type flakyFollowUps struct {
	recordingFollowUps
	fail bool
}

func (f *flakyFollowUps) ApplyWorkflowFollowUp(ctx context.Context, req FollowUpRequest) (FollowUpResult, error) {
	if f.fail {
		return FollowUpResult{}, errors.New("transient forge error")
	}
	return f.recordingFollowUps.ApplyWorkflowFollowUp(ctx, req)
}

// TestWorkflowFollowUpsRetriedAfterTransientError: a forge write that fails
// after the journal flushed is marked failed with its error, a later pass in
// the same state retries it, and the retried action still cannot start a
// chain (#28727).
func TestWorkflowFollowUpsRetriedAfterTransientError(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	writer := newFakeWriter()
	followUps := &flakyFollowUps{recordingFollowUps{labels: writer}, true}
	p := followUpProfile(t)
	store := stagelabels.NewStore("", nil)
	r := New(Options{
		Mode: ModeEnforce, Store: store, Writer: writer,
		Workflow: p, FollowUps: followUps,
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 9, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request"}
	reconcile := func() error {
		t.Helper()
		now = now.Add(time.Minute)
		labels, err := writer.Labels(ctx, ref.Owner, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		f := followUpFacts(ref, labels)
		_, err = r.Reconcile(ctx, f)
		return err
	}

	if err := reconcile(); err != nil {
		t.Fatalf("initial pass: %v", err)
	}
	writer.labels[key] = append(writer.labels[key], "techdocs/accepted")
	err := reconcile()
	if err == nil || !strings.Contains(err.Error(), "transient forge error") {
		t.Fatalf("failed apply: err = %v, want the forge error", err)
	}
	rec, _ := store.Get(key)
	if len(rec.FollowUps) != 1 || !rec.FollowUps[0].Failed || rec.FollowUps[0].Error != "transient forge error" {
		t.Fatalf("journal %+v, want one failed entry with its error", rec.FollowUps)
	}
	if slices.Contains(writer.labels[key], "techdocs/analysis") {
		t.Fatal("failed apply still wrote the follow-up label")
	}

	// A later pass in the same state retries the failed entry.
	followUps.fail = false
	if err := reconcile(); err != nil {
		t.Fatalf("retry pass: %v", err)
	}
	if !slices.Contains(writer.labels[key], "techdocs/analysis") {
		t.Fatal("retry did not run the follow-up label")
	}
	rec, _ = store.Get(key)
	if len(rec.FollowUps) != 1 || rec.FollowUps[0].Failed || rec.FollowUps[0].Error != "" {
		t.Fatalf("journal %+v, want the failure cleared", rec.FollowUps)
	}

	// The retried action's own label is still not an action source.
	if err := reconcile(); err != nil {
		t.Fatalf("follow-up pass: %v", err)
	}
	if len(followUps.seen) != 1 {
		t.Fatalf("retried action started a chain: %+v", followUps.seen)
	}
}

// holdingFollowUps records every request and fails while fail is set the way a transient forge error
// does, and otherwise answers the way the write-back gate does below the
// repository's level: the action is held, not run.
type holdingFollowUps struct {
	recordingFollowUps
	fail bool
}

func (h *holdingFollowUps) ApplyWorkflowFollowUp(_ context.Context, req FollowUpRequest) (FollowUpResult, error) {
	h.seen = append(h.seen, req)
	if h.fail {
		return FollowUpResult{}, errors.New("transient forge error")
	}
	return FollowUpResult{Held: true}, nil
}

// TestWorkflowFollowUpsHeldRetryJournalledAsHeld: a retried entry the gate
// now holds is journalled held — the hold is noted before anything else
// could durably read the retry as one that ran, and the failure mark the
// earlier attempt left is cleared, because holding completes the entry —
// and no later pass retries it again (#28727).
func TestWorkflowFollowUpsHeldRetryJournalledAsHeld(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	writer := newFakeWriter()
	followUps := &holdingFollowUps{recordingFollowUps{labels: writer}, true}
	p := followUpProfile(t)
	store := stagelabels.NewStore("", nil)
	r := New(Options{
		Mode: ModeEnforce, Store: store, Writer: writer,
		Workflow: p, FollowUps: followUps,
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 11, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request"}
	reconcile := func() error {
		t.Helper()
		now = now.Add(time.Minute)
		labels, err := writer.Labels(ctx, ref.Owner, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		f := followUpFacts(ref, labels)
		_, err = r.Reconcile(ctx, f)
		return err
	}

	// The transition's follow-up fails its write and is journalled failed.
	if err := reconcile(); err != nil {
		t.Fatalf("initial pass: %v", err)
	}
	writer.labels[key] = append(writer.labels[key], "techdocs/accepted")
	if err := reconcile(); err == nil || !strings.Contains(err.Error(), "transient forge error") {
		t.Fatalf("failed apply: err = %v, want the forge error", err)
	}
	rec, _ := store.Get(key)
	if len(rec.FollowUps) != 1 || !rec.FollowUps[0].Failed || rec.FollowUps[0].Error == "" {
		t.Fatalf("journal %+v, want one failed entry with its error", rec.FollowUps)
	}

	// The retry is held by the gate: the entry must read held with its
	// failure cleared, never as one that ran or one still owed a retry.
	followUps.fail = false
	if err := reconcile(); err != nil {
		t.Fatalf("held retry pass: %v", err)
	}
	rec, _ = store.Get(key)
	if len(rec.FollowUps) != 1 {
		t.Fatalf("journal %+v, want the one entry", rec.FollowUps)
	}
	e := rec.FollowUps[0]
	if !e.Held || e.Failed || e.Pending || e.Error != "" {
		t.Fatalf("journal entry %+v, want held with the failure cleared", e)
	}
	if len(followUps.seen) != 2 {
		t.Fatalf("requests %+v, want the failed apply and the one held retry", followUps.seen)
	}

	// A held entry is complete: no later pass retries it.
	if err := reconcile(); err != nil {
		t.Fatalf("later pass: %v", err)
	}
	if len(followUps.seen) != 2 {
		t.Fatalf("a held entry was retried again: %+v", followUps.seen)
	}
}

// TestWorkflowFollowUpsPendingEntryRetriedAfterRestart: a crash between the
// journal flush and the forge write leaves the entry pending — journalled,
// never completed, and before the pending mark indistinguishable from one
// that ran. A restarted process must retry it, once, and clear the mark
// (#28727).
func TestWorkflowFollowUpsPendingEntryRetriedAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "stages.json")
	now := time.Unix(1000, 0).UTC()
	writer := newFakeWriter()
	followUps := &recordingFollowUps{labels: writer}
	p := followUpProfile(t)
	store := stagelabels.NewStore(path, func() time.Time { return now })
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 10, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request", "techdocs/accepted"}

	// The sweep booked the state visit and flushed its journal, then died
	// before the first forge write: the entry sits pending on disk.
	prev, _ := store.Get(key)
	visit, changed, _ := store.ObserveWorkflowState(key, p.Name, p.Hash, "analysing", prev, now)
	if visit != 1 || changed {
		t.Fatalf("crashed sweep: visit %d changed %v, want 1 and false", visit, changed)
	}
	entryKey := p.Name + "@" + p.Hash + "#1:0:" + workflowmodel.EffectAddLabel
	if _, err := store.BeginWorkflowFollowUps(key, []stagelabels.WorkflowFollowUp{{
		Key: entryKey, Event: "accepted", Action: workflowmodel.EffectAddLabel,
		Params: map[string]string{"label": "techdocs/analysis"}, At: now,
	}}); err != nil {
		t.Fatalf("crashed sweep journal: %v", err)
	}

	// A restarted process reads the same store and owes the entry its run.
	restarted := stagelabels.NewStore(path, func() time.Time { return now })
	if err := restarted.Load(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	r := New(Options{
		Mode: ModeEnforce, Store: restarted, Writer: writer,
		Workflow: p, FollowUps: followUps,
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	now = now.Add(time.Minute)
	if _, err := r.Reconcile(ctx, followUpFacts(ref, writer.labels[key])); err != nil {
		t.Fatalf("restart pass: %v", err)
	}
	if len(followUps.seen) != 1 || followUps.seen[0].Effect.Action != workflowmodel.EffectAddLabel {
		t.Fatalf("restart follow-ups = %+v, want the pending add-label run once", followUps.seen)
	}
	if !slices.Contains(writer.labels[key], "techdocs/analysis") {
		t.Fatal("restart did not run the pending action")
	}
	rec, _ := restarted.Get(key)
	if len(rec.FollowUps) != 1 || rec.FollowUps[0].Pending || rec.FollowUps[0].Failed {
		t.Fatalf("journal %+v, want the completed entry without its pending mark", rec.FollowUps)
	}

	// The completed entry is not an action source and not a repeat source.
	now = now.Add(time.Minute)
	if _, err := r.Reconcile(ctx, followUpFacts(ref, writer.labels[key])); err != nil {
		t.Fatalf("follow-up pass: %v", err)
	}
	if len(followUps.seen) != 1 {
		t.Fatalf("completed pending entry repeated or chained: %+v", followUps.seen)
	}
}

// blockingFollowUps holds one forge write in flight until the test releases
// it, the way a slow forge call does.
type blockingFollowUps struct {
	recordingFollowUps
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingFollowUps) ApplyWorkflowFollowUp(ctx context.Context, req FollowUpRequest) (FollowUpResult, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.recordingFollowUps.ApplyWorkflowFollowUp(ctx, req)
}

// TestWorkflowFollowUpsRacingObserversRunOneRetry: the sweeps' reconciler
// and the out-of-cycle stage-facts reconciler are separate instances
// sharing the store but not per-Ref locks. When one holds a failed entry's
// retry in flight, the other's pass must not also retry it — a comment
// posted twice is the failure this guards (#28727).
func TestWorkflowFollowUpsRacingObserversRunOneRetry(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	store := stagelabels.NewStore("", nil)
	writer := newFakeWriter()
	followUps := &blockingFollowUps{
		recordingFollowUps: recordingFollowUps{labels: writer},
		entered:            make(chan struct{}),
		release:            make(chan struct{}),
	}
	p := followUpProfile(t)
	newReconciler := func() Reconciler {
		return New(Options{
			Mode: ModeEnforce, Store: store, Writer: writer,
			Workflow: p, FollowUps: followUps,
			Now:    func() time.Time { return now },
			Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
		})
	}
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 11, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request", "techdocs/accepted"}

	// An earlier pass left one failed entry on the journal.
	prev, _ := store.Get(key)
	visit, changed, _ := store.ObserveWorkflowState(key, p.Name, p.Hash, "analysing", prev, now)
	if visit != 1 || changed {
		t.Fatalf("booking: visit %d changed %v, want 1 and false", visit, changed)
	}
	entryKey := p.Name + "@" + p.Hash + "#1:0:" + workflowmodel.EffectAddLabel
	if _, err := store.BeginWorkflowFollowUps(key, []stagelabels.WorkflowFollowUp{{
		Key: entryKey, Event: "accepted", Action: workflowmodel.EffectAddLabel,
		Params: map[string]string{"label": "techdocs/analysis"}, At: now,
	}}); err != nil {
		t.Fatalf("journal: %v", err)
	}
	if err := store.NoteWorkflowFollowUpFailed(key, entryKey, errors.New("transient forge error")); err != nil {
		t.Fatalf("mark failed: %v", err)
	}

	// The sweep's reconciler starts the retry and its forge write is still
	// in flight when the stage-facts reconciler passes the same item. Both
	// derive from the same pre-pass facts.
	facts := followUpFacts(ref, writer.labels[key])
	sweep := newReconciler()
	done := make(chan error, 1)
	go func() {
		_, err := sweep.Reconcile(ctx, facts)
		done <- err
	}()
	select {
	case <-followUps.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep's retry never reached its forge write")
	}
	factsSink := newReconciler()
	raced := make(chan error, 1)
	go func() {
		_, err := factsSink.Reconcile(ctx, facts)
		raced <- err
	}()

	close(followUps.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("sweep pass: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep's pass never finished")
	}
	select {
	case err := <-raced:
		if err != nil {
			t.Fatalf("stage-facts pass: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stage-facts pass never finished")
	}

	if len(followUps.seen) != 1 {
		t.Fatalf("racing observers ran the failed entry %d times, want once: %+v", len(followUps.seen), followUps.seen)
	}
	if !slices.Contains(writer.labels[key], "techdocs/analysis") {
		t.Fatal("the retry did not run the follow-up label")
	}
	rec, _ := store.Get(key)
	if len(rec.FollowUps) != 1 || rec.FollowUps[0].Failed || rec.FollowUps[0].Pending {
		t.Fatalf("journal %+v, want the entry completed once", rec.FollowUps)
	}
}

// TestWorkflowFollowUpsUnrelatedFactNotSuppressed: a transition an
// unrelated fact fires runs its follow-ups even while the journal still
// holds a follow-up's label change; only the action's own label or claim
// suppresses (#28727).
func TestWorkflowFollowUpsUnrelatedFactNotSuppressed(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	writer := newFakeWriter()
	followUps := &recordingFollowUps{labels: writer}
	p := followUpProfile(t, workflowmodel.Effect{
		On: "draft-opened", Action: workflowmodel.EffectComment,
		Params: map[string]string{"body": "a covering PR is an unrelated fact"},
	})
	r := New(Options{
		Mode: ModeEnforce, Store: stagelabels.NewStore("", nil), Writer: writer,
		Workflow: p, FollowUps: followUps,
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 10, Kind: stagelabels.IssueItem}
	key := ref.Key()
	writer.labels[key] = []string{"techdocs/request"}
	reconcile := func(f Facts) {
		t.Helper()
		now = now.Add(time.Minute)
		if _, err := r.Reconcile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}

	// Observe the initial state before the accepted label opens the
	// requested -> analysing transition.
	reconcile(followUpFacts(ref, writer.labels[key]))

	// Entry into analysing runs the add-label follow-up.
	writer.labels[key] = append(writer.labels[key], "techdocs/accepted")
	reconcile(followUpFacts(ref, writer.labels[key]))
	if len(followUps.seen) != 1 {
		t.Fatalf("entry actions = %+v", followUps.seen)
	}

	// The follow-up's analysis label moves the model to analysis-review,
	// but the action's own echo must not start a comment chain.
	reconcile(followUpFacts(ref, writer.labels[key]))
	if len(followUps.seen) != 1 {
		t.Fatalf("action echo started a chain: %+v", followUps.seen)
	}

	// The action's label is on the item, but the next transition fires on
	// issue.covered — a fact the journal does not explain — so the
	// follow-up it declares still runs.
	f := followUpFacts(ref, writer.labels[key])
	f.Issue.CoveringPR = &Ref{Owner: "acme", Repo: "widgets", Number: 11, Kind: stagelabels.PRItem}
	reconcile(f)
	if len(followUps.seen) != 2 || followUps.seen[1].Effect.Action != workflowmodel.EffectComment {
		t.Fatalf("unrelated-fact transition suppressed its follow-up: %+v", followUps.seen)
	}
}

func newFakeWriter() *fakeWriter { return &fakeWriter{labels: map[string][]string{}} }

func (w *fakeWriter) Labels(_ context.Context, owner, repo string, number int) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.labels[stagelabels.Key(owner+"/"+repo, number)]...), nil
}

func (w *fakeWriter) AddLabels(_ context.Context, owner, repo string, number int, labels []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := stagelabels.Key(owner+"/"+repo, number)
	// A forge's label set has no duplicates: adding a present label is a no-op.
	for _, l := range labels {
		if !slices.Contains(w.labels[k], l) {
			w.labels[k] = append(w.labels[k], l)
		}
	}
	return nil
}

func (w *fakeWriter) RemoveLabel(_ context.Context, owner, repo string, number int, label string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := stagelabels.Key(owner+"/"+repo, number)
	var kept []string
	for _, l := range w.labels[k] {
		if l != label {
			kept = append(kept, l)
		}
	}
	w.labels[k] = kept
	return nil
}

func (w *fakeWriter) Apply(ctx context.Context, ref Ref, hint []string, want stagelabels.Desired) (stagelabels.Outcome, error) {
	if w.Err != nil {
		return stagelabels.Outcome{}, w.Err
	}
	out, err := stagelabels.Enforce(ctx, w, ref.Kind, ref.Owner, ref.Repo, ref.Number, hint, want)
	if out.Changed() {
		w.mu.Lock()
		w.Writes++
		w.mu.Unlock()
	}
	return out, err
}

func (w *fakeWriter) stageLabels(ref Ref) []string {
	labels, _ := w.Labels(context.Background(), ref.Owner, ref.Repo, ref.Number)
	return stagelabels.StageLabels(labels)
}

// tableDeriver derives from Facts.Issue.Bucket / Facts.PR.Lanes[0].Reason
// through a fixed table: enough variety for the property test without
// depending on the adapters in pkg/github.
func tableDeriver(k stagelabels.Item) Deriver {
	return DeriverFunc(k, func(f Facts) Decision {
		if !f.Open {
			return Decision{Terminal: true, Reason: "closed"}
		}
		if k == stagelabels.IssueItem {
			if f.Issue == nil {
				return abstain("no issue facts")
			}
			switch f.Issue.Bucket {
			case BucketActionable:
				return Decision{Stage: stagelabels.Actionable, Reason: "actionable"}
			case BucketClaimed:
				return Decision{Stage: stagelabels.Claimed, Reason: "claimed"}
			case BucketInProgress:
				return Decision{Stage: stagelabels.PRInProgress, Reason: "kick"}
			case BucketCoveredByPR:
				return Decision{Stage: stagelabels.CoveredByPR, Reason: "covered"}
			}
			return Decision{Reason: "filtered"}
		}
		if f.PR == nil || len(f.PR.Lanes) == 0 {
			return abstain("no lane")
		}
		switch f.PR.Lanes[0].Reason {
		case "pending":
			return Decision{Stage: stagelabels.ReviewPending, Role: stagelabels.RoleTrusted, Kind: f.Author.Kind}
		case "red":
			return Decision{Stage: stagelabels.FixingStageFor(f.Author.SelfAuthored, f.Author.Kind), Kind: f.Author.Kind}
		case "soaking":
			return Decision{Stage: stagelabels.MergeQueue, Kind: f.Author.Kind, DCO: f.PR.DCO}
		case "untrusted":
			return Decision{Stage: stagelabels.ReadyForHumanMerge, Role: stagelabels.RoleUntrusted, Human: &stagelabels.Route{Stage: stagelabels.ReadyForHumanMerge}}
		}
		return Decision{Stage: stagelabels.NeedsDecision, Human: &stagelabels.Route{Stage: stagelabels.NeedsDecision}}
	})
}

func randomFacts(rng *rand.Rand, n int) Facts {
	kinds := []authorkind.Kind{authorkind.Unknown, authorkind.Human, authorkind.Clanker, authorkind.Hive}
	f := Facts{
		Ref:    Ref{Owner: "acme", Repo: "widgets", Number: n},
		Open:   rng.Intn(8) != 0,
		Author: AuthorFacts{Login: "someone", Kind: kinds[rng.Intn(len(kinds))], SelfAuthored: rng.Intn(3) == 0},
	}
	// Pre-existing labels another writer left behind, including duplicates.
	stray := []string{stagelabels.Actionable.Label(), stagelabels.ReviewPending.Label(), stagelabels.MergeQueue.Label(), "bug", stagelabels.StalledLabel, "role/trusted"}
	for i := 0; i < rng.Intn(4); i++ {
		f.Labels = append(f.Labels, stray[rng.Intn(len(stray))])
	}
	if rng.Intn(2) == 0 {
		f.Ref.Kind = stagelabels.IssueItem
		buckets := []IssueBucket{BucketActionable, BucketClaimed, BucketInProgress, BucketCoveredByPR, BucketFiltered, "reporter_triage"}
		f.Issue = &IssueFacts{Bucket: buckets[rng.Intn(len(buckets))]}
	} else {
		f.Ref.Kind = stagelabels.PRItem
		reasons := []string{"pending", "red", "soaking", "untrusted", "hold"}
		f.PR = &PRFacts{HeadSHA: "abc", DCO: stagelabels.DCOState(rng.Intn(3)), Lanes: []LaneFact{{Lane: "self-authored", Reason: reasons[rng.Intn(len(reasons))]}}}
	}
	return f
}

func newTestReconciler(t *testing.T, mode Mode, w StageWriter) (Reconciler, *Counters, *stagelabels.Store) {
	t.Helper()
	store := stagelabels.NewStore("", nil)
	m := NewCounters()
	r := New(Options{
		Mode:    mode,
		Store:   store,
		Writer:  w,
		Issue:   tableDeriver(stagelabels.IssueItem),
		PR:      tableDeriver(stagelabels.PRItem),
		Now:     func() time.Time { return time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC) },
		Logger:  slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
		Metrics: m,
	})
	return r, m, store
}

// TestReconcileIdempotent: for random Facts, Reconcile twice in enforce
// mode against a fake writer → the second call writes nothing and the item
// carries exactly one stage label (or none, when the Decision is None).
func TestReconcileIdempotent(t *testing.T) {
	rng := rand.New(rand.NewSource(12999))
	ctx := context.Background()
	for i := 1; i <= 300; i++ {
		w := newFakeWriter()
		r, _, _ := newTestReconciler(t, ModeEnforce, w)
		f := randomFacts(rng, i)
		w.labels[f.Ref.Key()] = append([]string(nil), f.Labels...)

		first, err := r.Reconcile(ctx, f)
		if err != nil {
			t.Fatalf("#%d first reconcile: %v", i, err)
		}
		writes := w.Writes
		// The second pass sees what the first wrote, as a sweep would.
		f.Labels, _ = w.Labels(ctx, f.Ref.Owner, f.Ref.Repo, f.Ref.Number)
		second, err := r.Reconcile(ctx, f)
		if err != nil {
			t.Fatalf("#%d second reconcile: %v", i, err)
		}
		if w.Writes != writes || second.Outcome.Changed() {
			t.Fatalf("#%d second reconcile wrote %+v (facts %+v)", i, second.Outcome, f)
		}
		stages := w.stageLabels(f.Ref)
		d := tableDeriver(f.Ref.Kind).Derive(f)
		switch {
		case d.Abstain:
			// Nothing touched: whatever was there stays.
		case d.Stage == stagelabels.None:
			if len(stages) != 0 {
				t.Fatalf("#%d None decision left stage labels %v", i, stages)
			}
		default:
			if len(stages) != 1 || stages[0] != d.Stage.For(f.Ref.Kind).Label() {
				t.Fatalf("#%d stage labels %v, want exactly %s", i, stages, d.Stage.Label())
			}
			if first.To != d.Stage || second.From != d.Stage || second.To != d.Stage {
				t.Fatalf("#%d transitions first=%+v second=%+v", i, first, second)
			}
		}
	}
}

func prFacts(n int, reason string) Facts {
	return Facts{
		Ref:    Ref{Owner: "acme", Repo: "widgets", Number: n, Kind: stagelabels.PRItem},
		Open:   true,
		Labels: []string{"bug"},
		Author: AuthorFacts{Kind: authorkind.Human},
		PR:     &PRFacts{HeadSHA: "abc", Lanes: []LaneFact{{Lane: "trusted-author", Reason: reason}}},
	}
}

// Shadow: pure compute, nothing observed or written.
func TestShadowWritesNothing(t *testing.T) {
	ctx := context.Background()
	w := newFakeWriter()
	r, m, store := newTestReconciler(t, ModeShadow, w)
	f := prFacts(8, "soaking")
	tr, err := r.Reconcile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if w.Writes != 0 || len(w.stageLabels(f.Ref)) != 0 {
		t.Fatalf("shadow wrote %v", w.labels)
	}
	if _, ok := store.Get(f.Ref.Key()); ok {
		t.Fatal("shadow must not observe the store")
	}
	if tr.To != stagelabels.MergeQueue || m.Total(MetricDerivations) != 1 {
		t.Fatalf("transition %+v metrics %+v", tr, m.Snapshot())
	}
}

func TestEnforceNeedsWriter(t *testing.T) {
	r, _, _ := newTestReconciler(t, ModeEnforce, nil)
	if _, err := r.Reconcile(context.Background(), prFacts(1, "soaking")); !errors.Is(err, ErrNoWriter) {
		t.Fatalf("err = %v, want ErrNoWriter", err)
	}
}

func TestEnforceAnomalyIsCountedNotRejected(t *testing.T) {
	ctx := context.Background()
	w := newFakeWriter()
	r, m, store := newTestReconciler(t, ModeEnforce, w)
	f := prFacts(3, "soaking") // 100
	if _, err := r.Reconcile(ctx, f); err != nil {
		t.Fatal(err)
	}
	f.PR.Lanes[0].Reason = "pending" // 100 → 050: a regression the diagram does not draw
	f.Labels = []string{"bug", stagelabels.MergeQueue.Label()}
	tr, err := r.Reconcile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Anomaly == "" || tr.From != stagelabels.MergeQueue || tr.To != stagelabels.ReviewPending {
		t.Fatalf("transition %+v should be an anomaly", tr)
	}
	if got := w.stageLabels(f.Ref); len(got) != 1 || got[0] != stagelabels.ReviewPending.Label() {
		t.Fatalf("anomaly must still be applied; labels %v", got)
	}
	if rec, _ := store.Get(f.Ref.Key()); rec.Stage != stagelabels.ReviewPending {
		t.Fatalf("store %+v", rec)
	}
	if m.Total(MetricAnomaly) != 1 {
		t.Fatalf("anomaly counter %d", m.Total(MetricAnomaly))
	}
	// The same stage again is a no-op (050 → 050), never a second anomaly.
	f.Labels = []string{"bug", stagelabels.ReviewPending.Label()}
	if _, err := r.Reconcile(ctx, f); err != nil {
		t.Fatal(err)
	}
	if m.Total(MetricAnomaly) != 1 {
		t.Fatalf("anomaly counter %d after no-op", m.Total(MetricAnomaly))
	}
	// The same regression on another item counts again and logs again;
	// on the same item it counts but is logged once.
	g := prFacts(30, "soaking")
	if _, err := r.Reconcile(ctx, g); err != nil {
		t.Fatal(err)
	}
	g.PR.Lanes[0].Reason = "pending"
	for i := 0; i < 2; i++ {
		g.Labels = w.stageLabels(g.Ref)
		if _, err := r.Reconcile(ctx, g); err != nil {
			t.Fatal(err)
		}
		g.PR.Lanes[0].Reason = "soaking"
	}
	if m.Total(MetricAnomaly) != 2 {
		t.Fatalf("anomaly counter %d, want 2", m.Total(MetricAnomaly))
	}
}

func TestEnforceWritesMetricsAndHealsDuplicates(t *testing.T) {
	ctx := context.Background()
	w := newFakeWriter()
	r, m, _ := newTestReconciler(t, ModeEnforce, w)
	f := prFacts(4, "pending")
	f.Labels = []string{stagelabels.MergeQueue.Label(), stagelabels.Reviewed.Label()}
	w.labels[f.Ref.Key()] = append([]string(nil), f.Labels...)
	tr, err := r.Reconcile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Outcome.Healed || len(tr.Outcome.Removed) != 2 || len(tr.Outcome.Added) < 1 {
		t.Fatalf("outcome %+v", tr.Outcome)
	}
	if m.Total(MetricDuplicateHealed) != 1 || m.Total(MetricWriterWrites) != len(tr.Outcome.Added)+len(tr.Outcome.Removed) {
		t.Fatalf("metrics %+v", m.Snapshot())
	}
	// Terminal: every hive-owned label comes off and the record is dropped.
	f.Open = false
	f.Labels, _ = w.Labels(ctx, "acme", "widgets", 4)
	tr, err = r.Reconcile(ctx, f)
	if err != nil || tr.To != stagelabels.None || len(w.stageLabels(f.Ref)) != 0 {
		t.Fatalf("terminal: tr=%+v err=%v labels=%v", tr, err, w.labels)
	}
}

func TestWriterErrorIsReported(t *testing.T) {
	w := newFakeWriter()
	w.Err = errors.New("boom")
	r, _, _ := newTestReconciler(t, ModeEnforce, w)
	_, err := r.Reconcile(context.Background(), prFacts(5, "pending"))
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "acme/widgets#5") {
		t.Fatalf("err = %v", err)
	}
}

func TestAbstainTouchesNothing(t *testing.T) {
	w := newFakeWriter()
	r, m, store := newTestReconciler(t, ModeEnforce, w)
	f := prFacts(6, "pending")
	f.PR.Lanes = nil
	tr, err := r.Reconcile(context.Background(), f)
	if err != nil || w.Writes != 0 || m.Total(MetricDerivations) != 0 || len(store.Keys()) != 0 {
		t.Fatalf("abstain: tr=%+v err=%v writes=%d", tr, err, w.Writes)
	}
	if tr.Reason != "no lane" {
		t.Fatalf("reason %q", tr.Reason)
	}
}

func TestReconcileBatchDedupesAndKeepsOrder(t *testing.T) {
	ctx := context.Background()
	w := newFakeWriter()
	r, _, _ := newTestReconciler(t, ModeEnforce, w)
	a := prFacts(1, "pending")
	b := prFacts(2, "soaking")
	a2 := prFacts(1, "soaking") // later facts for #1 win, position stays first
	trs, err := r.ReconcileBatch(ctx, []Facts{a, b, a2})
	if err != nil {
		t.Fatal(err)
	}
	if len(trs) != 2 || trs[0].Ref.Number != 1 || trs[1].Ref.Number != 2 {
		t.Fatalf("transitions %+v", trs)
	}
	if trs[0].To != stagelabels.MergeQueue {
		t.Fatalf("#1 got %s, want the later facts' 100", trs[0].To)
	}
	// A failing item does not stop the others; its error is returned.
	w.Err = errors.New("boom")
	trs, err = r.ReconcileBatch(ctx, []Facts{a})
	if err == nil || len(trs) != 1 || trs[0].Err == nil {
		t.Fatalf("trs=%v err=%v", trs, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.ReconcileBatch(cancelled, []Facts{a}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled batch err = %v", err)
	}
}

// TestConcurrentReconcileOneStage: interleaved reconciles of one item (a
// FactSink submission racing a sweep) end with exactly one stage label.
func TestConcurrentReconcileOneStage(t *testing.T) {
	ctx := context.Background()
	w := newFakeWriter()
	r, _, _ := newTestReconciler(t, ModeEnforce, w)
	sink := NewFactSink(r, FactSinkOptions{})
	ref := Ref{Owner: "acme", Repo: "widgets", Number: 42, Kind: stagelabels.IssueItem}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = sink.Claimed(ctx, ref, ClaimFact{Holder: "bob"})
		}()
		go func() {
			defer wg.Done()
			_, _ = r.ReconcileBatch(ctx, []Facts{{Ref: ref, Open: true, Issue: &IssueFacts{Bucket: BucketActionable}}})
		}()
	}
	wg.Wait()
	if got := w.stageLabels(ref); len(got) != 1 {
		t.Fatalf("stage labels after interleaving: %v", got)
	}
}

func TestNewDefaults(t *testing.T) {
	r := New(Options{}).(*reconciler)
	if r.opts.Mode != DefaultMode || r.opts.Store == nil || r.opts.Issue == nil || r.opts.PR == nil || r.opts.Now == nil || r.opts.Logger == nil || r.opts.Metrics != DefaultCounters() {
		t.Fatalf("defaults not applied: %+v", r.opts)
	}
}

// suppressingWriter is a StageWriter standing in for the write-back gate
// refusing a contributor PR's labels: Apply reports Suppressed and lands
// nothing, as github.stageWriter does when the gate says no.
type suppressingWriter struct {
	suppress bool
	err      error
}

func (w *suppressingWriter) Apply(context.Context, Ref, []string, stagelabels.Desired) (stagelabels.Outcome, error) {
	out := stagelabels.Outcome{Suppressed: w.suppress}
	if w.suppress {
		out.SuppressedReason = "needs-opt-in-label — #15312 carries none of hive-review"
	}
	return out, w.err
}

// TestReconcileRecordsSuppressedLabels: a write the gate kept off GitHub
// marks the record so readers know its labels never carried the stage;
// the mark clears once a write lands, and a failed write leaves it as is.
func TestReconcileRecordsSuppressedLabels(t *testing.T) {
	ctx := context.Background()
	w := &suppressingWriter{suppress: true}
	r, _, store := newTestReconciler(t, ModeEnforce, w)
	f := prFacts(15312, "pending")
	if _, err := r.Reconcile(ctx, f); err != nil {
		t.Fatal(err)
	}
	rec, ok := store.Get(f.Ref.Key())
	if !ok || rec.Stage == stagelabels.None || !rec.LabelsSuppressed || rec.LabelsSuppressedReason != "needs-opt-in-label — #15312 carries none of hive-review" {
		t.Fatalf("suppressed write: record = %+v ok=%t, want stage kept with labels_suppressed and the gate's reason", rec, ok)
	}
	w.err = errors.New("boom")
	w.suppress = false
	if _, err := r.Reconcile(ctx, f); err == nil {
		t.Fatal("expected the writer's error")
	}
	if rec, _ := store.Get(f.Ref.Key()); !rec.LabelsSuppressed {
		t.Fatalf("failed write cleared labels_suppressed: %+v", rec)
	}
	w.err = nil
	if _, err := r.Reconcile(ctx, f); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Get(f.Ref.Key()); rec.LabelsSuppressed || rec.LabelsSuppressedReason != "" {
		t.Fatalf("landed write left labels_suppressed set: %+v", rec)
	}
}

// TestReconcileDampenerSuppressionSkipsWriter: when the store's transition
// dampener refuses a move, Reconcile reports the previous stage as both
// From and To, marks the outcome suppressed, and never reaches the writer.
func TestReconcileDampenerSuppressionSkipsWriter(t *testing.T) {
	ctx := context.Background()
	w := newFakeWriter()
	r, _, store := newTestReconciler(t, ModeEnforce, w)
	f := prFacts(16981, "pending")
	key := f.Ref.Key()
	head := f.PR.HeadSHA

	// Three moves between 050 and 095 on one head arm the dampener; the
	// record ends at 095, so the derived 050 would be the fourth.
	store.ObserveHead(key, head, stagelabels.ReviewPending, "pending")
	store.ObserveHead(key, head, stagelabels.MergeQueue, "soaking")
	store.ObserveHead(key, head, stagelabels.ReviewPending, "pending")
	store.ObserveHead(key, head, stagelabels.MergeQueue, "soaking")
	prev, _ := store.Get(key)
	if prev.Stage != stagelabels.MergeQueue {
		t.Fatalf("setup: stage = %s, want %s", prev.Stage, stagelabels.MergeQueue)
	}

	tr, err := r.Reconcile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Outcome.Suppressed {
		t.Fatalf("Outcome.Suppressed = false, want true: %+v", tr)
	}
	if tr.From != prev.Stage || tr.To != prev.Stage {
		t.Fatalf("From/To = %s/%s, want both %s", tr.From, tr.To, prev.Stage)
	}
	if w.Writes != 0 || len(w.stageLabels(f.Ref)) != 0 {
		t.Fatalf("writer applied a label change: writes=%d labels=%v", w.Writes, w.labels)
	}
	if rec, _ := store.Get(key); rec.Stage != prev.Stage {
		t.Fatalf("record stage = %s, want %s", rec.Stage, prev.Stage)
	}
}
