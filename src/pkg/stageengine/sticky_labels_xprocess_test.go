package stageengine

import (
	"path/filepath"
	"testing"
	"time"
)

// Two StickyLabels instances over one file are the two pods of a hosted-spoke
// rolling update (maxSurge=1 on a ReadWriteMany /data,
// hivecommons/hive#25959): each loads the file once, and whichever saved
// last used to overwrite the whole file with its own map, losing the other
// pod's remembered removals — which re-adds a label a person had taken off.

// stickyPassFor is a stable pass for one item: removals are bound to the
// fingerprint, so both pods compare against the same state.
func stickyXprocPass() StickyPass {
	return StickyPass{Fingerprint: "head1|review|050|true|false|false", State: "review", HeadSHA: "head1"}
}

// recordRemoval drives one item through the two passes that create a
// suppression: the label seen applied under the pass's fingerprint, then
// seen gone.
func recordRemoval(t *testing.T, s *StickyLabels, key string, at time.Time) {
	t.Helper()
	pass := stickyXprocPass()
	s.Filter(key, false, []string{stickyTurnLabel}, []string{stickyTurnLabel}, pass, at, at)
	allowed, dropped, recorded := s.Filter(key, false, nil, []string{stickyTurnLabel}, pass, at.Add(time.Minute), at.Add(time.Minute))
	if len(recorded) != 1 || recorded[0] != stickyTurnLabel {
		t.Fatalf("Filter did not record the removal for %s: allowed=%v dropped=%v recorded=%v", key, allowed, dropped, recorded)
	}
}

// The simulated handoff: pod A records item1's removal, pod B loads the
// file, both pods then record further removals and save in the order that
// used to lose the other side (B saves, then A saves its older snapshot).
// Every removal must survive.
func TestStickyLabelsHandoffPreservesBothPods(t *testing.T) {
	path := filepath.Join(t.TempDir(), StickyLabelFile)
	base := time.Unix(1_700_000_000, 0)

	a := OpenStickyLabels(path)
	recordRemoval(t, a, "acme/widgets#1", base)

	// Pod B comes up during the rollout overlap and loads A's state.
	b := OpenStickyLabels(path)
	if got := len(b.Suppressed("acme/widgets#1")); got != 1 {
		t.Fatalf("pod B loaded %d suppressions for item1, want 1", got)
	}

	recordRemoval(t, b, "acme/widgets#2", base.Add(10*time.Minute))
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}
	recordRemoval(t, a, "acme/widgets#3", base.Add(20*time.Minute))
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}

	reloaded := OpenStickyLabels(path)
	for _, key := range []string{"acme/widgets#1", "acme/widgets#2", "acme/widgets#3"} {
		if got := len(reloaded.Suppressed(key)); got != 1 {
			t.Errorf("%s carries %d suppressions after the handoff, want 1 (the removal must survive the roll)", key, got)
		}
	}
}

// A merged item's memory is dropped, and a peer's stale copy of it — written
// before this pod saw the merge — must not be merged back by this pod's
// next save.
func TestStickyLabelsDroppedItemNotResurrected(t *testing.T) {
	path := filepath.Join(t.TempDir(), StickyLabelFile)
	base := time.Unix(1_700_000_000, 0)

	a := OpenStickyLabels(path)
	recordRemoval(t, a, "acme/widgets#1", base)
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}

	// Pod B loads before the merge.
	b := OpenStickyLabels(path)

	// The item merges: pod A drops it and saves.
	a.Filter("acme/widgets#1", true, nil, nil, stickyXprocPass(), base.Add(10*time.Minute), base.Add(10*time.Minute))
	if got := len(a.Suppressed("acme/widgets#1")); got != 0 {
		t.Fatalf("merged item still suppressed in memory: %v", a.Suppressed("acme/widgets#1"))
	}

	// Pod B, still holding the pre-merge copy, saves it back to the file.
	recordRemoval(t, b, "acme/widgets#2", base.Add(11*time.Minute))
	if err := b.Save(); err != nil {
		t.Fatalf("pod B save: %v", err)
	}

	// Pod A's next save must not adopt the stale copy back.
	recordRemoval(t, a, "acme/widgets#3", base.Add(12*time.Minute))
	if err := a.Save(); err != nil {
		t.Fatalf("pod A save: %v", err)
	}
	if got := len(a.Suppressed("acme/widgets#1")); got != 0 {
		t.Fatalf("dropped item resurrected into memory: %v", a.Suppressed("acme/widgets#1"))
	}

	reloaded := OpenStickyLabels(path)
	if got := len(reloaded.Suppressed("acme/widgets#1")); got != 0 {
		t.Fatalf("dropped item resurrected in the file: %v", reloaded.Suppressed("acme/widgets#1"))
	}
	for _, key := range []string{"acme/widgets#2", "acme/widgets#3"} {
		if got := len(reloaded.Suppressed(key)); got != 1 {
			t.Errorf("%s carries %d suppressions, want 1", key, got)
		}
	}
}
