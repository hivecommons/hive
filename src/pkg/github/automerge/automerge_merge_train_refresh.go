package automerge

import (
	"strconv"
	"strings"
	"time"
)

// A train seat across the hive's own base update (hivecommons/hive#26252).
//
// A seat is bound to a head: a push owes CI and the verdicts again, so the
// member leaves the train (hivecommons/hive#15825). The base merge the hive
// itself makes on a seated head is not that push. On a base that requires
// up-to-date branches every front is behind after any merge, so the lane
// updates it, and ejecting it for that head move handed the front to the next
// member, which was behind too: the train rotated one update and one CI run
// per sweep and nothing merged, while the refreshed head, green and current,
// was held as a candidate behind a front that could not merge.
//
// So the seat is carried: a member whose branch the hive updated from its
// seated head keeps its seat and its place while CI runs on the refresh, for
// at most mergeTrainRefreshSeatWindow. A head that turns red, owes a review,
// or moves again without a hive update is ejected as before.

// mergeTrainRefreshSeatWindow is the default bound on how long a seat is
// carried after the hive updated the seated head's branch
// (auto_merge.merge_train.refreshed_seat_window). It matches
// preparationRefreshCoalesceMaxWait, the wait base preparation allows the CI
// of its own refresh, so a refresh whose CI never reports cannot hold the
// members behind it for good.
const mergeTrainRefreshSeatWindow = DefaultMergeTrainRefreshedSeatWindow

// mergeTrainRefreshedSeatWindow is the live
// auto_merge.merge_train.refreshed_seat_window.
func (c *Engine) mergeTrainRefreshedSeatWindow() time.Duration {
	if d := c.mergeTrainPolicyNow().RefreshedSeatWindow; d > 0 {
		return d
	}
	return mergeTrainRefreshSeatWindow
}

// noteMergeTrainSeatRefreshed records that the hive updated number's branch
// from fromHead: every lane's seat held at exactly that head is marked, so
// the head move that follows is read as the hive's refresh, not a push.
func (c *Engine) noteMergeTrainSeatRefreshed(owner, repo string, number int, fromHead string) {
	fromHead = strings.TrimSpace(fromHead)
	if c == nil || number <= 0 || fromHead == "" {
		return
	}
	suffix := "|" + owner + "/" + repo + "#" + strconv.Itoa(number)
	now := c.mergeTrainClock()
	c.mergeTrainMu.Lock()
	defer c.mergeTrainMu.Unlock()
	for key, seat := range c.mergeTrainSeats {
		if strings.HasSuffix(key, suffix) && seat.sha == fromHead {
			seat.refreshedFrom, seat.refreshedAt = fromHead, now
			c.mergeTrainSeats[key] = seat
		}
	}
}

// mergeTrainSeatCarried reports whether seat still stands for a PR whose
// head is now head: the hive refreshed the seated head within
// mergeTrainRefreshSeatWindow, and either the seat is still bound to the
// head it was refreshed from (the move to head is that refresh) or it was
// already rebound to head. A further move without a new hive update is a
// push and is not carried.
func mergeTrainSeatCarried(seat mergeTrainSeat, head string, now time.Time) bool {
	return mergeTrainSeatCarriedWithin(seat, head, now, mergeTrainRefreshSeatWindow)
}

// mergeTrainSeatCarriedWithin is mergeTrainSeatCarried under the window an
// operator set (auto_merge.merge_train.refreshed_seat_window).
func mergeTrainSeatCarriedWithin(seat mergeTrainSeat, head string, now time.Time, window time.Duration) bool {
	return mergeTrainSeatRefreshMove(seat, head) && now.Sub(seat.refreshedAt) < window
}

// mergeTrainSeatRefreshMove reports whether the difference between the
// seated head and head, if any, is the hive's refresh rather than a push,
// whenever that refresh was made. An ejection uses it to name the real
// cause (CI still pending, a review owed) instead of "head-moved".
func mergeTrainSeatRefreshMove(seat mergeTrainSeat, head string) bool {
	if seat.refreshedFrom == "" || head == "" {
		return false
	}
	return seat.sha == seat.refreshedFrom || seat.sha == head
}

// mergeTrainRefreshPending reports whether the lane's verdict on a
// refreshed head still allows the carried seat: none yet, CI running, or
// ready. A red check, a person's merge or a verdict that waits on a review
// ends the carry, and the member is ejected with that reason.
func (c *Engine) mergeTrainRefreshPending(lane, owner, repo string, number int, head string) bool {
	v, ok := c.mergeTrainVerdictFor(lane, owner, repo, number, head)
	if !ok || (v.landable && v.readiness == mergeTrainReadinessUnknown) {
		// A base-refresh wait is kept for the train pull request alone
		// (mergeTrainHeadReadiness); here it is no verdict.
		return true
	}
	if v.blocked || v.humanMerge {
		return false
	}
	return v.readiness == mergeTrainReadinessReady || classifyCIReason(v.reason) == ciReasonPending
}
