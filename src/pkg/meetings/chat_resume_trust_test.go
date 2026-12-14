package meetings

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// editingQuorum is a fakeQuorum that reports chat message ids, edits chat
// lines and plays the listening tone.
type editingQuorum struct {
	*fakeQuorum
	edits []string
	tones []string
}

func (q *editingQuorum) ChatPostWithID(ctx context.Context, nativeID, text string) (string, error) {
	return "msg-1", q.ChatPost(ctx, nativeID, text)
}

func (q *editingQuorum) ChatEdit(_ context.Context, _, messageID, text string) error {
	q.edits = append(q.edits, messageID+"|"+text)
	return nil
}

func (q *editingQuorum) SayTone(_ context.Context, nativeID string) error {
	q.tones = append(q.tones, nativeID)
	return nil
}

// savedMeeting stores a record directly, with no event follower.
func savedMeeting(t *testing.T, m *Manager, mt Meeting) Meeting {
	t.Helper()
	mt.ID = newMeetingID()
	if err := m.opts.Store.Save(mt); err != nil {
		t.Fatal(err)
	}
	return mt
}

func TestChatEditAndToneRequireLiveRecordedMeeting(t *testing.T) {
	q := &editingQuorum{fakeQuorum: newFakeQuorum()}
	m := newTestManager(t, q, 0)
	ctx := context.Background()
	now := time.Now()
	joining := savedMeeting(t, m, Meeting{State: StateJoining, NativeID: "q1"})
	pending := savedMeeting(t, m, Meeting{State: StateLive, NativeID: "q1"})
	live := savedMeeting(t, m, Meeting{State: StateLive, NativeID: "q1", ConsentPostedAt: &now})

	calls := map[string]func(id string) error{
		"PostChatWithID": func(id string) error { _, err := m.PostChatWithID(ctx, id, "Looking."); return err },
		"ChatEdit":       func(id string) error { return m.ChatEdit(ctx, id, "msg-1", "Done.") },
		"Tone":           func(id string) error { return m.Tone(ctx, id) },
	}
	for name, call := range calls {
		if err := call("mtg-000000000000"); err == nil {
			t.Errorf("%s on an unknown meeting succeeded", name)
		}
		if err := call(joining.ID); !errors.Is(err, ErrNotLive) {
			t.Errorf("%s before live = %v", name, err)
		}
		if err := call(pending.ID); !errors.Is(err, ErrConsentPending) {
			t.Errorf("%s before consent = %v", name, err)
		}
	}

	if id, err := m.PostChatWithID(ctx, live.ID, "Looking."); err != nil || id != "msg-1" {
		t.Fatalf("PostChatWithID = %q, %v", id, err)
	}
	if err := m.ChatEdit(ctx, live.ID, "msg-1", "Done."); err != nil {
		t.Fatal(err)
	}
	if err := m.Tone(ctx, live.ID); err != nil {
		t.Fatal(err)
	}
	if len(q.edits) != 1 || q.edits[0] != "msg-1|Done." || len(q.tones) != 1 || q.tones[0] != "q1" {
		t.Fatalf("edits %q tones %q", q.edits, q.tones)
	}

	// A Quorum without ids, edits or tones still posts the line.
	plain := q.fakeQuorum
	m.opts.Quorum = plain
	if id, err := m.PostChatWithID(ctx, live.ID, "static"); err != nil || id != "" {
		t.Fatalf("PostChatWithID without ids = %q, %v", id, err)
	}
	if err := m.ChatEdit(ctx, live.ID, "msg-1", "x"); !errors.Is(err, ErrChatEditUnsupported) {
		t.Fatalf("ChatEdit unsupported = %v", err)
	}
	if err := m.Tone(ctx, live.ID); err != nil {
		t.Fatalf("Tone without say.tone = %v", err)
	}
	if posts, _ := plain.snapshot(); len(posts) != 2 || posts[1] != "static" {
		t.Fatalf("posts %q", posts)
	}
}

func TestClientChatEditAndTone(t *testing.T) {
	f, srv := newFakeQuorumServer(t)
	c := NewClient(srv.URL, "tok", nil)
	ctx := context.Background()
	f.results["chat.post"] = `{"ok":true,"message_id":"m7"}`
	if id, err := c.ChatPostWithID(ctx, "q1", "Looking."); err != nil || id != "m7" {
		t.Fatalf("ChatPostWithID = %q, %v", id, err)
	}
	if err := c.ChatEdit(ctx, "q1", "m7", "Done."); err != nil {
		t.Fatal(err)
	}
	if err := c.SayTone(ctx, "q1"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	edit := f.args[1]
	f.mu.Unlock()
	if edit["message_id"] != "m7" || edit["text"] != "Done." {
		t.Fatalf("chat.edit args %+v", edit)
	}
	f.results["chat.post"] = `{"ok":false,"error":{"code":"not_live","message":"no"}}`
	if _, err := c.ChatPostWithID(ctx, "q1", "x"); !IsCode(err, CodeNotLive) {
		t.Fatalf("ChatPostWithID failure = %v", err)
	}
}

func TestRejoinBounds(t *testing.T) {
	q := newFakeQuorum()
	m := resumeManager(t, q, 2)
	ctx := context.Background()
	joins := func() int {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.joins)
	}
	lost := func() Meeting {
		return savedMeeting(t, m, Meeting{State: StateLive, NativeID: "q1", URL: "https://meet.google.com/abc-defg-hij"})
	}

	if _, ok := m.rejoin(ctx, "mtg-000000000000"); ok {
		t.Fatal("an unknown meeting cannot be rejoined")
	}
	ended := savedMeeting(t, m, Meeting{State: StateEnded, URL: "https://meet.google.com/x"})
	if _, ok := m.rejoin(ctx, ended.ID); ok {
		t.Fatal("an ended meeting is not rejoined")
	}
	anon := savedMeeting(t, m, Meeting{State: StateLive, NativeID: "q1"})
	m.rejoin(ctx, anon.ID)
	if got, _ := m.Get(anon.ID); got.State != StateFailed || got.Resumable {
		t.Fatalf("no identity: %+v", got)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	m.rejoin(canceled, lost().ID)
	if n := joins(); n != 0 {
		t.Fatalf("joins before any bounded attempt = %d", n)
	}

	q.joinErr = &ToolError{Code: CodeBlocked}
	if got, ok := m.rejoin(ctx, lost().ID); ok || !got.Resumable || joins() != 1 {
		t.Fatalf("a blocked rejoin stops at once: %+v joins=%d", got, joins())
	}
	q.joinErr = errors.New("down")
	if _, ok := m.rejoin(ctx, lost().ID); ok || joins() != 3 {
		t.Fatalf("a failing rejoin is tried twice: joins=%d", joins())
	}

	// A failed notice does not undo the rejoin, and an unknown state is
	// recorded as joining.
	q.joinErr, q.chatErr = nil, errors.New("chat down")
	q.joinRes = JoinResult{MeetingID: "q2", State: "weird"}
	now := time.Now()
	mt := savedMeeting(t, m, Meeting{State: StateFailed, Resumable: true, URL: "https://meet.google.com/x", ConsentPostedAt: &now, LastSeq: 9})
	got, ok := m.rejoin(ctx, mt.ID)
	if !ok || got.NativeID != "q2" || got.State != StateJoining || got.LastSeq != 0 || got.LiveAt == nil {
		t.Fatalf("resumed %+v ok=%v", got, ok)
	}

	// Marking an ended or unknown meeting lost changes nothing.
	m.markLost(ended.ID, true, nil)
	m.markLost("mtg-000000000000", true, nil)
	if cur, _ := m.Get(ended.ID); cur.State != StateEnded || cur.Resumable {
		t.Fatalf("ended meeting changed: %+v", cur)
	}
}

func TestResumeRejoinsResumableMeeting(t *testing.T) {
	q := newFakeQuorum()
	q.joinRes = JoinResult{MeetingID: "q2", State: StateLive}
	m := resumeManager(t, q, 0)
	mt := savedMeeting(t, m, Meeting{State: StateFailed, Resumable: true, URL: "https://meet.google.com/x"})
	if n := m.Resume(); n != 1 {
		t.Fatalf("Resume = %d", n)
	}
	eventually(t, "the resumable meeting rejoined", func() bool {
		cur, err := m.Get(mt.ID)
		return err == nil && cur.NativeID == "q2" && cur.State == StateLive && !cur.Resumable
	})
}

func TestTrustRemoveAndUnreadableList(t *testing.T) {
	m := newTestManager(t, newFakeQuorum(), 0)
	if list, err := m.TrustedRequesters(); err != nil || list != nil {
		t.Fatalf("no trust store: %v, %v", list, err)
	}
	if found, err := m.Untrust(PlatformDiscord, ownerDiscordID); err != nil || found {
		t.Fatalf("Untrust without a store = %v, %v", found, err)
	}
	tr := NewTrustStore(t.TempDir())
	m.opts.Trust = tr
	if _, err := tr.Add(Trusted{Platform: PlatformDiscord, ID: ownerDiscordID}); err != nil {
		t.Fatal(err)
	}
	if list, err := m.TrustedRequesters(); err != nil || len(list) != 1 {
		t.Fatalf("TrustedRequesters = %v, %v", list, err)
	}
	if found, err := m.Untrust(PlatformDiscord, otherDiscordID); err != nil || found {
		t.Fatalf("Untrust of an unlisted id = %v, %v", found, err)
	}
	if found, err := m.Untrust(PlatformDiscord, ownerDiscordID); err != nil || !found {
		t.Fatalf("Untrust = %v, %v", found, err)
	}
	if tr.IsTrusted(PlatformDiscord, ownerDiscordID) {
		t.Fatal("removed id is still trusted")
	}

	if err := os.WriteFile(tr.path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TrustedRequesters(); err == nil {
		t.Fatal("a corrupt list must be reported")
	}
	if _, err := m.Untrust(PlatformDiscord, ownerDiscordID); err == nil {
		t.Fatal("Untrust on a corrupt list must fail")
	}
	if _, err := tr.Add(Trusted{Platform: PlatformDiscord, ID: ownerDiscordID}); err == nil {
		t.Fatal("Add on a corrupt list must fail")
	}
	if tr.IsTrusted(PlatformDiscord, ownerDiscordID) {
		t.Fatal("a corrupt list trusts nobody")
	}
}
