package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testArtifactURL = "https://github.com/user-attachments/files/123/c1-real.json"

func TestBlockedArtifactMarkerRoundTrip(t *testing.T) {
	m := BlockedArtifactMarker("c1-real.json")
	if name, ok := ParseBlockedArtifactMarker("Waiting on the scorecard.\n" + m); !ok || name != "c1-real.json" {
		t.Fatalf("ParseBlockedArtifactMarker(%q) = %q, %v", m, name, ok)
	}
	if _, ok := ParseBlockedArtifactMarker("<!-- hive:blocked-on artifact=../etc -->"); ok {
		t.Fatal("a name that is not one plain file name must not parse")
	}
	reason := blockedFilterReason(m)
	if !IsBlockedIssueReason(reason) {
		t.Fatalf("reason %q is not a blocked reason", reason)
	}
	if name, ok := ParseBlockedArtifactReason(reason); !ok || name != "c1-real.json" {
		t.Fatalf("ParseBlockedArtifactReason(%q) = %q, %v", reason, name, ok)
	}
	if _, ok := ParseBlockedOwnerReason(reason); ok {
		t.Fatalf("artifact reason %q read as owner-action", reason)
	}
	if _, _, _, ok := parseBlockedOnReason(reason); ok {
		t.Fatalf("artifact reason %q read as a PR or issue blocker", reason)
	}
}

func TestBlockedArtifactWait(t *testing.T) {
	marker := "Not started: waiting on the scorecard.\n" + BlockedArtifactMarker("c1-real.json")
	cases := []struct {
		name       string
		body       string
		comments   []string
		wantOK     bool
		wantLanded bool
	}{
		{"no marker", "", []string{"hello"}, false, false},
		{"comment marker, nothing attached", "", []string{marker, "still recording"}, true, false},
		{"marker alone never satisfies itself", "", []string{marker + "\nattach " + "<!-- " + testArtifactURL + " -->"}, true, false},
		{"attached after the marker", "", []string{marker, "Scorecard: [c1-real.json](" + testArtifactURL + ")"}, true, true},
		{"release asset, case-insensitive", "", []string{marker, "https://github.com/o/r/releases/download/v1/C1-Real.json."}, true, true},
		{"attached before the marker does not count", "", []string{"old: " + testArtifactURL, marker}, true, false},
		{"another file name", "", []string{marker, "https://github.com/user-attachments/files/9/c1-synthetic.json"}, true, false},
		{"body marker, attached in a comment", marker, []string{testArtifactURL}, true, true},
		{"newer owner-action marker replaces it", "", []string{marker, BlockedOwnerMarker("grant access")}, false, false},
		{"newer artifact marker replaces a PR marker", "", []string{BlockedOnMarker("o/r", 5), marker}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, landed, ok := blockedArtifactWait(tc.body, tc.comments)
			if ok != tc.wantOK || landed != tc.wantLanded {
				t.Fatalf("blockedArtifactWait = %q landed=%v ok=%v, want landed=%v ok=%v", name, landed, ok, tc.wantLanded, tc.wantOK)
			}
			if ok && name != "c1-real.json" {
				t.Fatalf("name = %q", name)
			}
		})
	}
}

// hivecommons/hive#22011 × #29179: a hive-applied `blocked` whose comment
// marker waits on an artifact moves once onto the hold label with the file's
// name recorded (never lifted as marker-less, `needs-human` never touched),
// and the hive lifts that hold by itself once the file is attached — an item
// whose file was already attached when the sweep first read it keeps today's
// direct unblock.
func TestReconcileBlockedIssuesArtifactWait(t *testing.T) {
	holdTestPath(t)
	var mu sync.Mutex
	var calls []string
	var notes []string
	labels90 := []string{"blocked", "needs-human", "help wanted"}
	botLabeled := `[{"event":"labeled","created_at":"2026-12-07T10:05:00Z","label":{"name":"blocked"},"actor":{"login":"` + testBot + `","type":"Bot"}}]`
	waiting := "Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json")
	commentsJSON := func(bodies ...string) string {
		parts := make([]string, 0, len(bodies))
		for i, b := range bodies {
			enc, _ := json.Marshal(b)
			parts = append(parts, fmt.Sprintf(`{"id":%d,"body":%s}`, i+1, enc))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/90/comments":
			_, _ = io.WriteString(w, commentsJSON(waiting))
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/91/comments":
			_, _ = io.WriteString(w, commentsJSON(waiting, "Here it is: [c1-real.json]("+testArtifactURL+")"))
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/90":
			labels := make([]string, 0, len(labels90))
			for _, l := range labels90 {
				labels = append(labels, `{"name":`+strconv.Quote(l)+"}")
			}
			_, _ = io.WriteString(w, `{"number":90,"state":"open","labels":[`+strings.Join(labels, ",")+`],"user":{"login":"reporter","type":"User"},"created_at":"2026-12-07T10:00:00Z"}`)
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues/90/labels":
			mu.Lock()
			labels90 = append(labels90, "hold")
			mu.Unlock()
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/timeline"):
			_, _ = io.WriteString(w, botLabeled)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
			mu.Lock()
			removed := strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues/")
			removed = removed[strings.Index(removed, "/labels/")+len("/labels/"):]
			labels90 = withoutLabels(labels90, []string{removed})
			mu.Unlock()
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			notes = append(notes, payload.Body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":9}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"o/r": {Issues: []RepoWorkIssue{
			{Repo: "o/r", Number: 90, Labels: []string{"blocked", "needs-human", "help wanted"}, Bucket: workBucketFiltered, Reason: "blocked"},
			{Repo: "o/r", Number: 91, Labels: []string{"blocked", "needs-human"}, Bucket: workBucketFiltered, Reason: "blocked"},
		}},
	}}
	res := ReconcileBlockedIssues(context.Background(), c, result, nil)
	if res.Items != 2 || res.Unblocked != 1 || res.Stripped != 1 || res.Held != 1 || res.Errors != 0 {
		t.Fatalf("result = %+v, want Items=2 Unblocked=1 Stripped=1 Held=1 Errors=0", res)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 90)
	if !ok || wait.Kind != BlockedKindArtifact || wait.Reason != "c1-real.json" || !wait.Recheck.IsZero() {
		t.Fatalf("held-wait record for #90 = %+v, ok=%v", wait, ok)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(calls, "\n")
	for _, never := range []string{"DELETE /repos/o/r/issues/90/labels/needs-human", "DELETE /repos/o/r/issues/91/labels/needs-human"} {
		if strings.Contains(joined, never) {
			t.Errorf("unexpected call %q in:\n%s", never, joined)
		}
	}
	for _, want := range []string{
		"POST /repos/o/r/issues/90/labels",
		"DELETE /repos/o/r/issues/90/labels/blocked",
		"DELETE /repos/o/r/issues/90/labels/help wanted",
		"DELETE /repos/o/r/issues/91/labels/blocked",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q in:\n%s", want, joined)
		}
	}
	var held, unblocked string
	for _, n := range notes {
		if strings.Contains(n, blockedWaitHoldMarker) {
			held = n
		}
		if strings.Contains(n, "is attached") {
			unblocked = n
		}
	}
	if held == "" || !strings.Contains(held, "an attached file (`c1-real.json`)") || !strings.Contains(held, "the hive lifts the hold once a comment links that file") {
		t.Errorf("held note = %q", held)
	}
	if unblocked == "" || !strings.Contains(unblocked, "`c1-real.json` is attached") {
		t.Errorf("unblocked note = %q", unblocked)
	}
}

// hivecommons/hive#21472: while the artifact is missing an agent's
// `needs-human` on the blocked issue is refused; once it lands, or with no
// artifact marker, the add goes through as before.
func TestWaitingOnInputRefusal(t *testing.T) {
	waiting := humanComment(40, "hive[bot]", "Not started.\n"+BlockedArtifactMarker("c1-real.json"))
	attached := humanComment(41, "owner", "Scorecard: "+testArtifactURL)
	cases := []struct {
		name        string
		labels      []wireLabel
		comments    []unparkWireComment
		add         []string
		wantRefused bool
	}{
		{"waiting", []wireLabel{{Name: "blocked"}}, []unparkWireComment{waiting}, []string{"needs-human"}, true},
		{"artifact landed", []wireLabel{{Name: "blocked"}}, []unparkWireComment{waiting, attached}, []string{"needs-human"}, false},
		{"not blocked", []wireLabel{{Name: "kind/bug"}}, []unparkWireComment{waiting}, []string{"needs-human"}, false},
		{"other label", []wireLabel{{Name: "blocked"}}, []unparkWireComment{waiting}, []string{"kind/bug"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := parkedIssue(21472, tc.comments...)
			issue.Labels = tc.labels
			server, _ := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
			c := newTestClient(t, server, "org", []string{"repo"})
			reason, refused, err := c.waitingOnInputRefusal(context.Background(), "org/repo", 21472, tc.add)
			if err != nil {
				t.Fatalf("waitingOnInputRefusal: %v", err)
			}
			if refused != tc.wantRefused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.wantRefused)
			}
			if refused && (!strings.Contains(reason, "c1-real.json") || !strings.Contains(reason, "needs-human")) {
				t.Fatalf("refusal %q should name the artifact and the label", reason)
			}
		})
	}
}
