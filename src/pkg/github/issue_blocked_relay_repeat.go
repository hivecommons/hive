package github

import (
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// relayMarkerFooter ends every comment the contributor relay posts itself.
// bin/contributor-relay.js builds the footer inline into the comments it
// posts; keep this spelling in sync with the relay. A restyled footer would
// silently blind relayRepeatsOutsideEvent (#27305 would regress while every
// Go test stayed green), so TestRelayMarkerFooterMatchesContributorRelay
// pins the spelling against the relay's source.
const relayMarkerFooter = "<sub>-- hive contributor relay</sub>"

// relayRepeatWindow is how soon after its worker's outside-event marker a
// relay's own marker, or the hive's own blocked-on PR comment, counts as a
// repeat of the same wait.
const relayRepeatWindow = 10 * time.Minute

// relayRepeatsOutsideEvent reports whether comments[i] is a relay's own
// blocked-on marker, or the hive's own blocked-on PR comment
// (hivecommons/hive#28211), posted right after the worker marked the issue as
// waiting on an outside event. Both describe one wait, and the worker's marker
// carries the recheck date, so the later one must not replace it. Relays with
// hivecommons/hive#26504 do not post the second marker, but an older relay
// does, and the hub cannot tell its version.
func relayRepeatsOutsideEvent(comments []*gh.IssueComment, i int) bool {
	body := comments[i].GetBody()
	if !strings.Contains(body, relayMarkerFooter) && !strings.Contains(body, verdictBlockerCommentLead) {
		return false
	}
	for j := i - 1; j >= 0; j-- {
		body := comments[j].GetBody()
		if _, _, ok := ParseBlockedOutsideEventMarker(body); ok {
			return comments[i].GetCreatedAt().Sub(comments[j].GetCreatedAt().Time) <= relayRepeatWindow
		}
		if strings.Contains(body, "hive:blocked-on") {
			return false
		}
	}
	return false
}
