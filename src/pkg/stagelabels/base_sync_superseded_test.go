package stagelabels

import (
	"testing"
	"time"
)

// hivecommons/hive#23328: once the hive opened an adoption copy, the
// original's branch is never base-synced; an in-place adoption, an attempt
// that opened nothing and a copy closed unmerged do not block the sync.
func TestBaseSyncSupersededBy(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	st := NewStore("", func() time.Time { return now })
	key := Key("acme/exult", 573)

	if got := st.BaseSyncSupersededBy("acme/exult", 573); got != 0 {
		t.Fatalf("no record: got %d, want 0", got)
	}
	st.Observe(key, AdoptedByHive, "")
	st.MarkAdopted(key, "aaa", 0, now)
	if got := st.BaseSyncSupersededBy("acme/exult", 573); got != 0 {
		t.Fatalf("attempt that opened no copy: got %d, want 0", got)
	}
	st.MarkAdopted(key, "aaa", 577, now)
	if got := st.BaseSyncSupersededBy("ACME/exult", 573); got != 577 {
		t.Fatalf("open copy: got %d, want 577", got)
	}
	if got := st.BaseSyncSupersededBy("acme/exult", 577); got != 0 {
		t.Fatalf("the copy itself: got %d, want 0", got)
	}
	st.ClearAdoption(key)
	if got := st.BaseSyncSupersededBy("acme/exult", 573); got != 0 {
		t.Fatalf("copy closed unmerged: got %d, want 0", got)
	}
	st.MarkAdoptedInPlace(key, "bbb", "red-ci", now)
	if got := st.BaseSyncSupersededBy("acme/exult", 573); got != 0 {
		t.Fatalf("in-place adoption: got %d, want 0", got)
	}
	var nilStore *Store
	if got := nilStore.BaseSyncSupersededBy("acme/exult", 573); got != 0 {
		t.Fatalf("nil store: got %d, want 0", got)
	}
}
