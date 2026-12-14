package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	personPRLane   = "scanner <scanner@hive.kubestellar.io>"
	personPRSigned = "msg\n\nSigned-off-by: scanner <scanner@hive.kubestellar.io>"
	personPRPerson = "Andy <andy@example.com>"
	personPRJSON   = `[{"number":42,"user":{"login":"andy","type":"User"},"labels":[{"name":"kind/bug"}]}]`
	// personPRRepoJSON is GET /repos/o/r: not renamed, not a fork.
	personPRRepoJSON = `{"full_name":"o/r","fork":false}`
	zeroOID          = "0000000000000000000000000000000000000000"
	oldOID           = "1111111111111111111111111111111111111111"
	newOID           = "3333333333333333333333333333333333333333"
)

// personPRProxy is a test proxy whose GitHub lookup answers prJSON (or err)
// for a PR list and personPRRepoJSON (or err) for the repository lookup. It
// counts PR list calls; lastURL keeps the URL of the most recent one.
func personPRProxy(prJSON string, err error) (*GitHubProxy, *int32, *atomic.Value) {
	p := newTestProxy()
	var calls int32
	var lastURL atomic.Value
	p.referenceLookup = func(url, token string) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		if !strings.Contains(url, "/pulls?") {
			return []byte(personPRRepoJSON), nil
		}
		atomic.AddInt32(&calls, 1)
		lastURL.Store(url)
		return []byte(prJSON), nil
	}
	return p, &calls, &lastURL
}

// testPushCommands builds a receive-pack body with the given "old new ref"
// commands followed by the pack testPackBody builds from objs. With no objs
// it is a zero-object pack: what git sends for a fast-forward to a commit
// the server already has.
func testPushCommands(t *testing.T, cmds []string, objs ...[2]any) []byte {
	t.Helper()
	var buf bytes.Buffer
	for i, c := range cmds {
		if i == 0 {
			c += "\x00 report-status"
		}
		fmt.Fprintf(&buf, "%04x%s", len(c)+4, c)
	}
	buf.WriteString("0000")
	full := testPackBody(t, objs...)
	i := bytes.Index(full, []byte("PACK"))
	if i < 0 {
		t.Fatal("testPackBody built no pack")
	}
	buf.Write(full[i:])
	return buf.Bytes()
}

// runPersonPRCheck pushes body as the scanner lane through the person-PR
// rule, and checks the body still forwards unchanged.
func runPersonPRCheck(t *testing.T, p *GitHubProxy, body []byte) string {
	t.Helper()
	req := pushReq(body)
	got := p.personPRPushRefusal(req, "scanner")
	fwd, _ := io.ReadAll(req.Body)
	if !bytes.Equal(fwd, body) {
		t.Fatal("push body not restored for forwarding")
	}
	return got
}

func laneCommitPush(t *testing.T) []byte {
	return testPackBody(t, [2]any{1, testCommit(personPRLane, personPRLane, personPRSigned, 1)}, [2]any{3, "blob data"})
}

func TestPersonPRPushRefusal(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	cases := []struct {
		name    string
		prs     string
		guard   *ReviewThreadGuard
		refused bool
	}{
		{name: "person-authored PR", prs: personPRJSON, refused: true},
		{name: "hive App bot PR", prs: `[{"number":42,"user":{"login":"hive-app[bot]","type":"Bot"}}]`},
		{
			name:  "hive login Bot PR",
			prs:   `[{"number":42,"user":{"login":"hive-other[bot]","type":"Bot"}}]`,
			guard: &ReviewThreadGuard{HiveLogins: func() []string { return []string{"hive-other[bot]"} }},
		},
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
		// laneCommitPush creates the branch (zero old id), so the exempt PR's
		// added commits cannot be told apart and the push fails closed
		// (#20636); push_person_pr_exempt_test.go covers exempt updates.
		{name: "merge-method/merge exemption, branch created by the push", prs: `[{"number":42,"user":{"login":"andy","type":"User"},"labels":[{"name":"merge-method/merge"}]}]`, refused: true},
		{name: "branch with no PR", prs: `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, calls, lastURL := personPRProxy(tc.prs, nil)
			p.SetAppBotIdentityFunc(func() (int64, string) { return 1, "hive-app[bot]" })
			if tc.guard != nil {
				p.SetReviewThreadGuard(*tc.guard)
			}
			reason := runPersonPRCheck(t, p, laneCommitPush(t))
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
			if !strings.HasPrefix(u, "https://api.github.com/repos/o/r/pulls?") || !strings.Contains(u, "state=all") || !strings.Contains(u, "head=o%3Ax") {
				t.Fatalf("lookup URL = %q, want PRs of o/r in every state with head o:x", u)
			}
		})
	}
}

// Bypass 1 (empty-pack fast-forward): the lane pushes its commit to a scratch
// branch first, then fast-forwards the person's branch to it. The second push
// carries an empty pack, so no lane commit is in it; the ref update itself is
// what is judged, and it is refused.
func TestPersonPRPushRefusalEmptyPackFastForward(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, calls, _ := personPRProxy(personPRJSON, nil)
	body := testPushCommands(t, []string{oldOID + " " + newOID + " refs/heads/x"})
	reason := runPersonPRCheck(t, p, body)
	if !strings.Contains(reason, "#42") || !strings.Contains(reason, "refs/heads/x") {
		t.Fatalf("empty-pack fast-forward onto a person's PR branch must be refused, got %q", reason)
	}
	if atomic.LoadInt32(calls) != 1 {
		t.Fatalf("lookups = %d, want 1", atomic.LoadInt32(calls))
	}
}

// A delete-only push (no pack at all) of a person's PR branch is refused too.
func TestPersonPRPushRefusalDeleteOfPersonBranch(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy(personPRJSON, nil)
	cmd := oldOID + " " + zeroOID + " refs/heads/x\x00 report-status"
	body := []byte(fmt.Sprintf("%04x%s0000", len(cmd)+4, cmd))
	if reason := runPersonPRCheck(t, p, body); !strings.Contains(reason, "#42") {
		t.Fatalf("deleting a person's PR branch must be refused, got %q", reason)
	}
}

// Bypass 2 (commit metadata): the rule keys on the pushing lane, never on
// the commit fields. A commit whose author is the person (--amend on their
// commit, --author=), whose author is some other name (a changed user.name),
// or whose committer alone is the lane is refused just like a lane-authored
// one. This replaces the old test that let person-authored commits through.
func TestPersonPRPushRefusalIgnoresCommitIdentity(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	for name, commit := range map[string]string{
		"amend keeps the person as author": testCommit(personPRPerson, personPRPerson, "msg", 1),
		"--author= someone else":           testCommit("Someone <someone@example.com>", personPRLane, "msg", 1),
		"changed user.name":                testCommit("Not A Lane <x@example.com>", "Not A Lane <x@example.com>", "msg", 1),
		"committer-only lane commit":       testCommit(personPRPerson, personPRLane, "msg", 1),
	} {
		t.Run(name, func(t *testing.T) {
			p, calls, _ := personPRProxy(personPRJSON, nil)
			reason := runPersonPRCheck(t, p, testPackBody(t, [2]any{1, commit}))
			if !strings.Contains(reason, "#42") {
				t.Fatalf("a lane push to a person's PR branch must be refused whatever the commit says, got %q", reason)
			}
			if atomic.LoadInt32(calls) != 1 {
				t.Fatalf("lookups = %d, want 1", atomic.LoadInt32(calls))
			}
		})
	}
}

// Every branch in a multi-ref push is checked; tags are never looked up.
func TestPersonPRPushRefusalMultiRefAndTags(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p := newTestProxy()
	var urls []string
	p.referenceLookup = func(url, token string) ([]byte, error) {
		if !strings.Contains(url, "/pulls?") {
			return []byte(personPRRepoJSON), nil
		}
		urls = append(urls, url)
		if strings.Contains(url, "head=o%3Aperson") {
			return []byte(personPRJSON), nil
		}
		return []byte(`[]`), nil
	}
	body := testPushCommands(t, []string{
		zeroOID + " " + newOID + " refs/tags/v1",
		zeroOID + " " + newOID + " refs/heads/mine",
		oldOID + " " + newOID + " refs/heads/person",
	})
	reason := runPersonPRCheck(t, p, body)
	if !strings.Contains(reason, "refs/heads/person") {
		t.Fatalf("the person's branch in a multi-ref push must be refused, got %q", reason)
	}
	if len(urls) != 2 {
		t.Fatalf("lookups = %v, want one per branch and none for the tag", urls)
	}

	tagsOnly, _, _ := personPRProxy(personPRJSON, nil)
	calls := int32(0)
	tagsOnly.referenceLookup = func(string, string) ([]byte, error) {
		atomic.AddInt32(&calls, 1)
		return []byte(personPRJSON), nil
	}
	if reason := runPersonPRCheck(t, tagsOnly, testPushCommands(t, []string{zeroOID + " " + newOID + " refs/tags/v1"})); reason != "" {
		t.Fatalf("a tag-only push must pass, got %q", reason)
	}
	if calls != 0 {
		t.Fatalf("a tag-only push made %d lookups", calls)
	}
}

// A lookup that errors refuses the push (fail closed) with the push named.
func TestPersonPRPushRefusalFailedLookup(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy("", errors.New("GitHub answered 502"))
	reason := runPersonPRCheck(t, p, laneCommitPush(t))
	if !strings.Contains(reason, "could not confirm") || !strings.Contains(reason, "refs/heads/x") || !strings.Contains(reason, "502") {
		t.Fatalf("failed lookup must refuse with a clear reason, got %q", reason)
	}
}

// Malformed or overfull PR lists refuse instead of passing.
func TestPersonPRPushRefusalMalformedPRList(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	full := make([]string, pushPRLookupPage)
	for i := range full {
		full[i] = fmt.Sprintf(`{"number":%d,"user":{"login":"bot[bot]","type":"Bot"}}`, i+1)
	}
	for name, prs := range map[string]string{
		"not JSON":       `{`,
		"no number":      `[{"user":{"login":"andy","type":"User"}}]`,
		"no author":      `[{"number":42,"user":{}}]`,
		"more than page": "[" + strings.Join(full, ",") + "]",
	} {
		t.Run(name, func(t *testing.T) {
			p, _, _ := personPRProxy(prs, nil)
			if reason := runPersonPRCheck(t, p, laneCommitPush(t)); !strings.Contains(reason, "could not confirm") {
				t.Fatalf("malformed PR list must refuse, got %q", reason)
			}
		})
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
	req := pushReq(laneCommitPush(t))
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
	for name, guard := range map[string]ReviewThreadGuard{
		"OwnPR":      {OwnPR: func(string, int) (string, bool) { panic("audit store down") }},
		"HiveLogins": {HiveLogins: func() []string { panic("config store down") }},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, _ := personPRProxy(`[{"number":42,"user":{"login":"owner","type":"User"}}]`, nil)
			p.SetReviewThreadGuard(guard)
			if reason := runPersonPRCheck(t, p, laneCommitPush(t)); !strings.Contains(reason, "could not confirm") {
				t.Fatalf("failed ownership seam must refuse, got %q", reason)
			}
		})
	}
}

// The hive itself and non-push requests are never looked up. An
// unidentified caller is (#20837): its push onto a person's PR branch is
// refused like a lane's.
func TestPersonPRPushRefusalScope(t *testing.T) {
	p, calls, _ := personPRProxy(personPRJSON, nil)
	if reason := p.personPRPushRefusal(pushReq(laneCommitPush(t)), internalCallerName); reason != "" {
		t.Fatalf("the hive itself was refused: %q", reason)
	}
	get, _ := http.NewRequest(http.MethodGet, "https://github.com/o/r.git/info/refs", nil)
	if reason := p.personPRPushRefusal(get, "scanner"); reason != "" {
		t.Fatalf("a ref advertisement was refused: %q", reason)
	}
	if reason := p.personPRPushRefusal(nil, "scanner"); reason != "" {
		t.Fatalf("a nil request was refused: %q", reason)
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Fatalf("lookups = %d, want 0", atomic.LoadInt32(calls))
	}

	reason := p.personPRPushRefusal(pushReq(laneCommitPush(t)), "")
	if !strings.Contains(reason, "#42") {
		t.Fatalf("an unidentified caller's push onto a person's PR branch was not refused: %q", reason)
	}
	odd, _ := http.NewRequest(http.MethodPost, "https://github.com/git-receive-pack", bytes.NewReader(laneCommitPush(t)))
	if reason := p.personPRPushRefusal(odd, "scanner"); !strings.Contains(reason, "could not confirm") {
		t.Fatalf("a push whose repository cannot be read must refuse, got %q", reason)
	}
	bad := pushReq([]byte("zzzz"))
	if reason := p.personPRPushRefusal(bad, "scanner"); !strings.Contains(reason, "unreadable") {
		t.Fatalf("an unreadable command list must refuse, got %q", reason)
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

// Through the MITM loop, lane pushes onto a person's PR branch are refused
// with the push_person_pr reason and never reach GitHub: a lane-authored
// commit, a person-authored commit and an empty-pack fast-forward alike.
func TestProxyHTTPHostPushPersonPRRefused(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	for name, body := range map[string][]byte{
		"lane commit":             laneCommitPush(t),
		"person commit":           testPackBody(t, [2]any{1, testCommit(personPRPerson, personPRPerson, "msg", 1)}),
		"empty-pack fast-forward": testPushCommands(t, []string{oldOID + " " + newOID + " refs/heads/x"}),
	} {
		t.Run(name, func(t *testing.T) {
			p, _, _ := personPRProxy(personPRJSON, nil)
			h := newPushSignoffLoopHarnessFor(t, p)
			h.sendPush(body, "")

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
		})
	}
}

// A lane push to its own branch still forwards through the loop.
func TestProxyHTTPHostPushOwnBranchForwarded(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy(`[]`, nil)
	h := newPushSignoffLoopHarnessFor(t, p)
	h.sendPush(laneCommitPush(t), "")
	select {
	case <-h.forwarded:
	case <-time.After(5 * time.Second):
		t.Fatal("a lane push to a branch with no PR was not forwarded")
	}
}

// A push from a shallow clone lists "shallow <oid>" lines before its
// commands. They are skipped, so the command after them is still judged; a
// malformed shallow line still refuses.
func TestPersonPRPushRefusalShallowClone(t *testing.T) {
	p, calls, _ := personPRProxy(personPRJSON, nil)
	shallow := "shallow " + oldOID + "\n"
	cmd := oldOID + " " + newOID + " refs/heads/x\x00 report-status"
	body := []byte(fmt.Sprintf("%04x%s%04x%s0000", len(shallow)+4, shallow, len(cmd)+4, cmd))
	if reason := runPersonPRCheck(t, p, body); !strings.Contains(reason, "#42") {
		t.Fatalf("a shallow push onto a person's PR branch must be refused, got %q", reason)
	}
	if atomic.LoadInt32(calls) != 1 {
		t.Fatalf("lookups = %d, want 1", atomic.LoadInt32(calls))
	}
	bad := "shallow nothex"
	badBody := []byte(fmt.Sprintf("%04x%s%04x%s0000", len(bad)+4, bad, len(cmd)+4, cmd))
	// A refused push is not forwarded, so its body need not be restored.
	if reason := p.personPRPushRefusal(pushReq(badBody), "scanner"); !strings.Contains(reason, "unreadable") {
		t.Fatalf("a malformed shallow line must refuse, got %q", reason)
	}
}

// Close, push, reopen: a closed person's PR still guards its branch, because
// PRs in every state are looked up.
func TestPersonPRPushRefusalClosedPR(t *testing.T) {
	p, _, lastURL := personPRProxy(`[{"number":42,"state":"closed","user":{"login":"andy","type":"User"}}]`, nil)
	if reason := runPersonPRCheck(t, p, laneCommitPush(t)); !strings.Contains(reason, "#42") {
		t.Fatalf("a push to a closed person's PR branch must be refused, got %q", reason)
	}
	if u, _ := lastURL.Load().(string); !strings.Contains(u, "state=all") {
		t.Fatalf("lookup URL = %q, want state=all", u)
	}
}

// A push with more ref updates than the rule will look up is refused.
func TestPersonPRPushRefusalTooManyRefs(t *testing.T) {
	p, calls, _ := personPRProxy(`[]`, nil)
	cmds := make([]string, maxPushRefsChecked+1)
	for i := range cmds {
		cmds[i] = fmt.Sprintf("%s %s refs/heads/b%d", zeroOID, newOID, i)
	}
	if reason := runPersonPRCheck(t, p, testPushCommands(t, cmds)); !strings.Contains(reason, "split it") {
		t.Fatalf("an oversized push must be refused, got %q", reason)
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Fatalf("lookups = %d, want 0", atomic.LoadInt32(calls))
	}
}

// A reference repo's write Login is the owner's own account; a PR it opened
// by hand is a person's, so lanes may not push to it.
func TestPersonPRPushRefusalReferenceLoginIsAPerson(t *testing.T) {
	p, _, _ := personPRProxy(`[{"number":42,"user":{"login":"owner","type":"User"}}]`, nil)
	p.SetReferenceRepos([]ReferenceRepoPolicy{{Repo: "o/r", Login: "owner"}})
	if reason := runPersonPRCheck(t, p, laneCommitPush(t)); !strings.Contains(reason, "#42") {
		t.Fatalf("the owner's hand-made PR must count as a person's, got %q", reason)
	}
}

// git over HTTPS sends the token as the Basic password; the lookup uses it.
func TestReviewLookupTokenBasicAuth(t *testing.T) {
	p := newTestProxy()
	req := pushReq(nil)
	req.SetBasicAuth("x-access-token", "tok123")
	if got := p.reviewLookupToken(req, "scanner", "o/r"); got != "tok123" {
		t.Fatalf("token = %q, want the Basic password", got)
	}
}

// Bot ownership (#20638): only the hive's own App bot (or a configured hive
// login) counts as the hive. A PR another App opened, such as a coding agent
// a person assigned, is that person's and is refused.
func TestPersonPRPushRefusalThirdPartyBot(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	other := `[{"number":42,"user":{"login":"Copilot","type":"Bot"}}]`
	p, _, _ := personPRProxy(other, nil)
	p.SetAppBotIdentityFunc(func() (int64, string) { return 1, "hive-app[bot]" })
	if reason := runPersonPRCheck(t, p, laneCommitPush(t)); !strings.Contains(reason, "#42") || !strings.Contains(reason, "Copilot") {
		t.Fatalf("a third-party Bot PR must be refused, got %q", reason)
	}

	own, _, _ := personPRProxy(`[{"number":42,"user":{"login":"hive-app[bot]","type":"Bot"}}]`, nil)
	own.SetAppBotIdentityFunc(func() (int64, string) { return 1, "hive-app[bot]" })
	if reason := runPersonPRCheck(t, own, laneCommitPush(t)); reason != "" {
		t.Fatalf("the hive App bot's PR must pass, got %q", reason)
	}

	// A Bot PR the relay opened (audit trail) is still the hive's.
	relayed, _, _ := personPRProxy(other, nil)
	relayed.SetReviewThreadGuard(ReviewThreadGuard{OwnPR: func(repo string, number int) (string, bool) {
		return "scanner", repo == "o/r" && number == 42
	}})
	if reason := runPersonPRCheck(t, relayed, laneCommitPush(t)); reason != "" {
		t.Fatalf("a relay-opened PR must pass, got %q", reason)
	}
}

// githubRepoFake answers the person's-PR lookups from fixed tables: repos
// maps a slug to its GET /repos answer, prs maps "repo|head" to a PR list
// (default []). Every URL is recorded.
type githubRepoFake struct {
	repos map[string]string
	prs   map[string]string
	urls  []string
}

func (f *githubRepoFake) lookup(u, token string) ([]byte, error) {
	f.urls = append(f.urls, u)
	rest, ok := strings.CutPrefix(u, "https://api.github.com/repos/")
	if !ok {
		return nil, fmt.Errorf("unexpected URL %s", u)
	}
	if repo, query, isPulls := strings.Cut(rest, "/pulls?"); isPulls {
		q, err := url.ParseQuery(query)
		if err != nil {
			return nil, err
		}
		if prs, ok := f.prs[repo+"|"+q.Get("head")]; ok {
			return []byte(prs), nil
		}
		return []byte(`[]`), nil
	}
	if r, ok := f.repos[rest]; ok {
		return []byte(r), nil
	}
	return nil, errors.New("GitHub answered 404")
}

func (f *githubRepoFake) pullsCalls() int {
	n := 0
	for _, u := range f.urls {
		if strings.Contains(u, "/pulls?") {
			n++
		}
	}
	return n
}

// Renamed or transferred repositories and fork PRs (#20629): the lookup
// canonicalizes the slug with GET /repos and, for a fork, asks the parent
// and source for PRs from {fork-owner}:{branch}.
func TestPersonPRPushRefusalCanonicalRepoAndForks(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	cases := []struct {
		name      string
		fake      *githubRepoFake
		refused   string // substring of the reason; "" = allowed
		pullsWant int
	}{
		{
			name: "old slug answers a new full_name",
			fake: &githubRepoFake{
				repos: map[string]string{"o/r": `{"full_name":"neworg/renamed","fork":false}`},
				prs:   map[string]string{"neworg/renamed|neworg:x": personPRJSON},
			},
			refused:   "#42",
			pullsWant: 1,
		},
		{
			name: "fork PR into the parent",
			fake: &githubRepoFake{
				repos: map[string]string{"o/r": `{"full_name":"o/r","fork":true,"parent":{"full_name":"up/r"},"source":{"full_name":"up/r"}}`},
				prs:   map[string]string{"up/r|o:x": personPRJSON},
			},
			refused:   "#42",
			pullsWant: 2,
		},
		{
			name: "fork PR into the source of a fork of a fork",
			fake: &githubRepoFake{
				repos: map[string]string{"o/r": `{"full_name":"o/r","fork":true,"parent":{"full_name":"mid/r"},"source":{"full_name":"up/r"}}`},
				prs:   map[string]string{"up/r|o:x": personPRJSON},
			},
			refused:   "#42",
			pullsWant: 3,
		},
		{
			name: "renamed fork asks the parent under the canonical owner",
			fake: &githubRepoFake{
				repos: map[string]string{"o/r": `{"full_name":"neworg/r","fork":true,"parent":{"full_name":"up/r"},"source":{"full_name":"up/r"}}`},
				prs:   map[string]string{"up/r|neworg:x": personPRJSON},
			},
			refused:   "#42",
			pullsWant: 2,
		},
		{
			name:      "repository lookup fails",
			fake:      &githubRepoFake{},
			refused:   "could not confirm",
			pullsWant: 0,
		},
		{
			name:      "repository answer without full_name",
			fake:      &githubRepoFake{repos: map[string]string{"o/r": `{"fork":false}`}},
			refused:   "could not confirm",
			pullsWant: 0,
		},
		{
			name:      "fork without a readable parent",
			fake:      &githubRepoFake{repos: map[string]string{"o/r": `{"full_name":"o/r","fork":true}`}},
			refused:   "could not confirm",
			pullsWant: 0,
		},
		{
			name: "parent PR lookup fails",
			fake: &githubRepoFake{
				repos: map[string]string{"o/r": `{"full_name":"o/r","fork":true,"parent":{"full_name":"up/r"}}`},
				prs:   map[string]string{"up/r|o:x": `{`},
			},
			refused:   "could not confirm",
			pullsWant: 2,
		},
		{
			name:      "not renamed, not a fork: one PR lookup",
			fake:      &githubRepoFake{repos: map[string]string{"o/r": personPRRepoJSON}},
			pullsWant: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			p.referenceLookup = tc.fake.lookup
			reason := runPersonPRCheck(t, p, laneCommitPush(t))
			if tc.refused == "" && reason != "" {
				t.Fatalf("refused: %q", reason)
			}
			if !strings.Contains(reason, tc.refused) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.refused)
			}
			if got := tc.fake.pullsCalls(); got != tc.pullsWant {
				t.Fatalf("PR lookups = %d (%v), want %d", got, tc.fake.urls, tc.pullsWant)
			}
			if len(tc.fake.urls) == 0 || tc.fake.urls[0] != "https://api.github.com/repos/o/r" {
				t.Fatalf("first lookup = %v, want the repository canonicalization", tc.fake.urls)
			}
		})
	}
}

// The core lookup needs no *http.Request, so the control-plane push relay can
// reuse it with its own GET.
func TestBranchHeadPRsPlainLookup(t *testing.T) {
	fake := &githubRepoFake{
		repos: map[string]string{"o/r": `{"full_name":"o/r","fork":true,"parent":{"full_name":"up/r"}}`},
		prs:   map[string]string{"up/r|o:x": personPRJSON},
	}
	prs, err := branchHeadPRs(func(u string) ([]byte, error) { return fake.lookup(u, "") }, "https://api.github.com", "o/r", "x")
	if err != nil || len(prs) != 1 || prs[0].repo != "up/r" || prs[0].pr.Number != 42 {
		t.Fatalf("branchHeadPRs = %+v, %v; want #42 in up/r", prs, err)
	}
}
