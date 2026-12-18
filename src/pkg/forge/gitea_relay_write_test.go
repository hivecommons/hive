package forge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The relay write seams of gitea_relay_write.go
// (hivecommons/hive#22074), against a fake Forgejo API: close, edit, review
// and review-thread reply, each checked for the wire shape Gitea expects.

// fakeForgejoRelayWrites is a fake Forgejo API that records every request
// body by "METHOD path".
type fakeForgejoRelayWrites struct {
	mu        sync.Mutex
	bodies    map[string][]string
	replyFail bool
}

func newFakeForgejoRelayWrites() *fakeForgejoRelayWrites {
	return &fakeForgejoRelayWrites{bodies: map[string][]string{}}
}

func (f *fakeForgejoRelayWrites) record(r *http.Request, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.bodies[key] = append(f.bodies[key], body)
}

func (f *fakeForgejoRelayWrites) lastBody(key string) string {
	calls := f.allBodies(key)
	if len(calls) == 0 {
		return ""
	}
	return calls[len(calls)-1]
}

func (f *fakeForgejoRelayWrites) allBodies(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies[key]...)
}

func (f *fakeForgejoRelayWrites) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token fj" {
			t.Errorf("%s %s: Authorization = %q", r.Method, r.URL.Path, got)
		}
		data, _ := io.ReadAll(r.Body)
		f.record(r, string(data))
		const repo = "/api/v1/repos/acme/widgets"
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == repo+"/issues/5":
			_, _ = w.Write([]byte(`{"number": 5, "state": "closed"}`))
		case r.Method == http.MethodPatch && r.URL.Path == repo+"/pulls/7":
			_, _ = w.Write([]byte(`{"number": 7, "title": "t", "body": "b"}`))
		case r.Method == http.MethodPost && r.URL.Path == repo+"/pulls/7/reviews":
			_, _ = w.Write([]byte(`{"id": 11}`))
		case r.Method == http.MethodPost && r.URL.Path == repo+"/pulls/7/comments/12/replies":
			if f.replyFail {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"comment is not a review comment"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id": 13}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newRelayWriteForge builds a Forgejo or Gitea adapter against fake's server.
func newRelayWriteForge(t *testing.T, kind Kind, fake *fakeForgejoRelayWrites) Forge {
	t.Helper()
	f, err := NewForge(kind, "fj", Options{BaseURL: fake.server(t).URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestGiteaRelayWriteCloseIssue(t *testing.T) {
	fake := newFakeForgejoRelayWrites()
	f := newRelayWriteForge(t, KindForgejo, fake)
	if err := f.(IssueCloser).CloseIssue(context.Background(), "widgets", 5); err != nil {
		t.Fatalf("CloseIssue: %v", err)
	}
	if got := fake.lastBody("PATCH /api/v1/repos/acme/widgets/issues/5"); !strings.Contains(got, `"closed"`) {
		t.Errorf("close body = %s, want state closed", got)
	}
	if err := f.(IssueCloser).CloseIssue(context.Background(), "widgets", 0); err == nil {
		t.Fatal("CloseIssue with no number: want an error")
	}
}

func TestGiteaRelayWriteEditChangeRequest(t *testing.T) {
	fake := newFakeForgejoRelayWrites()
	f := newRelayWriteForge(t, KindGitea, fake)
	title, body := "Refreshed", "Updated"
	if err := f.(ChangeRequestEditor).EditChangeRequest(context.Background(), "widgets", 7, &title, &body); err != nil {
		t.Fatalf("EditChangeRequest: %v", err)
	}
	if got := fake.lastBody("PATCH /api/v1/repos/acme/widgets/pulls/7"); !strings.Contains(got, "Refreshed") || !strings.Contains(got, "Updated") {
		t.Errorf("edit body = %s, want the title and body", got)
	}
	if err := f.(ChangeRequestEditor).EditChangeRequest(context.Background(), "widgets", 7, nil, nil); err != nil {
		t.Fatalf("EditChangeRequest with nothing to set: %v", err)
	}
	if err := f.(ChangeRequestEditor).EditChangeRequest(context.Background(), "widgets", 0, &title, nil); err == nil {
		t.Fatal("EditChangeRequest with no number: want an error")
	}
}

func TestGiteaRelayWritePostReview(t *testing.T) {
	fake := newFakeForgejoRelayWrites()
	f := newRelayWriteForge(t, KindGitea, fake)
	poster := f.(ReviewPoster)
	if err := poster.PostChangeRequestReview(context.Background(), "widgets", 7, ReviewEventApprove, "clean"); err != nil {
		t.Fatalf("PostChangeRequestReview: %v", err)
	}
	if err := poster.PostChangeRequestReview(context.Background(), "widgets", 7, ReviewEventRequestChanges, "fix it"); err != nil {
		t.Fatalf("PostChangeRequestReview: %v", err)
	}
	if err := poster.PostChangeRequestReview(context.Background(), "widgets", 7, ReviewEventComment, "note"); err != nil {
		t.Fatalf("PostChangeRequestReview: %v", err)
	}
	const key = "POST /api/v1/repos/acme/widgets/pulls/7/reviews"
	posted := fake.allBodies(key)
	if len(posted) != 3 {
		t.Fatalf("posted %d reviews, want the three valid ones", len(posted))
	}
	if got := posted[0]; !strings.Contains(got, `"APPROVED"`) || !strings.Contains(got, "clean") {
		t.Errorf("approve body = %s", got)
	}
	if got := posted[1]; !strings.Contains(got, `"REQUEST_CHANGES"`) {
		t.Errorf("request_changes body = %s", got)
	}
	if got := posted[2]; !strings.Contains(got, `"COMMENT"`) {
		t.Errorf("comment body = %s", got)
	}
	// A comment without a body, and an unknown event, are refused here
	// rather than sent to the forge.
	if err := poster.PostChangeRequestReview(context.Background(), "widgets", 7, ReviewEventComment, " "); err == nil {
		t.Fatal("comment with no body: want an error")
	}
	if err := poster.PostChangeRequestReview(context.Background(), "widgets", 7, ReviewEvent("pending"), "b"); err == nil {
		t.Fatal("unknown event: want an error")
	}
	if got := len(fake.allBodies(key)); got != 3 {
		t.Errorf("posted %d reviews, want only the three valid ones", got)
	}
}

func TestGiteaRelayWriteReplyToReviewComment(t *testing.T) {
	fake := newFakeForgejoRelayWrites()
	f := newRelayWriteForge(t, KindForgejo, fake)
	poster := f.(ReviewPoster)
	if err := poster.ReplyToChangeRequestReviewComment(context.Background(), "widgets", 7, 12, "addressed"); err != nil {
		t.Fatalf("ReplyToChangeRequestReviewComment: %v", err)
	}
	if got := fake.lastBody("POST /api/v1/repos/acme/widgets/pulls/7/comments/12/replies"); !strings.Contains(got, "addressed") {
		t.Errorf("reply body = %s", got)
	}
	if err := poster.ReplyToChangeRequestReviewComment(context.Background(), "widgets", 7, 0, "b"); err == nil {
		t.Fatal("reply with no comment id: want an error")
	}
	if err := poster.ReplyToChangeRequestReviewComment(context.Background(), "widgets", 7, 12, " "); err == nil {
		t.Fatal("reply with no body: want an error")
	}
	// A comment that is not a review comment of this pull request is the
	// forge's own binding refusal.
	fake.replyFail = true
	if err := poster.ReplyToChangeRequestReviewComment(context.Background(), "widgets", 7, 12, "again"); err == nil {
		t.Fatal("reply to a non-review comment: want the forge's refusal")
	}
}
