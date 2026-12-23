// Package mergestack is the hive's own speculative merge queue
// (hivecommons/hive#26315): the next few ready members of a base's merge
// train are tested as a stack on throwaway refs, so more than one of them
// can merge per CI cycle without any of them merging on a base it was not
// tested on, and without a single new head on any pull request.
//
// For a base tip B and ready members m1..mk in train order, ref n is
// B + m1 + ... + mn: each member's head merged into the ref before it, the
// way merging that pull request lands it. CI runs on every ref. When ref 1
// is green, m1 is merged the ordinary way; the base then has ref 1's tree,
// which is the tree ref 2 was built on, so m2 may merge on the proof of ref
// 2, and so on.
//
// The invariant, enforced by MayMerge immediately before every merge:
//
//   - the member is the first slot of the stack and its ref passed every
//     required check;
//   - the member's head is the head its ref was built from;
//   - the base tip's tree is the tree the member's ref was built on;
//   - the tree the forge says this merge will produce on that tip is the
//     tree of the member's ref.
//
// So nothing merges unless the exact tree the base will have after the merge
// has passed the required checks. Anything else, an outside merge, a moved
// head, a different merge result, discards the proofs it voids; the refs are
// rebuilt and nothing merges on a stale proof. The package only decides and
// keeps the ledger: it never merges, and it writes nothing but its own refs.
package mergestack

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultDepth is how many members are tested at once when a policy does not
// say; DefaultRefPrefix the branch namespace the throwaway refs live in.
const (
	DefaultDepth        = 3
	DefaultRefPrefix    = "hive-train"
	DefaultProofTimeout = 90 * time.Minute
	// MergeVisibleWithin is how long after a stack merge the base may still
	// show the tree from before it without the stack being discarded.
	MergeVisibleWithin = 5 * time.Minute
)

// Member is one ready pull request, in train order.
type Member struct {
	Number int
	Head   string
}

// CheckState is what the required checks say about one commit.
type CheckState int

const (
	// ChecksPending: at least one required check has not finished.
	ChecksPending CheckState = iota
	// ChecksGreen: every required check is reported and passed.
	ChecksGreen
	// ChecksFailed: a required check failed.
	ChecksFailed
	// ChecksMissing: a required check is not reported on the commit at all.
	ChecksMissing
)

// CheckResult is the state and, for failed or missing, the check that says so.
type CheckResult struct {
	State CheckState
	Check string
}

// Forge is what the stack needs from the code host. Merge merges head into
// the branch ref the way merging that pull request lands it and reports the
// new commit and its tree; conflict is a head that does not merge cleanly.
// PredictedMergeTree is the tree the host says merging pull request number
// at head into the base tip baseTip will produce; ok is false when the host
// has not computed it for exactly that tip and head.
type Forge interface {
	BaseTip(ctx context.Context, base string) (commit, tree string, err error)
	CreateRef(ctx context.Context, ref, commit string) error
	Merge(ctx context.Context, ref, head string, number int) (commit, tree string, conflict bool, err error)
	DeleteRef(ctx context.Context, ref string) error
	Checks(ctx context.Context, commit string, required []string) (CheckResult, error)
	PredictedMergeTree(ctx context.Context, number int, baseTip, head string) (tree string, ok bool, err error)
}

// Policy is one repository's settings.
type Policy struct {
	// Depth is the most members tested at once; 0 or less means DefaultDepth.
	Depth int
	// RequiredChecks are the checks that constitute the proof. With none
	// there is no proof and nothing is stacked.
	RequiredChecks []string
	// RetryFailedOnce rebuilds a ref once when a required check fails on it,
	// before the member is ejected.
	RetryFailedOnce bool
	// RefPrefix is the branch namespace; empty means DefaultRefPrefix.
	RefPrefix string
	// ProofTimeout is how long a ref may wait for its required checks to be
	// reported and finish; 0 or less means DefaultProofTimeout.
	ProofTimeout time.Duration
}

func (p Policy) depth() int {
	if p.Depth <= 0 {
		return DefaultDepth
	}
	return p.Depth
}

func (p Policy) prefix() string {
	if s := strings.Trim(strings.TrimSpace(p.RefPrefix), "/"); s != "" {
		return s
	}
	return DefaultRefPrefix
}

func (p Policy) proofTimeout() time.Duration {
	if p.ProofTimeout <= 0 {
		return DefaultProofTimeout
	}
	return p.ProofTimeout
}

// Slot is one member's place in the stack and the proof for it.
type Slot struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Ref    string `json:"ref"`
	// Commit and Tree are the ref's head; ParentCommit and ParentTree what
	// it was built on (the base tip for the first slot, the slot ahead
	// otherwise).
	Commit       string    `json:"commit"`
	Tree         string    `json:"tree"`
	ParentCommit string    `json:"parent_commit"`
	ParentTree   string    `json:"parent_tree"`
	Proven       bool      `json:"proven,omitempty"`
	Retried      bool      `json:"retried,omitempty"`
	BuiltAt      time.Time `json:"built_at"`
	// Waiting names a required check that is not reported on the ref yet.
	Waiting string `json:"waiting,omitempty"`
}

// Exclusion is why a member is left out of the stack at one head: a required
// check failed on its ref (Check), it does not merge on top of the members
// ahead (Conflict), or its proof never arrived (Unproven). A new head lifts
// it, and for a conflict so does a base that moved (OnBase is the base tree
// it was tried over): a member ahead merged, or left.
type Exclusion struct {
	Head     string `json:"head"`
	Check    string `json:"check,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
	Unproven bool   `json:"unproven,omitempty"`
	OnBase   string `json:"on_base,omitempty"`
	OnTopOf  []int  `json:"on_top_of,omitempty"`
}

// Metrics are a base's running totals. No field counts heads pushed to a
// pull request: the stack never pushes one.
type Metrics struct {
	RefsBuilt  int `json:"refs_built"`
	RefsWasted int `json:"refs_wasted"`
	Merged     int `json:"merged"`
	Ejected    int `json:"ejected"`
	Discards   int `json:"discards"`
}

// Stack is the ledger of one base.
type Stack struct {
	Base string `json:"base"`
	// BaseTree is the tree the first slot is built on: the base tip's tree
	// when the stack was started, then the tree of each slot that merged.
	BaseTree string `json:"base_tree"`
	// AfterMerge is the member whose merge BaseTree now stands for, until
	// the base tip is seen to have that tree.
	AfterMerge int `json:"after_merge,omitempty"`
	// PrevTree and MergedAt are the base tree before that merge and when it
	// was recorded: for MergeVisibleWithin a base that still shows PrevTree
	// is a merge the forge has not shown yet, not a different base.
	PrevTree string    `json:"prev_tree,omitempty"`
	MergedAt time.Time `json:"merged_at,omitempty"`

	Seq      int               `json:"seq"`
	Slots    []Slot            `json:"slots,omitempty"`
	Excluded map[int]Exclusion `json:"excluded,omitempty"`
	Metrics  Metrics           `json:"metrics"`
}

// Store keeps one Stack per key. Load of an unknown key is an empty Stack.
type Store interface {
	Load(key string) (Stack, error)
	Save(key string, st Stack) error
}

// MemoryStore is a Store for tests and for a hive without a state volume.
type MemoryStore struct {
	mu    sync.Mutex
	items map[string]Stack
}

func (m *MemoryStore) Load(key string) (Stack, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneStack(m.items[key]), nil
}

func (m *MemoryStore) Save(key string, st Stack) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]Stack{}
	}
	m.items[key] = cloneStack(st)
	return nil
}

func cloneStack(st Stack) Stack {
	st.Slots = slices.Clone(st.Slots)
	excluded := make(map[int]Exclusion, len(st.Excluded))
	for n, e := range st.Excluded {
		e.OnTopOf = slices.Clone(e.OnTopOf)
		excluded[n] = e
	}
	st.Excluded = excluded
	return st
}

// Member states reported by Advance.
const (
	StateProven   = "proven"    // its ref passed; it merges when it is first
	StateTesting  = "testing"   // its ref is built and CI runs on it
	StateNoProof  = "no-proof"  // a required check is not reported on its ref
	StateWaiting  = "waiting"   // beyond the stack depth
	StateEjected  = "ejected"   // a required check failed on its ref
	StateConflict = "conflict"  // does not merge on top of the members ahead
	StateUnproven = "unproven"  // its proof never arrived; not stacked at this head
	StateNoChecks = "no-checks" // the repository lists no checks to prove with
)

// Status is where one ready member stands after Advance.
type Status struct {
	Number   int
	State    string
	Position int   // 1-based place in the stack, 0 when not in it
	Of       int   // members in the stack
	OnTopOf  []int // the members its ref was built on
	Check    string
}

// Event is one thing Advance did, for the log.
type Event struct {
	Kind    string // build, proof, discard, eject, retry, exclude
	Number  int
	Ref     string
	Detail  string
	OnTopOf []int
}

// Engine advances stacks. One Engine serves every base of a repository; the
// key a caller passes names the repository and base.
type Engine struct {
	Forge Forge
	Store Store
	Now   func() time.Time
	mu    sync.Mutex
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func refName(p Policy, base string, seq, position int) string {
	return fmt.Sprintf("%s/%s/%d/%d", p.prefix(), strings.Trim(base, "/"), seq, position)
}

func (st *Stack) ahead(i int) []int {
	out := make([]int, 0, i)
	for _, s := range st.Slots[:i] {
		out = append(out, s.Number)
	}
	return out
}

// discardFrom deletes the refs of slots[i:] and drops them. The proofs are
// void: the tree they were built on will not exist.
func (e *Engine) discardFrom(ctx context.Context, st *Stack, i int, why string, events *[]Event) {
	if i >= len(st.Slots) {
		return
	}
	for _, s := range st.Slots[i:] {
		// A ref that cannot be deleted now is deleted by Sweep later; the
		// ledger no longer vouches for it either way.
		_ = e.Forge.DeleteRef(ctx, s.Ref)
		st.Metrics.RefsWasted++
		*events = append(*events, Event{Kind: "discard", Number: s.Number, Ref: s.Ref, Detail: why})
	}
	st.Slots = st.Slots[:i]
	st.Metrics.Discards++
}

// Advance brings the stack of key up to date with the base and the ready
// members (in train order) and reports where each member stands. It builds
// at most policy.Depth refs, checks the proofs of the ones built, ejects a
// member whose ref failed and voids every proof behind it. It merges nothing.
func (e *Engine) Advance(ctx context.Context, key, base string, ready []Member, policy Policy) ([]Status, []Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.Store.Load(key)
	if err != nil {
		return nil, nil, err
	}
	st.Base = base
	if st.Excluded == nil {
		st.Excluded = map[int]Exclusion{}
	}
	var events []Event
	tip, tipTree, err := e.Forge.BaseTip(ctx, base)
	if err != nil {
		return nil, nil, err
	}
	if tip == "" || tipTree == "" {
		return nil, nil, fmt.Errorf("mergestack: base %s has no readable tip", base)
	}
	switch {
	case st.BaseTree == tipTree:
		st.AfterMerge, st.PrevTree = 0, ""
	case st.AfterMerge != 0 && tipTree == st.PrevTree && e.now().Sub(st.MergedAt) < MergeVisibleWithin:
		// The merge is recorded and the forge does not show it yet. Nothing
		// is built or judged against the old tip.
		out := make([]Status, 0, len(ready))
		for _, m := range ready {
			status := Status{Number: m.Number, State: StateWaiting, Of: len(st.Slots)}
			if i := slices.IndexFunc(st.Slots, func(s Slot) bool { return s.Number == m.Number }); i >= 0 {
				status.Position, status.OnTopOf, status.State = i+1, st.ahead(i), StateTesting
			}
			out = append(out, status)
		}
		return out, nil, nil
	case len(st.Slots) > 0 || st.AfterMerge != 0:
		// The base is not what the stack was built on: somebody else merged,
		// or a merge landed a tree other than the tested one. Every proof is
		// void.
		why := "base-moved"
		if st.AfterMerge != 0 {
			why = fmt.Sprintf("base-differs-from-tested-tree-after-#%d", st.AfterMerge)
		}
		e.discardFrom(ctx, &st, 0, why, &events)
		st.BaseTree, st.AfterMerge, st.PrevTree = tipTree, 0, ""
	default:
		st.BaseTree = tipTree
	}
	byNumber := map[int]Member{}
	for _, m := range ready {
		byNumber[m.Number] = m
	}
	// A slot stands only while its member is ready at the head it was built
	// from; from the first that does not, the rest were built on it.
	for i, s := range st.Slots {
		if m, ok := byNumber[s.Number]; !ok || m.Head != s.Head {
			why := "member-not-ready"
			if ok {
				why = "member-head-moved"
			}
			e.discardFrom(ctx, &st, i, why, &events)
			break
		}
	}
	for n, x := range st.Excluded {
		if m, ok := byNumber[n]; !ok || m.Head != x.Head {
			delete(st.Excluded, n) // a new head, or gone: judged again
		}
	}
	if len(policy.RequiredChecks) == 0 {
		e.discardFrom(ctx, &st, 0, "no-required-checks", &events)
		out := make([]Status, 0, len(ready))
		for _, m := range ready {
			out = append(out, Status{Number: m.Number, State: StateNoChecks})
		}
		return out, events, e.Store.Save(key, st)
	}
	// Proofs, front first. A failure voids everything behind it.
	for i := 0; i < len(st.Slots); i++ {
		s := &st.Slots[i]
		if s.Proven {
			continue
		}
		res, err := e.Forge.Checks(ctx, s.Commit, policy.RequiredChecks)
		if err != nil {
			return nil, events, err
		}
		s.Waiting = ""
		switch res.State {
		case ChecksGreen:
			s.Proven = true
			events = append(events, Event{Kind: "proof", Number: s.Number, Ref: s.Ref, OnTopOf: st.ahead(i)})
		case ChecksFailed:
			number, head, retried, onTop := s.Number, s.Head, s.Retried, st.ahead(i)
			e.discardFrom(ctx, &st, i, "check-failed:"+res.Check, &events)
			if policy.RetryFailedOnce && !retried {
				// One more run on a fresh ref before the member is blamed.
				if err := e.build(ctx, &st, tip, Member{Number: number, Head: head}, policy, true, &events); err != nil {
					return nil, events, err
				}
				events = append(events, Event{Kind: "retry", Number: number, Detail: res.Check, OnTopOf: onTop})
			} else {
				st.Excluded[number] = Exclusion{Head: head, Check: res.Check, OnTopOf: onTop}
				st.Metrics.Ejected++
				events = append(events, Event{Kind: "eject", Number: number, Detail: res.Check, OnTopOf: onTop})
			}
		case ChecksMissing, ChecksPending:
			if res.State == ChecksMissing {
				s.Waiting = res.Check
			}
			if e.now().Sub(s.BuiltAt) >= policy.proofTimeout() {
				number, head, onTop := s.Number, s.Head, st.ahead(i)
				e.discardFrom(ctx, &st, i, "no-proof-within-timeout", &events)
				st.Excluded[number] = Exclusion{Head: head, Unproven: true, Check: res.Check, OnTopOf: onTop}
				events = append(events, Event{Kind: "exclude", Number: number, Detail: "no proof within " + policy.proofTimeout().String(), OnTopOf: onTop})
			}
		}
		if i >= len(st.Slots) {
			break
		}
	}
	// Build up to the depth, in train order, on top of what stands.
	for _, m := range ready {
		if len(st.Slots) >= policy.depth() {
			break
		}
		if slices.ContainsFunc(st.Slots, func(s Slot) bool { return s.Number == m.Number }) {
			continue
		}
		if x, ok := st.Excluded[m.Number]; ok {
			if !x.Conflict || x.OnBase == st.BaseTree {
				continue
			}
			delete(st.Excluded, m.Number) // the base moved: try again
		}
		if err := e.build(ctx, &st, tip, m, policy, false, &events); err != nil {
			return nil, events, err
		}
	}
	out := make([]Status, 0, len(ready))
	for _, m := range ready {
		status := Status{Number: m.Number, State: StateWaiting, Of: len(st.Slots)}
		if i := slices.IndexFunc(st.Slots, func(s Slot) bool { return s.Number == m.Number }); i >= 0 {
			s := st.Slots[i]
			status.Position, status.OnTopOf, status.State = i+1, st.ahead(i), StateTesting
			switch {
			case s.Proven:
				status.State = StateProven
			case s.Waiting != "":
				status.State, status.Check = StateNoProof, s.Waiting
			}
		} else if x, ok := st.Excluded[m.Number]; ok {
			status.OnTopOf, status.Check = x.OnTopOf, x.Check
			switch {
			case x.Conflict:
				status.State = StateConflict
			case x.Unproven:
				status.State = StateUnproven
			default:
				status.State = StateEjected
			}
		}
		out = append(out, status)
	}
	return out, events, e.Store.Save(key, st)
}

// build adds m as the next slot: a new ref at the slot ahead (or the base
// tip) with m's head merged into it.
func (e *Engine) build(ctx context.Context, st *Stack, tip string, m Member, policy Policy, retried bool, events *[]Event) error {
	parentCommit, parentTree := tip, st.BaseTree
	if n := len(st.Slots); n > 0 {
		parentCommit, parentTree = st.Slots[n-1].Commit, st.Slots[n-1].Tree
	}
	st.Seq++
	ref := refName(policy, st.Base, st.Seq, len(st.Slots)+1)
	if err := e.Forge.CreateRef(ctx, ref, parentCommit); err != nil {
		return err
	}
	commit, tree, conflict, err := e.Forge.Merge(ctx, ref, m.Head, m.Number)
	if err != nil || conflict || commit == "" || tree == "" {
		_ = e.Forge.DeleteRef(ctx, ref)
		if err != nil {
			return err
		}
		st.Excluded[m.Number] = Exclusion{Head: m.Head, Conflict: true, OnBase: st.BaseTree, OnTopOf: st.ahead(len(st.Slots))}
		*events = append(*events, Event{Kind: "exclude", Number: m.Number, Detail: "does not merge on top of the members ahead", OnTopOf: st.ahead(len(st.Slots))})
		return nil
	}
	st.Slots = append(st.Slots, Slot{Number: m.Number, Head: m.Head, Ref: ref, Commit: commit, Tree: tree,
		ParentCommit: parentCommit, ParentTree: parentTree, Retried: retried, BuiltAt: e.now()})
	st.Metrics.RefsBuilt++
	*events = append(*events, Event{Kind: "build", Number: m.Number, Ref: ref, OnTopOf: st.ahead(len(st.Slots) - 1)})
	return nil
}

// MayMerge is the invariant, checked immediately before the merge of number
// at head: "" when the exact tree the base will have after that merge has
// passed the required checks, else why it has not. It reads the ref's
// checks, the base tip and the forge's predicted merge fresh, so a proof
// that was withdrawn (a check re-run that failed) does not stand, and it
// changes nothing.
func (e *Engine) MayMerge(ctx context.Context, key, base string, number int, head string, required []string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.Store.Load(key)
	if err != nil {
		return "", err
	}
	if len(st.Slots) == 0 || st.Slots[0].Number != number {
		return "not-first-in-the-stack", nil
	}
	s := st.Slots[0]
	switch {
	case !s.Proven:
		return "ref-not-proven", nil
	case head == "" || s.Head != head:
		return "head-moved-since-the-ref-was-built", nil
	case s.ParentTree != st.BaseTree:
		return "ref-built-on-another-tree", nil
	case st.AfterMerge != 0:
		// The merge ahead is recorded but the base has not been seen with
		// its tree yet; the tip read below must show it.
	}
	if len(required) == 0 {
		return "no-required-checks", nil
	}
	if res, err := e.Forge.Checks(ctx, s.Commit, required); err != nil {
		return "", err
	} else if res.State != ChecksGreen {
		return "ref-checks-no-longer-green", nil
	}
	tip, tipTree, err := e.Forge.BaseTip(ctx, base)
	if err != nil {
		return "", err
	}
	if tipTree != s.ParentTree {
		return "base-tree-is-not-the-tree-the-ref-was-built-on", nil
	}
	predicted, ok, err := e.Forge.PredictedMergeTree(ctx, number, tip, head)
	if err != nil {
		return "", err
	}
	if !ok {
		return "merge-result-not-computed-for-this-base-tip", nil
	}
	if predicted != s.Tree {
		return "merge-result-differs-from-the-tested-tree", nil
	}
	return "", nil
}

// NoteMerged records that number, the first slot, merged: the base is now
// expected to have its ref's tree, which is what the next slot was built on.
// The next Advance checks that it does and discards everything if not.
func (e *Engine) NoteMerged(ctx context.Context, key string, number int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.Store.Load(key)
	if err != nil {
		return err
	}
	if len(st.Slots) == 0 || st.Slots[0].Number != number {
		return nil // not a stack merge: the next Advance sees the base moved
	}
	s := st.Slots[0]
	_ = e.Forge.DeleteRef(ctx, s.Ref)
	st.PrevTree, st.MergedAt = st.BaseTree, e.now()
	st.BaseTree, st.AfterMerge = s.Tree, number
	st.Slots = st.Slots[1:]
	st.Metrics.Merged++
	return e.Store.Save(key, st)
}

// Discard deletes every ref of key's stack and forgets its proofs: the
// setting was turned off, or the base is no longer one the stack may serve.
func (e *Engine) Discard(ctx context.Context, key, why string) ([]Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.Store.Load(key)
	if err != nil || (len(st.Slots) == 0 && st.AfterMerge == 0) {
		return nil, err
	}
	var events []Event
	e.discardFrom(ctx, &st, 0, why, &events)
	st.BaseTree, st.AfterMerge = "", 0
	return events, e.Store.Save(key, st)
}

// Snapshot is key's ledger as stored.
func (e *Engine) Snapshot(key string) (Stack, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Store.Load(key)
}
