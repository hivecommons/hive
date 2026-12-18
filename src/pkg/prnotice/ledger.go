package prnotice

import (
	"fmt"
	"strings"
	"time"
)

// The at-most-once ledger (hivecommons/hive#25213).
//
// One row exists per occurrence per channel, keyed
// `occurrence|channel`. The occurrence names everything that makes a
// notice a distinct notice:
//
//	stage and health events: repo#number|transition|to_stage|entered_at
//	merge and close:         repo#number|transition
//
// The stage form includes entered_at deliberately: a PR that reaches
// needs-decision, leaves and returns has two stage visits and therefore
// two occurrences, while a re-observation of the same visit (the stage
// pass seeing it again on the next sweep) is the same occurrence and
// never notifies twice.
//
// A notice is written `in_flight` durably *before* the Sender is called.
// A crash between that write and the channel's answer leaves an in_flight
// row; the next boot promotes it to `unknown` and audits it as
// delivery_unknown rather than risking a second delivery. A definite
// failure (`failed`) keeps the rendered payload and is retried. `queued`
// is a notice waiting inside a burst summary — it was never sent, so a
// reload keeps waiting instead of calling it unknown.

// Occurrence builds the identity of one transition.
func Occurrence(transition, repo string, number int, toStage string, enteredAt time.Time) string {
	pr := PRKey(repo, number)
	switch transition {
	case string(TransitionMerged), string(TransitionClosed):
		return pr + "|" + transition
	}
	return fmt.Sprintf("%s|%s|%s|%s", pr, transition, toStage,
		enteredAt.UTC().Format(time.RFC3339Nano))
}

// LedgerKey is the at-most-once key: occurrence plus the channel.
func LedgerKey(occurrence string, channel ChannelRef) string {
	return occurrence + "|" + channel.Key()
}

// LedgerKeyParts splits a ledger key back into its occurrence and
// channel parts (the channel is the last "|" field).
func LedgerKeyParts(key string) (occurrence, channel string) {
	i := strings.LastIndex(key, "|")
	if i < 0 {
		return key, ""
	}
	return key[:i], key[i+1:]
}

// ChannelRefFromKey parses a channel key back into a ref. It cannot tell
// a Name from a Kind for a channel without one, which is why the ledger
// stores the channel key only for de-duplication and the payload for
// everything the sender needs.
func ChannelRefFromKey(key string) ChannelRef {
	if kind, name, ok := strings.Cut(key, ":"); ok {
		return ChannelRef{Kind: kind, Name: name}
	}
	return ChannelRef{Kind: key}
}

// ledgerBlocked reports whether the ledger's current state means the
// occurrence must not be sent again on this channel, and with which
// reason. It returns false for an absent row and for `failed` (retry).
func ledgerBlocked(e LedgerEntry, ok bool) (Reason, bool) {
	if !ok {
		return "", false
	}
	switch e.State {
	case StateSent:
		return ReasonDedupe, true
	case StateQueued:
		return ReasonDedupe, true
	case StateInFlight, StateUnknown:
		return ReasonDeliveryUnknown, true
	}
	return "", false
}
