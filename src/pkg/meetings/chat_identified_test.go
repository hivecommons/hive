package meetings

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestIdentifiedChatConsentAndDelivery(t *testing.T) {
	f, srv := newFakeQuorumServer(t)
	c := NewClient(srv.URL, "tok", nil)
	m := newTestManager(t, c, 0)
	ctx := context.Background()
	mt := Meeting{ID: "m1", NativeID: "q1", State: StateJoining}
	if err := m.opts.Store.Save(mt); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PostChatWithID(ctx, "missing", "hello"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing post: %v", err)
	}
	if err := m.ChatEdit(ctx, "missing", "msg1", "updated"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing edit: %v", err)
	}
	if _, err := m.PostChatWithID(ctx, mt.ID, "hello"); !errors.Is(err, ErrNotLive) {
		t.Fatalf("joining post: %v", err)
	}
	if err := m.ChatEdit(ctx, mt.ID, "msg1", "updated"); !errors.Is(err, ErrNotLive) {
		t.Fatalf("joining edit: %v", err)
	}
	mt.State = StateLive
	if err := m.opts.Store.Save(mt); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PostChatWithID(ctx, mt.ID, "hello"); !errors.Is(err, ErrConsentPending) {
		t.Fatalf("unconsented post: %v", err)
	}
	if err := m.ChatEdit(ctx, mt.ID, "msg1", "updated"); !errors.Is(err, ErrConsentPending) {
		t.Fatalf("unconsented edit: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("sent before consent: %v", f.calls)
	}
	now := time.Now()
	mt.ConsentPostedAt = &now
	if err := m.opts.Store.Save(mt); err != nil {
		t.Fatal(err)
	}
	f.results["chat.post"] = `{"ok":true,"message_id":"msg1"}`
	id, err := m.PostChatWithID(ctx, mt.ID, "hello")
	if err != nil || id != "msg1" {
		t.Fatalf("post = %q, %v", id, err)
	}
	if err := m.ChatEdit(ctx, mt.ID, id, "updated"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || f.calls[0] != "chat.post" || f.calls[1] != "chat.edit" || f.args[0]["meeting_id"] != "q1" || f.args[0]["text"] != "hello" || f.args[0]["confirm"] != false || f.args[1]["meeting_id"] != "q1" || f.args[1]["message_id"] != "msg1" || f.args[1]["text"] != "updated" {
		t.Fatalf("calls %v args %v", f.calls, f.args)
	}
	f.results["chat.post"] = `{"ok":true}`
	if id, err := m.PostChatWithID(ctx, mt.ID, "old quorum"); err != nil || id != "" {
		t.Fatalf("old quorum post = %q, %v", id, err)
	}
	f.results["chat.post"] = `{"ok":false,"error":{"code":"not_live","message":"not live"}}`
	if _, err := m.PostChatWithID(ctx, mt.ID, "failed"); !IsCode(err, CodeNotLive) {
		t.Fatalf("post error: %v", err)
	}
	f.results["chat.edit"] = `{"ok":false,"error":{"code":"not_live","message":"not live"}}`
	if err := m.ChatEdit(ctx, mt.ID, "msg1", "failed"); !IsCode(err, CodeNotLive) {
		t.Fatalf("edit error: %v", err)
	}
}

func TestIdentifiedChatFallback(t *testing.T) {
	q := newFakeQuorum()
	m := newTestManager(t, q, 0)
	now := time.Now()
	if err := m.opts.Store.Save(Meeting{ID: "m1", NativeID: "q1", State: StateLive, ConsentPostedAt: &now}); err != nil {
		t.Fatal(err)
	}
	id, err := m.PostChatWithID(context.Background(), "m1", "hello")
	if err != nil || id != "" || len(q.posts) != 1 || q.posts[0] != "hello" {
		t.Fatalf("fallback = %q, %v, %v", id, err, q.posts)
	}
	if err := m.ChatEdit(context.Background(), "m1", "msg1", "updated"); !errors.Is(err, ErrChatEditUnsupported) {
		t.Fatalf("edit = %v", err)
	}
}
