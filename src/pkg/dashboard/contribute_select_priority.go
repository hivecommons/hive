package dashboard

import (
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Priority items on the websocket relay's issue selection
// (hivecommons/hive#26453). The lanes arrange a whole list
// (arrangeLanePriority); a relay is handed one item per ask, so here the
// starvation guard is a count: after ordinary_after priority items handed out
// in a row for a role, the next ask is offered an ordinary item first.
//
// "Priority item" is the verdict of the hive's ONE classifier
// (priorityClassifier, rotationPriorityItem). This file holds no definition
// of its own.

// relayOrdinaryIsDue reports whether the guard makes an ordinary item due:
// run priority items were handed out in a row and ordinaryAfter is the
// ordinary_after setting of hub.priority_items. 0 turns the guard off, as
// on the lanes.
func relayOrdinaryIsDue(run, ordinaryAfter int) bool {
	return ordinaryAfter > 0 && run >= ordinaryAfter
}

// relayPriorityClass is an item's sort class: class 0 is offered before
// class 1. Priority items are class 0, unless an ordinary item is due, when
// the ordinary items are. With the classifier off both arguments are false
// and every item is class 1, so the class never decides.
func relayPriorityClass(priority, ordinaryDue bool) int {
	if priority != ordinaryDue {
		return 0
	}
	return 1
}

// relayPriorityRunOf is how many priority items were handed out in a row for
// role. relayPriorityMu is a leaf lock: nothing else is locked or called
// while it is held.
func (h *ContributeWSHub) relayPriorityRunOf(role string) int {
	h.relayPriorityMu.Lock()
	defer h.relayPriorityMu.Unlock()
	return h.relayPriorityRun[role]
}

// noteRelayHandOut counts one committed hand-out for role: a priority item
// extends the run, an ordinary item ends it.
func (h *ContributeWSHub) noteRelayHandOut(role string, priority bool) {
	h.relayPriorityMu.Lock()
	defer h.relayPriorityMu.Unlock()
	if h.relayPriorityRun == nil {
		h.relayPriorityRun = map[string]int{}
	}
	if priority {
		h.relayPriorityRun[role]++
		return
	}
	h.relayPriorityRun[role] = 0
}

// relayPriorityState is the classifier for one ask and whether the guard
// makes an ordinary item due for role. With hub.priority_items off the
// classifier is not active and nothing is ever due.
func (h *ContributeWSHub) relayPriorityState(role string) (*ghpkg.PriorityItemClassifier, bool) {
	if h == nil || h.server == nil {
		return nil, false
	}
	prio := h.server.priorityClassifier()
	if !prio.Active() {
		return prio, false
	}
	return prio, relayOrdinaryIsDue(h.relayPriorityRunOf(role), prio.OrdinaryAfter())
}
