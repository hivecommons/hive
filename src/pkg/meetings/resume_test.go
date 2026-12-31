package meetings

import (
	"context"
	"errors"
	"testing"
	"time"
)

// loseStream ends the fake Quorum's current event stream, the way a quorum
// restart does.
func loseStream(q *fakeQuorum, nativeID string) {
	q.mu.Lock()
	ch := q.streams[nativeID]
	q.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func resumeManager(t *testing.T, q Quorum, attempts int) *Manager {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(Options{
		Store: st, Quorum: q, BotName: "hive (notes)", ConsentText: testConsent,
		ReconnectMin: time.Millisecond, ReconnectMax: 5 * time.Millisecond,
		ResumeAttempts: attempts, ResumeBackoff: time.Millisecond, CallTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

// A quorum restart that loses the meeting rejoins the same platform meeting
// and keeps the record live, instead of ending it as quorum_lost_meeting.
func TestQuorumLostMeetingIsRejoined(t *testing.T) {
	q := newFakeQuorum()
	m := resumeManager(t, q, 2)
	mt, err := m.Join(context.Background(), JoinRequest{URL: "https://meet.google.com/abc-defg-hij"})
	if err != nil {
		t.Fatal(err)
	}
	// The consent notice was delivered before the restart, so the rejoin
	// may post the one-line "I'm back" notice.
	now := time.Now()
	if _, err := m.update(mt.ID, nil, func(cur *Meeting) { cur.ConsentPostedAt = &now }); err != nil {
		t.Fatal(err)
	}
	q.mu.Lock()
	q.gone["q1"] = true
	q.joinRes = JoinResult{MeetingID: "q2", Platform: PlatformGoogleMeet, State: StateLive}
	q.mu.Unlock()
	loseStream(q, "q1")
	eventually(t, "the meeting rejoined", func() bool {
		cur, err := m.Get(mt.ID)
		return err == nil && cur.NativeID == "q2" && cur.StreamResumed == 1 && cur.State == StateLive
	})
	cur, _ := m.Get(mt.ID)
	if cur.Resumable || cur.StateReason == ReasonQuorumLost {
		t.Fatalf("a resumed meeting is not failed: %+v", cur)
	}
	q.mu.Lock()
	joins := len(q.joins)
	q.mu.Unlock()
	if joins != 2 {
		t.Fatalf("joins = %d, want the original and the rejoin", joins)
	}
	// The record is written before the room is told: rejoin records the new
	// native id first and posts the notice after, on the same goroutine, so
	// the poll above can observe the resumed record while the post is still
	// in flight. Poll for the line instead of reading the posts once.
	eventually(t, "the room is told hive is back", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.posts) > 0 && q.posts[len(q.posts)-1] == ResumedText
	})
}

// When the rejoin fails, the meeting is failed with the clear reason and
// marked resumable, so the panel can offer it.
func TestQuorumLostMeetingFailingRejoinIsResumable(t *testing.T) {
	q := newFakeQuorum()
	m := resumeManager(t, q, 1)
	mt, err := m.Join(context.Background(), JoinRequest{URL: "https://meet.google.com/abc-defg-hij"})
	if err != nil {
		t.Fatal(err)
	}
	q.mu.Lock()
	q.gone["q1"] = true
	q.joinErr = errors.New("platform refused the rejoin")
	q.mu.Unlock()
	loseStream(q, "q1")
	eventually(t, "the meeting marked lost", func() bool {
		cur, err := m.Get(mt.ID)
		return err == nil && cur.State == StateFailed && cur.StateReason == ReasonQuorumLost
	})
	cur, _ := m.Get(mt.ID)
	if !cur.Resumable || cur.StreamLost != 1 {
		t.Fatalf("a lost meeting with a platform identity is resumable: %+v", cur)
	}
}

// A meeting with no platform identity (nothing to rejoin) is failed without
// a rejoin attempt and without being advertised as resumable.
func TestQuorumLostWithNoIdentityIsNotResumable(t *testing.T) {
	if resumable(Meeting{Platform: PlatformDiscord}) {
		t.Fatal("a Discord meeting needs guild and channel to rejoin")
	}
	if resumable(Meeting{Platform: PlatformGoogleMeet}) {
		t.Fatal("a Meet meeting needs a URL to rejoin")
	}
	if !resumable(Meeting{Platform: PlatformDiscord, GuildID: "g", ChannelID: "c"}) {
		t.Fatal("guild and channel identify a Discord meeting")
	}
}
