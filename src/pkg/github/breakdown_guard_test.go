package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// breakdownServer is a relay mock whose parent o/r#1482 reports subIssues
// from GET .../sub_issues, and which counts issue creates and sub-issue
// links (hivecommons/hive#21062).
type breakdownServer struct {
	mu        sync.Mutex
	subIssues []subIssueRef
	creates   int
	links     int
}

func newBreakdownServer(t *testing.T, subIssues []subIssueRef) (*breakdownServer, *httptest.Server) {
	t.Helper()
	s := &breakdownServer{subIssues: subIssues}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/1482/sub_issues":
			_ = json.NewEncoder(w).Encode(s.subIssues)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sub_issues"):
			s.links++
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/labels/"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			s.creates++
			_, _ = io.WriteString(w, `{"id":990099,"number":1502,"html_url":"https://github.example/o/r/issues/1502"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

// fileBreakdownChild runs one child request for parent o/r#1482 through the
// relay and returns the result.
func fileBreakdownChild(t *testing.T, srvURL string) (string, IssueResponse) {
	t.Helper()
	c := issueTestClient(t, srvURL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] Local HTTPS quote fixtures with a test CA", Agent: "scanner", Parent: 1482,
		Body: "Part of #1482\n\nServe the quote fixtures over HTTPS with a throwaway CA.",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	return reqPath, readIssueResult(t, reqPath)
}

// relayChild is a sub-issue the relay filed under o/r#1482 at created.
func relayChild(n int, state string, created time.Time) subIssueRef {
	return subIssueRef{Number: n, State: state, CreatedAt: created, Body: "Part of #1482\n\n" + ParentMarker(1482)}
}

// The reported case: four children from a breakdown seven hours ago are
// still open (two with PRs), and a later session files a second breakdown
// of the same parent. The relay must refuse it and name the open children.
func TestIssueRequestWatcher_RepeatBreakdownRefused(t *testing.T) {
	earlier := time.Now().Add(-7 * time.Hour)
	fake, srv := newBreakdownServer(t, []subIssueRef{
		relayChild(1495, "open", earlier),
		relayChild(1496, "open", earlier.Add(time.Minute)),
		relayChild(1497, "open", earlier.Add(2*time.Minute)),
		relayChild(1498, "open", earlier.Add(3*time.Minute)),
	})

	reqPath, resp := fileBreakdownChild(t, srv.URL)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.creates != 0 || fake.links != 0 {
		t.Fatalf("a second breakdown was filed: creates=%d links=%d", fake.creates, fake.links)
	}
	if resp.OK || !strings.Contains(resp.Error, "#1495, #1496, #1497, #1498") || !strings.Contains(resp.Error, "o/r#1482") {
		t.Fatalf("result must refuse and name the open children: %+v", resp)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("a refused repeat breakdown is terminal; request file should be consumed: %v", err)
	}
}

// Children of the breakdown in progress are filed minutes apart by one
// session: the next child of that same breakdown must still go through.
func TestIssueRequestWatcher_SameBreakdownContinues(t *testing.T) {
	recent := time.Now().Add(-5 * time.Minute)
	fake, srv := newBreakdownServer(t, []subIssueRef{
		relayChild(1495, "open", recent),
		relayChild(1496, "open", recent.Add(time.Minute)),
	})

	_, resp := fileBreakdownChild(t, srv.URL)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !resp.OK || fake.creates != 1 || fake.links != 1 {
		t.Fatalf("next child of the current breakdown must be filed and linked: resp=%+v creates=%d links=%d", resp, fake.creates, fake.links)
	}
}

// Only an earlier breakdown with OPEN relay-filed children blocks: a parent
// whose earlier children all closed, or whose only open sub-issue a person
// linked by hand, may be broken down.
func TestIssueRequestWatcher_BreakdownAllowedWithoutOpenRelayChildren(t *testing.T) {
	earlier := time.Now().Add(-7 * time.Hour)
	for name, subs := range map[string][]subIssueRef{
		"earlier children closed": {relayChild(1495, "closed", earlier), relayChild(1496, "closed", earlier)},
		"person-linked sub-issue": {{Number: 1400, State: "open", CreatedAt: earlier, Body: "tracked by hand"}},
		"no sub-issues":           {},
	} {
		t.Run(name, func(t *testing.T) {
			fake, srv := newBreakdownServer(t, subs)
			_, resp := fileBreakdownChild(t, srv.URL)
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if !resp.OK || fake.creates != 1 {
				t.Fatalf("child must be filed: resp=%+v creates=%d", resp, fake.creates)
			}
		})
	}
}

func TestEarlierBreakdownChildren(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)
	earlier := now.Add(-7 * time.Hour)
	tests := []struct {
		name   string
		refs   []subIssueRef
		ledger map[string]SplitParent
		want   []ChildRef
	}{
		{
			// The marker can be edited out of a body; the ledger the relay
			// wrote after linking still names the child.
			name:   "ledger-recorded child without marker",
			refs:   []subIssueRef{{Number: 1495, State: "open", CreatedAt: earlier}},
			ledger: map[string]SplitParent{"o/r#1495": {Parent: 1482}},
			want:   []ChildRef{{Number: 1495}},
		},
		{
			name:   "ledger entry for another parent does not count",
			refs:   []subIssueRef{{Number: 1495, State: "open", CreatedAt: earlier}},
			ledger: map[string]SplitParent{"o/r#1495": {Parent: 1}},
		},
		{
			// A cross-repo child (hivecommons/hive#18680) carries the full
			// marker form and is named in full.
			name: "cross-repo child",
			refs: []subIssueRef{{Number: 7, State: "open", CreatedAt: earlier, RepositoryURL: "https://api.github.com/repos/o/companion", Body: ParentMarkerFor("o/r", 1482)}},
			want: []ChildRef{{Repo: "o/companion", Number: 7}},
		},
		{
			// A bare marker in another repo names that repo's #1482.
			name: "bare marker in another repo",
			refs: []subIssueRef{{Number: 7, State: "open", CreatedAt: earlier, RepositoryURL: "https://api.github.com/repos/o/companion", Body: ParentMarker(1482)}},
		},
		{
			// The newest open child decides: one filed a minute ago means
			// the breakdown is still being filed.
			name: "newest open child inside the window",
			refs: []subIssueRef{relayChild(1495, "open", earlier), relayChild(1496, "open", now.Add(-time.Minute))},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := earlierBreakdownChildren(tt.refs, tt.ledger, "o/r", 1482, now)
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %+v, want %+v", got, tt.want)
				}
			}
		})
	}
}
