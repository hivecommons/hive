package dashboard

import (
	"slices"
	"time"
)

// The Live Activity feed's presence rows: the two fixed update causes a relay
// may report (#29197), how a presence row is booked from a contributor
// connection, and how a return retracts the departure it closed — both the
// update replacement (#29197) and the reconnect flap (#5151). Moved out of
// contribute_ws.go by the go-file-size ratchet (hivecommons/hive#29197):
// line moves only, no behaviour change.

const (
	activityRelayUpdate = "relay_update"
	activityHiveUpgrade = "hive_upgrade"
	// mirrors bin/contributor-relay.js RELAY_UPDATE_CLOSE
	relayUpdateClose = "relay restarting for update"
)

// addPresence accepts only display hints. A relay's free-form close text or
// auth fields never reach the public feed, audit, task release or admission.
func (h *ContributeWSHub) addPresence(c *ContributorConnection, action, reason, previous string) {
	c.mu.Lock()
	entry := ActivityEntry{
		Username: c.profile.GitHubUsername, Action: action, Role: c.role, CLI: c.cliBackend,
		Model: c.model, Effort: c.reasoningEffort, EffortSource: c.reasoningEffortSource,
		RelayKey: fleetRelayKey(c.connID),
	}
	adv := c.advisor()
	c.mu.Unlock()
	if reason == activityRelayUpdate || reason == activityHiveUpgrade {
		entry.Reason = reason
		if action == "joined" && len(previous) == 16 {
			entry.Replaces = fleetRelayKey(previous)
		}
	}
	h.recordActivity(entry, "", "", 0, adv)
}

// reconnectFlapWindow is how recently a "left" must have been written for the
// following "joined" to count as the same contributor bouncing rather than a
// genuine departure followed later by a fresh arrival.
//
// It is sized against the relay's reconnect backoff, not against human behaviour:
// BASE_RECONNECT_DELAY_MS is 1s and MAX_RECONNECT_DELAY_MS is 60s, so a relay that
// is coming back does so inside a minute. Matching activityDebounceSecs keeps one
// notion of "the same session, still" in the package rather than two that can drift.
const reconnectFlapWindow = activityDebounceSecs * time.Second

// An upgrade can interleave many relays' departures and returns. With the
// previous socket known we can match across the bounded ring, even for
// concurrent relays of one account. Only a recent departure authorizes a
// replacement. Keep work rows and other sockets' history intact.
func (h *ContributeWSHub) absorbUpdateLocked(join *ActivityEntry) {
	matches := func(e ActivityEntry) bool {
		if e.Username != join.Username || e.RelayKey != join.Replaces {
			return false
		}
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		return err == nil && time.Since(t) < reconnectFlapWindow
	}
	if !slices.ContainsFunc(h.activity, func(e ActivityEntry) bool { return e.Action == "left" && matches(e) }) {
		join.Replaces = ""
		return
	}
	h.activity = slices.DeleteFunc(h.activity, func(e ActivityEntry) bool {
		return (e.Action == "left" || e.Action == "joined") && matches(e)
	})
	h.absorbedReconnects++
}

// absorbReconnectFlapLocked retracts the trailing "left" — and the
// "released: connection lost" that may immediately precede it — written for this
// user by a disconnect that a reconnect has now undone (kubestellar/hive#5151).
//
// Called from addActivity with activityMu already held, immediately before a
// "joined" is appended. It walks back over at most the two rows one flap can
// write, requires them to belong to THIS user and to be inside
// reconnectFlapWindow, and stops at anything else. It therefore cannot reach past
// a flap into unrelated history, cannot collapse two different users' rows
// together, and cannot touch a "picked up" or "completed" — the rows an operator
// actually wants and that this churn was evicting.
//
// A departure with no reconnect behind it is never reached at all: this runs only
// on "joined". A departure whose reconnect arrives later than the window keeps its
// rows, because at that distance it is no longer a flap.
//
// The flap stays COUNTABLE. #5151 is explicit that absorbing must not become
// silence — the hub-side "[contribute-ws] disconnected" log line and the relay's
// describeWsClose output are untouched and unconditional (they are the #5107
// instrumentation and the real diagnostic surface), and absorbedReconnects
// increments here so "this contributor flapped N times" stays answerable more
// cheaply than by counting feed rows, which is what the issue asked for.
func (h *ContributeWSHub) absorbReconnectFlapLocked(username string) {
	if username == "" {
		return
	}
	end := len(h.activity)
	i := end
	sawLeft := false
	// At most three rows, which is everything one flap cycle can leave behind:
	// the "left", the "released: connection lost" that may precede it, and the
	// "joined" written by the PREVIOUS absorbed flap.
	//
	// That third row is what makes repeated flapping actually collapse. Each
	// absorbed flap leaves its own "joined" as the new trailing row, so on the next
	// flap the walk would stop at it and the feed would still grow by one row per
	// flap — 20 flaps leaving 20 "joined" rows, which is the same eviction #5151
	// reports, only quieter. Consuming the superseded "joined" makes a contributor
	// that flaps N times in a row occupy ONE row rather than N: the arrival that is
	// still true is the one about to be appended, and the earlier ones describe a
	// presence that never lapsed.
	//
	// Bounded explicitly rather than by a general scan so this can never chew
	// through the feed.
	for i > 0 && end-i < 3 {
		e := h.activity[i-1]
		if e.Username != username {
			break
		}
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || time.Since(t) >= reconnectFlapWindow {
			break
		}
		if e.Action == "left" && !sawLeft {
			// Another relay of this user may be coming online while the
			// updating one is still gone. Only its own return can retract it.
			if e.Reason != "" {
				break
			}
			sawLeft = true
			i--
			continue
		}
		if sawLeft && e.Action == "released: connection lost" {
			i--
			continue
		}
		// Only reachable once the left (and any released) above it have been
		// consumed, so this can only ever be the arrival that opened the session
		// this flap just closed — never an unrelated join.
		if sawLeft && e.Action == "joined" {
			i--
			continue
		}
		break
	}
	// Only collapse when a "left" was actually found. Without it there is no
	// departure to undo, and a bare "released: connection lost" must survive — it
	// describes work, not presence.
	if !sawLeft {
		return
	}
	h.activity = h.activity[:i]
	h.absorbedReconnects++
}
