package governor

import (
	"testing"
	"time"
)

// TestKickTurnEndedMatchesTheDeliveryToItsOwnTurn pins the match the
// adjudication-hold release relies on (#29507): a kick delivery is stamped
// just after the runtime's own kick stamp, so the delivery belongs to the
// turn whose [kick, end] window contains it — the same convention the claims
// ledger uses for the same pair of stamps. A turn with no classified ending,
// or only an earlier turn's, may still be live, and the answer must be false
// so nothing withholds work on the turn's say-so.
func TestKickTurnEndedMatchesTheDeliveryToItsOwnTurn(t *testing.T) {
	g := continuousWakeGovernor(new(time.Time))
	kickAt := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	// The dispatcher stamps deliveredAt after the runtime stamps the kick:
	// both describe the same delivery.
	deliveredAt := kickAt.Add(500 * time.Millisecond)
	endedAt := kickAt.Add(4 * time.Minute)

	if g.KickTurnEnded("reviewer", deliveredAt) {
		t.Fatal("a turn with no classified ending reported as over")
	}
	// An earlier turn's ending does not end this delivery's turn.
	g.RecordKickOutcome("reviewer", KickOutcomeEnded, "done", kickAt.Add(-30*time.Minute), kickAt.Add(-25*time.Minute))
	if g.KickTurnEnded("reviewer", deliveredAt) {
		t.Fatal("an earlier turn's ending reported this delivery's turn as over")
	}

	g.RecordKickOutcome("reviewer", KickOutcomeEnded, "done", kickAt, endedAt)
	if !g.KickTurnEnded("reviewer", deliveredAt) {
		t.Fatal("the delivery's own classified ending did not end its turn")
	}
	// A delivery after the window belongs to a later turn this record knows
	// nothing about: the answer stays false.
	if g.KickTurnEnded("reviewer", endedAt.Add(time.Minute)) {
		t.Fatal("a later delivery reported as over by an earlier turn's record")
	}

	if g.KickTurnEnded("quality", deliveredAt) {
		t.Fatal("an agent with no outcomes reported a turn as over")
	}
	if g.KickTurnEnded("", deliveredAt) || g.KickTurnEnded("reviewer", time.Time{}) {
		t.Fatal("an empty agent or delivery time must not report a turn as over")
	}
}
