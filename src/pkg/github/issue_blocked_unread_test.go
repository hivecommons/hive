package github

import (
	"testing"
	"time"
)

// hivecommons/hive#27354: after a restart the sweep's memory is empty, and an
// issue it has not read again is unread, not unexplained.
func TestBlockedReasonUnread(t *testing.T) {
	start := time.Date(2026, 12, 27, 5, 25, 0, 0, time.UTC)
	c := &Client{}
	c.blockedScans.started = start
	at := func(d time.Duration) time.Time { return start.Add(d) }

	if !c.BlockedReasonUnread("hivecommons/hive", 24795, at(11*time.Minute)) {
		t.Fatal("eleven minutes after the restart, before the sweep read it: want unread")
	}
	// The sweep spells the repository without its owner; the row with it.
	c.noteBlockedScanned("hive", 24795)
	if c.BlockedReasonUnread("hivecommons/hive", 24795, at(12*time.Minute)) || c.BlockedReasonUnread("Hive", 24795, at(12*time.Minute)) {
		t.Fatal("the sweep read it: what it found is the answer")
	}
	if !c.BlockedReasonUnread("hivecommons/hive", 26155, at(12*time.Minute)) {
		t.Fatal("another issue the sweep has not reached is still unread")
	}
	if c.BlockedReasonUnread("hivecommons/hive", 26155, at(blockedReasonUnreadGrace)) {
		t.Fatal("past the grace an issue the sweep never reached is reported as before")
	}
	var none *Client
	if none.BlockedReasonUnread("hivecommons/hive", 1, start) {
		t.Fatal("no client: nothing is unread")
	}

	// A memory nobody started begins at its first use.
	fresh := &Client{}
	if !fresh.BlockedReasonUnread("o/r", 1, start) || fresh.BlockedReasonUnread("o/r", 1, start.Add(blockedReasonUnreadGrace)) {
		t.Fatal("the grace runs from the first use")
	}

	for reason, bare := range map[string]bool{"blocked": true, "blocked on issue o/r#5": false, "blocked outside-event: x": false, "": false} {
		if IsBareBlockedReason(reason) != bare {
			t.Errorf("IsBareBlockedReason(%q) = %v", reason, !bare)
		}
	}
}
