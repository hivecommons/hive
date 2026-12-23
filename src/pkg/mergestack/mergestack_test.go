package mergestack

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeForge is a code host reduced to what the stack touches: commits with
// trees, branches, required checks per commit, and pull requests that merge
// into the base. A tree is a function of the tree below and the head merged
// on it, so two merges of the same head on the same tree give the same tree,
// as git does for a clean merge.
type fakeForge struct {
	t        *testing.T
	trees    map[string]string // commit -> tree
	branches map[string]string // branch -> commit
	checks   map[string]CheckResult
	heads    map[int]string
	conflict map[string]bool // "tree|head" that does not merge
	// skew makes the real merge of a pull request land a tree other than
	// the one a ref merge of the same head produced.
	skew         map[int]bool
	noPrediction bool
	unsupported  map[string]bool // heads the forge will not build
	cancelled    []string
	// fail makes a write fail, after a Build already created its branch.
	fail          func() bool
	seq           int
	calls         map[string]int
	mergedOnTrees []string
}

var errForge = errors.New("forge unavailable")

func newFakeForge(t *testing.T) *fakeForge {
	f := &fakeForge{t: t, trees: map[string]string{"c0": "T0"}, branches: map[string]string{"main": "c0"}, checks: map[string]CheckResult{},
		heads: map[int]string{}, conflict: map[string]bool{}, skew: map[int]bool{}, calls: map[string]int{}}
	return f
}

func mergedTree(tree, head string) string { return "(" + tree + "+" + head + ")" }

func (f *fakeForge) commit(tree string) string {
	f.seq++
	c := fmt.Sprintf("c%d", f.seq)
	f.trees[c] = tree
	return c
}

func (f *fakeForge) BaseTip(_ context.Context, base string) (string, string, error) {
	f.calls["tip"]++
	c := f.branches[base]
	return c, f.trees[c], nil
}

func (f *fakeForge) Build(_ context.Context, ref, parent, parentTree string, m Member) (Built, error) {
	f.calls["build"]++
	if _, taken := f.branches[ref]; taken {
		return Built{}, fmt.Errorf("ref %s exists", ref)
	}
	if !strings.HasPrefix(ref, DefaultRefPrefix+"/") {
		f.t.Fatalf("the stack wrote ref %q outside its namespace", ref)
	}
	if m.Method != MethodSquash && m.Method != MethodMerge {
		f.t.Fatalf("member %+v built with no merge method", m)
	}
	below := f.trees[parent]
	if below != parentTree {
		f.t.Fatalf("ref %s built on %s with tree %s, want %s", ref, parent, parentTree, below)
	}
	if f.conflict[below+"|"+m.Head] {
		return Built{Refused: "does not merge cleanly", Conflict: true}, nil
	}
	if f.unsupported[m.Head] {
		return Built{Refused: "changes a workflow file"}, nil
	}
	c := f.commit(mergedTree(below, m.Head))
	f.branches[ref] = c
	if f.fail != nil && f.fail() {
		return Built{}, errForge // the ref exists, and the caller never hears of its commit
	}
	return Built{Commit: c, Tree: f.trees[c]}, nil
}

func (f *fakeForge) CancelRuns(_ context.Context, commit string) error {
	f.calls["cancel"]++
	f.cancelled = append(f.cancelled, commit)
	return nil
}

func (f *fakeForge) Abandon(ctx context.Context, ref string) error { return f.DeleteRef(ctx, ref) }

func (f *fakeForge) DeleteRef(_ context.Context, ref string) error {
	f.calls["delete"]++
	if ref == "main" || !strings.HasPrefix(ref, DefaultRefPrefix+"/") {
		f.t.Fatalf("the stack deleted %q", ref)
	}
	if f.fail != nil && f.fail() {
		return errForge
	}
	delete(f.branches, ref)
	return nil
}

func (f *fakeForge) Checks(_ context.Context, commit string, required []string) (CheckResult, error) {
	f.calls["checks"]++
	if len(required) == 0 {
		f.t.Fatal("checks asked with no required check")
	}
	return f.checks[commit], nil
}

func (f *fakeForge) landedTree(number int) string {
	tree := mergedTree(f.trees[f.branches["main"]], f.heads[number])
	if f.skew[number] {
		tree += "!"
	}
	return tree
}

func (f *fakeForge) PredictedMergeTree(_ context.Context, number int, baseTip, head string) (string, bool, error) {
	f.calls["predict"]++
	if f.noPrediction || baseTip != f.branches["main"] || head != f.heads[number] {
		return "", false, nil
	}
	return f.landedTree(number), true, nil
}

// mergePR is the ordinary merge of a pull request into the base.
func (f *fakeForge) mergePR(number int) string {
	tree := f.landedTree(number)
	f.branches["main"] = f.commit(tree)
	delete(f.heads, number)
	f.mergedOnTrees = append(f.mergedOnTrees, tree)
	return tree
}

// outsideMerge moves the base by something the stack did not test.
func (f *fakeForge) outsideMerge(what string) {
	f.branches["main"] = f.commit(mergedTree(f.trees[f.branches["main"]], what))
}

// provenTrees are the trees of commits whose required checks passed.
func (f *fakeForge) provenTrees() map[string]bool {
	out := map[string]bool{}
	for c, r := range f.checks {
		if r.State == ChecksGreen {
			out[f.trees[c]] = true
		}
	}
	return out
}

func (f *fakeForge) refs() []string {
	var out []string
	for b := range f.branches {
		if b != "main" {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out
}

type harness struct {
	t      *testing.T
	f      *fakeForge
	e      *Engine
	now    time.Time
	policy Policy
	ready  []Member
}

func newHarness(t *testing.T, members int) *harness {
	h := &harness{t: t, f: newFakeForge(t), now: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
		policy: Policy{RequiredChecks: []string{"build", "test"}}}
	h.e = &Engine{Forge: h.f, Store: &MemoryStore{}, Now: func() time.Time { return h.now }}
	for n := 1; n <= members; n++ {
		h.f.heads[n] = fmt.Sprintf("h%d", n)
		h.ready = append(h.ready, Member{Number: n, Head: h.f.heads[n], Method: MethodSquash})
	}
	return h
}

func (h *harness) advance() ([]Status, []Event) {
	h.t.Helper()
	statuses, events, err := h.e.Advance(context.Background(), "acme/widget:main", "main", h.ready, h.policy)
	if err != nil {
		h.t.Fatal(err)
	}
	return statuses, events
}

// restart is a new hive process: only the ledger survives.
func (h *harness) restart() {
	store := h.e.Store
	if f, ok := store.(*FileStore); ok {
		store = &FileStore{Dir: f.Dir}
	}
	h.e = &Engine{Forge: h.f, Store: store, Now: h.e.Now}
}

// try is a pass that may fail on a forge error, as a real one does.
func (h *harness) try() {
	h.t.Helper()
	if _, _, err := h.e.Advance(context.Background(), "acme/widget:main", "main", h.ready, h.policy); err != nil && !errors.Is(err, errForge) {
		h.t.Fatal(err)
	}
}

func (h *harness) stack() Stack {
	st, _ := h.e.Snapshot("acme/widget:main")
	return st
}

func (h *harness) setChecks(number int, res CheckResult) {
	h.t.Helper()
	for _, s := range h.stack().Slots {
		if s.Number == number {
			h.f.checks[s.Commit] = res
			return
		}
	}
	h.t.Fatalf("#%d has no slot", number)
}

func (h *harness) mayMerge(number int, head string) (string, error) {
	method := MethodSquash
	for _, m := range h.ready {
		if m.Number == number {
			method = m.Method
		}
	}
	return h.e.MayMerge(context.Background(), "acme/widget:main", "main", Member{Number: number, Head: head, Method: method}, h.policy.RequiredChecks)
}

// merge merges number the way the lane does: only when MayMerge allows it,
// and it asserts the invariant on the tree that landed.
func (h *harness) merge(number int) string {
	h.t.Helper()
	why, err := h.mayMerge(number, h.f.heads[number])
	if err != nil {
		h.t.Fatal(err)
	}
	if why != "" {
		return why
	}
	proven := h.f.provenTrees()
	tree := h.f.mergePR(number)
	if !proven[tree] {
		h.t.Fatalf("#%d merged and the base now has tree %s, which never passed the required checks", number, tree)
	}
	if err := h.e.NoteMerged(context.Background(), "acme/widget:main", number); err != nil {
		h.t.Fatal(err)
	}
	h.ready = slices.DeleteFunc(h.ready, func(m Member) bool { return m.Number == number })
	return ""
}

func states(statuses []Status) string {
	parts := make([]string, len(statuses))
	for i, s := range statuses {
		parts[i] = fmt.Sprintf("#%d:%s@%d", s.Number, s.State, s.Position)
	}
	return strings.Join(parts, " ")
}

func kinds(events []Event) string {
	parts := make([]string, len(events))
	for i, e := range events {
		parts[i] = fmt.Sprintf("%s#%d", e.Kind, e.Number)
	}
	return strings.Join(parts, " ")
}

// Three ready members, one CI cycle, three merges, no pull request head moved.
func TestStackMergesEveryProvenMemberInOneCycle(t *testing.T) {
	h := newHarness(t, 3)
	statuses, events := h.advance()
	if got := states(statuses); got != "#1:testing@1 #2:testing@2 #3:testing@3" {
		t.Fatalf("after build: %s", got)
	}
	if got := kinds(events); got != "build#1 build#2 build#3" {
		t.Fatalf("events: %s", got)
	}
	if !slices.Equal(statuses[2].OnTopOf, []int{1, 2}) {
		t.Fatalf("#3 tested on top of %v, want [1 2]", statuses[2].OnTopOf)
	}
	if why := h.merge(1); why != "ref-not-proven" {
		t.Fatalf("an unproven member merged or was refused for %q", why)
	}
	for n := 1; n <= 3; n++ {
		h.setChecks(n, CheckResult{State: ChecksGreen})
	}
	if got := states(first(h.advance())); got != "#1:proven@1 #2:proven@2 #3:proven@3" {
		t.Fatalf("after CI: %s", got)
	}
	if why := h.merge(2); why != "not-first-in-the-stack" {
		t.Fatalf("#2 merged ahead of #1: %q", why)
	}
	for n := 1; n <= 3; n++ {
		if why := h.merge(n); why != "" {
			t.Fatalf("#%d refused: %s", n, why)
		}
	}
	h.advance()
	st := h.stack()
	if st.Metrics != (Metrics{Rounds: 1, RefsBuilt: 3, Merged: 3}) || len(h.f.refs()) != 0 {
		t.Fatalf("metrics %+v, refs left %v", st.Metrics, h.f.refs())
	}
	if h.f.calls["build"] != 3 || h.f.calls["delete"] != 3 || h.f.calls["cancel"] != 0 {
		t.Fatalf("forge writes %v, want one build and one delete per member", h.f.calls)
	}
}

func first(s []Status, _ []Event) []Status { return s }

// A failing ref ejects its member, leaves the members ahead alone and voids
// the proofs behind it, which are rebuilt on the last ref that stands.
func TestStackEjectsFailedMemberAndRebuildsBehindIt(t *testing.T) {
	h := newHarness(t, 4)
	h.policy.Depth = 4
	h.advance()
	before := h.stack()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.setChecks(2, CheckResult{State: ChecksFailed, Check: "test"})
	h.setChecks(3, CheckResult{State: ChecksGreen}) // green on a tree that will never exist
	statuses, events := h.advance()
	if got := states(statuses); got != "#1:proven@1 #2:ejected@0 #3:testing@2 #4:testing@3" {
		t.Fatalf("after the failure: %s", got)
	}
	if statuses[1].Check != "test" || !slices.Equal(statuses[1].OnTopOf, []int{1}) {
		t.Fatalf("ejected row: %+v", statuses[1])
	}
	if got := kinds(events); got != "proof#1 discard#2 discard#3 discard#4 eject#2 build#3 build#4" {
		t.Fatalf("events: %s", got)
	}
	after := h.stack()
	if after.Slots[0].Commit != before.Slots[0].Commit || !after.Slots[0].Proven {
		t.Fatal("the member ahead of the failure was rebuilt")
	}
	if after.Slots[1].Commit == before.Slots[2].Commit || after.Slots[1].ParentTree != after.Slots[0].Tree {
		t.Fatalf("#3 kept a proof built on the ejected member: %+v", after.Slots[1])
	}
	if after.Metrics.RefsWasted != 3 || after.Metrics.Ejected != 1 || after.Metrics.RefsBuilt != 6 {
		t.Fatalf("metrics %+v", after.Metrics)
	}
	// The ejected member is not stacked again at the same head, and is at a new one.
	if got := states(first(h.advance())); !strings.Contains(got, "#2:ejected@0") {
		t.Fatalf("ejected member re-stacked at the same head: %s", got)
	}
	h.f.heads[2] = "h2b"
	h.ready[1].Head = "h2b"
	if got := states(first(h.advance())); !strings.Contains(got, "#2:testing@4") {
		t.Fatalf("a new head did not lift the ejection: %s", got)
	}
	if why := h.merge(1); why != "" {
		t.Fatalf("#1 refused: %s", why)
	}
}

func TestStackRetriesAFailedRefOnceBeforeEjecting(t *testing.T) {
	h := newHarness(t, 2)
	h.policy.RetryFailedOnce = true
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksFailed, Check: "test"})
	statuses, events := h.advance()
	if got := states(statuses); got != "#1:testing@1 #2:testing@2" {
		t.Fatalf("after the first failure: %s", got)
	}
	if !strings.Contains(kinds(events), "retry#1") || strings.Contains(kinds(events), "eject") {
		t.Fatalf("events: %s", kinds(events))
	}
	h.setChecks(1, CheckResult{State: ChecksFailed, Check: "test"})
	statuses, events = h.advance()
	if got := states(statuses); got != "#1:ejected@0 #2:testing@1" || !strings.Contains(kinds(events), "eject#1") {
		t.Fatalf("after the second failure: %s (%s)", got, kinds(events))
	}
}

// A merge the stack did not make voids every proof: nothing merges on them.
func TestStackOutsideMergeInvalidatesEveryProof(t *testing.T) {
	h := newHarness(t, 2)
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.setChecks(2, CheckResult{State: ChecksGreen})
	h.advance()
	h.f.outsideMerge("someone-else")
	if why := h.merge(1); why != "base-tree-is-not-the-tree-the-ref-was-built-on" {
		t.Fatalf("merged on a stale proof, or refused for %q", why)
	}
	statuses, events := h.advance()
	if got := states(statuses); got != "#1:testing@1 #2:testing@2" {
		t.Fatalf("after the outside merge: %s", got)
	}
	if got := kinds(events); got != "discard#1 discard#2 build#1 build#2" || events[0].Detail != "base-moved" {
		t.Fatalf("events: %s (%s)", got, events[0].Detail)
	}
	if why := h.merge(1); why != "ref-not-proven" {
		t.Fatalf("the rebuilt ref was treated as proven: %q", why)
	}
}

// A member's head moving voids its proof and every proof behind it.
func TestStackMemberHeadMoveInvalidatesFromThatMember(t *testing.T) {
	h := newHarness(t, 3)
	h.advance()
	for n := 1; n <= 3; n++ {
		h.setChecks(n, CheckResult{State: ChecksGreen})
	}
	h.advance()
	before := h.stack()
	h.f.heads[2] = "h2b"
	if why, _ := h.mayMerge(2, "h2b"); why == "" {
		t.Fatal("a moved head was allowed to merge")
	}
	h.ready[1].Head = "h2b"
	statuses, events := h.advance()
	if got := states(statuses); got != "#1:proven@1 #2:testing@2 #3:testing@3" {
		t.Fatalf("after the push: %s", got)
	}
	if got := kinds(events); got != "discard#2 discard#3 build#2 build#3" || events[0].Detail != "member-head-moved" {
		t.Fatalf("events: %s", got)
	}
	if h.stack().Slots[0] != before.Slots[0] {
		t.Fatal("the member ahead of the push lost its proof")
	}
	// A member that stops being ready is treated the same way.
	h.ready = slices.DeleteFunc(h.ready, func(m Member) bool { return m.Number == 2 })
	if got := states(first(h.advance())); got != "#1:proven@1 #3:testing@2" {
		t.Fatalf("after #2 left: %s", got)
	}
}

// A required check that is not reported on the ref is no proof: no merge, a
// visible reason, and past the timeout stacking pauses on the base.
func TestStackMissingRequiredCheckBlocksTheMerge(t *testing.T) {
	h := newHarness(t, 2)
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksMissing, Check: "test"})
	statuses, _ := h.advance()
	if statuses[0].State != StateNoProof || statuses[0].Check != "test" {
		t.Fatalf("status %+v", statuses[0])
	}
	if why := h.merge(1); why != "ref-not-proven" {
		t.Fatalf("merged without a proof, or refused for %q", why)
	}
	// Past the timeout the base goes without a stack for a while: a check
	// that never reports is the repository's setup, and trying every member
	// in turn would spend a CI run on each.
	h.now = h.now.Add(DefaultProofTimeout)
	statuses, events := h.advance()
	if got := states(statuses); got != "#1:paused@0 #2:paused@0" || !strings.Contains(statuses[0].Check, "test") || !strings.Contains(kinds(events), "pause#1") {
		t.Fatalf("past the timeout: %s (%s)", got, kinds(events))
	}
	if refs := h.f.refs(); len(refs) != 0 || len(h.f.cancelled) != 2 {
		t.Fatalf("refs %v left, cancelled %v", refs, h.f.cancelled)
	}
	h.now = h.now.Add(PauseAfterNoProof)
	if got := states(first(h.advance())); got != "#1:testing@1 #2:testing@2" {
		t.Fatalf("after the pause: %s", got)
	}
	// With no checks to prove with, nothing is built at all.
	h2 := newHarness(t, 2)
	h2.policy.RequiredChecks = nil
	if got := states(first(h2.advance())); got != "#1:no-checks@0 #2:no-checks@0" || len(h2.f.refs()) != 0 {
		t.Fatalf("no required checks: %s, refs %v", got, h2.f.refs())
	}
}

// The merge is refused when the forge's own merge result is not the tested
// tree, or is not computed for the current tip.
func TestStackRefusesAMergeThatWouldLandAnotherTree(t *testing.T) {
	h := newHarness(t, 2)
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.setChecks(2, CheckResult{State: ChecksGreen})
	h.advance()
	h.f.skew[1] = true
	if why := h.merge(1); why != "merge-result-differs-from-the-tested-tree" {
		t.Fatalf("skewed merge: %q", why)
	}
	h.f.skew[1], h.f.noPrediction = false, true
	if why := h.merge(1); why != "merge-result-not-computed-for-this-base-tip" {
		t.Fatalf("no prediction: %q", why)
	}
	h.f.noPrediction = false
	if why := h.merge(1); why != "" {
		t.Fatalf("refused: %s", why)
	}
	// The merge of #2 lands a different tree than tested, behind our back:
	// the next pass sees the base differ and voids what is left.
	h.f.heads[3] = "h3"
	h.ready = append(h.ready, Member{Number: 3, Head: "h3", Method: MethodSquash})
	h.advance()
	h.f.mergePR(2) // not through MayMerge
	h.f.outsideMerge("x")
	_ = h.e.NoteMerged(context.Background(), "acme/widget:main", 2)
	h.ready = slices.DeleteFunc(h.ready, func(m Member) bool { return m.Number == 2 })
	_, events := h.advance()
	if len(events) == 0 || events[0].Kind != "mismatch" || !strings.Contains(events[0].Detail, "base-differs-from-tested-tree-after-#2") {
		t.Fatalf("a base that differs from the tested tree after a merge was not flagged: %+v", events)
	}
}

func TestStackDepthOrderAndConflicts(t *testing.T) {
	h := newHarness(t, 5)
	h.policy.Depth = 2
	// The caller's order is the train order: priority first, then oldest.
	h.ready = []Member{h.ready[3], h.ready[0], h.ready[1], h.ready[2], h.ready[4]}
	if got := states(first(h.advance())); got != "#4:testing@1 #1:testing@2 #2:waiting@0 #3:waiting@0 #5:waiting@0" {
		t.Fatalf("depth 2 in the given order: %s", got)
	}
	if len(h.f.refs()) != 2 {
		t.Fatalf("refs %v, want 2", h.f.refs())
	}
	// A member that does not merge on top of the ones ahead is skipped, not
	// stacked, and tried again when the stack ahead of it changes.
	h2 := newHarness(t, 3)
	h2.f.conflict[mergedTree("T0", "h1")+"|h2"] = true
	statuses, _ := h2.advance()
	if got := states(statuses); got != "#1:testing@1 #2:conflict@0 #3:testing@2" {
		t.Fatalf("conflict: %s", got)
	}
	builds := h2.f.calls["build"]
	h2.advance()
	if h2.f.calls["build"] != builds {
		t.Fatal("a conflicting member was rebuilt every pass")
	}
}

// Property: over random stacks, check results, pushes, outside merges, merge
// method changes, failing forge writes, restarts and merge attempts in any
// order, no pull request merges unless the tree the
// base has afterwards passed the required checks (harness.merge asserts it),
// every ready member that keeps passing merges in the end, and no ref is
// left behind.
func TestStackNeverMergesAnUntestedTree(t *testing.T) {
	for seed := int64(1); seed <= 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		h := newHarness(t, 2+rng.Intn(6))
		h.policy.Depth = 1 + rng.Intn(4)
		h.policy.RetryFailedOnce = rng.Intn(2) == 0
		merged, next, prove := 0, 100, seed%10 == 0
		if prove {
			// Every tenth run the forge fails one write in eight.
			h.f.fail = func() bool { return rng.Intn(8) == 0 }
		}
		for step := 0; step < 400 && len(h.ready) > 0; step++ {
			switch op := rng.Intn(22); {
			case op < 8:
				h.try()
			case op == 20: // the hive restarts: only the ledger survives
				h.restart()
			case op == 21: // a label changes how a member merges
				i := rng.Intn(len(h.ready))
				h.ready[i].Method = []string{MethodSquash, MethodMerge}[rng.Intn(2)]
			case op < 14: // CI reports on a ref
				if st := h.stack(); len(st.Slots) > 0 {
					s := st.Slots[rng.Intn(len(st.Slots))]
					res := CheckResult{State: ChecksGreen}
					if rng.Intn(6) == 0 {
						res = CheckResult{State: ChecksFailed, Check: "test"}
					}
					h.f.checks[s.Commit] = res
				}
			case op < 17: // somebody tries to merge any ready member
				m := h.ready[rng.Intn(len(h.ready))]
				if h.merge(m.Number) == "" {
					merged++
				}
			case op == 17: // a push to a ready member
				i := rng.Intn(len(h.ready))
				next++
				h.ready[i].Head = fmt.Sprintf("p%d", next)
				h.f.heads[h.ready[i].Number] = h.ready[i].Head
			case op == 18:
				next++
				h.f.outsideMerge(fmt.Sprintf("o%d", next))
			default: // a member stops being ready for a while, or comes back
				if len(h.ready) > 1 && rng.Intn(2) == 0 {
					h.ready = h.ready[:len(h.ready)-1]
				}
			}
		}
		// Quiet end: everything left passes, and the queue drains.
		h.f.fail = nil
		for round := 0; round < 200 && len(h.ready) > 0; round++ {
			h.advance()
			for _, s := range h.stack().Slots {
				h.f.checks[s.Commit] = CheckResult{State: ChecksGreen}
			}
			h.advance()
			if st := h.stack(); len(st.Slots) > 0 && h.merge(st.Slots[0].Number) == "" {
				merged++
				continue
			}
			// Whoever was ejected at its head gets a new one, as an author would push.
			for i, m := range h.ready {
				if x, ok := h.stack().Excluded[m.Number]; ok && x.Kind != StateConflict {
					next++
					h.ready[i].Head = fmt.Sprintf("p%d", next)
					h.f.heads[m.Number] = h.ready[i].Head
				}
			}
		}
		if len(h.ready) != 0 {
			t.Fatalf("seed %d: %d members never merged: %+v", seed, len(h.ready), h.stack())
		}
		h.advance()
		if refs := h.f.refs(); len(refs) != 0 {
			t.Fatalf("seed %d: refs left behind: %v", seed, refs)
		}
		if st := h.stack(); st.Metrics.Merged != merged || st.Metrics.RefsBuilt < merged || st.Metrics.HeadsPushed != 0 {
			t.Fatalf("seed %d: metrics %+v for %d merges", seed, st.Metrics, merged)
		}
	}
}

func TestStackDiscardAndMergeNotVisibleYet(t *testing.T) {
	h := newHarness(t, 2)
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.setChecks(2, CheckResult{State: ChecksGreen})
	h.advance()
	// The merge is recorded before the forge shows it: the proof behind it stands.
	if err := h.e.NoteMerged(context.Background(), "acme/widget:main", 1); err != nil {
		t.Fatal(err)
	}
	h.ready = h.ready[1:]
	if _, events := h.advance(); len(events) != 0 {
		t.Fatalf("a merge not visible yet discarded the stack: %+v", events)
	}
	if why, _ := h.mayMerge(2, "h2"); why != "base-tree-is-not-the-tree-the-ref-was-built-on" {
		t.Fatalf("#2 allowed before the merge ahead is visible: %q", why)
	}
	h.now = h.now.Add(MergeVisibleWithin)
	if _, events := h.advance(); len(events) == 0 || events[0].Kind != "mismatch" {
		t.Fatalf("a merge that never showed kept the stack: %+v", events)
	}
	events, err := h.e.Discard(context.Background(), "acme/widget:main", "setting-off")
	if err != nil || len(events) != 1 || len(h.f.refs()) != 0 || len(h.stack().Slots) != 0 {
		t.Fatalf("discard: %+v %v refs=%v", events, err, h.f.refs())
	}
}

// An ejected member that leaves the line and comes back at the same head is
// still ejected: it must not buy the same failing CI run again.
func TestStackRemembersAnEjectionWhileTheMemberIsAway(t *testing.T) {
	h := newHarness(t, 1)
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksFailed, Check: "test"})
	h.advance()
	away := h.ready
	h.ready = nil
	h.advance()
	h.ready = away
	if got := states(first(h.advance())); got != "#1:ejected@0" || h.f.calls["build"] != 1 {
		t.Fatalf("came back as %s after %d builds", got, h.f.calls["build"])
	}
}

// A hive that stops, or loses the forge, between creating a ref and recording
// it deletes the ref on its next pass.
func TestStackDeletesARefItNeverRecorded(t *testing.T) {
	h := newHarness(t, 1)
	h.e.Store = &FileStore{Dir: t.TempDir()}
	h.f.fail = func() bool { return true }
	h.try()
	if len(h.f.refs()) != 1 || len(h.stack().Doomed) != 1 {
		t.Fatalf("setup: refs %v, ledger %+v", h.f.refs(), h.stack())
	}
	orphan := h.f.refs()[0]
	h.f.fail = nil
	h.restart()
	h.advance()
	if refs := h.f.refs(); len(refs) != 1 || refs[0] == orphan || len(h.stack().Doomed) != 0 {
		t.Fatalf("refs %v (orphan %s), ledger %+v", refs, orphan, h.stack())
	}
}

// Proofs survive a restart: the next member merges without another build.
func TestStackLedgerSurvivesARestart(t *testing.T) {
	h := newHarness(t, 2)
	h.e.Store = &FileStore{Dir: t.TempDir()}
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.setChecks(2, CheckResult{State: ChecksGreen})
	h.advance()
	h.restart()
	for n := 1; n <= 2; n++ {
		if why := h.merge(n); why != "" {
			t.Fatalf("#%d refused after the restart: %s", n, why)
		}
	}
	if h.f.calls["build"] != 2 {
		t.Fatalf("%d builds, want 2", h.f.calls["build"])
	}
	if keys, err := h.e.Store.Keys("acme/widget:"); err != nil || !slices.Equal(keys, []string{"acme/widget:main"}) {
		t.Fatalf("keys %v %v", keys, err)
	}
}

// A member the forge will not build at all is left out, the ones behind it
// are not held up, and another merge method voids a proof.
func TestStackUnsupportedMemberAndMethodChange(t *testing.T) {
	h := newHarness(t, 2)
	h.f.unsupported = map[string]bool{"h1": true}
	if got := states(first(h.advance())); got != "#1:unsupported@0 #2:testing@1" {
		t.Fatalf("got %s", got)
	}
	h.setChecks(2, CheckResult{State: ChecksGreen})
	h.advance()
	h.ready[1].Method = MethodMerge
	if why := h.merge(2); why != "merge-method-differs-from-the-ref" {
		t.Fatalf("merged by another method than tested: %q", why)
	}
	if _, events := h.advance(); kinds(events) != "discard#2 build#2" {
		t.Fatalf("events %s", kinds(events))
	}
}

// A proof withdrawn after it was recorded does not stand, and a proven front
// that its lane never merges gives way to the members behind it.
func TestStackWithdrawnProofAndStalledFront(t *testing.T) {
	h := newHarness(t, 2)
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.setChecks(2, CheckResult{State: ChecksGreen})
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksPending})
	if why := h.merge(1); why != "ref-checks-no-longer-green" || h.stack().Slots[0].Proven {
		t.Fatalf("withdrawn proof: %q, %+v", why, h.stack().Slots[0])
	}
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.advance()
	h.now = h.now.Add(DefaultProofTimeout)
	if got := states(first(h.advance())); got != "#1:stalled@0 #2:testing@1" {
		t.Fatalf("stalled front: %s", got)
	}
}
