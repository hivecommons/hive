package stagelabels

import "time"

// A draft has no stage and so no stage record. A contributor's draft gets one
// only when the takeover clock runs out on it: the adoption engine works from
// a record (hivecommons/hive#27329).

// StartDraftTakeover records that the takeover clock ran out on the draft's
// head, which last moved at movedAt. It records no nudge, because none is
// posted: the adoption clock reads the draft's own fields through
// TakeoverClock. Nudges from before the pull request became a draft are
// dropped, so they cannot run that clock. A head already started keeps its
// times: the hive's own writes to the pull request must not restart the clock.
func (s *Store) StartDraftTakeover(key, head string, online bool, movedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.DraftTakeoverHead == head {
		return
	}
	r.DraftTakeoverHead, r.DraftMovedAt, r.DraftAuthorOnline = head, movedAt, online
	r.NudgeHead, r.NudgeCount, r.NudgeOnline = "", 0, false
	r.FirstNudgeAt, r.LastNudgeAt = time.Time{}, time.Time{}
	s.items[key] = r
	s.dirty = true
}

// EndDraftTakeover forgets the record of a draft its author marked ready
// before the hive's copy opened: the pull request starts on the ladder like a
// new one, with its own nudge and its own wait. A record without a takeover,
// or with a copy open, is left alone.
func (s *Store) EndDraftTakeover(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.items[key]; ok && r.DraftTakeoverHead != "" && r.AdoptedBy == 0 {
		s.forgetStageLocked(key, r)
	}
}

// TakeoverClock is what the wait before an adoption counts from.
type TakeoverClock struct {
	// Started is false when nothing started a clock on the record.
	Started bool
	// Head is the head the clock runs on.
	Head string
	// Since is the first nudge at Head, or when a draft last moved.
	Since time.Time
	// Online is whether the author's relay was online when the clock was
	// recorded: it selects the grace when there is no live presence.
	Online bool
}

// TakeoverClock returns the record's clock: the nudge's, or for a draft, whose
// author is never nudged, the time it last moved. A reader that asks "how long
// has this head waited" reads this; one that says or counts what was sent to
// the author reads the Nudge* fields.
func (r Record) TakeoverClock() TakeoverClock {
	if r.NudgeCount == 0 && r.DraftTakeoverHead != "" {
		return TakeoverClock{Started: true, Head: r.DraftTakeoverHead, Since: r.DraftMovedAt, Online: r.DraftAuthorOnline}
	}
	return TakeoverClock{Started: r.NudgeCount > 0, Head: r.NudgeHead, Since: r.NudgeStart(), Online: r.NudgeOnline}
}
