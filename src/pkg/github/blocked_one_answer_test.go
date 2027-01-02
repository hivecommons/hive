package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29179, "Done when": the row, the filter and the dispatcher
// give the same answer, in one shared test. Every reader asks blockedNow, so
// each case below is put to all of them at once:
//
//   - the row the listing (fetchIssues) and a webhook's patch
//     (webhook_item_patch) publish: blockedRow, whose labels are also the
//     cached labels the dashboard's admission skip-label gate reads;
//   - the stage the row derives (IssueStageFor), which is what the board's
//     row shows and what its blocked filter lists (#29191);
//   - the claim gate (IssueClaimBlockReason) and the dispatcher's start gate
//     (IssueDispatchBlockReason), which read the issue from GitHub again.
//
// A case is blocked for all of them or for none.
func TestBlockedIsOneAnswerForRowStageAndDispatch(t *testing.T) {
	const self = "/repos/o/r/issues/1"
	on := func(ref string) string { return "<!-- hive:blocked-on " + ref + " -->" }
	for _, tc := range []struct {
		name    string
		comment string
		// parent is the issue's own parent_issue_url, "" for none.
		parent string
		// native is the listing's count of open "blocked by" links, -1 when
		// the payload carried none (the claim gate always asks with -1).
		native int
		// comments502 makes the issue's comments unreadable.
		comments502 bool
		// answers are GitHub's, by path; any other path is a 404.
		answers map[string]string
		// blocked is the one answer; reason is the row's when blocked.
		blocked bool
		reason  string
	}{
		{name: "a named open issue blocks", comment: on("issue=o/r#5"), native: -1,
			answers: map[string]string{"/repos/o/r/issues/5": `{"number":5,"state":"open"}`},
			blocked: true, reason: "blocked on issue o/r#5"},
		{name: "a named open pull request blocks", comment: on("pr=o/r#6"), native: -1,
			answers: map[string]string{"/repos/o/r/pulls/6": `{"number":6,"state":"open"}`},
			blocked: true, reason: "blocked on o/r#6"},
		{name: "closing the named item frees it with no write in between", comment: on("issue=o/r#5"), native: -1,
			answers: map[string]string{"/repos/o/r/issues/5": `{"number":5,"state":"closed"}`, "/repos/o/r/issues/5/comments": `[]`, "/repos/o/r/issues/5/timeline": `[]`}},
		{name: "a merged pull request frees it", comment: on("pr=o/r#6"), native: -1,
			answers: map[string]string{"/repos/o/r/pulls/6": `{"number":6,"state":"closed","merged":true}`}},
		{name: "a named item that does not exist blocks nothing", comment: on("issue=o/r#5"), native: -1},
		{name: "its own parent blocks nothing", comment: on("issue=o/r#5"), parent: "https://api.github.com/repos/o/r/issues/5", native: -1,
			answers: map[string]string{"/repos/o/r/issues/5": `{"number":5,"state":"open"}`}},
		{name: "its own child blocks nothing", comment: on("issue=o/r#5"), native: -1,
			answers: map[string]string{"/repos/o/r/issues/5": `{"number":5,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/1"}`}},
		{name: "the label with nothing behind it blocks nothing", native: -1},
		{name: "an open \"blocked by\" link blocks", native: 1,
			answers: map[string]string{
				self + "/dependencies/blocked_by": `[{"number":5,"state":"open","repository_url":"https://api.github.com/repos/o/r"}]`,
				"/repos/o/r/issues/5":             `{"number":5,"state":"open"}`},
			blocked: true, reason: "blocked on issue o/r#5"},
		{name: "a closed \"blocked by\" link blocks nothing", native: -1,
			answers: map[string]string{self + "/dependencies/blocked_by": `[{"number":5,"state":"closed","repository_url":"https://api.github.com/repos/o/r"}]`}},
		{name: "what cannot be read still blocks", comments502: true, native: -1, blocked: true, reason: "blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issueJSON := map[string]any{"number": 1, "state": "open", "body": "", "labels": []map[string]any{{"name": BlockedLabel}}}
			if tc.parent != "" {
				issueJSON["parent_issue_url"] = tc.parent
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				path := strings.TrimPrefix(r.URL.Path, "/api/v3")
				switch {
				case path == self+"/comments" && tc.comments502:
					w.WriteHeader(http.StatusBadGateway)
					return
				case path == self+"/comments":
					out := []map[string]any{}
					if tc.comment != "" {
						out = append(out, map[string]any{"id": 1, "body": tc.comment})
					}
					_ = json.NewEncoder(w).Encode(out)
					return
				case path == self:
					_ = json.NewEncoder(w).Encode(issueJSON)
					return
				}
				if a, ok := tc.answers[path]; ok {
					_, _ = io.WriteString(w, a)
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{}`)
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			ctx := context.Background()
			issue := &gh.Issue{Number: gh.Ptr(1), State: gh.Ptr("open"), Body: gh.Ptr("")}
			if tc.parent != "" {
				raw, _ := json.Marshal(issueJSON)
				if err := json.Unmarshal(raw, issue); err != nil {
					t.Fatal(err)
				}
			}

			// The row, and the labels everything reading the row sees.
			row, labels := c.blockedRow(ctx, "o/r", issue, []string{BlockedLabel}, tc.native, nil)
			if got := row != nil; got != tc.blocked {
				t.Fatalf("row blocked = %v, want %v", got, tc.blocked)
			}
			if got := hasBlockedLabel(labels); got != tc.blocked {
				t.Fatalf("row labels %v carry blocked = %v, want %v: admission's skip-label gate would disagree", labels, got, tc.blocked)
			}

			// The stage the board shows, and its blocked filter lists.
			in := IssueStageInput{Repo: "o/r", Number: 1, Labels: labels}
			if row != nil {
				if row.Reason != tc.reason {
					t.Fatalf("row reason = %q, want %q", row.Reason, tc.reason)
				}
				in.Bucket, in.Reason = row.Bucket, row.Reason
			}
			stage, _, reason := IssueStageFor(in, nil)
			if got := stage == stagelabels.Excluded && IsBlockedIssueReason(reason); got != tc.blocked {
				t.Fatalf("stage = %s (%q): blocked = %v, want %v", stage.Label(), reason, got, tc.blocked)
			}
			if tc.blocked && reason != tc.reason {
				t.Fatalf("stage reason = %q, want the row's %q", reason, tc.reason)
			}

			// The claim gate and the dispatcher, from a fresh read.
			for gate, ask := range map[string]func(context.Context, string, int) (string, error){
				"claim":    c.IssueClaimBlockReason,
				"dispatch": c.IssueDispatchBlockReason,
			} {
				refusal, err := ask(ctx, "o/r", 1)
				if err != nil {
					t.Fatalf("%s gate: %v", gate, err)
				}
				if got := strings.HasPrefix(refusal, ClaimBlockReasonBlockedPrefix); got != tc.blocked {
					t.Fatalf("%s gate refusal = %q: blocked = %v, want %v", gate, refusal, got, tc.blocked)
				}
				if !tc.blocked && refusal != "" {
					t.Fatalf("%s gate refusal = %q, want none: nothing holds the issue", gate, refusal)
				}
			}
		})
	}
}
