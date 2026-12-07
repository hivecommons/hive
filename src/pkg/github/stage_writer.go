package github

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// StageLabelerSelector maps a stage write's Ref to the stagelabels.Labeler
// the write is enforced through. It returns nil when the write belongs to
// this client's GitHub path, which is the default for every repo: nothing
// is installed on a GitHub hive, so every write keeps going through
// stageLabeler exactly as before. A hive with non-GitHub repos installs
// one that routes each such repo's refs to that repo's forge labeler
// (hivecommons/hive#22086); the selector is read per write, so installing
// one takes effect on the next write without rebuilding the writer.
type StageLabelerSelector func(ref stageengine.Ref) stagelabels.Labeler

// stageWriter is the ONLY stageengine.StageWriter (ADR-0025): every stage/*
// label the hub writes — PR sweep, issue sweep, FactSink submissions —
// goes through Apply. It wraps stagelabels.Enforce over a labeler resolved
// per Ref (labeler, below): the GitHub stageLabeler by default, or the
// installed selector's answer for a non-GitHub repo. Either way a write is
// planned against a re-read of the item and journaled against that read's
// updated_at (stage_labeler.go), and writes are serialised per Ref so a
// relay submission racing the sweep on one item cannot leave two stages
// behind. pkg/stageengine's admission test allows exactly this
// implementation.
type stageWriter struct {
	c *Client
	// labelerFor holds the installed StageLabelerSelector, if any. Atomic
	// because SetStageLabelerFor can install one while writes are in
	// flight (a config reload re-installs it).
	labelerFor atomic.Pointer[StageLabelerSelector]
	// forgeLabeler resolves the labeler for explicitly sourced (non-GitHub)
	// refs the selector does not cover; installed by StageWriterWithForges.
	forgeLabeler atomic.Pointer[forgeStageResolver]
	locks        sync.Map // Ref.Key() → *sync.Mutex
}

type forgeStageResolver func(stageengine.Ref) (stagelabels.Labeler, error)

// Enforce reads before either mutation and skips even the read on a settled
// item. Resolve credentials and build the adapter only when that read is due.
type forgeStageIO struct {
	stagelabels.Labeler
	ref     stageengine.Ref
	resolve forgeStageResolver
}

func (l *forgeStageIO) Labels(ctx context.Context, owner, repo string, number int) ([]string, error) {
	writer, err := l.resolve(l.ref)
	if err != nil {
		return nil, err
	}
	l.Labeler = writer
	return writer.Labels(ctx, owner, repo, number)
}

// StageWriterWithForges extends the client's existing writer to explicitly
// sourced refs. With no client it builds a forge-only writer instead.
func (c *Client) StageWriterWithForges(labeler func(stageengine.Ref) (stagelabels.Labeler, error)) stageengine.StageWriter {
	w := &stageWriter{}
	if c != nil {
		w = c.StageWriter().(*stageWriter)
	}
	selectLabeler := forgeStageResolver(labeler)
	w.forgeLabeler.Store(&selectLabeler)
	return w
}

// Apply implements stageengine.StageWriter.
func (w *stageWriter) Apply(ctx context.Context, ref stageengine.Ref, hint []string, want stagelabels.Desired) (stagelabels.Outcome, error) {
	if w == nil {
		return stagelabels.Outcome{}, ErrNoGitHubClient
	}
	l := w.labeler(ref)
	if l == nil {
		return stagelabels.Outcome{}, ErrNoGitHubClient
	}
	m, _ := w.locks.LoadOrStore(ref.Key(), &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	out, err := stagelabels.Enforce(ctx, l, ref.Kind, ref.Owner, ref.Repo, ref.Number, hint, want)
	if !ref.IsDefaultSource() && errors.Is(err, writeback.ErrSuppressed) {
		out.Suppressed = true
		return out, nil
	}
	if s, ok := l.(suppressedLabeler); ok && s.Suppressed() {
		// The write-back gate kept the labels off a contributor PR: the
		// stage is tracked internally (the reconciler's Store recorded it
		// before calling here), nothing landed on GitHub.
		out.Added, out.Removed = nil, nil
		out.Suppressed = true
	}
	return out, err
}

// labeler resolves the labeler one write on ref is enforced through: the
// installed selector's answer when it has one; else, for an explicitly
// sourced ref, the StageWriterWithForges resolver (nil if none is
// installed, so the write fails closed rather than reaching GitHub); else
// a fresh GitHub stageLabeler over this client. A selector that answers
// nil keeps the GitHub path for a GitHub ref, so a hive that installs one
// only for its non-GitHub repos leaves its GitHub repos' writes
// byte-for-byte unchanged.
func (w *stageWriter) labeler(ref stageengine.Ref) stagelabels.Labeler {
	if sel := w.labelerFor.Load(); sel != nil {
		if l := (*sel)(ref); l != nil {
			return l
		}
	}
	if !ref.IsDefaultSource() {
		// An explicitly sourced ref never falls back to GitHub: without a
		// forge resolver it fails closed.
		if res := w.forgeLabeler.Load(); res != nil && *res != nil {
			return &forgeStageIO{ref: ref, resolve: *res}
		}
		return nil
	}
	if w.c == nil || w.c.client == nil {
		return nil
	}
	return &stageLabeler{c: w.c, observed: map[int]string{}}
}

// suppressedLabeler is the optional report a labeler's write-back gate
// makes to the stage writer: the gate refused a write during the Enforce
// that just ran, so the outcome is suppressed rather than applied. The
// GitHub stageLabeler implements it; a forge labeler with its own gate can
// too, and one without simply does not.
type suppressedLabeler interface {
	Suppressed() bool
}

// StageWriter returns the client's stage writer. One per client, so the
// per-Ref locks are shared by every reconciler built over it.
func (c *Client) StageWriter() stageengine.StageWriter {
	if c == nil {
		return nil
	}
	c.stageEngineMu.Lock()
	defer c.stageEngineMu.Unlock()
	if c.stageWriter == nil {
		c.stageWriter = &stageWriter{c: c}
	}
	return c.stageWriter
}

// SetStageLabelerFor installs the per-repo stage labeler selector on this
// client's stage writer (creating the writer first if no reconciler has
// yet). A Ref the selector answers with a labeler is enforced through that
// labeler; nil answers keep the GitHub stageLabeler, so installing one
// changes nothing for the repos a GitHub hive sweeps. Safe to call while
// writes are in flight: the writer reads the selector per write.
func (c *Client) SetStageLabelerFor(sel StageLabelerSelector) {
	if c == nil || sel == nil {
		return
	}
	c.stageEngineMu.Lock()
	defer c.stageEngineMu.Unlock()
	if c.stageWriter == nil {
		c.stageWriter = &stageWriter{c: c}
	}
	c.stageWriter.labelerFor.Store(&sel)
}

// StageReconciler returns the reconciler the sweeps route their stage
// writes through, built once per Store over this client's StageWriter.
// opts may be nil: the default is stageengine.DefaultMode (enforce), so
// the engine's derivation is what lands on the item. A caller's opts are
// honoured field by field; nil fields take the same defaults. The first
// call for a Store fixes its reconciler; later calls return it whatever
// opts they pass, so cmd/hive's boot-time call is the one construction
// and the sweeps share it.
func (c *Client) StageReconciler(store *stagelabels.Store, opts *stageengine.Options, logger *slog.Logger) stageengine.Reconciler {
	if c == nil {
		return nil
	}
	if store == nil {
		store = stagelabels.Shared()
	}
	c.stageEngineMu.Lock()
	defer c.stageEngineMu.Unlock()
	if r, ok := c.stageEngines[store]; ok {
		return r
	}
	var o stageengine.Options
	if opts != nil {
		o = *opts
	}
	o.Store = store
	if o.Writer == nil {
		if c.stageWriter == nil {
			c.stageWriter = &stageWriter{c: c}
		}
		o.Writer = c.stageWriter
	}
	if o.Mode == "" {
		o.Mode = stageengine.DefaultMode
	}
	if o.Logger == nil && logger != nil {
		o.Logger = logger
	}
	if o.WorkflowFor != nil {
		// The in-progress sweep and the FactSink must derive through the
		// same bound model as the sweeps (hivecommons/hive#18434).
		c.SetStageWorkflowFor(o.WorkflowFor)
	}
	if o.StickyRemovalActor == nil {
		// Attribute a manual whose-turn label removal to its timeline actor
		// (hivecommons/hive#20979) through this client's existing read
		// permissions.
		o.StickyRemovalActor = c.stickyRemovalActor
	}
	r := stageengine.New(o)
	if c.stageEngines == nil {
		c.stageEngines = map[*stagelabels.Store]stageengine.Reconciler{}
	}
	c.stageEngines[store] = r
	return r
}
