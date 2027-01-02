package stageengine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Transition is what Reconcile reports to its caller and the audit log.
type Transition struct {
	Ref      Ref
	From, To stagelabels.Stage
	Reason   string
	Anomaly  string // "" when expected; otherwise why the from→to pair is unexpected
	Outcome  stagelabels.Outcome
	// Err is the item's write error inside a ReconcileBatch; the batch
	// still reports the item so the caller can finish its side effects.
	Err error
}

// Reconciler derives, asserts the transition, records it in the Store and —
// in enforce mode — writes it. One instance per process.
type Reconciler interface {
	// Reconcile handles one item. In shadow mode it computes the Decision,
	// counts it and reports the would-be transition; nothing is observed
	// or written.
	Reconcile(ctx context.Context, f Facts) (Transition, error)
	// ReconcileBatch is what the sweeps call; it dedupes refs and preserves
	// per-item ordering with concurrent FactSink submissions.
	ReconcileBatch(ctx context.Context, facts []Facts) ([]Transition, error)
}

// Options configures New.
type Options struct {
	Mode   Mode
	Store  *stagelabels.Store // stagelabels.Shared() by default; API unchanged
	Writer StageWriter
	Issue  Deriver // defaults to DeriveIssue
	PR     Deriver // defaults to DerivePR
	// Workflow, when set, derives through the compiled workflow model
	// (DeriveFromModel) and overrides Issue and PR. hivecommons/hive#17620.
	Workflow *workflowmodel.Profile
	// WorkflowFor, when set, resolves the compiled model bound to a
	// repository (owner/repo) at derivation time; nil means the repository
	// is unbound and the Issue/PR derivers run unchanged. It composes with
	// Workflow: Workflow is the engine-wide model, WorkflowFor the
	// per-repository override. hivecommons/hive#17620 (RFC phase 2).
	WorkflowFor func(owner, repo string) *workflowmodel.Profile
	// FollowUps performs a workflow's compiled bookkeeping action. It is
	// installed by a forge adapter; the engine still journals and logs an
	// action when the adapter is absent.
	FollowUps FollowUpWriter
	// FollowUpsEnabledFor is the per-workflow rollback switch. Nil means on.
	FollowUpsEnabledFor func(workflow string) bool
	// WorkflowProvisioned remembers, per repository, the model labels the
	// label reconciler created, so a later pass can tell its own labels
	// from the repository's. nil: nothing is remembered and no model label
	// is ever deleted. hivecommons/hive#17620 (RFC phase 4 follow-up).
	WorkflowProvisioned workflowmodel.ProvisionedStore
	// WorkflowLabelGC, read on every pass, says whether a remembered model
	// label the current binding no longer declares may be deleted from the
	// repository (workflow.label_gc). nil means true.
	WorkflowLabelGC func() bool
	// WorkflowLabelGCFor, when set, replaces WorkflowLabelGC with the
	// answer for the workflow that provisioned the label (its name, the part
	// before @version) (hivecommons/hive#28680).
	WorkflowLabelGCFor func(workflow string) bool
	// StickyLabels remembers whose-turn labels a person removed, and
	// StickyLabelRemoval, read on every pass, says whether to honour that
	// (workflow.sticky_label_removal). Either nil leaves the old behaviour:
	// the reconciler re-adds a removed label. hivecommons/hive#20979.
	StickyLabels       *StickyLabels
	StickyLabelRemoval func() bool
	// StickyLabelRemovalFor, when set, replaces StickyLabelRemoval with a
	// per-workflow answer: workflow is the name of the model deriving the
	// item ("" for none). An item whose workflow has it off forgets what
	// was recorded for it, and only it (hivecommons/hive#28680).
	StickyLabelRemovalFor func(workflow string) bool
	// StickyRemovalActor resolves who took a label off an item, from the
	// item's label timeline, when the reconciler records a new manual
	// removal. nil, an empty actor or an error leaves the removal recorded
	// without an actor rather than failing the pass.
	// hivecommons/hive#20979.
	StickyRemovalActor func(ctx context.Context, ref Ref, label string) (RemovalActor, error)
	// StageLabelDebounce, read on every pass, is how long a PR's desired
	// stage must hold before its stage-label move is written
	// (governor.labels.stage.debounce, hivecommons/hive#22942). nil or 0
	// writes every move at once, as before. A held pass reports
	// Outcome.Debounced and writes every non-stage label as usual. See
	// debounce.go.
	StageLabelDebounce func() time.Duration
	Now                func() time.Time
	Logger             *slog.Logger
	Metrics            Metrics
}

// ErrNoWriter is returned by an enforce-mode Reconcile with no Writer.
var ErrNoWriter = errors.New("stage engine: enforce mode needs a StageWriter")

type reconciler struct {
	opts Options
	mode atomic.Pointer[Mode]

	locks  sync.Map // Ref.Key() → *sync.Mutex
	writes sync.Map // Ref.Key() → stageWriteTransition; protected by the per-Ref lock
	// pendingMoves holds the stage-label move a debounce is holding, per
	// Ref.Key() → pendingStageMove; protected by the per-Ref lock.
	pendingMoves sync.Map

	mu        sync.Mutex
	anomalies map[string]bool // key+from→to already logged
}

// New returns the Reconciler for o. Zero fields take their defaults: Mode
// DefaultMode, Store stagelabels.Shared(), Issue/PR the delegating
// DeriveIssue/DerivePR, Now time.Now, Logger slog.Default(), Metrics
// DefaultCounters().
func New(o Options) Reconciler {
	if o.Mode == "" {
		o.Mode = DefaultMode
	}
	if o.Store == nil {
		o.Store = stagelabels.Shared()
	}
	if o.Workflow != nil {
		o.Issue = DeriveFromModel(o.Workflow, stagelabels.IssueItem)
		o.PR = DeriveFromModel(o.Workflow, stagelabels.PRItem)
	}
	if o.Issue == nil {
		o.Issue = IssueDeriver()
	}
	if o.PR == nil {
		o.PR = PRDeriver()
	}
	if o.WorkflowFor != nil {
		o.Issue = DeriveForRepo(o.WorkflowFor, o.Issue)
		o.PR = DeriveForRepo(o.WorkflowFor, o.PR)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Metrics == nil {
		o.Metrics = DefaultCounters()
	}
	r := &reconciler{opts: o, anomalies: map[string]bool{}}
	m := o.Mode
	r.mode.Store(&m)
	return r
}

// Mode implements ModeSwitch.
func (r *reconciler) Mode() Mode { return *r.mode.Load() }

// SetMode implements ModeSwitch. An invalid mode is ignored.
func (r *reconciler) SetMode(m Mode) bool {
	if !m.Valid() {
		return false
	}
	prev := r.mode.Swap(&m)
	if *prev == m {
		return false
	}
	r.opts.Logger.Warn("stage engine: mode changed", slog.String("from", prev.String()), slog.String("to", m.String()))
	return true
}

func (r *reconciler) lock(key string) func() {
	m, _ := r.locks.LoadOrStore(key, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (r *reconciler) deriver(k stagelabels.Item) Deriver {
	if k == stagelabels.PRItem {
		return r.opts.PR
	}
	return r.opts.Issue
}

// Reconcile implements Reconciler.
func (r *reconciler) Reconcile(ctx context.Context, f Facts) (Transition, error) {
	tr := Transition{Ref: f.Ref}
	mode := r.Mode()
	if f.ObservedAt.IsZero() {
		f.ObservedAt = r.opts.Now()
	}
	unlock := r.lock(f.Ref.Key())
	defer unlock()
	r.fillClock(&f)

	d := r.deriver(f.Ref.Kind).Derive(f)
	if d.Abstain {
		tr.Reason = d.Reason
		// No opinion this pass: a pending hold must be seen holding on a
		// pass that does have the same opinion, so it restarts there.
		r.pendingMoves.Delete(f.Ref.Key())
		return tr, nil
	}
	r.opts.Metrics.Derivation(f.Ref.Kind, d.Stage)
	if mode == ModeShadow {
		r.pendingMoves.Delete(f.Ref.Key())
		return r.shadowOnly(tr, d), nil
	}
	if r.opts.Writer == nil {
		r.pendingMoves.Delete(f.Ref.Key())
		return tr, ErrNoWriter
	}

	key := f.Ref.Key()
	prev, _ := r.opts.Store.Get(key)
	tr.From, tr.To, tr.Reason = prev.Stage, d.Stage, d.Reason
	if last, suppressed := r.suppressStageFlap(f, d); suppressed {
		tr.From, tr.To, tr.Reason = last.to, last.to, last.reason
		// Legacy sweep callers may already have observed their opinion.
		// Restore the last written stage rather than retaining that reversal.
		r.opts.Store.UndoSuppressedMove(key, last.to, last.reason)
		tr.Outcome.Suppressed = true
		// The suppressed reversal was not the pass's applied opinion, so a
		// held move must not keep its old window across this pass.
		r.pendingMoves.Delete(key)
		return tr, nil
	}
	// A PR the lane only found in GitHub's merge queue going back to the
	// person's hand-off when the entry leaves is not an undrawn fall
	// (stagelabels.NativeQueueHandBack); every other 100 exit is checked.
	if a := Anomaly(f.Ref.Kind, tr.From, tr.To); a != "" && !stagelabels.NativeQueueHandBack(prev, tr.To) {
		tr.Anomaly = a
		r.recordAnomaly(f.Ref, tr.From, tr.To, d.Reason, a)
	}
	head := ""
	if f.PR != nil {
		head = f.PR.HeadSHA
	}
	storeTr := r.opts.Store.ObserveProgressHead(key, head, d.Stage, d.Reason, d.Progress)
	if storeTr.Suppressed {
		tr.From, tr.To, tr.Reason = prev.Stage, prev.Stage, prev.Reason
		tr.Outcome.Suppressed = true
		r.pendingMoves.Delete(key)
		return tr, nil
	}
	noteCoveringPR(r.opts.Store, key, f, d.Stage)

	// The record above moved at once; a debounce only holds the stage
	// label. Everything else the pass would write (role, author kind,
	// stage/stalled, DCO, merge method, model labels) is still written:
	// only the stage label waits for the desired stage to hold
	// (hivecommons/hive#22942).
	want := d.Desired()
	debounced := r.holdStageMove(f, d)
	if debounced {
		want = keepStage(want, stagelabels.Current(f.Labels), f.Labels)
	}
	pass := stickyPass(f, d)
	sticky := r.stickyActive(key, d)
	if sticky {
		var dropped, recorded []string
		want.ModelLabels, dropped, recorded = r.opts.StickyLabels.Filter(key, f.Merged, f.Labels, want.ModelLabels, pass, f.ObservedAt, r.opts.Now())
		if len(dropped) > 0 {
			r.opts.Logger.Info("stage engine: not re-adding labels a person removed", slog.String("ref", f.Ref.String()), slog.Any("labels", dropped))
		}
		r.recordStickyRemovers(ctx, key, f.Ref, pass, recorded)
	}
	out, err := r.opts.Writer.Apply(ctx, f.Ref, f.Labels, want)
	tr.Outcome = out
	tr.Outcome.Debounced = debounced
	if sticky && err == nil {
		r.opts.StickyLabels.Wrote(key, pass.Fingerprint, onlyLabels(out.Added, want.ModelLabels), out.Removed, r.opts.Now())
	}
	if err == nil && !out.Suppressed && !debounced {
		// Use the writer's fresh-read removal, not Store: legacy callers
		// can pre-observe a different opinion before entering Reconcile.
		// A debounced pass wrote no stage move, so it arms no reversal
		// guard (the next undebounced write records the real move).
		if from := stagelabels.Current(out.Removed); from != stagelabels.None && from != out.Stage {
			r.rememberStageWrite(f, from, out.Stage, d.Reason)
		}
	}
	noteTriageCleared(r.opts.Store, key, f, out.Removed)
	noteOpenPRLabelCleared(r.opts.Store, key, f, out.Removed)
	if err == nil {
		// The gate's refusal is a fact about the record: readers that
		// compare the record with the item's labels must know the labels
		// never carried the stage.
		r.opts.Store.NoteLabelsSuppressed(key, out.Suppressed, out.SuppressedReason)
	}
	r.opts.Metrics.WriterWrite(f.Ref.Kind, OpAdd, len(out.Added))
	r.opts.Metrics.WriterWrite(f.Ref.Kind, OpRemove, len(out.Removed))
	if out.Healed {
		r.opts.Metrics.DuplicateHealed(f.Ref.Kind)
	}
	if err != nil {
		return tr, fmt.Errorf("stage engine: write %s: %w", f.Ref, err)
	}
	if err := r.runFollowUps(ctx, f, prev, d); err != nil {
		return tr, err
	}
	return tr, nil
}

func (r *reconciler) runFollowUps(ctx context.Context, f Facts, previous stagelabels.Record, d Decision) error {
	profile := d.ModelProfile
	if profile == nil || d.ModelState == "" || len(profile.Bookkeeping) == 0 {
		return nil
	}
	// Follow-up execution is serialized per Ref across every reconciler
	// instance in the process: the sweep and the out-of-cycle stage-facts
	// sink share the store but not their own locks, and the journal's
	// admission dedup does not extend to execution — a racing observer must
	// not retry an entry another observer is running, nor run an entry it
	// just journalled, twice (#28727).
	unlock := followUpLock(f.Ref.Key())
	defer unlock()
	visit, changed, base := r.opts.Store.ObserveWorkflowState(
		f.Ref.Key(), profile.Name, profile.Hash, d.ModelState, previous, f.ObservedAt,
	)
	if !changed {
		// A repeat pass still owes the journal its retries: a transient
		// forge error must not permanently drop an admitted action (#28727).
		return r.retryFailedFollowUps(ctx, f, profile)
	}
	effects := followUpEffects(profile, f, base.WorkflowState, d.ModelState)
	if len(effects) == 0 || actionCausedTransition(profile, base, f, d.ModelState) {
		return nil
	}

	run := r.opts.FollowUpsEnabledFor == nil || r.opts.FollowUpsEnabledFor(profile.Name)
	records := make([]stagelabels.WorkflowFollowUp, len(effects))
	for i, effect := range effects {
		records[i] = stagelabels.WorkflowFollowUp{
			Key:   fmt.Sprintf("%s@%s#%d:%d:%s", profile.Name, profile.Hash, visit, i, effect.Action),
			Event: effect.On, Action: effect.Action, Params: effect.Params, At: f.ObservedAt,
			DryRun: !run,
		}
	}
	started, err := r.opts.Store.BeginWorkflowFollowUps(f.Ref.Key(), records)
	if err != nil {
		return fmt.Errorf("workflow follow-up: journal %s: %w", f.Ref, err)
	}
	var firstErr error
	for i, effect := range effects {
		if !started[i] {
			continue
		}
		r.opts.Logger.Info("workflow follow-up",
			"ref", f.Ref.String(), "workflow", profile.Name+"@"+profile.Version,
			"from", base.WorkflowState, "to", d.ModelState,
			"event", effect.On, "action", effect.Action, "run", run)
		if r.opts.FollowUps == nil {
			continue
		}
		result, err := r.opts.FollowUps.ApplyWorkflowFollowUp(ctx, FollowUpRequest{
			Ref: f.Ref, Workflow: profile.Name, From: base.WorkflowState,
			To: d.ModelState, Effect: effect, Run: run,
		})
		if err != nil {
			// The write failed after the journal flushed: mark the entry so
			// it neither reads as one that ran nor is dropped silently, and
			// try the batch's remaining actions — a later pass retries the
			// failed one (#28727).
			if markErr := r.opts.Store.NoteWorkflowFollowUpFailed(f.Ref.Key(), records[i].Key, err); markErr != nil {
				return fmt.Errorf("workflow follow-up: record failed %s %s: %w", f.Ref, effect.Action, markErr)
			}
			r.opts.Logger.Warn("workflow follow-up failed; a later pass retries it",
				"ref", f.Ref.String(), "workflow", profile.Name+"@"+profile.Version,
				"from", base.WorkflowState, "to", d.ModelState,
				"event", effect.On, "action", effect.Action, "error", err)
			if firstErr == nil {
				firstErr = fmt.Errorf("workflow follow-up: %s %s: %w", f.Ref, effect.Action, err)
			}
			continue
		}
		if result.Held {
			// The gate kept the write below the repository's level: the
			// action is logged and not run, and the journal must not read
			// as one that ran (#28727).
			r.opts.Logger.Warn("workflow follow-up held by the write-back gate",
				"ref", f.Ref.String(), "workflow", profile.Name+"@"+profile.Version,
				"from", base.WorkflowState, "to", d.ModelState,
				"event", effect.On, "action", effect.Action)
			if err := r.opts.Store.NoteWorkflowFollowUpHeld(f.Ref.Key(), records[i].Key); err != nil {
				return fmt.Errorf("workflow follow-up: record held %s %s: %w", f.Ref, effect.Action, err)
			}
			continue
		}
		// The action completed: clear the pending mark set at journal time,
		// so the entry reads as one that ran and no later pass retries it
		// (#28727).
		if err := r.opts.Store.NoteWorkflowFollowUpRan(f.Ref.Key(), records[i].Key); err != nil {
			return fmt.Errorf("workflow follow-up: record ran %s %s: %w", f.Ref, effect.Action, err)
		}
		if result.Changed {
			if err := r.opts.Store.NoteWorkflowFollowUpChange(f.Ref.Key(), effect.Action, effect.Params); err != nil {
				return fmt.Errorf("workflow follow-up: record %s %s: %w", f.Ref, effect.Action, err)
			}
		}
	}
	return firstErr
}

// retryFailedFollowUps re-attempts the journal's failed and still-pending
// entries for the state the item is still in: a transient forge error must
// not permanently drop an admitted action, and neither may a crash between
// the journal flush and the forge write — an entry still carrying its
// pending mark never completed, so a later pass runs it rather than reading
// it as one that ran (#28727). Held and dry-run entries never retried; a
// retry that fails again keeps its mark and the pass stays green, so one
// broken action cannot starve the rest of the sweep. The caller holds the
// per-Ref follow-up lock, so the read-apply-mark sequence cannot race
// another reconciler instance's on the same entry.
func (r *reconciler) retryFailedFollowUps(ctx context.Context, f Facts, profile *workflowmodel.Profile) error {
	if r.opts.FollowUps == nil {
		return nil
	}
	run := r.opts.FollowUpsEnabledFor == nil || r.opts.FollowUpsEnabledFor(profile.Name)
	if !run {
		return nil
	}
	rec, ok := r.opts.Store.Get(f.Ref.Key())
	if !ok {
		return nil
	}
	for _, entry := range rec.FollowUps {
		if (!entry.Failed && !entry.Pending) || entry.Held || entry.DryRun {
			continue
		}
		effect := workflowmodel.Effect{On: entry.Event, Action: entry.Action, Params: entry.Params}
		result, err := r.opts.FollowUps.ApplyWorkflowFollowUp(ctx, FollowUpRequest{
			Ref: f.Ref, Workflow: profile.Name, To: rec.WorkflowState, Effect: effect, Run: true,
		})
		if err != nil {
			r.opts.Logger.Warn("workflow follow-up retry failed",
				"ref", f.Ref.String(), "workflow", profile.Name+"@"+profile.Version,
				"event", entry.Event, "action", entry.Action, "error", err)
			if markErr := r.opts.Store.NoteWorkflowFollowUpFailed(f.Ref.Key(), entry.Key, err); markErr != nil {
				return fmt.Errorf("workflow follow-up: record failed %s %s: %w", f.Ref, entry.Action, markErr)
			}
			continue
		}
		if result.Held {
			// Mark the hold before anything else could durably read the
			// retry as one that ran — the same order runFollowUps uses, so
			// a crash between the two flushes leaves the entry held, not
			// silently completed (#28727).
			if err := r.opts.Store.NoteWorkflowFollowUpHeld(f.Ref.Key(), entry.Key); err != nil {
				return fmt.Errorf("workflow follow-up: record held %s %s: %w", f.Ref, entry.Action, err)
			}
			continue
		}
		if err := r.opts.Store.NoteWorkflowFollowUpRan(f.Ref.Key(), entry.Key); err != nil {
			return fmt.Errorf("workflow follow-up: record ran %s %s: %w", f.Ref, entry.Action, err)
		}
		if result.Changed {
			if err := r.opts.Store.NoteWorkflowFollowUpChange(f.Ref.Key(), entry.Action, entry.Params); err != nil {
				return fmt.Errorf("workflow follow-up: record %s %s: %w", f.Ref, entry.Action, err)
			}
		}
	}
	return nil
}

// actionCausedTransition reports whether every event that moves the model
// from the record's state to the derived one on this pass is a predicate the
// follow-up journal explains: a label the action added or removed, or the
// claim an assignment left. A transition an unrelated fact also fires — a
// check, a review, a hold — is not the action's echo, so the follow-ups it
// declares still run; the journal alone, however fresh, explains nothing
// (#28727).
func actionCausedTransition(profile *workflowmodel.Profile, rec stagelabels.Record, f Facts, to string) bool {
	if profile == nil || rec.WorkflowState == "" || to == "" || rec.WorkflowState == to {
		return false
	}
	events := make(map[string]workflowmodel.Event, len(profile.Events))
	for _, event := range profile.Events {
		events[event.ID] = event
	}
	any := false
	for _, tr := range profile.Transitions {
		if tr.From != rec.WorkflowState || tr.To != to {
			continue
		}
		event, ok := events[tr.On]
		if !ok || !holdsIn(profile, f, event.Fact) {
			continue
		}
		any = true
		if !journalExplainsPredicate(rec, event.Fact) {
			return false
		}
	}
	return any
}

// journalExplainsPredicate reports whether the journal's recorded effects
// satisfy pred: a label predicate matches a journalled change of that label
// in the direction the predicate tests, and the claim predicate matches an
// assignment the action made.
func journalExplainsPredicate(rec stagelabels.Record, pred workflowmodel.Predicate) bool {
	switch pred.Fact {
	case "labels":
		for _, change := range rec.LabelChanges {
			if !matchGlob(pred.Value, change.Label) {
				continue
			}
			if pred.Op == workflowmodel.OpHas && change.Present {
				return true
			}
			if pred.Op == workflowmodel.OpLacks && !change.Present {
				return true
			}
		}
		return false
	case "issue.claimed":
		return rec.FollowUpStateChange && pred.Op == workflowmodel.OpTrue
	default:
		return false
	}
}

func followUpEffects(profile *workflowmodel.Profile, f Facts, from, to string) []workflowmodel.Effect {
	fired := map[string]bool{}
	for _, event := range profile.Events {
		if holdsIn(profile, f, event.Fact) {
			fired[event.ID] = true
		}
	}
	enteredOn := map[string]bool{}
	for _, transition := range profile.Transitions {
		if transition.From == from && transition.To == to && fired[transition.On] {
			enteredOn[transition.On] = true
		}
	}
	var out []workflowmodel.Effect
	for _, effect := range profile.Bookkeeping {
		if enteredOn[effect.On] {
			out = append(out, effect)
		}
	}
	return out
}

// fillClock gives a workflow's time conditions the hive's own stage
// record (hivecommons/hive#28728): when the item entered the state it is
// recorded at and when its head last changed. Times a caller already set
// are kept; an item with no record keeps them unknown, which is "not yet".
func (r *reconciler) fillClock(f *Facts) {
	if f.Clock.Now.IsZero() {
		f.Clock.Now = f.ObservedAt
	}
	rec, ok := r.opts.Store.Get(f.Ref.Key())
	if !ok {
		return
	}
	if f.Clock.EnteredAt.IsZero() {
		f.Clock.EnteredAt = rec.EnteredAt
	}
	if f.Clock.HeadAt.IsZero() {
		f.Clock.HeadAt = rec.LastHeadChange()
	}
}

// stickyActive reports whether manual label removals are honoured on this
// pass for the item keyed key, derived as d. Turning the setting off forgets
// what was recorded: for the item alone when the setting is per workflow,
// for every item otherwise.
func (r *reconciler) stickyActive(key string, d Decision) bool {
	if r.opts.StickyLabels == nil {
		return false
	}
	if r.opts.StickyLabelRemovalFor != nil {
		workflow := ""
		if d.ModelProfile != nil {
			workflow = d.ModelProfile.Name
		}
		if r.opts.StickyLabelRemovalFor(workflow) {
			return true
		}
		r.opts.StickyLabels.Forget(key)
		return false
	}
	if r.opts.StickyLabelRemoval != nil && !r.opts.StickyLabelRemoval() {
		r.opts.StickyLabels.Reset()
		return false
	}
	return true
}

// recordStickyRemovers attributes each newly recorded removal to the actor
// the item's timeline names. Best effort: a resolve error, a cancelled
// context or an unresolved actor leaves the record without one and never
// fails the pass.
func (r *reconciler) recordStickyRemovers(ctx context.Context, key string, ref Ref, pass StickyPass, labels []string) {
	if r.opts.StickyRemovalActor == nil {
		return
	}
	for _, label := range labels {
		actor, err := r.opts.StickyRemovalActor(ctx, ref, label)
		if err != nil {
			r.opts.Logger.Debug("stage engine: could not resolve who removed a label", slog.String("ref", ref.String()), slog.String("label", label), slog.Any("error", err))
			continue
		}
		r.opts.StickyLabels.RecordRemover(key, label, pass, actor)
	}
}

// onlyLabels keeps the entries of labels that are in keep, case-insensitively.
func onlyLabels(labels, keep []string) []string {
	var out []string
	for _, l := range labels {
		if slices.ContainsFunc(keep, func(k string) bool { return strings.EqualFold(k, l) }) {
			out = append(out, l)
		}
	}
	return out
}

// noteTriageCleared records on the issue's record that this write took the
// reporter-trust awaiting label off. Every hive write that can remove it —
// the issue sweep's batch and every FactSink submission — passes through
// Reconcile, so this is the one place the removal is booked; a later read
// that finds the label back makes the hive yield it on that issue
// (hivecommons/hive#18387).
func noteTriageCleared(store *stagelabels.Store, key string, f Facts, removed []string) {
	if store == nil || f.Issue == nil || f.Ref.Kind != stagelabels.IssueItem {
		return
	}
	label := strings.TrimSpace(f.Issue.TriageAwaitingLabel)
	if label == "" {
		return
	}
	if slices.ContainsFunc(removed, func(l string) bool { return strings.EqualFold(l, label) }) {
		store.NoteTriageCleared(key, f.ObservedAt)
	}
}

// noteOpenPRLabelCleared records on the issue's record that this write
// took a stale `has-open-pr` off, so a later read that finds it back with
// still no linking PR makes the hive yield it on that issue.
func noteOpenPRLabelCleared(store *stagelabels.Store, key string, f Facts, removed []string) {
	if store == nil || f.Issue == nil || f.Ref.Kind != stagelabels.IssueItem {
		return
	}
	label := strings.TrimSpace(f.Issue.StaleOpenPRLabel)
	if label == "" {
		return
	}
	if slices.ContainsFunc(removed, func(l string) bool { return strings.EqualFold(l, label) }) {
		store.NoteOpenPRLabelCleared(key, f.ObservedAt)
	}
}

// noteCoveringPR keeps the issue record's memory of its covering PR in
// step with the stage just observed: the named PR while the issue is at
// 040-covered-by-pr, nothing at any other stage. A 040 whose PR the facts
// did not name leaves whatever was remembered in place - except a 040 that
// rests on the issue's covered remainder, which names no single PR and so
// forgets any earlier one (hivecommons/hive#22571).
func noteCoveringPR(store *stagelabels.Store, key string, f Facts, stage stagelabels.Stage) {
	if store == nil || f.Issue == nil || f.Ref.Kind != stagelabels.IssueItem {
		return
	}
	switch {
	case stage != stagelabels.CoveredByPR:
		store.SetCoveringPR(key, "")
	case f.Issue.RemainderCovered:
		store.SetCoveringPR(key, "")
	case f.Issue.CoveringPR != nil && f.Issue.CoveringPR.Number > 0:
		store.SetCoveringPR(key, f.Issue.CoveringPR.Key())
	}
}

// shadowOnly is shadow mode: the derivation is counted and reported
// against the Store's current record, nothing is observed or written.
func (r *reconciler) shadowOnly(tr Transition, d Decision) Transition {
	prev, _ := r.opts.Store.Get(tr.Ref.Key())
	tr.From, tr.To, tr.Reason = prev.Stage, d.Stage, d.Reason
	if !stagelabels.NativeQueueHandBack(prev, tr.To) {
		tr.Anomaly = Anomaly(tr.Ref.Kind, tr.From, tr.To)
	}
	return tr
}

func (r *reconciler) recordAnomaly(ref Ref, from, to stagelabels.Stage, reason, anomaly string) {
	r.opts.Metrics.TransitionAnomaly(ref.Kind, from, to)
	k := ref.Key() + "|" + from.String() + "→" + to.String()
	r.mu.Lock()
	seen := r.anomalies[k]
	r.anomalies[k] = true
	r.mu.Unlock()
	if seen {
		return
	}
	r.opts.Logger.Warn(fmt.Sprintf("stage: unexpected %s→%s on %s: %s", from, to, ref, reason),
		slog.String("kind", ref.Kind.String()), slog.String("from", from.String()), slog.String("to", to.String()),
		slog.String("ref", ref.String()), slog.String("anomaly", anomaly))
}

// ReconcileBatch implements Reconciler. The last Facts for a Ref wins; the
// first occurrence fixes its position. Every attempted item has a
// Transition in the result, in order, so a sweep can
// pair them with its own per-item work; an item whose write failed carries
// the error in Transition.Err and the first such error is also returned.
// Context cancellation or a writer deadline stops the batch with transitions
// so far; callers must skip per-item side effects for the unattempted tail.
func (r *reconciler) ReconcileBatch(ctx context.Context, facts []Facts) ([]Transition, error) {
	order := make([]string, 0, len(facts))
	latest := make(map[string]Facts, len(facts))
	for _, f := range facts {
		k := f.Ref.Key()
		if _, dup := latest[k]; !dup {
			order = append(order, k)
		}
		latest[k] = f
	}
	out := make([]Transition, 0, len(order))
	var firstErr error
	for _, k := range order {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		tr, err := r.Reconcile(ctx, latest[k])
		if err != nil {
			tr.Err = err
			if firstErr == nil {
				firstErr = err
			}
		}
		out = append(out, tr)
		// A pacer can exhaust the budget before ctx.Err() becomes non-nil.
		// Retrying every remaining item would only repeat the same failure.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return out, err
		}
	}
	return out, firstErr
}
