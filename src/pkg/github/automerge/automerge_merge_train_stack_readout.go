package automerge

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/mergestack"
)

// MergeTrainStackLedger is one base's stack ledger as stored, with the
// repository and base its key names (hivecommons/hive#26342). It is a
// read-only copy for the dashboard: the running totals a pass logs are the
// totals the Activity Monitor shows, so an operator no longer needs the log
// to follow a stack.
type MergeTrainStackLedger struct {
	// Repo is owner/repo, lower-cased as the key stores it.
	Repo string
	// BaseRef is the base the stack stands on.
	BaseRef string
	// Stack is the ledger as stored.
	Stack mergestack.Stack
}

// MergeTrainStackLedgers lists every stored merge-train stack ledger, sorted
// by repository and base. It never mutates a ledger, builds a ref or calls
// GitHub; an error is unreadable state, not an empty set. A ledger with no
// slots, proofs, pending deletions, pause or totals is left out: it is a
// base the stack never served.
func (c *Engine) MergeTrainStackLedgers() ([]MergeTrainStackLedger, error) {
	store := c.preparationStore().trainStacks().store
	keys, err := store.Keys("")
	if err != nil {
		return nil, err
	}
	var out []MergeTrainStackLedger
	for _, key := range keys {
		repo, base, ok := strings.Cut(key, ":")
		if !ok || repo == "" || base == "" {
			continue
		}
		st, err := store.Load(key)
		if err != nil {
			return nil, err
		}
		if len(st.Slots) == 0 && st.AfterMerge == 0 && len(st.Doomed) == 0 &&
			st.PausedUntil.IsZero() && st.Metrics == (mergestack.Metrics{}) {
			continue
		}
		out = append(out, MergeTrainStackLedger{Repo: repo, BaseRef: base, Stack: st})
	}
	slices.SortFunc(out, func(a, b MergeTrainStackLedger) int {
		if c := strings.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		return strings.Compare(a.BaseRef, b.BaseRef)
	})
	return out, nil
}
