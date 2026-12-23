package dashboard

import (
	"strconv"
	"strings"
	"time"
)

// A deferral is one agent's "not this cycle", so it ends (hivecommons/hive
// #26488). It used to stand for as long as the head did: buzzsaw#329 read
// "Deferred · waiting on #286" for nine hours after a scanner put it off to the
// next cycle, and nothing asked whether #286 was moving. An agent's deferral now
// stands for the online contributor grace
// (governor.labels.stage.contributor_grace_online, default 2h). One tied to a
// shared-CI incident lifts with the incident, and one that says a maintainer may
// close the PR waits on that person: both are left alone.

// stageTrackerDeferralSuccessors indexes when each listed item last moved, by
// "owner/repo#N" in lower case.
func stageTrackerDeferralSuccessors(items []StageTrackerItem, qualify func(string) string) map[string]time.Time {
	out := make(map[string]time.Time, len(items))
	for i := range items {
		if it := &items[i]; it.UpdatedAt != nil {
			out[strings.ToLower(qualify(it.Repo)+"#"+strconv.Itoa(it.Number))] = *it.UpdatedAt
		}
	}
	return out
}

// stageTrackerReviewDeferral returns d while it stands, and what the row says
// about it besides: that it ended, and that the item it names is not moving
// either.
func stageTrackerReviewDeferral(d *StageTrackerDeferral, repo string, movedAt map[string]time.Time, window time.Duration, now time.Time) (*StageTrackerDeferral, string) {
	if d == nil || d.Since == nil || d.Incident > 0 || d.CloseOK || window <= 0 {
		return d, ""
	}
	stalled := ""
	if len(d.Successors) > 0 {
		ref := d.Successors[0]
		key := ref
		if strings.HasPrefix(ref, "#") {
			key = repo + ref
		}
		if at, ok := movedAt[strings.ToLower(key)]; ok && now.Sub(at) >= window {
			stalled = ref + " has not moved for " + stageTrackerShortDuration(now.Sub(at))
		}
	}
	if now.Sub(*d.Since) < window {
		return d, stalled
	}
	who := d.Actor
	if who == "" {
		who = "the hive"
	}
	note := "the deferral by " + who + " ended after " + stageTrackerShortDuration(window)
	if stalled != "" {
		note += "; " + stalled
	} else if len(d.Successors) > 0 {
		note += " (it waited on " + d.Successors[0] + ")"
	}
	return nil, note
}

// stageTrackerNoteDeferral puts that note on the row's code activity.
func stageTrackerNoteDeferral(it *StageTrackerItem, note string) {
	if note == "" || it.CodeActivity == nil {
		return
	}
	sameCaption := it.Caption == it.CodeActivity.Caption
	it.CodeActivity.Caption += " · " + note
	it.CodeActivity.Detail = strings.TrimSpace(it.CodeActivity.Detail + " " + strings.ToUpper(note[:1]) + note[1:] + ".")
	if sameCaption {
		it.Caption = it.CodeActivity.Caption
	}
}
