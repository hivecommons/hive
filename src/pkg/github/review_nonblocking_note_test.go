package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#29138: a review whose every requested change is a low or
// info finding on a PR the hive did not author is recorded as approve, so the
// posted review says plainly that the request does not block the merge —
// without that sentence a maintainer cannot tell whether approving is fine,
// and the incident's maintainer handed the hive the change as `/hive note`
// work instead of approving.

// nonBlockingNoteReport is a valid one-perspective report whose findings are
// all severity/scope, verdict changes_requested.
func nonBlockingNoteReport(t *testing.T, severity, reviewScope string) string {
	t.Helper()
	report := map[string]any{
		"lane":        "review-swarm",
		"kind":        "review",
		"perspective": "docs-currency",
		"verdict":     "changes_requested",
		"repo":        "o/r",
		"number":      5,
		"head_sha":    "abc",
		"summary":     "judged",
		"findings": []map[string]any{
			{"title": "changelog entry", "severity": severity, "summary": "add a changelog fragment", "review_scope": reviewScope},
		},
		"prs_opened":  []any{},
		"beads_filed": []any{},
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if _, err := review.ValidateReport(raw); err != nil {
		t.Fatalf("fixture report invalid: %v", err)
	}
	return string(raw)
}

// nonBlockingNoteServer serves the review post (capturing the body) and the
// PR read of the note's authorship check; prAuthor is the PR author's login.
func nonBlockingNoteServer(t *testing.T, prAuthor string, posted *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews"):
			var body struct {
				Body string `json:"body"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			*posted = body.Body
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"state":"COMMENTED"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/5"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":5,"state":"open","user":{"login":"`+prAuthor+`"},"labels":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestReviewRequestWatcher_NonBlockingChangeRequestNote(t *testing.T) {
	cases := []struct {
		name         string
		severity     string
		scope        string
		prAuthor     string
		wantNote     bool
		hiveBotLogin bool
	}{
		{
			// The incident's shape: a low in-scope request on a
			// contributor's PR.
			name: "low in-scope finding on a contributor PR", severity: "low", scope: "in-scope", prAuthor: "hanthor", wantNote: true,
		},
		{
			name: "low in-scope finding on the hive's own PR", severity: "low", scope: "in-scope", prAuthor: "hive[bot]", hiveBotLogin: true,
		},
		{
			name: "medium finding blocks", severity: "medium", scope: "in-scope", prAuthor: "hanthor",
		},
		{
			name: "out-of-scope finding is not a request on this PR", severity: "low", scope: "out-of-scope", prAuthor: "hanthor",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var posted string
			srv := nonBlockingNoteServer(t, tc.prAuthor, &posted)
			defer srv.Close()
			c := reviewTestClient(t, srv.URL)
			if tc.hiveBotLogin {
				c.SetAppBotLogin("hive[bot]")
			}
			dir := withReviewDir(t)

			if _, err := WriteReviewRequest(dir, ReviewRequest{
				Repo: "o/r", Number: 5, Event: "comment", Agent: "reviewer",
				Body:   "**docs-currency** — add a changelog fragment",
				Report: nonBlockingNoteReport(t, tc.severity, tc.scope),
			}); err != nil {
				t.Fatal(err)
			}
			c.ProcessReviewRequestsOnce(context.Background())

			if posted == "" {
				t.Fatal("no review posted")
			}
			if got := strings.Contains(posted, nonBlockingChangeRequestNoteLead); got != tc.wantNote {
				t.Fatalf("note present = %v, want %v; body:\n%s", got, tc.wantNote, posted)
			}
			if tc.wantNote && !strings.Contains(posted, "nothing requested here blocks the merge") {
				t.Fatalf("note does not say the request does not block:\n%s", posted)
			}
		})
	}
}

// The note is not appended twice when the same body is built again, and a
// request-changes review never carries it.
func TestAppendNonBlockingChangeRequestNoteIdempotent(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	body := "review text\n\n" + nonBlockingChangeRequestNote
	if got := c.appendNonBlockingChangeRequestNote(context.Background(), ReviewRequest{Repo: "o/r", Number: 5}, body, "COMMENT"); got != body {
		t.Fatalf("note appended twice:\n%s", got)
	}
	if got := c.appendNonBlockingChangeRequestNote(context.Background(), ReviewRequest{Repo: "o/r", Number: 5}, "review text", "REQUEST_CHANGES"); got != "review text" {
		t.Fatalf("note appended to a request-changes review:\n%s", got)
	}
	// A decision question asks a person; the note would answer it.
	question := "Should we merge ahead of #12?\n<!-- hive-decision-question: merge ahead of #12? -->"
	if got := c.appendNonBlockingChangeRequestNote(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Body: question, Report: nonBlockingNoteReport(t, "low", "in-scope")}, "review text", "COMMENT"); got != "review text" {
		t.Fatalf("note appended to a decision question:\n%s", got)
	}
}
