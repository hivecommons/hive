package dashboard

import (
	"net/http"
	"sort"
	"strings"
)

// contributeQueueControlsRequested reports whether GET /api/contribute/queue
// asked for the stored state behind the Operations card's queue controls
// (?controls=1). It is an explicit opt-in like ?withheld=1, so the payload
// every existing client parses stays byte-identical.
func contributeQueueControlsRequested(r *http.Request) bool {
	return r != nil && queryFlagEnabled(r.URL.Query().Get("controls"))
}

// contributeQueueControls returns the stored lists the queue controls edit:
// the operator's pinned order (Config.HubView().ContributeQueueOrder), the hold set
// (ContributeQueueHold) and each held key's note (ContributeQueueHoldReasons).
//
// The queue rows alone cannot answer what these lists hold. A pinned or held
// key whose issue is no longer admissible is not a row, and the rows' order
// mixes pinned issues with the default order. The admin MCP's
// contributor_queue.* previews read this to show an operator the list before
// and after a change, and to refuse a confirm when someone else changed it in
// between.
//
// Reasons come as a list of {key, reason} in hold order rather than a map
// keyed by issue, so the response has one stable order and no issue key is
// ever a JSON field name. Every list is non-nil, so "nothing pinned" is [] and
// never null.
func (s *Server) contributeQueueControls() map[string]any {
	order := []string{}
	hold := []string{}
	reasons := []map[string]string{}
	if s.deps != nil && s.deps.Config != nil {
		hub := s.deps.Config.HubView()
		order = append(order, hub.ContributeQueueOrder...)
		hold = append(hold, hub.ContributeQueueHold...)
		for _, key := range hub.ContributeQueueHold {
			if reason := strings.TrimSpace(hub.ContributeQueueHoldReasons[key]); reason != "" {
				reasons = append(reasons, map[string]string{"key": key, "reason": reason})
			}
		}
	}
	return map[string]any{"order": order, "hold": hold, "hold_reasons": reasons}
}

// queueOrderIndex builds a "owner/repo#number" -> priority-rank map from the
// operator's ordered override list. Earlier entries rank lower (offered sooner).
// Keys not present rank as "unpinned" for callers (they use a sentinel above the
// map size). Returned map is nil-safe to range over when the override is empty.
func queueOrderIndex(order []string) map[string]int {
	if len(order) == 0 {
		return nil
	}
	idx := make(map[string]int, len(order))
	for i, key := range order {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		// First occurrence wins so a duplicated key keeps its earliest (highest)
		// priority rather than being demoted by a later copy.
		if _, seen := idx[key]; !seen {
			idx[key] = i
		}
	}
	return idx
}

// queueHoldSet builds a "owner/repo#number" -> struct{} membership set from the
// operator's HOLD list (Config.HubView().ContributeQueueHold). A key present here means
// the issue is manually parked and must never be OFFERED. The keys use the SAME
// canonical "%s#%d" (repo.Full # number) form every other admission check builds
// (cooldown / active / failure), so the exclusion cannot silently miss on a
// repo-name spelling mismatch (the #2648 class of bug). nil-safe to range over
// (returns nil for an empty list); membership on a nil map is a clean false.
func queueHoldSet(hold []string) map[string]struct{} {
	if len(hold) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(hold))
	for _, key := range hold {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		set[key] = struct{}{}
	}
	return set
}

// applyQueueOrder stably reorders items so any whose "repo#number" key appears in
// the operator override sort to the front in the operator's order, with unpinned
// items keeping their original relative (scan) order behind them. In place; no-op
// when the override is empty.
func applyQueueOrder(items []ReadyQueueItem, order []string) {
	idx := queueOrderIndex(order)
	if len(idx) == 0 {
		return
	}
	// Unpinned items rank at len(idx) (all pinned ranks are < len(idx)), so they all
	// sort behind every pinned item while SliceStable preserves their scan order.
	rank := func(it ReadyQueueItem) int {
		if r, ok := idx[it.identityKey()]; ok {
			return r
		}
		return len(idx)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return rank(items[i]) < rank(items[j])
	})
}
