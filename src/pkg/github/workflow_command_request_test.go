package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var (
	verifyCmd  = WorkflowCommand{Text: "/verify", Kind: WorkflowCommandDispatch, words: []string{"verify"}}
	approveCmd = WorkflowCommand{Text: "/hive approve", Kind: WorkflowCommandReply, words: []string{"approve"}}
	changesCmd = WorkflowCommand{Text: "/hive request-changes", Kind: WorkflowCommandReply, words: []string{"request", "changes"}}
)

func TestClassifyWorkflowRequest(t *testing.T) {
	cmds := []WorkflowCommand{verifyCmd, approveCmd, changesCmd}
	cases := []struct {
		name    string
		body    string
		want    WorkflowRequestVerdict
		command string
	}{
		{"verify again", "/hive verify again", WorkflowRequestMatch, "/verify"},
		{"issue wording", "/hive @maintainer would like you to run the verification again", WorkflowRequestMatch, "/verify"},
		{"verifier", "/hive please re-run the verifier.", WorkflowRequestMatch, "/verify"},
		{"multi-word verb", "/hive could you request changes", WorkflowRequestMatch, "/hive request-changes"},
		{"ambiguous", "/hive verify and approve", WorkflowRequestAmbiguous, ""},
		{"plain feedback", "/hive please fix the typo in the intro", WorkflowRequestNone, ""},
		{"negated", "/hive don't verify this yet", WorkflowRequestNone, ""},
		{"long feedback mentioning a verb", "/hive the drafter should verify every claim in the second section against the cited sources again", WorkflowRequestNone, ""},
		{"literal model verb is not a request", "/hive approve please verify", WorkflowRequestNone, ""},
		{"not a /hive line", "please verify again", WorkflowRequestNone, ""},
		{"quoted", "> /hive verify again", WorkflowRequestNone, ""},
		{"no text", "/hive", WorkflowRequestNone, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, hits := ClassifyWorkflowRequest(tc.body, cmds)
			if got != tc.want {
				t.Fatalf("verdict = %v (%v); want %v", got, hits, tc.want)
			}
			if tc.command != "" && (len(hits) != 1 || hits[0].Text != tc.command) {
				t.Fatalf("hits = %v; want %s", hits, tc.command)
			}
		})
	}
	if got, _ := ClassifyWorkflowRequest("/hive verify again", nil); got != WorkflowRequestNone {
		t.Fatal("no commands must classify nothing")
	}
}

func commandRequestServer(t *testing.T) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/cncf/techdocs/collaborators/writer/permission", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"permission":"write","role_name":"write"}`))
	})
	mux.HandleFunc("/repos/cncf/techdocs/collaborators/reader/permission", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"permission":"read","role_name":"read"}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	c := newTestClient(t, server, "cncf", []string{"techdocs"})
	c.SetStageWorkflowFor(techdocsDispatchClient(t).stageWorkflowFor)
	return c
}

// A "verify again" request on a drafting PR never reaches the drafter: a
// writer's is handed to the verifier, anyone else's is answered with the
// exact command, and ordinary feedback still goes to the agent.
func TestSplitWorkflowCommandRequests(t *testing.T) {
	c := commandRequestServer(t)
	labels := []string{"Docs analysis", "phase/assessment"}
	item := func(id, author, body string) FeedbackItem {
		return FeedbackItem{ID: "conversation:" + id, Kind: PRCommentConversation, Author: author, Body: body}
	}
	items := []FeedbackItem{
		item("1", "writer", "/hive would like you to run the verification again"),
		item("2", "reader", "/hive verify again"),
		item("3", "writer", "/hive please fix the typo in the intro"),
		{ID: "inline:4", Kind: PRCommentInline, Author: "writer", Body: "/hive verify again"},
	}
	kept, reqs, err := c.splitWorkflowCommandRequests(context.Background(), "cncf/techdocs", 458, true, labels, items)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 || kept[0].ID != "conversation:3" || kept[1].ID != "inline:4" {
		t.Fatalf("kept = %+v; want the typo request and the inline comment", kept)
	}
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v", reqs)
	}
	if !reqs[0].Dispatched || reqs[0].HintReply() != "" {
		t.Fatalf("writer request = %+v; want dispatched, no reply", reqs[0])
	}
	hint := reqs[1].HintReply()
	if reqs[1].Dispatched || !strings.Contains(hint, "`/verify`") || !strings.Contains(hint, FeedbackHandledMarker([]string{"conversation:2"})) {
		t.Fatalf("reader request = %+v hint %q; want the exact command and the handled marker", reqs[1], hint)
	}

	// Past the verifier's state the command is no longer offered: the same
	// words are ordinary feedback.
	kept, reqs, err = c.splitWorkflowCommandRequests(context.Background(), "cncf/techdocs", 458, true, []string{"Docs analysis", "verified"}, items[:1])
	if err != nil || len(kept) != 1 || len(reqs) != 0 {
		t.Fatalf("verified state: kept %v reqs %v err %v", kept, reqs, err)
	}
	// An unbound repository costs nothing and changes nothing.
	kept, reqs, err = c.splitWorkflowCommandRequests(context.Background(), "other/repo", 1, true, labels, items)
	if err != nil || len(kept) != len(items) || len(reqs) != 0 {
		t.Fatalf("unbound: kept %d reqs %v err %v", len(kept), reqs, err)
	}
}

func TestWorkflowCommandRequestAmbiguousHint(t *testing.T) {
	r := WorkflowCommandRequest{Item: FeedbackItem{ID: "conversation:9", Author: "writer"}, Verdict: WorkflowRequestAmbiguous,
		Commands: []WorkflowCommand{verifyCmd, approveCmd}}
	hint := r.HintReply()
	for _, want := range []string{"`/verify`", "`/hive approve`", "more than one"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint %q missing %q", hint, want)
		}
	}
}

// The dispatch pass takes a writer's plain-words request as the /verify
// reply, and passes over a reader's.
func TestLatestDispatchReplyForPlainWords(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	type wireComment struct {
		ID        int64     `json:"id"`
		Body      string    `json:"body"`
		User      wireUser  `json:"user"`
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	comments := []wireComment{
		{ID: 1, Body: "/hive run the verification again", User: wireUser{Login: "writer"}, CreatedAt: created, UpdatedAt: created},
		{ID: 2, Body: "/hive verify again", User: wireUser{Login: "reader"}, CreatedAt: created.Add(time.Minute), UpdatedAt: created.Add(time.Minute)},
		{ID: 3, Body: "/hive please fix the typo", User: wireUser{Login: "writer"}, CreatedAt: created.Add(2 * time.Minute), UpdatedAt: created.Add(2 * time.Minute)},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/cncf/techdocs/issues/458/comments", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(comments)
	})
	mux.HandleFunc("/repos/cncf/techdocs/collaborators/writer/permission", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"permission":"write","role_name":"write"}`))
	})
	mux.HandleFunc("/repos/cncf/techdocs/collaborators/reader/permission", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"permission":"read","role_name":"read"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "cncf", []string{"techdocs"})
	got, ok, err := c.LatestDispatchReplyFor(context.Background(), "cncf/techdocs", 458, "/verify", []WorkflowCommand{verifyCmd})
	if err != nil || !ok || got.CommentID != 1 {
		t.Fatalf("reply = %+v %v %v; want the writer's comment 1", got, ok, err)
	}
	if _, ok, _ := c.LatestDispatchReply(context.Background(), "cncf/techdocs", 458, "/verify"); ok {
		t.Fatal("plain words must not match without the state's commands")
	}
}
