package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// closeReasonServer wraps issueCloseRequestServer and records, in order, the
// comments posted on item 12 and the close itself.
type closeReasonServer struct {
	stub     *issueCloseRequestServer
	mu       sync.Mutex
	comments []string
	order    []string
}

func (s *closeReasonServer) handler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/12/comments":
		var c struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&c)
		s.mu.Lock()
		s.comments = append(s.comments, c.Body)
		s.order = append(s.order, "comment")
		s.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "body": c.Body})
		return
	case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/12":
		s.mu.Lock()
		s.order = append(s.order, "close")
		s.mu.Unlock()
	}
	s.stub.handler(w, r)
}

// hivecommons/hive#25711: an agent's close request on an issue the
// reporter-confirmation gate does not cover carries the agent's reason. The
// reason is posted on the issue before it closes.
func TestIssueRequestWatcher_CloseReasonPostedOnUngatedIssue(t *testing.T) {
	s := &closeReasonServer{stub: &issueCloseRequestServer{payload: issueCloseRequestPayload(nil, false)}}
	srv := httptest.NewServer(http.HandlerFunc(s.handler))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner", StateReason: "not_planned", OverrideReason: "Nothing left to fix: the change this came from was closed."})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if res := readIssueCloseRequestResult(t, reqPath); !res.OK {
		t.Fatalf("result = %+v, want ok", res)
	}
	if got := s.stub.closes.Load(); got != 1 {
		t.Fatalf("closes = %d, want 1", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.comments) != 1 || !strings.Contains(s.comments[0], "Nothing left to fix: the change this came from was closed.") {
		t.Fatalf("close reason not posted on the issue: comments = %q", s.comments)
	}
	if len(s.order) < 2 || s.order[0] != "comment" || s.order[1] != "close" {
		t.Fatalf("order = %v, want the comment before the close", s.order)
	}
}

// A close request without a reason posts nothing, as before.
func TestIssueRequestWatcher_CloseWithoutReasonPostsNothing(t *testing.T) {
	s := &closeReasonServer{stub: &issueCloseRequestServer{payload: issueCloseRequestPayload(nil, false)}}
	srv := httptest.NewServer(http.HandlerFunc(s.handler))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if res := readIssueCloseRequestResult(t, reqPath); !res.OK {
		t.Fatalf("result = %+v, want ok", res)
	}
	if got := s.stub.closes.Load(); got != 1 {
		t.Fatalf("closes = %d, want 1", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.comments) != 0 {
		t.Fatalf("comments = %q, want none without a reason", s.comments)
	}
}
