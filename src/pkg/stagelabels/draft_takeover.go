package stagelabels

import "time"

// A draft has no stage and so no stage record. A contributor's draft gets one
// only when the takeover clock runs out on it: the adoption engine works from
// a record (hivecommons/hive#27329).

// StartDraftTakeover records that the takeover clock ran out on the draft's
// head, which last moved at movedAt. The head is recorded as asked for since
// then, so the adoption clock every other pull request has reads it as due;
// no nudge is posted for it. A head already started keeps its times: the
// hive's own writes to the pull request must not restart the clock.
func (s *Store) StartDraftTakeover(key, head string, online bool, movedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.DraftTakeoverHead == head {
		return
	}
	r.DraftTakeoverHead = head
	r.NudgeHead, r.NudgeCount, r.NudgeOnline = head, 1, online
	r.FirstNudgeAt, r.LastNudgeAt = movedAt, movedAt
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
