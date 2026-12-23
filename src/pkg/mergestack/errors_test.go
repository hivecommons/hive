package mergestack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// brokenForge fails one read of a working forge.
type brokenForge struct {
	Forge
	tip, checks, predict bool
	noTree               bool
}

func (b *brokenForge) BaseTip(ctx context.Context, base string) (string, string, error) {
	if b.tip {
		return "", "", errForge
	}
	c, tree, err := b.Forge.BaseTip(ctx, base)
	if b.noTree {
		tree = ""
	}
	return c, tree, err
}

func (b *brokenForge) Checks(ctx context.Context, commit string, required []string) (CheckResult, error) {
	if b.checks {
		return CheckResult{}, errForge
	}
	return b.Forge.Checks(ctx, commit, required)
}

func (b *brokenForge) PredictedMergeTree(ctx context.Context, number int, tip, head string) (string, bool, error) {
	if b.predict {
		return "", false, errForge
	}
	return b.Forge.PredictedMergeTree(ctx, number, tip, head)
}

// A read that fails never lets a merge through, and a failed pass keeps the
// proofs it already had.
func TestStackForgeReadErrorsFailClosed(t *testing.T) {
	h := newHarness(t, 2)
	b := &brokenForge{Forge: h.f}
	h.e.Forge = b
	h.advance()
	h.setChecks(1, CheckResult{State: ChecksGreen})
	h.advance()
	for name, set := range map[string]func(bool){
		"tip": func(v bool) { b.tip = v }, "checks": func(v bool) { b.checks = v }, "predicted merge": func(v bool) { b.predict = v },
	} {
		set(true)
		if why, err := h.mayMerge(1, "h1"); !errors.Is(err, errForge) || why != "" {
			t.Errorf("%s unreadable: %q %v", name, why, err)
		}
		set(false)
	}
	pass := func() error {
		_, _, err := h.e.Advance(context.Background(), "acme/widget:main", "main", h.ready, h.policy)
		return err
	}
	b.tip = true
	if err := pass(); !errors.Is(err, errForge) {
		t.Errorf("pass with no tip: %v", err)
	}
	b.tip, b.checks = false, true
	if err := pass(); !errors.Is(err, errForge) {
		t.Errorf("pass with no checks: %v", err)
	}
	b.checks, b.noTree = false, true
	if err := pass(); err == nil {
		t.Error("a tip without a tree was accepted")
	}
	b.noTree = false
	if why := h.merge(1); why != "" {
		t.Errorf("the proof was lost to a failed read: %s", why)
	}
	if _, err := h.e.MayMerge(context.Background(), "acme/widget:main", "main", h.ready[0], nil); err != nil {
		t.Error(err)
	}
}

// An unreadable ledger directory stops every operation; an unreadable file is
// an empty ledger, never a proof.
func TestStackLedgerErrors(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, nil, ledgerFileMode); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, 1)
	h.e.Store = &FileStore{Dir: file} // a file where the directory should be
	if _, _, err := h.e.Advance(ctx, "k", "main", h.ready, h.policy); err == nil {
		t.Error("Advance")
	}
	if _, err := h.e.MayMerge(ctx, "k", "main", h.ready[0], h.policy.RequiredChecks); err == nil {
		t.Error("MayMerge")
	}
	if h.e.NoteMerged(ctx, "k", 1) == nil || h.e.NoteHeadPushed("k", 1) == nil {
		t.Error("NoteMerged or NoteHeadPushed")
	}
	if _, err := h.e.Discard(ctx, "k", "x"); err == nil {
		t.Error("Discard")
	}
	if _, err := h.e.Store.Keys(""); err == nil || h.e.Store.Save("k", Stack{}) == nil {
		t.Error("Keys or Save")
	}

	good := &FileStore{Dir: filepath.Join(dir, "ledgers")}
	if keys, err := good.Keys(""); err != nil || len(keys) != 0 {
		t.Errorf("no directory yet: %v %v", keys, err)
	}
	if err := good.Save("k", Stack{Base: "main", Slots: []Slot{{Number: 1, Proven: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(good.path("k"), []byte("{torn"), ledgerFileMode); err != nil {
		t.Fatal(err)
	}
	if st, err := good.Load("k"); err != nil || len(st.Slots) != 0 {
		t.Errorf("a torn ledger read as %+v %v", st, err)
	}
	if keys, err := good.Keys(""); err != nil || len(keys) != 0 {
		t.Errorf("keys of a torn ledger: %v %v", keys, err)
	}
	mem := &MemoryStore{}
	_ = mem.Save("a/b:x", Stack{})
	_ = mem.Save("c/d:x", Stack{})
	if keys, _ := mem.Keys("a/b:"); !slices.Equal(keys, []string{"a/b:x"}) {
		t.Errorf("memory keys %v", keys)
	}
}

// The count of heads pushed to stacked pull requests moves only for a member
// of the stack.
func TestStackCountsHeadPushes(t *testing.T) {
	h := newHarness(t, 1)
	h.advance()
	for _, n := range []int{1, 99} {
		if err := h.e.NoteHeadPushed("acme/widget:main", n); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.stack().Metrics.HeadsPushed; got != 1 {
		t.Fatalf("heads pushed %d, want 1", got)
	}
	if err := h.e.NoteMerged(context.Background(), "acme/widget:main", 99); err != nil || h.stack().Metrics.Merged != 0 {
		t.Fatalf("a merge outside the stack was counted: %v %+v", err, h.stack().Metrics)
	}
}
