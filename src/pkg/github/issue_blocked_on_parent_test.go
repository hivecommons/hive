package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// parentBlockForge serves o/parent#10, blocked at 12:00 on the open issue #1,
// and the timeline of #1. Issue #2 is another open issue, closed when second
// carries its extra JSON fields.
type parentBlockForge struct {
	mu       sync.Mutex
	child    string // issue #10's extra JSON fields
	marker   string // the blocked-on comment on #10
	events   string // the timeline of #1
	second   string // issue #2's JSON from `"number":2` on, closing brace included; "" is open
	failRead bool   // the timeline of #1 answers 500
	lifted   int
	linked   int
	comments []string
}

func (f *parentBlockForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	const base = "/repos/o/parent/issues"
	issue := `{"number":10,"state":"open","labels":[{"name":"blocked"}]` + f.child + `}`
	switch path := r.URL.Path; {
	case r.Method == "GET" && path == base && strings.Contains(r.URL.RawQuery, "labels=blocked"):
		_, _ = io.WriteString(w, "["+issue+"]")
	case r.Method == "GET" && path == base+"/10":
		_, _ = io.WriteString(w, issue)
	case r.Method == "GET" && (path == base+"/1" || path == base+"/2"):
		if n := path[len(base)+1:]; n == "2" && f.second != "" {
			_, _ = fmt.Fprintf(w, `{"id":77,"number":2%s`, f.second)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":77,"number":%s,"state":"open"}`, path[len(base)+1:])
	case r.Method == "GET" && path == base+"/10/comments":
		if f.marker == "" {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = fmt.Fprintf(w, `[{"id":5,"user":{"login":"sam"},"author_association":"MEMBER","body":%q}]`, f.marker)
	case r.Method == "GET" && path == base+"/10/timeline":
		_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2026-12-30T12:00:00Z","label":{"name":"blocked"},"actor":{"login":"hive[bot]"}}]`)
	case r.Method == "GET" && path == base+"/1/timeline":
		if f.failRead {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, f.events)
	case r.Method == "GET" && strings.HasSuffix(path, "/dependencies/blocked_by"):
		_, _ = io.WriteString(w, `[]`)
	case r.Method == "POST" && strings.HasSuffix(path, "/dependencies/blocked_by"):
		f.linked++
		_, _ = io.WriteString(w, `{}`)
	case r.Method == "DELETE" && path == base+"/10/labels/blocked":
		f.lifted++
		_, _ = io.WriteString(w, `[]`)
	case r.Method == "POST" && path == base+"/10/comments":
		body, _ := io.ReadAll(r.Body)
		f.comments = append(f.comments, string(body))
		_, _ = io.WriteString(w, `{"id":6}`)
	case r.Method == "POST" || r.Method == "PATCH":
		_, _ = io.WriteString(w, `{"id":1}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{}`)
	}
}

const (
	nativeParentField = `,"body":"text","parent_issue_url":"https://api.github.com/repos/o/parent/issues/1"`
	noParentField     = `,"body":"Best after #1."`
	// A parent marker the issue's own body carries, with no native link: the
	// lift must not read it, its author can edit one in.
	bodyParentField = `,"body":"<!-- hive:parent o/parent#1 -->"`
)

// parentPartEvent is pull request #7 in o/parent naming #1 on #1's timeline.
// An empty mergedAt is an open one.
func parentPartEvent(body, mergedAt string) string {
	return parentPartEventIn("o/parent", body, mergedAt)
}

// parentPartEventIn is parentPartEvent for a pull request in repo.
func parentPartEventIn(repo, body, mergedAt string) string {
	state, merged := "open", "null"
	if mergedAt != "" {
		state, merged = "closed", `"`+mergedAt+`"`
	}
	return fmt.Sprintf(`[{"event":"cross-referenced","created_at":"2026-12-30T11:00:00Z","source":{"type":"issue","issue":{"number":7,"state":%q,"body":%q,"repository":{"full_name":%q},"pull_request":{"merged_at":%s}}}}]`, state, body, repo, merged)
}

// hivecommons/hive#28900 waited for slice 1 of its parent #28901. The slice
// merged, and the block stayed, because the parent closes only after #28900.
func TestABlockOnTheParentEndsWithItsNextMergedPart(t *testing.T) {
	const after, before = "2026-12-30T18:00:00Z", "2026-12-30T09:00:00Z"
	onParent := BlockedOnMarker("o/parent", 1)
	for _, tc := range []struct {
		name          string
		child, marker string
		events        string
		failRead      bool
		lifted        int
		errors        int
	}{
		{name: "a part merged after the block", child: nativeParentField, marker: onParent, events: parentPartEvent("Refs #1", after), lifted: 1},
		{name: "written with issue=", child: nativeParentField, marker: blockedOnIssueMarker("o/parent", 1), events: parentPartEvent("Part of #1", after), lifted: 1},
		{name: "the part is still open", child: nativeParentField, marker: onParent, events: parentPartEvent("Refs #1", "")},
		{name: "the part merged before the block", child: nativeParentField, marker: onParent, events: parentPartEvent("Refs #1", before)},
		{name: "the pull request only mentions the parent", child: nativeParentField, marker: onParent, events: parentPartEvent("Seen while reading #1", after)},
		{name: "the blocker is not the parent", child: noParentField, marker: onParent, events: parentPartEvent("Refs #1", after)},
		{name: "a parent marker in the body is not the parent", child: bodyParentField, marker: onParent, events: parentPartEvent("Refs #1", after)},
		{name: "the part is in a repository the hive does not manage", child: nativeParentField, marker: onParent, events: parentPartEventIn("evil/repo", "Refs o/parent#1", after)},
		{name: "the timeline cannot be read", child: nativeParentField, marker: onParent, failRead: true, errors: 1},
		{name: "another blocker is still open", child: nativeParentField, marker: onParent + "\n" + blockedOnIssueMarker("o/parent", 2), events: parentPartEvent("Refs #1", after)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &parentBlockForge{child: tc.child, marker: tc.marker, events: tc.events, failRead: tc.failRead}
			srv := httptest.NewServer(f)
			defer srv.Close()
			c := testClient(t, srv.URL)
			c.SetRepos([]string{"o/parent"})
			res, err := c.SweepBlockedIssues(context.Background(), BlockedSweepOptions{Repos: []string{"o/parent"}})
			if err != nil {
				t.Fatal(err)
			}
			if f.lifted != tc.lifted || res.Unblocked != tc.lifted || res.Errors != tc.errors {
				t.Fatalf("lifted = %d, result = %+v; want %d lifted and %d errors", f.lifted, res, tc.lifted, tc.errors)
			}
			if tc.lifted == 1 && (len(f.comments) != 1 || !strings.Contains(f.comments[0], "o/parent#7, a part of o/parent#1, has merged")) {
				t.Errorf("comments = %q, want one that names the merged part", f.comments)
			}
		})
	}
}

// A relay's verdict that names the parent gets a marker the sweep can end. A
// native "blocked by" link would wait for the parent to close.
func TestAVerdictThatNamesTheParentIsMarkedNotLinked(t *testing.T) {
	for _, tc := range []struct {
		name, child string
		want        VerdictBlockerOutcome
	}{
		{"the parent", nativeParentField, VerdictBlockerMarked},
		{"another issue", noParentField, VerdictBlockerLinked},
		{"a parent marker in the body", bodyParentField, VerdictBlockerLinked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &parentBlockForge{child: tc.child, events: `[]`}
			srv := httptest.NewServer(f)
			defer srv.Close()
			c := testClient(t, srv.URL)
			c.SetRepos([]string{"o/parent"})
			got, err := c.writeVerdictBlocker(context.Background(), "o", "parent", 10, VerdictBlocker{Repo: "o/parent", Number: 1})
			if err != nil || got != tc.want {
				t.Fatalf("outcome = %q, %v; want %q", got, err, tc.want)
			}
			marked := len(f.comments) == 1 && strings.Contains(f.comments[0], "hive:blocked-on pr=o/parent#1")
			if marked != (tc.want == VerdictBlockerMarked) || (f.linked == 1) != (tc.want == VerdictBlockerLinked) {
				t.Errorf("comments = %q, links = %d", f.comments, f.linked)
			}
		})
	}
}

// Among several blockers the parent settles with its merged part, not with
// its close: the lift records the part's merge time (the parent is still
// open, so noteBlockersClosed cannot read it) and the all-settled note names
// the part instead of claiming the parent is no longer open.
func TestAllSettledWithAParentRecordsThePartNotItsClose(t *testing.T) {
	const after = "2026-12-30T18:00:00Z"
	f := &parentBlockForge{
		child:  nativeParentField,
		marker: BlockedOnMarker("o/parent", 1) + "\n" + blockedOnIssueMarker("o/parent", 2),
		events: parentPartEvent("Refs #1", after),
		second: `,"state":"closed","closed_at":"2026-12-30T13:00:00Z"}`,
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.SetRepos([]string{"o/parent"})
	res, err := c.SweepBlockedIssues(context.Background(), BlockedSweepOptions{Repos: []string{"o/parent"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.lifted != 1 || res.Unblocked != 1 || res.Errors != 0 {
		t.Fatalf("lifted = %d, result = %+v; want 1 lifted and no errors", f.lifted, res)
	}
	wantNote := blockedUnblockedMarker + "\nUnblocked: a part of o/parent#1 has merged and o/parent#2 is no longer open. This issue is actionable again."
	if len(f.comments) != 1 {
		t.Fatalf("comments = %q, want exactly one", f.comments)
	}
	// The forge records the raw POST body, so the note is wrapped in its
	// JSON envelope; compare the decoded body, not the wire bytes.
	var posted struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(f.comments[0]), &posted); err != nil {
		t.Fatalf("posted comment %q is not a JSON body: %v", f.comments[0], err)
	}
	if posted.Body != wantNote {
		t.Errorf("comment body = %q, want exactly %q", posted.Body, wantNote)
	}
	mergedAt, err := time.Parse(time.RFC3339, after)
	if err != nil {
		t.Fatal(err)
	}
	if rec, ok := stagelabels.Shared().Get(stagelabels.Key("o/parent", 10)); !ok || !rec.BlockerClosedAt.Equal(mergedAt) {
		t.Errorf("blocker closed at = %v, ok = %v; want the part's merge time %v", rec.BlockerClosedAt, ok, mergedAt)
	}
}
