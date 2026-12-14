package knowledge

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Entry retirement (#23961). The lifecycle state API rewrites an entry's
// frontmatter, which only works for a writable local channel. Entries the
// bead synthesizer writes into its reserved vault, entries of a git source
// and entries of a remote wiki layer cannot be rewritten that way, so a stale
// one used to stay approved and primed forever. The retirement store records
// an owner's decision by entry id instead: a retired id is deprecated in
// every layer (Fact.EffectiveState) without touching the layer that holds it,
// so it leaves kicks, the table of contents, default search and the public
// MCP, and stays readable with include_states=deprecated. Restoring the id
// (state approved) undoes it and records an owner re-verification time,
// which also refreshes the entry's age for the primer.

//go:embed retired_seed.tsv
var retiredSeedTSV string

// retirementsFile is the retirement store under knowledgeBaseDir.
const retirementsFile = "retired-entries.json"

// retirementRecord is an owner decision about one entry id. Retired false
// with a VerifiedAt is a restore or re-verification; it also overrides a
// seeded retirement.
type retirementRecord struct {
	Retired    bool      `json:"retired"`
	Reason     string    `json:"reason,omitempty"`
	Layer      string    `json:"layer,omitempty"`
	At         time.Time `json:"at"`
	VerifiedAt time.Time `json:"verified_at,omitempty"`
}

type retirementRegistry struct {
	mu sync.RWMutex
	// seed is the documented-stale stock shipped with the binary
	// (retired_seed.tsv): id -> reason.
	seed map[string]string
	// records are the owner decisions persisted under knowledgeBaseDir.
	records map[string]retirementRecord
	loaded  bool
}

// retirements is the process-wide retirement store. Fact.EffectiveState reads
// it on every call, so it is package state rather than a KnowledgeAPI field:
// the primer, the table of contents and the dashboard all build facts without
// a KnowledgeAPI at hand.
var retirements = newRetirementRegistry(parseRetiredSeed(retiredSeedTSV))

func newRetirementRegistry(seed map[string]string) *retirementRegistry {
	return &retirementRegistry{seed: seed, records: map[string]retirementRecord{}}
}

// parseRetiredSeed reads <id><TAB><reason> lines, ignoring comments and
// blank lines.
func parseRetiredSeed(tsv string) map[string]string {
	seed := map[string]string{}
	for _, line := range strings.Split(tsv, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, reason, _ := strings.Cut(line, "\t")
		if id = strings.TrimSpace(id); id != "" {
			seed[id] = strings.TrimSpace(reason)
		}
	}
	return seed
}

// retired reports whether id is retired: an owner record says so, or the
// seed lists it and no owner record overrides it.
func (r *retirementRegistry) retired(id string) bool {
	if id == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if rec, ok := r.records[id]; ok {
		return rec.Retired
	}
	_, seeded := r.seed[id]
	return seeded
}

// verifiedAt returns the owner re-verification time recorded for id, or zero.
func (r *retirementRegistry) verifiedAt(id string) time.Time {
	if id == "" {
		return time.Time{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.records[id].VerifiedAt
}

// path is the store file; it follows knowledgeBaseDir so tests redirect it
// with SetBaseDirForTest.
func (r *retirementRegistry) path() string {
	return filepath.Join(knowledgeBaseDir, retirementsFile)
}

// loadLocked reads the store once. A missing file is an empty store.
func (r *retirementRegistry) loadLocked() error {
	if r.loaded {
		return nil
	}
	data, err := os.ReadFile(r.path())
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.loaded = true
		return nil
	case err != nil:
		return fmt.Errorf("reading retirement store: %w", err)
	}
	var stored map[string]retirementRecord
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("parsing retirement store %s: %w", r.path(), err)
	}
	for id, rec := range stored {
		r.records[id] = rec
	}
	r.loaded = true
	return nil
}

// set records rec for id and persists the store. The store is loaded first,
// so a write never drops decisions made before this process started.
func (r *retirementRegistry) set(id string, rec retirementRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.loadLocked(); err != nil {
		return err
	}
	next := make(map[string]retirementRecord, len(r.records)+1)
	for k, v := range r.records {
		next[k] = v
	}
	next[id] = rec
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.path()), 0o755); err != nil {
		return fmt.Errorf("creating retirement store dir: %w", err)
	}
	tmp := r.path() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("writing retirement store: %w", err)
	}
	if err := os.Rename(tmp, r.path()); err != nil {
		return fmt.Errorf("renaming retirement store into place: %w", err)
	}
	r.records = next
	return nil
}

// LoadRetirements reads the persisted retirement store under the knowledge
// data directory. The hive calls it once at boot; until then only the seeded
// retirements apply.
func LoadRetirements() error {
	retirements.mu.Lock()
	defer retirements.mu.Unlock()
	return retirements.loadLocked()
}

// IsolateRetirementsForTest gives t an empty, unseeded retirement store and
// restores the process store when t ends.
func IsolateRetirementsForTest(t interface {
	Helper()
	Cleanup(func())
}) {
	t.Helper()
	old := retirements
	retirements = newRetirementRegistry(map[string]string{})
	t.Cleanup(func() { retirements = old })
}

// EntryNotWritableError reports that no writable local channel holds an
// entry, naming the layer that does hold it so the owner knows where its
// truth lives (#23961). It matches ErrEntryNotWritable with errors.Is.
type EntryNotWritableError struct {
	ID string
	// Holder names the layer holding the entry; empty when no layer does.
	Holder string
	// SourceLayer is the holder's source_layer selector.
	SourceLayer LayerType
	// Hint says what the owner can do instead.
	Hint string
}

func (e *EntryNotWritableError) Error() string {
	if e.Holder == "" {
		return fmt.Sprintf("%s: no knowledge layer holds %q", ErrEntryNotWritable, e.ID)
	}
	msg := fmt.Sprintf("%s: %q is held by %s (source_layer %s)", ErrEntryNotWritable, e.ID, e.Holder, e.SourceLayer)
	if e.Hint != "" {
		msg += "; " + e.Hint
	}
	return msg
}

func (e *EntryNotWritableError) Unwrap() error { return ErrEntryNotWritable }

// entryHolder describes the non-writable layer holding an entry.
type entryHolder struct {
	name   string
	source LayerType
	hint   string
	fact   *Fact
}

const (
	retireHint        = "only state deprecated (retire) or approved (restore) applies to it"
	wikiLayerHint     = "change its status on the wiki with PUT /api/knowledge/{layer}/{slug}, or set state deprecated to retire it here"
	gitSourceHint     = "edit it in the source repository, or set state deprecated to retire it here"
	reservedVaultHint = "it is written by the bead synthesizer; " + retireHint
)

// lookupEntryHolder finds the first non-writable layer holding id: a vault
// the state API may not rewrite (the reserved bead-synth vault), a ready git
// source, then a remote wiki layer. A non-empty source restricts the lookup
// to that source_layer.
func (k *KnowledgeAPI) lookupEntryHolder(ctx context.Context, source LayerType, id string) *entryHolder {
	for _, v := range k.FileStores() {
		sl := vaultSourceLayer(v)
		if source != "" && source != sl {
			continue
		}
		if f, err := v.ReadPage(id); err == nil {
			f.SourceLayer = sl
			name := fmt.Sprintf("vault %q", v.Name())
			hint := retireHint
			if v.Name() == reservedVaultName {
				name = fmt.Sprintf("the reserved automation channel %q", v.Name())
				hint = reservedVaultHint
			}
			return &entryHolder{name: name, source: sl, hint: hint, fact: f}
		}
	}
	sources := k.gitSourceSnapshot()
	gitLayers := gitSourceLayers(sources)
	for _, gs := range sources {
		sl := gitLayers[gs]
		store := gs.Store()
		if (source != "" && source != sl) || !gs.Ready() || store == nil {
			continue
		}
		if f, err := store.ReadPage(id); err == nil {
			f.Layer = gs.Config().Layer
			f.SourceLayer = sl
			return &entryHolder{name: fmt.Sprintf("git source %q", gs.Config().Name), source: sl, hint: gitSourceHint, fact: f}
		}
	}
	for _, lc := range k.wikiLayers() {
		sl := lc.wikiSourceLayer()
		if source != "" && source != sl {
			continue
		}
		if f := k.readWikiFact(ctx, sl, id); f != nil {
			return &entryHolder{name: fmt.Sprintf("wiki layer %q", lc.layerType), source: sl, hint: wikiLayerHint, fact: f}
		}
	}
	return nil
}

// ApplyEntryState is the owner's lifecycle change by entry id (PUT
// /api/knowledge/entry/{id}/state). An entry in a writable channel has its
// frontmatter rewritten (SetEntryStateInLayer); approving it also stamps
// `verified_at:` with now, the owner's re-verification. An entry in a layer
// the API cannot rewrite is retired (deprecated) or restored (approved) in
// the retirement store instead, and change.Retired says so. Any other change
// to such an entry returns an EntryNotWritableError naming its layer.
func (k *KnowledgeAPI) ApplyEntryState(ctx context.Context, source LayerType, id string, state LifecycleState, supersededBy, reason string, now time.Time) (EntryStateChange, error) {
	change, err := k.SetEntryStateInLayer(source, id, state, supersededBy)
	if err == nil {
		return k.afterWritableChange(source, id, state, change, now)
	}
	if !errors.Is(err, ErrEntryNotWritable) {
		return change, err
	}
	holder := k.lookupEntryHolder(ctx, source, id)
	if holder == nil {
		return EntryStateChange{}, &EntryNotWritableError{ID: id}
	}
	notWritable := &EntryNotWritableError{ID: id, Holder: holder.name, SourceLayer: holder.source, Hint: holder.hint}
	if supersededBy != "" {
		return EntryStateChange{}, notWritable
	}
	previous := holder.fact.EffectiveState()
	var rec retirementRecord
	switch {
	case state == StateDeprecated:
		rec = retirementRecord{Retired: true, Reason: reason, Layer: string(holder.source), At: now.UTC()}
	case state == StateApproved && (retirements.retired(id) || previous == StateApproved):
		rec = retirementRecord{Retired: false, Reason: reason, Layer: string(holder.source), At: now.UTC(), VerifiedAt: now.UTC()}
	default:
		return EntryStateChange{}, notWritable
	}
	if err := retirements.set(id, rec); err != nil {
		return EntryStateChange{}, err
	}
	// Re-read so a file-backed fact's State reflects the new decision: the
	// read above folded the old retirement into it.
	if after := k.lookupEntryHolder(ctx, holder.source, id); after != nil {
		holder = after
	}
	f := *holder.fact
	f.State = f.EffectiveState()
	return EntryStateChange{Channel: holder.name, Previous: previous, Fact: &f, Retired: true}, nil
}

// afterWritableChange finishes a frontmatter change: an owner approval
// stamps verified_at, and an id the retirement store retired is released so
// the entry's own state rules again.
func (k *KnowledgeAPI) afterWritableChange(source LayerType, id string, state LifecycleState, change EntryStateChange, now time.Time) (EntryStateChange, error) {
	released := retirements.retired(id)
	if released {
		if err := retirements.set(id, retirementRecord{Retired: false, Layer: string(change.Fact.SourceLayer), At: now.UTC()}); err != nil {
			return change, err
		}
	}
	if state != StateApproved && !released {
		return change, nil
	}
	v, _ := k.writableVaultHolding(source, id)
	if v == nil {
		return change, nil
	}
	if state == StateApproved {
		if err := v.MarkVerified(id, now); err != nil {
			return change, err
		}
	}
	after, err := v.ReadPage(id)
	if err != nil {
		return change, err
	}
	after.SourceLayer = vaultSourceLayer(v)
	change.Fact = after
	return change, nil
}

// MarkVerified records at as the entry's `verified_at:` frontmatter, the time
// an owner last confirmed it, which restarts its age for the primer.
func (s *FileStore) MarkVerified(slug string, at time.Time) error {
	if err := s.rewriteFrontmatter(slug, map[string]string{"verified_at": at.UTC().Format(time.RFC3339)}); err != nil {
		return err
	}
	s.reindex()
	return nil
}
