// Package mergestack is the hive's own speculative merge queue
// (hivecommons/hive#26315): the next few ready members of a base's merge
// train are tested as a stack on throwaway refs, so more than one of them
// can merge per CI cycle without any of them merging on a base it was not
// tested on, and without a single new head on any pull request.
//
// For a base tip B and ready members m1..mk in train order, ref n is
// B + m1 + ... + mn: each member applied to the ref before it the way merging
// that pull request lands it (Member.Method). CI runs on every ref. When ref 1
// is green, m1 is merged the ordinary way; the base then has ref 1's tree,
// which is the tree ref 2 was built on, so m2 may merge on the proof of ref
// 2, and so on.
//
// The invariant, enforced by MayMerge immediately before every merge:
//
//   - the member is the first slot of the stack and its ref passed every
//     required check;
//   - the member's head is the head its ref was built from, and it merges by
//     the method the ref was built with;
//   - the base tip's tree is the tree the member's ref was built on;
//   - the tree the forge says this merge will produce on that tip is the
//     tree of the member's ref.
//
// So nothing merges unless the exact tree the base will have after the merge
// has passed the required checks. Anything else, an outside merge, a moved
// head, a different merge result, discards the proofs it voids; the refs are
// rebuilt and nothing merges on a stale proof.
//
// One base has one stack. Two stacks side by side on one base would void each
// other: the first merge of either changes the base tree the other was built
// on. So every ready pull request of a base stands in the same stack, whether
// or not it shares files with the others. The package only decides and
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
	// PauseAfterNoProof is how long a base is left without a stack after a
	// ref's proof never arrived. That is the repository's setup (a workflow
	// that does not run on the refs) or its runners, not a member's fault, so
	// stacking stops instead of spending a round of CI on every member.
	PauseAfterNoProof = 6 * time.Hour
	// exclusionKeptFor bounds how long an ejection of a pull request that is
	// no longer seen is remembered.
	exclusionKeptFor = 14 * 24 * time.Hour
)

// Member is one ready pull request, in train order.
type Member struct {
	Number int
	Head   string
	// Method is how merging it lands: "squash" or "merge".
	Method string
}

// Merge methods a member can be stacked with. A rebase merge lands commits
// the ref cannot reproduce, so it has no value here.
const (
	MethodSquash = "squash"
	MethodMerge  = "merge"
)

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

// Built is the outcome of building one ref. Refused is why the member cannot
// be applied ("" when it was built); Conflict says it does not apply on top
// of this parent, which another parent may change, and otherwise the forge
// will not build it at this head at all.
type Built struct {
	Commit, Tree string
	Refused      string
	Conflict     bool
}

// Forge is what the stack needs from the code host. Build creates the branch
// ref holding parent plus the member, applied by m.Method, in one step: the
// branch appears once, with the commit CI is to test. DeleteRef of a ref that
// does not exist is no error, and neither is Abandon, which also removes
// whatever an interrupted Build of ref left behind. CancelRuns stops the CI runs of a commit whose
// proof is void.
// PredictedMergeTree is the tree the host says merging pull request number
// at head into the base tip baseTip will produce; ok is false when the host
// has not computed it for exactly that tip and head.
type Forge interface {
	BaseTip(ctx context.Context, base string) (commit, tree string, err error)
	Build(ctx context.Context, ref, parent, parentTree string, m Member) (Built, error)
	CancelRuns(ctx context.Context, commit string) error
	DeleteRef(ctx context.Context, ref string) error
	Abandon(ctx context.Context, ref string) error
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
	Method string `json:"method"`
	Ref    string `json:"ref"`
	// Commit and Tree are the ref's head; ParentCommit and ParentTree what
	// it was built on (the base tip for the first slot, the slot ahead
	// otherwise).
	Commit       string    `json:"commit"`
	Tree         string    `json:"tree"`
	ParentCommit string    `json:"parent_commit"`
	ParentTree   string    `json:"parent_tree"`
	Proven       bool      `json:"proven,omitempty"`
	ProvenAt     time.Time `json:"proven_at,omitempty"`
	Retried      bool      `json:"retried,omitempty"`
	BuiltAt      time.Time `json:"built_at"`
	// Waiting names a required check that is not reported on the ref yet.
	Waiting string `json:"waiting,omitempty"`
}

// Exclusion is why a member is left out of the stack at one head. A new head
// lifts every kind.
type Exclusion struct {
	Head string `json:"head"`
	// Kind is StateEjected, StateConflict, StateUnsupported or StateStalled.
	Kind string `json:"kind"`
	// Check is the failed check, or why the forge would not build the ref.
	Check   string `json:"check,omitempty"`
	OnTopOf []int  `json:"on_top_of,omitempty"`
	// OnBase is the base tree a conflict was met over: a base that moved
	// lifts it, because a member ahead merged or left.
	OnBase string    `json:"on_base,omitempty"`
	At     time.Time `json:"at"`
	// Until lifts a stall.
	Until time.Time `json:"until,omitempty"`
}

// Metrics are a base's running totals.
type Metrics struct {
	// Rounds counts the passes that built at least one ref: CI cycles.
	Rounds     int `json:"rounds"`
	RefsBuilt  int `json:"refs_built"`
	RefsWasted int `json:"refs_wasted"`
	Merged     int `json:"merged"`
	Ejected    int `json:"ejected"`
	Discards   int `json:"discards"`
	// HeadsPushed counts branch updates the hive made to a pull request that
	// was in the stack (NoteHeadPushed). It must stay zero.
	HeadsPushed int `json:"heads_pushed"`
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

	// Doomed are refs to delete: written before a ref is created and kept
	// until its slot is recorded, so a hive that stops in between leaves
	// nothing behind, and refs whose deletion failed.
	Doomed []string `json:"doomed,omitempty"`
	// PausedUntil and PausedWhy: no stack is built on this base for now.
	PausedUntil time.Time `json:"paused_until,omitempty"`
	PausedWhy   string    `json:"paused_why,omitempty"`

	Seq      int64             `json:"seq"`
	Slots    []Slot            `json:"slots,omitempty"`
	Excluded map[int]Exclusion `json:"excluded,omitempty"`
	Metrics  Metrics           `json:"metrics"`
}

// Store keeps one Stack per key. Load of an unknown key is an empty Stack.
type Store interface {
	Load(key string) (Stack, error)
	Save(key string, st Stack) error
	// Keys lists the stored keys that start with prefix.
	Keys(prefix string) ([]string, error)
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

func (m *MemoryStore) Keys(prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for key := range m.items {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

func cloneStack(st Stack) Stack {
	st.Slots = slices.Clone(st.Slots)
	st.Doomed = slices.Clone(st.Doomed)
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
	StateProven      = "proven"      // its ref passed; it merges when it is first
	StateTesting     = "testing"     // its ref is built and CI runs on it
	StateNoProof     = "no-proof"    // a required check is not reported on its ref
	StateWaiting     = "waiting"     // beyond the stack depth
	StateEjected     = "ejected"     // a required check failed on its ref
	StateConflict    = "conflict"    // does not merge on top of the members ahead
	StateUnsupported = "unsupported" // the forge will not build a ref for it
	StateStalled     = "stalled"     // proven and first, and did not merge in time
	StatePaused      = "paused"      // no stack on this base for now (Stack.PausedWhy)
	StateNoChecks    = "no-checks"   // the repository lists no checks to prove with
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
	Kind    string // build, proof, discard, eject, retry, exclude, pause, landed, mismatch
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

func refName(p Policy, base string, seq int64, position int) string {
	return fmt.Sprintf("%s/%s/%d/%d", p.prefix(), strings.Trim(base, "/"), seq, position)
}

func (st *Stack) ahead(i int) []int {
	out := make([]int, 0, i)
	for _, s := range st.Slots[:i] {
		out = append(out, s.Number)
	}
	return out
}

// removeRef deletes ref, or remembers it in Doomed for the next pass.
func (e *Engine) removeRef(ctx context.Context, st *Stack, ref string) {
	st.Doomed = slices.DeleteFunc(st.Doomed, func(d string) bool { return d == ref })
	if err := e.Forge.DeleteRef(ctx, ref); err != nil {
		st.Doomed = append(st.Doomed, ref)
	}
}

// removeDoomed abandons the refs earlier passes left.
func (e *Engine) removeDoomed(ctx context.Context, st *Stack) {
	st.Doomed = slices.DeleteFunc(st.Doomed, func(ref string) bool { return e.Forge.Abandon(ctx, ref) == nil })
}

// discardFrom drops slots[i:], deletes their refs and stops their CI. The
// proofs are void: the tree they were built on will not exist.
func (e *Engine) discardFrom(ctx context.Context, st *Stack, i int, why string, events *[]Event) {
	if i >= len(st.Slots) {
		return
	}
	for _, s := range st.Slots[i:] {
		if !s.Proven {
			// Best effort: a run that is not cancelled costs minutes, and
			// nothing reads its result.
			_ = e.Forge.CancelRuns(ctx, s.Commit)
		}
		e.removeRef(ctx, st, s.Ref)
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
// What it did is saved even when it returns an error.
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
	if st.Seq == 0 {
		// Ref names stay unique even after a ledger is lost.
		st.Seq = e.now().Unix()
	}
	var events []Event
	err = e.advance(ctx, key, &st, ready, policy, &events)
	if saveErr := e.Store.Save(key, st); err == nil {
		err = saveErr
	}
	if err != nil {
		return nil, events, err
	}
	return st.Statuses(ready, policy, e.now()), events, nil
}

func (e *Engine) advance(ctx context.Context, key string, st *Stack, ready []Member, policy Policy, events *[]Event) error {
	e.removeDoomed(ctx, st)
	if len(policy.RequiredChecks) == 0 {
		e.discardFrom(ctx, st, 0, "no-required-checks", events)
		return nil
	}
	now := e.now()
	if now.Before(st.PausedUntil) {
		e.discardFrom(ctx, st, 0, "paused", events)
		return nil
	}
	st.PausedWhy = ""
	tip, tipTree, err := e.Forge.BaseTip(ctx, st.Base)
	if err != nil {
		return err
	}
	if tip == "" || tipTree == "" {
		return fmt.Errorf("mergestack: base %s has no readable tip", st.Base)
	}
	switch {
	case st.BaseTree == tipTree:
		if st.AfterMerge != 0 {
			*events = append(*events, Event{Kind: "landed", Number: st.AfterMerge, Detail: "base has the tested tree"})
		}
		st.AfterMerge, st.PrevTree = 0, ""
	case st.AfterMerge != 0 && tipTree == st.PrevTree && now.Sub(st.MergedAt) < MergeVisibleWithin:
		// The merge is recorded and the forge does not show it yet. Nothing
		// is built or judged against the old tip.
		return nil
	case len(st.Slots) > 0 || st.AfterMerge != 0:
		// The base is not what the stack was built on: somebody else merged,
		// or a merge landed a tree other than the tested one. Every proof is
		// void.
		why := "base-moved"
		if st.AfterMerge != 0 {
			why = fmt.Sprintf("base-differs-from-tested-tree-after-#%d", st.AfterMerge)
			*events = append(*events, Event{Kind: "mismatch", Number: st.AfterMerge, Detail: why})
		}
		e.discardFrom(ctx, st, 0, why, events)
		st.BaseTree, st.AfterMerge, st.PrevTree = tipTree, 0, ""
	default:
		st.BaseTree = tipTree
	}
	byNumber := map[int]Member{}
	for _, m := range ready {
		byNumber[m.Number] = m
	}
	// A slot stands only while its member is ready at the head, and with the
	// method, it was built from; from the first that is not, the rest were
	// built on it.
	for i, s := range st.Slots {
		m, ok := byNumber[s.Number]
		why := ""
		switch {
		case !ok:
			why = "member-not-ready"
		case m.Head != s.Head:
			why = "member-head-moved"
		case m.Method != s.Method:
			why = "member-merge-method-changed"
		default:
			continue
		}
		e.discardFrom(ctx, st, i, why, events)
		break
	}
	for n, x := range st.Excluded {
		// An ejection outlives the member leaving the line: it leaves
		// because it was ejected, and coming back at the same head must not
		// buy it another CI run.
		m, ok := byNumber[n]
		if (ok && m.Head != x.Head) || now.Sub(x.At) >= exclusionKeptFor ||
			(x.Kind == StateConflict && x.OnBase != st.BaseTree) ||
			(x.Kind == StateStalled && !now.Before(x.Until)) {
			delete(st.Excluded, n)
		}
	}
	if err := e.judge(ctx, key, st, tip, policy, events); err != nil || now.Before(st.PausedUntil) {
		return err
	}
	// Build up to the depth, in train order, on top of what stands.
	built := false
	for _, m := range ready {
		if len(st.Slots) >= policy.depth() {
			break
		}
		if st.position(m.Number) >= 0 {
			continue
		}
		if _, ok := st.Excluded[m.Number]; ok {
			continue
		}
		if err := e.build(ctx, key, st, tip, m, policy, false, events); err != nil {
			return err
		}
		built = true
	}
	if built {
		st.Metrics.Rounds++
	}
	return nil
}

// judge reads the checks of every ref that is not proven, front first. A
// failure voids everything behind it.
func (e *Engine) judge(ctx context.Context, key string, st *Stack, tip string, policy Policy, events *[]Event) error {
	now := e.now()
	for i := 0; i < len(st.Slots); i++ {
		s := &st.Slots[i]
		if s.Proven {
			since := s.ProvenAt
			if st.MergedAt.After(since) {
				since = st.MergedAt
			}
			if i == 0 && now.Sub(since) >= policy.proofTimeout() {
				// Proven, first, and its own lane does not merge it: it must
				// not hold the members behind it.
				x := Exclusion{Head: s.Head, Kind: StateStalled, At: now, Until: now.Add(policy.proofTimeout())}
				number := s.Number
				e.discardFrom(ctx, st, 0, "front-did-not-merge", events)
				st.Excluded[number] = x
				*events = append(*events, Event{Kind: "exclude", Number: number, Detail: "proven and first, not merged within " + policy.proofTimeout().String()})
				return nil
			}
			continue
		}
		res, err := e.Forge.Checks(ctx, s.Commit, policy.RequiredChecks)
		if err != nil {
			return err
		}
		s.Waiting = ""
		if res.State == ChecksMissing {
			s.Waiting = res.Check
		}
		switch {
		case res.State == ChecksGreen:
			s.Proven, s.ProvenAt = true, now
			*events = append(*events, Event{Kind: "proof", Number: s.Number, Ref: s.Ref, OnTopOf: st.ahead(i)})
		case res.State == ChecksFailed:
			m, retried, onTop := Member{Number: s.Number, Head: s.Head, Method: s.Method}, s.Retried, st.ahead(i)
			e.discardFrom(ctx, st, i, "check-failed:"+res.Check, events)
			if policy.RetryFailedOnce && !retried {
				// One more run on a fresh ref before the member is blamed.
				*events = append(*events, Event{Kind: "retry", Number: m.Number, Detail: res.Check, OnTopOf: onTop})
				return e.build(ctx, key, st, tip, m, policy, true, events)
			}
			st.Excluded[m.Number] = Exclusion{Head: m.Head, Kind: StateEjected, Check: res.Check, OnTopOf: onTop, At: now}
			st.Metrics.Ejected++
			*events = append(*events, Event{Kind: "eject", Number: m.Number, Detail: res.Check, OnTopOf: onTop})
			return nil
		case now.Sub(s.BuiltAt) >= policy.proofTimeout():
			st.PausedUntil = now.Add(PauseAfterNoProof)
			st.PausedWhy = "no proof within " + policy.proofTimeout().String() + ": " + res.Check
			number := s.Number
			e.discardFrom(ctx, st, 0, "no-proof-within-timeout", events)
			*events = append(*events, Event{Kind: "pause", Number: number, Detail: st.PausedWhy})
			return nil
		}
	}
	return nil
}

func (st *Stack) position(number int) int {
	return slices.IndexFunc(st.Slots, func(s Slot) bool { return s.Number == number })
}

// Statuses is where each ready member stands in st. It reads nothing else.
func (st Stack) Statuses(ready []Member, policy Policy, now time.Time) []Status {
	out := make([]Status, 0, len(ready))
	for _, m := range ready {
		status := Status{Number: m.Number, State: StateWaiting, Of: len(st.Slots)}
		x, excluded := st.Excluded[m.Number]
		switch i := st.position(m.Number); {
		case len(policy.RequiredChecks) == 0:
			status.State = StateNoChecks
		case now.Before(st.PausedUntil):
			status.State, status.Check = StatePaused, st.PausedWhy
		case i >= 0 && st.Slots[i].Head == m.Head:
			s := st.Slots[i]
			status.Position, status.OnTopOf, status.State = i+1, st.ahead(i), StateTesting
			switch {
			case s.Proven:
				status.State = StateProven
			case s.Waiting != "":
				status.State, status.Check = StateNoProof, s.Waiting
			}
		case excluded && x.Head == m.Head:
			status.State, status.OnTopOf, status.Check = x.Kind, x.OnTopOf, x.Check
		}
		out = append(out, status)
	}
	return out
}

// build adds m as the next slot: a new ref holding the slot ahead (or the
// base tip) plus m. The ref's name is saved before the ref exists.
func (e *Engine) build(ctx context.Context, key string, st *Stack, tip string, m Member, policy Policy, retried bool, events *[]Event) error {
	parentCommit, parentTree := tip, st.BaseTree
	if n := len(st.Slots); n > 0 {
		parentCommit, parentTree = st.Slots[n-1].Commit, st.Slots[n-1].Tree
	}
	onTop := st.ahead(len(st.Slots))
	st.Seq++
	ref := refName(policy, st.Base, st.Seq, len(st.Slots)+1)
	st.Doomed = append(st.Doomed, ref)
	if err := e.Store.Save(key, *st); err != nil {
		return err
	}
	built, err := e.Forge.Build(ctx, ref, parentCommit, parentTree, m)
	if err != nil {
		return err // the ref stays in Doomed: the next pass deletes it
	}
	if built.Refused != "" || built.Commit == "" || built.Tree == "" {
		e.removeRef(ctx, st, ref)
		x := Exclusion{Head: m.Head, Kind: StateUnsupported, Check: built.Refused, OnTopOf: onTop, At: e.now()}
		if built.Conflict {
			x.Kind, x.OnBase = StateConflict, st.BaseTree
		}
		st.Excluded[m.Number] = x
		*events = append(*events, Event{Kind: "exclude", Number: m.Number, Detail: x.Kind + ": " + built.Refused, OnTopOf: onTop})
		return nil
	}
	st.Doomed = slices.DeleteFunc(st.Doomed, func(d string) bool { return d == ref })
	st.Slots = append(st.Slots, Slot{Number: m.Number, Head: m.Head, Method: m.Method, Ref: ref, Commit: built.Commit, Tree: built.Tree,
		ParentCommit: parentCommit, ParentTree: parentTree, Retried: retried, BuiltAt: e.now()})
	st.Metrics.RefsBuilt++
	*events = append(*events, Event{Kind: "build", Number: m.Number, Ref: ref, OnTopOf: onTop})
	return nil
}

// MayMerge is the invariant, checked immediately before the merge of number
// at head: "" when the exact tree the base will have after that merge has
// passed the required checks, else why it has not. It reads the ref's
// checks, the base tip and the forge's predicted merge fresh, so a proof
// that was withdrawn (a check re-run that failed) does not stand; such a slot
// goes back to being tested. The forge offers no merge conditional on the
// base tip, so a merge by somebody else between this answer and the merge
// call is not excluded here; the next Advance reports it (a mismatch event).
func (e *Engine) MayMerge(ctx context.Context, key, base string, m Member, required []string) (string, error) {
	number, head := m.Number, m.Head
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
	case m.Method != s.Method:
		return "merge-method-differs-from-the-ref", nil
	case s.ParentTree != st.BaseTree:
		return "ref-built-on-another-tree", nil
	}
	if len(required) == 0 {
		return "no-required-checks", nil
	}
	if res, err := e.Forge.Checks(ctx, s.Commit, required); err != nil {
		return "", err
	} else if res.State != ChecksGreen {
		st.Slots[0].Proven = false
		if err := e.Store.Save(key, st); err != nil {
			return "", err
		}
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
	e.removeRef(ctx, &st, s.Ref)
	st.PrevTree, st.MergedAt = st.BaseTree, e.now()
	st.BaseTree, st.AfterMerge = s.Tree, number
	st.Slots = st.Slots[1:]
	st.Metrics.Merged++
	return e.Store.Save(key, st)
}

// NoteHeadPushed counts a branch update made to number while it is in key's
// stack. Nothing in the stack does that; the count shows it stays so.
func (e *Engine) NoteHeadPushed(key string, number int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.Store.Load(key)
	if err != nil || st.position(number) < 0 {
		return err
	}
	st.Metrics.HeadsPushed++
	return e.Store.Save(key, st)
}

// Discard deletes every ref of key's stack and forgets its proofs: the
// setting was turned off, or the base is no longer one the stack may serve.
func (e *Engine) Discard(ctx context.Context, key, why string) ([]Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.Store.Load(key)
	if err != nil || (len(st.Slots) == 0 && st.AfterMerge == 0 && len(st.Doomed) == 0) {
		return nil, err
	}
	var events []Event
	e.removeDoomed(ctx, &st)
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
