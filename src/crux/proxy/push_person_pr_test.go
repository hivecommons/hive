package proxy

import (
	"bytes"
	"errors"
	"fmt"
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
	if reason, refused, _ := pushSignoffRefusal(req, "scanner", nil); refused {
		t.Fatalf("sign-off check refused the push: %s", reason)
	}
	got := p.personPRPushRefusal(req, "scanner")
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
	if reason, refused, _ := pushSignoffRefusal(req, "scanner", nil); refused {
		t.Fatalf("sign-off check refused the push: %s", reason)
	}
	done := make(chan string, 1)
	go func() { done <- p.personPRPushRefusal(req, "scanner") }()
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

// The rule is keyed on the pushing lane, not on commit identities: a person
// commit amended by the lane, --author=, a committer-only lane commit, an
// App-noreply commit while the App bot is unresolved, and an empty pack that
// fast-forwards to a commit the server already has are all refused.
func TestPersonPRPushRefusalKeyedOnPusher(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	person := "Andy <andy@example.com>"
	appNoreply := "scanner <280983584+hive-app[bot]@users.noreply.github.com>"
	cases := map[string][]byte{
		"person author and committer": testPackBody(t, [2]any{1, testCommit(person, person, "msg", 1)}),
		"committer-only lane commit":  testPackBody(t, [2]any{1, testCommit(person, personPRLane, "msg", 1)}),
		"App noreply lane commit":     testPackBody(t, [2]any{1, testCommit(appNoreply, appNoreply, "msg", 1)}),
		"empty pack fast-forward":     testPackBody(t),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			p, calls, _ := personPRProxy(`[{"number":42,"user":{"login":"andy","type":"User"}}]`, nil)
			req := pushReq(body)
			reason := p.personPRPushRefusal(req, "scanner")
			if !strings.Contains(reason, "#42") {
				t.Fatalf("lane push onto a person's PR must be refused, got %q", reason)
			}
			if atomic.LoadInt32(calls) != 1 {
				t.Fatalf("lookups = %d, want 1", atomic.LoadInt32(calls))
			}
			if fwd, _ := io.ReadAll(req.Body); !bytes.Equal(fwd, body) {
				t.Fatal("push body not restored for forwarding")
			}
		})
	}
}

// pushCommandsBody is a receive-pack body with the given "<old> <new> <ref>"
// commands and an empty pack.
func pushCommandsBody(cmds ...string) []byte {
	var buf bytes.Buffer
	for i, c := range cmds {
		if i == 0 {
			c += "\x00 report-status"
		}
		fmt.Fprintf(&buf, "%04x%s", len(c)+4, c)
	}
	buf.WriteString("0000PACK\x00\x00\x00\x02\x00\x00\x00\x00")
	return buf.Bytes()
}

const (
	zeroID = "0000000000000000000000000000000000000000"
	someID = "1111111111111111111111111111111111111111"
)

// Deletions, tags and non-pushes are not looked up; in a multi-ref push every
// branch update is checked.
func TestPersonPRPushRefusalRefSelection(t *testing.T) {
	t.Run("delete and tag only", func(t *testing.T) {
		p, calls, _ := personPRProxy(`[{"number":42,"user":{"login":"andy","type":"User"}}]`, nil)
		body := pushCommandsBody(someID+" "+zeroID+" refs/heads/x", zeroID+" "+someID+" refs/tags/v1")
		if reason := p.personPRPushRefusal(pushReq(body), "scanner"); reason != "" {
			t.Fatalf("delete/tag push refused: %q", reason)
		}
		if atomic.LoadInt32(calls) != 0 {
			t.Fatalf("lookups = %d, want 0", atomic.LoadInt32(calls))
		}
	})
	t.Run("second branch is a person's PR", func(t *testing.T) {
		p := newTestProxy()
		var urls []string
		p.referenceLookup = func(u, token string) ([]byte, error) {
			urls = append(urls, u)
			if strings.Contains(u, "head=o%3Ay") {
				return []byte(`[{"number":7,"user":{"login":"andy","type":"User"}}]`), nil
			}
			return []byte(`[]`), nil
		}
		body := pushCommandsBody(zeroID+" "+someID+" refs/heads/x", zeroID+" "+someID+" refs/heads/y")
		if reason := p.personPRPushRefusal(pushReq(body), "scanner"); !strings.Contains(reason, "refs/heads/y") || !strings.Contains(reason, "#7") {
			t.Fatalf("multi-ref push must be refused on the person's branch, got %q (lookups %v)", reason, urls)
		}
	})
	t.Run("not checked", func(t *testing.T) {
		p, calls, _ := personPRProxy(`[{"number":42,"user":{"login":"andy","type":"User"}}]`, nil)
		body := testPackBody(t)
		if reason := p.personPRPushRefusal(pushReq(body), internalCallerName); reason != "" {
			t.Fatalf("the hive's own push refused: %q", reason)
		}
		if reason := p.personPRPushRefusal(pushReq(body), ""); reason != "" {
			t.Fatalf("an unidentified caller is handled elsewhere, got %q", reason)
		}
		get, _ := http.NewRequest(http.MethodGet, "https://github.com/o/r.git/info/refs", nil)
		if reason := p.personPRPushRefusal(get, "scanner"); reason != "" {
			t.Fatalf("a non-push refused: %q", reason)
		}
		if atomic.LoadInt32(calls) != 0 {
			t.Fatalf("lookups = %d, want 0", atomic.LoadInt32(calls))
		}
	})
}

// A HiveLogins seam or App bot seam that fails, and a malformed PR list entry,
// refuse the push (fail closed).
func TestPersonPRPushRefusalSeamAndShapeFailures(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	commit := testCommit(personPRLane, personPRLane, personPRSigned, 1)
	t.Run("HiveLogins panics", func(t *testing.T) {
		p, _, _ := personPRProxy(`[{"number":42,"user":{"login":"owner","type":"User"}}]`, nil)
		p.SetReviewThreadGuard(ReviewThreadGuard{HiveLogins: func() []string { panic("config store down") }})
		if reason := runPersonPRCheck(t, p, commit); !strings.Contains(reason, "could not confirm") {
			t.Fatalf("failed HiveLogins seam must refuse, got %q", reason)
		}
	})
	t.Run("App bot seam panics", func(t *testing.T) {
		p, _, _ := personPRProxy(`[{"number":42,"user":{"login":"owner","type":"User"}}]`, nil)
		p.SetAppBotIdentityFunc(func() (int64, string) { panic("App metadata down") })
		if reason := p.personPRPushRefusal(pushReq(testPackBody(t, [2]any{1, commit})), "scanner"); !strings.Contains(reason, "could not confirm") {
			t.Fatalf("failed App bot seam must refuse, got %q", reason)
		}
	})
	for name, prs := range map[string]string{
		"entry without author": `[{"number":42,"user":{"login":"","type":"User"}}]`,
		"entry without number": `[{"number":0,"user":{"login":"andy","type":"User"}}]`,
		"not a list":           `{"message":"Not Found"}`,
	} {
		t.Run(name, func(t *testing.T) {
			p, _, _ := personPRProxy(prs, nil)
			if reason := runPersonPRCheck(t, p, commit); !strings.Contains(reason, "could not confirm") {
				t.Fatalf("malformed PR list must refuse, got %q", reason)
			}
		})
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
