package proxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	personPRLane   = "scanner <scanner@hive.kubestellar.io>"
	personPRSigned = "msg\n\nSigned-off-by: scanner <scanner@hive.kubestellar.io>"
)

// personPRProxy is a test proxy whose GitHub lookup answers prJSON (or err)
// and counts calls; lastURL keeps the URL of the most recent call.
func personPRProxy(prJSON string, err error) (*GitHubProxy, *int32, *atomic.Value) {
	p := newTestProxy()
	var calls int32
	var lastURL atomic.Value
	p.referenceLookup = func(url, token string) ([]byte, error) {
		atomic.AddInt32(&calls, 1)
		lastURL.Store(url)
		if err != nil {
			return nil, err
		}
		return []byte(prJSON), nil
	}
	return p, &calls, &lastURL
}

// runPersonPRCheck pushes commit to refs/heads/x of o/r as the scanner lane
// through the sign-off inspection and the person-PR rule, and checks the body
// still forwards unchanged.
func runPersonPRCheck(t *testing.T, p *GitHubProxy, commit string) string {
	t.Helper()
	body := testPackBody(t, [2]any{1, commit}, [2]any{3, "blob data"})
	req := pushReq(body)
	push, reason, refused, _ := inspectLanePush(req, "scanner", nil)
	if refused {
		t.Fatalf("sign-off check refused the push: %s", reason)
	}
	got := p.personPRPushRefusal(req, "scanner", push)
	fwd, _ := io.ReadAll(req.Body)
	if !bytes.Equal(fwd, body) {
		t.Fatal("push body not restored for forwarding")
	}
	return got
}

func TestPersonPRPushRefusal(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	person := `[{"number":42,"user":{"login":"andy","type":"User"},"labels":[{"name":"kind/bug"}]}]`
	cases := []struct {
		name    string
		prs     string
		guard   *ReviewThreadGuard
		refused bool
	}{
		{name: "person-authored PR", prs: person, refused: true},
		{name: "hive App bot PR", prs: `[{"number":42,"user":{"login":"hive-app[bot]","type":"Bot"}}]`},
		{
			name:  "hive login PR",
			prs:   `[{"number":42,"user":{"login":"hive-machine","type":"User"}}]`,
			guard: &ReviewThreadGuard{HiveLogins: func() []string { return []string{"Hive-Machine"} }},
		},
		{
			name: "PR a hive agent opened",
			prs:  `[{"number":42,"user":{"login":"owner","type":"User"}}]`,
			guard: &ReviewThreadGuard{OwnPR: func(repo string, number int) (string, bool) {
				return "scanner", repo == "o/r" && number == 42
			}},
		},
		{name: "merge-method/merge exemption", prs: `[{"number":42,"user":{"login":"andy","type":"User"},"labels":[{"name":"merge-method/merge"}]}]`},
		{name: "branch with no PR", prs: `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, calls, lastURL := personPRProxy(tc.prs, nil)
			if tc.guard != nil {
				p.SetReviewThreadGuard(*tc.guard)
			}
			reason := runPersonPRCheck(t, p, testCommit(personPRLane, personPRLane, personPRSigned, 1))
			if (reason != "") != tc.refused {
				t.Fatalf("reason = %q, refused want %v", reason, tc.refused)
			}
			if tc.refused && (!strings.Contains(reason, "#42") || !strings.Contains(reason, "andy") || !strings.Contains(reason, mergeMethodMergeLabel)) {
				t.Fatalf("refusal must name the PR, its author and the exemption label: %q", reason)
			}
			if atomic.LoadInt32(calls) != 1 {
				t.Fatalf("lookups = %d, want 1", atomic.LoadInt32(calls))
			}
			u, _ := lastURL.Load().(string)
			if !strings.HasPrefix(u, "https://api.github.com/repos/o/r/pulls?") || !strings.Contains(u, "state=open") || !strings.Contains(u, "head=o%3Ax") {
				t.Fatalf("lookup URL = %q, want open PRs of o/r with head o:x", u)
			}
		})
	}
}

// A lookup that errors refuses the push (fail closed) with the push named.
func TestPersonPRPushRefusalFailedLookup(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy("", errors.New("GitHub answered 502"))
	reason := runPersonPRCheck(t, p, testCommit(personPRLane, personPRLane, personPRSigned, 1))
	if !strings.Contains(reason, "could not confirm") || !strings.Contains(reason, "refs/heads/x") || !strings.Contains(reason, "502") {
		t.Fatalf("failed lookup must refuse with a clear reason, got %q", reason)
	}
}

// A lookup that never answers is cut off by the policy-seam timeout and
// refuses the push.
func TestPersonPRPushRefusalLookupTimeout(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	prevLookup := referenceLookupTimeout
	referenceLookupTimeout = 50 * time.Millisecond
	p := newTestProxy()
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		referenceLookupTimeout = prevLookup
	})
	p.referenceLookup = func(url, token string) ([]byte, error) {
		<-release
		return []byte(`[]`), nil
	}
	req := pushReq(testPackBody(t, [2]any{1, testCommit(personPRLane, personPRLane, personPRSigned, 1)}))
	push, reason, refused, _ := inspectLanePush(req, "scanner", nil)
	if refused {
		t.Fatalf("sign-off check refused the push: %s", reason)
	}
	done := make(chan string, 1)
	go func() { done <- p.personPRPushRefusal(req, "scanner", push) }()
	select {
	case reason := <-done:
		if !strings.Contains(reason, "could not confirm") {
			t.Fatalf("timed-out lookup must refuse, got %q", reason)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("person-PR check did not time out its lookup")
	}
}

// A failing ownership seam refuses instead of treating the PR as a person's
// or the hive's.
func TestPersonPRPushRefusalOwnershipSeamPanics(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy(`[{"number":42,"user":{"login":"owner","type":"User"}}]`, nil)
	p.SetReviewThreadGuard(ReviewThreadGuard{OwnPR: func(string, int) (string, bool) { panic("audit store down") }})
	reason := runPersonPRCheck(t, p, testCommit(personPRLane, personPRLane, personPRSigned, 1))
	if !strings.Contains(reason, "could not confirm") {
		t.Fatalf("failed ownership seam must refuse, got %q", reason)
	}
}

// A push with no lane-authored commit is never looked up: the rule is about
// the lane's own commits landing under a person.
func TestPersonPRPushRefusalSkipsPersonCommits(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, calls, _ := personPRProxy(`[{"number":42,"user":{"login":"andy","type":"User"}}]`, nil)
	person := "Andy <andy@example.com>"
	if reason := runPersonPRCheck(t, p, testCommit(person, person, "msg", 1)); reason != "" {
		t.Fatalf("person-authored commit refused: %q", reason)
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Fatalf("lookups = %d, want 0", atomic.LoadInt32(calls))
	}
	if reason := p.personPRPushRefusal(pushReq(nil), "scanner", nil); reason != "" {
		t.Fatalf("an uninspected push must pass, got %q", reason)
	}
}

func TestReceivePackRepo(t *testing.T) {
	for path, want := range map[string]string{
		"/o/r.git/git-receive-pack":   "o/r",
		"/o/r/git-receive-pack":       "o/r",
		"/o/r.git/info/refs":          "",
		"/git-receive-pack":           "",
		"/a/b/c.git/git-receive-pack": "",
	} {
		if got := receivePackRepo(path); got != want {
			t.Errorf("receivePackRepo(%q) = %q, want %q", path, got, want)
		}
	}
}

// Through the MITM loop, a lane push onto a person's PR branch is refused
// with the push_person_pr reason and never reaches GitHub.
func TestProxyHTTPHostPushPersonPRRefused(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy(`[{"number":42,"user":{"login":"andy","type":"User"}}]`, nil)
	h := newPushSignoffLoopHarnessFor(t, p)
	h.sendPush(testPackBody(t, [2]any{1, testCommit(personPRLane, personPRLane, personPRSigned, 1)}, [2]any{3, "blob data"}), "")

	resp := h.readResponse(t)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get(ProxyDenialHeader); got != DenyReasonPushPersonPR {
		t.Fatalf("%s = %q, want %q", ProxyDenialHeader, got, DenyReasonPushPersonPR)
	}
	select {
	case <-h.forwarded:
		t.Fatal("refused push was forwarded upstream")
	case <-time.After(100 * time.Millisecond):
	}
}
