package dashboard

// contribute_eval.go — the operator eval queue (hivecommons/hive#22339, part of
// the head-to-head evaluation mode in #22316).
//
// An operator queues issues as eval tasks (contribute_eval_api.go). The hub
// hands an eval entry only to a relay that has opted in, is under its daily
// cap, and would otherwise sit idle (selectTaskOrEval in contribute_select.go),
// and gives the same entry to at least WantedConfigurations DIFFERENT run
// configurations so their results can be compared on the same task.
//
// Eval dispatch is in-memory bookkeeping plus this file's JSON: it never
// claims, assigns, labels or comments on the GitHub issue, never sets the
// connection's currentTask (so no lease, claim ledger entry, scoped token or
// pickup comment exists for it), and never counts against the production
// rate windows. The only GitHub traffic in this feature is the read-only
// base-commit lookup when an operator queues an entry without a base_sha.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

const (
	// evalQueueFileName is the persisted queue, kept in the contributors state
	// directory beside the task-run log (and the eval result log that
	// #22336 adds there).
	evalQueueFileName = "eval_queue.json"
	// evalDefaultWantedConfigurations is how many distinct configurations an
	// entry is handed to when the operator does not say: two is the smallest
	// head-to-head.
	evalDefaultWantedConfigurations = 2
	// evalMaxWantedConfigurations bounds an operator-supplied value.
	evalMaxWantedConfigurations = 16
	// evalDefaultDailyCap is used when a relay opts in without naming a cap.
	// Eval costs the contributor tokens, so the default is conservative.
	evalDefaultDailyCap = 1
	// evalMaxDailyCap bounds a relay-declared cap.
	evalMaxDailyCap = 100
	// evalDispatchWindow is the rolling window the hub-side daily counter uses.
	evalDispatchWindow = 24 * time.Hour
	// evalMaxQueueRequest bounds one POST so an operator typo cannot queue
	// thousands of entries (and thousands of base-commit lookups).
	evalMaxQueueRequest = 50
)

// ContributorEvalDeclaration is the relay's opt-in to eval tasks, declared on
// auth_response under capabilities.eval. A relay that never sends it is not
// offered eval work.
type ContributorEvalDeclaration struct {
	OptIn     bool `json:"opt_in,omitempty"`
	MaxPerDay int  `json:"max_per_day,omitempty"`
}

// sanitizedEvalDeclaration bounds a declared cap; nil stays nil.
func sanitizedEvalDeclaration(d *ContributorEvalDeclaration) *ContributorEvalDeclaration {
	if d == nil || (!d.OptIn && d.MaxPerDay == 0) {
		return nil
	}
	out := *d
	if out.MaxPerDay < 0 {
		out.MaxPerDay = 0
	}
	if out.MaxPerDay > evalMaxDailyCap {
		out.MaxPerDay = evalMaxDailyCap
	}
	return &out
}

// dailyCap is the effective per-day cap for an opted-in relay.
func (d *ContributorEvalDeclaration) dailyCap() int {
	if d == nil || !d.OptIn {
		return 0
	}
	if d.MaxPerDay <= 0 {
		return evalDefaultDailyCap
	}
	return d.MaxPerDay
}

// EvalQueueEntry is one queued eval task. Assigned holds the configuration
// keys (evalConfigurationKey) it was handed to, Results the ones that
// reported back; the entry retires once Results reaches WantedConfigurations.
type EvalQueueEntry struct {
	EvalID               string     `json:"eval_id"`
	Repo                 string     `json:"repo"`
	Number               int        `json:"number"`
	BaseSHA              string     `json:"base_sha"`
	WantedConfigurations int        `json:"wanted_configurations"`
	Assigned             []string   `json:"assigned"`
	Results              []string   `json:"results,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	CreatedBy            string     `json:"created_by,omitempty"`
	RetiredAt            *time.Time `json:"retired_at,omitempty"`
}

func (e *EvalQueueEntry) retired() bool { return e.RetiredAt != nil }

func (e *EvalQueueEntry) clone() EvalQueueEntry {
	out := *e
	out.Assigned = append([]string{}, e.Assigned...)
	out.Results = append([]string(nil), e.Results...)
	if e.RetiredAt != nil {
		t := *e.RetiredAt
		out.RetiredAt = &t
	}
	return out
}

// evalQueueFile is the on-disk shape. Dispatches is the hub-side daily
// counter, kept so a restart cannot reset a relay's cap.
type evalQueueFile struct {
	Entries    []*EvalQueueEntry      `json:"entries"`
	Dispatches map[string][]time.Time `json:"dispatches,omitempty"`
}

// evalQueue is the operator eval queue. All methods are safe for concurrent use.
type evalQueue struct {
	mu         sync.Mutex
	path       string
	entries    []*EvalQueueEntry
	dispatches map[string][]time.Time
}

var errEvalEntryNotFound = errors.New("eval entry not found")

// newEvalQueue loads the queue at path; an empty path keeps it in memory only.
func newEvalQueue(path string) *evalQueue {
	q := &evalQueue{path: path, dispatches: map[string][]time.Time{}}
	if path == "" {
		return q
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return q
	}
	var f evalQueueFile
	if json.Unmarshal(data, &f) != nil {
		return q
	}
	for _, e := range f.Entries {
		if e != nil && e.EvalID != "" {
			q.entries = append(q.entries, e)
		}
	}
	for k, v := range f.Dispatches {
		q.dispatches[k] = v
	}
	return q
}

func (q *evalQueue) saveLocked() error {
	if q.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(evalQueueFile{Entries: q.entries, Dispatches: q.dispatches}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(q.path), 0o755); err != nil {
		return err
	}
	tmp := q.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, q.path)
}

func newEvalID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ev-%d", time.Now().UnixNano())
	}
	return "ev-" + hex.EncodeToString(b[:])
}

// Enqueue adds entries, skipping any that duplicate a live (not retired)
// entry for the same repo, number and base commit. It returns the entries
// actually added.
func (q *evalQueue) Enqueue(in []EvalQueueEntry, by string, now time.Time) ([]EvalQueueEntry, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var added []EvalQueueEntry
	for _, e := range in {
		dup := false
		for _, have := range q.entries {
			if !have.retired() && strings.EqualFold(have.Repo, e.Repo) && have.Number == e.Number && have.BaseSHA == e.BaseSHA {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		wanted := e.WantedConfigurations
		if wanted <= 0 {
			wanted = evalDefaultWantedConfigurations
		}
		if wanted > evalMaxWantedConfigurations {
			wanted = evalMaxWantedConfigurations
		}
		entry := &EvalQueueEntry{
			EvalID:               newEvalID(),
			Repo:                 e.Repo,
			Number:               e.Number,
			BaseSHA:              e.BaseSHA,
			WantedConfigurations: wanted,
			Assigned:             []string{},
			CreatedAt:            now.UTC(),
			CreatedBy:            by,
		}
		q.entries = append(q.entries, entry)
		added = append(added, entry.clone())
	}
	if len(added) == 0 {
		return nil, nil
	}
	return added, q.saveLocked()
}

// List returns a copy of every entry, oldest first.
func (q *evalQueue) List() []EvalQueueEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]EvalQueueEntry, 0, len(q.entries))
	for _, e := range q.entries {
		out = append(out, e.clone())
	}
	return out
}

// dispatchedToday counts identity's eval dispatches in the rolling window.
func (q *evalQueue) dispatchedToday(identity string, now time.Time) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pruneLocked(identity, now))
}

func (q *evalQueue) pruneLocked(identity string, now time.Time) []time.Time {
	cutoff := now.Add(-evalDispatchWindow)
	kept := q.dispatches[identity][:0]
	for _, t := range q.dispatches[identity] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(q.dispatches, identity)
		return nil
	}
	q.dispatches[identity] = kept
	return kept
}

// Offer picks the oldest live entry that still wants a configuration and has
// not been given to this one, records the assignment and the dispatch, and
// returns a copy. It returns false when identity is at dailyCap or nothing
// fits. An empty configuration never matches: without one the hub cannot tell
// two runs apart.
func (q *evalQueue) Offer(identity, configuration string, dailyCap int, now time.Time) (EvalQueueEntry, bool) {
	if identity == "" || configuration == "" || dailyCap <= 0 {
		return EvalQueueEntry{}, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pruneLocked(identity, now)) >= dailyCap {
		return EvalQueueEntry{}, false
	}
	for _, e := range q.entries {
		if e.retired() || len(e.Assigned) >= e.WantedConfigurations || containsFold(e.Assigned, configuration) {
			continue
		}
		e.Assigned = append(e.Assigned, configuration)
		q.dispatches[identity] = append(q.dispatches[identity], now.UTC())
		_ = q.saveLocked()
		return e.clone(), true
	}
	return EvalQueueEntry{}, false
}

// RecordResult notes that configuration reported a result for evalID and
// retires the entry once WantedConfigurations results are in. A configuration
// the entry was never handed to, or one that already reported, is refused.
func (q *evalQueue) RecordResult(evalID, configuration string, now time.Time) (EvalQueueEntry, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.entries {
		if e.EvalID != evalID {
			continue
		}
		if !containsFold(e.Assigned, configuration) {
			return e.clone(), fmt.Errorf("eval %s was not assigned to configuration %q", evalID, configuration)
		}
		if containsFold(e.Results, configuration) {
			return e.clone(), fmt.Errorf("eval %s already has a result from configuration %q", evalID, configuration)
		}
		e.Results = append(e.Results, configuration)
		if len(e.Results) >= e.WantedConfigurations && e.RetiredAt == nil {
			t := now.UTC()
			e.RetiredAt = &t
		}
		return e.clone(), q.saveLocked()
	}
	return EvalQueueEntry{}, errEvalEntryNotFound
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// evalConfigurationKey names a relay's run configuration: backend, model and
// reasoning effort. Two relays with the same key are the same configuration
// for head-to-head purposes. Empty when the relay did not report a model.
func evalConfigurationKey(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	backend, model, effort := c.cliBackend, c.model, c.reasoningEffort
	c.mu.Unlock()
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return ""
	}
	backend = strings.ToLower(strings.TrimSpace(backend))
	if backend == "" {
		backend = "unknown"
	}
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" {
		effort = "default"
	}
	return backend + "/" + model + "/" + effort
}

// evalQueueStore returns the hub's eval queue, loading it on first use.
func (h *ContributeWSHub) evalQueueStore() *evalQueue {
	h.evalQueueOnce.Do(func() {
		if h.evalQueue == nil {
			h.evalQueue = newEvalQueue(h.evalQueueFile)
		}
	})
	return h.evalQueue
}

// evalBaseResolver finds the commit an eval entry pins when the operator gave
// none. Read-only.
type evalBaseResolver interface {
	ResolveEvalBase(ctx context.Context, repo string, number int) (string, error)
}

// githubEvalBaseResolver resolves a base commit with read-only REST calls:
// for an issue closed by a commit (a merged fix), the first parent of that
// commit, i.e. the tree the fix was written against; otherwise the head of
// the repository's default branch.
type githubEvalBaseResolver struct {
	client *gh.Client
}

func (r githubEvalBaseResolver) ResolveEvalBase(ctx context.Context, repo string, number int) (string, error) {
	if r.client == nil {
		return "", errors.New("no GitHub client configured")
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return "", fmt.Errorf("repository %q is not owner/name", repo)
	}
	issue, _, err := r.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return "", fmt.Errorf("read %s#%d: %w", repo, number, err)
	}
	if issue.GetState() == "closed" {
		if sha := r.fixBase(ctx, owner, name, number); sha != "" {
			return sha, nil
		}
	}
	info, _, err := r.client.Repositories.Get(ctx, owner, name)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", repo, err)
	}
	branch, _, err := r.client.Repositories.GetBranch(ctx, owner, name, info.GetDefaultBranch(), 1)
	if err != nil {
		return "", fmt.Errorf("read %s default branch: %w", repo, err)
	}
	sha := branch.GetCommit().GetSHA()
	if sha == "" {
		return "", fmt.Errorf("%s default branch has no head commit", repo)
	}
	return sha, nil
}

// fixBase returns the first parent of the commit that closed the issue, or
// "" when the issue was not closed by a commit.
func (r githubEvalBaseResolver) fixBase(ctx context.Context, owner, name string, number int) string {
	events, _, err := r.client.Issues.ListIssueEvents(ctx, owner, name, number, &gh.ListOptions{PerPage: 100})
	if err != nil {
		return ""
	}
	closing := ""
	for _, ev := range events {
		if ev.GetEvent() == "closed" && ev.GetCommitID() != "" {
			closing = ev.GetCommitID()
		}
	}
	if closing == "" {
		return ""
	}
	commit, _, err := r.client.Git.GetCommit(ctx, owner, name, closing)
	if err != nil || len(commit.Parents) == 0 {
		return ""
	}
	return commit.Parents[0].GetSHA()
}
