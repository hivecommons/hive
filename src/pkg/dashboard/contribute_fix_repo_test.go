package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// fixRepoTestConfig manages myorg/repo1 (the issue's repository) and
// myorg/vexa (a sibling managed repository a fix can belong to).
func fixRepoTestConfig(s *Server) {
	s.deps.Config.Project.Repos = []string{"repo1", "vexa"}
}

// fixRepoIssueStatus installs one actionable issue in myorg/repo1 whose body
// is body.
func fixRepoIssueStatus(s *Server, body string) {
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{
		{
			Name: "repo1",
			Full: "myorg/repo1",
			ActionableIssues: []any{
				map[string]any{
					"number": float64(101),
					"title":  "Finding about another repository",
					"body":   body,
					"url":    "https://github.com/myorg/repo1/issues/101",
					"author": "someone-else",
				},
			},
		},
	}}
	s.statusMu.Unlock()
}

// recordingAppAuth is an AppAuth whose installation-token endpoint records
// the repository list every mint asked for, so a test can assert which
// repository a task credential was scoped to.
func recordingAppAuth(t *testing.T) (*ghpkg.AppAuth, *[]([]string)) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	keyFile := filepath.Join(t.TempDir(), "app-key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	var mu sync.Mutex
	var asked []([]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Repositories []string `json:"repositories"`
		}
		_ = json.Unmarshal(body, &req)
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/access_tokens") {
			mu.Lock()
			asked = append(asked, req.Repositories)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"tok-%s","expires_at":%q}`, req.Repositories, time.Now().Add(wsTokenTTL).UTC().Format(time.RFC3339))
	}))
	t.Cleanup(srv.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	auth, err := ghpkg.NewAppAuthWithCache(1, 2, keyFile, filepath.Join(t.TempDir(), "token.cache"), logger, srv.URL)
	if err != nil {
		t.Fatalf("NewAppAuthWithCache: %v", err)
	}
	return auth, &asked
}

// noteRecorder is a planIssueCommenter that records the comments it is asked
// to post.
type noteRecorder struct {
	mu       sync.Mutex
	posted   []string
	failNext bool
}

func (r *noteRecorder) CreateIssueComment(_ context.Context, repo string, number int, body string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext {
		r.failNext = false
		return fmt.Errorf("post failed")
	}
	r.posted = append(r.posted, fmt.Sprintf("%s#%d: %s", repo, number, body))
	return nil
}

func (r *noteRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.posted)
}

func (r *noteRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.posted) == 0 {
		return ""
	}
	return r.posted[len(r.posted)-1]
}

// TestFixRepositoryFromBody: the declaration is a line-anchored directive,
// not prose.
func TestFixRepositoryFromBody(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{name: "plain", body: "Fix repository: myorg/vexa", want: "myorg/vexa"},
		{name: "hyphenated key", body: "fix-repo: myorg/vexa", want: "myorg/vexa"},
		{name: "bold with backticks", body: "**Fix repo:** `myorg/vexa`", want: "myorg/vexa"},
		{name: "short key", body: "Fix: myorg/vexa", want: "myorg/vexa"},
		{name: "after a sentence", body: "Issues are off there. Fix repository: myorg/vexa (see the links).", want: "myorg/vexa"},
		{name: "trailing period", body: "Fix repository: myorg/vexa.", want: "myorg/vexa"},
		{name: "dotted names", body: "Fix repository: my.name.vexa/my.repo.name", want: "my.name.vexa/my.repo.name"},
		{name: "list item", body: "- Fix repository: myorg/vexa\n- other", want: "myorg/vexa"},
		{name: "malformed url value is carried, not dropped", body: "Fix repository: https://evil.example/x", want: "https://evil.example/x"},
		{name: "malformed url behind the short key is prose", body: "Fix: https://evil.example/x"},
		{name: "cross-reference behind the short key is prose", body: "Fix: myorg/vexa#141"},
		{name: "path behind the short key is prose", body: "Fix: cmd/foo/bar.go"},
		{name: "malformed value behind the explicit hyphen key is carried", body: "fix-repo: myorg/vexa#141", want: "myorg/vexa#141"},
		{name: "prose mention is not a directive", body: "The fix repository for this is not decided yet."},
		{name: "no colon", body: "Fix repository myorg/vexa"},
		{name: "bare repo is not a slug", body: "Fix repository: vexa"},
		{name: "bare repo behind the short key is not a slug", body: "Fix: vexa"},
		{name: "short-key prose does not shadow a later explicit declaration", body: "Fix: cmd/foo/bar.go\n\nFix repository: myorg/vexa", want: "myorg/vexa"},
		{name: "short-key cross-reference does not shadow a later explicit declaration", body: "Fix: myorg/vexa#141\n\nFix repository: myorg/vexa", want: "myorg/vexa"},
		{name: "a valueless key does not shadow a later declaration", body: "Fix repository: vexa\n\nFix repository: myorg/vexa", want: "myorg/vexa"},
		{name: "leftmost value-yielding declaration wins", body: "Fix: myorg/vexa\n\nFix repository: myorg/other", want: "myorg/vexa"},
		{name: "an early malformed explicit declaration is carried, not skipped", body: "Fix repository: https://evil.example/x\nFix repository: myorg/vexa", want: "https://evil.example/x"},
		{name: "empty body", body: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fixRepositoryFromBody(tc.body); got != tc.want {
				t.Fatalf("fixRepositoryFromBody(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

// TestResolveTaskFixRepo: text in an issue alone never widens a credential —
// only a repository the hive already manages resolves.
func TestResolveTaskFixRepo(t *testing.T) {
	cfg := &config.Config{Project: config.ProjectConfig{Org: "myorg", Repos: []string{"repo1", "vexa"}}}
	for _, tc := range []struct {
		name, body, issueRepo, wantRepo string
		wantErr                         bool
	}{
		{name: "no declaration", body: "ordinary issue", issueRepo: "myorg/repo1", wantRepo: ""},
		{name: "managed sibling", body: "Fix repository: myorg/vexa", issueRepo: "myorg/repo1", wantRepo: "myorg/vexa"},
		{name: "bare name is not a directive", body: "Fix repository: vexa", issueRepo: "myorg/repo1", wantRepo: ""},
		{name: "short-key cross-reference is prose, not a declaration", body: "Fix: myorg/vexa#141", issueRepo: "myorg/repo1", wantRepo: ""},
		{name: "short-key path is prose, not a declaration", body: "Fix: cmd/foo/bar.go", issueRepo: "myorg/repo1", wantRepo: ""},
		{name: "same repository as the issue is ordinary", body: "Fix repository: myorg/repo1", issueRepo: "myorg/repo1", wantRepo: ""},
		{name: "unmanaged repository refused", body: "Fix repository: other/target", issueRepo: "myorg/repo1", wantErr: true},
		{name: "malformed slug refused", body: "Fix repository: https://evil.example/x", issueRepo: "myorg/repo1", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, err := resolveTaskFixRepo(cfg, tc.body, tc.issueRepo)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected a refusal for %q, got %q", tc.body, repo)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if repo != tc.wantRepo {
				t.Fatalf("resolveTaskFixRepo = %q, want %q", repo, tc.wantRepo)
			}
		})
	}
	// A declaration with no configuration to verify it against is refused,
	// never honoured on trust.
	if _, err := resolveTaskFixRepo(nil, "Fix repository: myorg/vexa", "myorg/repo1"); err == nil {
		t.Fatal("a declaration with no config must be refused")
	}
}

// TestResolveTaskFixRepo_ForgeRestriction: a target on a forge the hive
// cannot start a task session for is refused at resolution, before any
// worker is handed the item.
func TestResolveTaskFixRepo_ForgeRestriction(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "myorg",
			Repos: []string{"repo1", "vexa", "gitlabone"},
			RepoPolicies: []config.RepoPolicy{
				{Repo: "myorg/gitlabone", Forge: "gitlab"},
			},
		},
	}
	if _, err := resolveTaskFixRepo(cfg, "Fix repository: myorg/gitlabone", "myorg/repo1"); err == nil {
		t.Fatal("a GitLab fix repository must be refused: no task session can be started for it")
	}
	// A GitHub issue may not route its fix to a Forgejo managed repository
	// either: the relay would run the session as a GitHub task holding a
	// Forgejo credential — the undeliverable dead end this feature exists to
	// remove, so the declaration is refused at resolution (review on #28886).
	forgejoCfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "myorg",
			Repos: []string{"repo1", "vexa", "forgeone"},
			RepoPolicies: []config.RepoPolicy{
				{Repo: "myorg/forgeone", Forge: "forgejo"},
			},
		},
	}
	if _, err := resolveTaskFixRepo(forgejoCfg, "Fix repository: myorg/forgeone", "myorg/repo1"); err == nil {
		t.Fatal("a cross-forge fix repository must be refused: the relay runs the session as the issue's forge")
	}
}

// TestSelectTask_FixRepoDeclarationMintsForTargetRepo is the acceptance test
// for the delivery path: an issue in repository A whose fix belongs to
// managed repository B hands the worker a credential scoped to B (and to
// nothing else), and the prompt sends the work to B.
func TestSelectTask_FixRepoDeclarationMintsForTargetRepo(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Issues are disabled on the target. Fix repository: myorg/vexa")
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth

	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %+v", msg)
	}
	// The assignment keeps naming the ISSUE; the fix target rides along.
	if msg.Repo != "myorg/repo1" || msg.Number != 101 {
		t.Fatalf("expected the issue's own repo/number, got %s#%d", msg.Repo, msg.Number)
	}
	if msg.FixRepo != "myorg/vexa" || msg.FixForge != "github" {
		t.Fatalf("expected fix repo myorg/vexa (github), got %q (%q)", msg.FixRepo, msg.FixForge)
	}
	// The credential was minted for the fix repository alone.
	if len(*asked) != 1 || len((*asked)[0]) != 1 || (*asked)[0][0] != "vexa" {
		t.Fatalf("expected exactly one mint scoped to [vexa], got %v", *asked)
	}
	// The prompt sends the work to the fix repository, not the issue's.
	if !strings.Contains(msg.Prompt, "its fix belongs in myorg/vexa") {
		t.Fatalf("prompt does not name the fix repository: %q", msg.Prompt)
	}
	// The prompt's WORK instructions name the fix repository — the checkout
	// and the PR both target it — and never send the work back to the issue's
	// own repository (review on #28886: the earlier form was satisfiable by
	// any mention of the slug).
	if !strings.Contains(msg.Prompt, "gh repo clone myorg/vexa") && !strings.Contains(msg.Prompt, "gh repo fork myorg/vexa") {
		t.Fatalf("prompt does not check out the fix repository: %q", msg.Prompt)
	}
	if !strings.Contains(msg.Prompt, "gh pr create --repo myorg/vexa") && !strings.Contains(msg.Prompt, "open the PR against myorg/vexa") {
		t.Fatalf("prompt does not open the PR in the fix repository: %q", msg.Prompt)
	}
	if strings.Contains(msg.Prompt, "gh pr create --repo myorg/repo1") {
		t.Fatalf("prompt must not open the PR in the issue's repository: %q", msg.Prompt)
	}
	// The connection's task fences the credential on the fix repository, so
	// the heartbeat refresh re-mints for it too.
	hub.mu.RLock()
	var held *ContributorConnection
	for _, c := range hub.connections {
		if c.currentTask != nil && c.currentTask.TaskID == msg.TaskID {
			held = c
		}
	}
	hub.mu.RUnlock()
	if held == nil {
		t.Fatalf("no connection holds task %s", msg.TaskID)
	}
	held.mu.Lock()
	repo, forge := held.currentTask.taskCredentialTarget()
	held.mu.Unlock()
	if repo != "myorg/vexa" || forge != "github" {
		t.Fatalf("credential target = %s (%s), want myorg/vexa (github)", repo, forge)
	}
	// The lease persists the target, so a resume re-mints for it.
	lease := hub.lookupLease("c-alice", msg.TaskID, "myorg/repo1", 101, msg.TaskGen, time.Now())
	if lease == nil {
		t.Fatalf("no lease for task %s", msg.TaskID)
	}
	if lrepo, _ := lease.leaseCredentialTarget(); lrepo != "myorg/vexa" {
		t.Fatalf("lease credential target = %s, want myorg/vexa", lrepo)
	}
}

// TestSelectTask_FixRepoUnmanagedWithholdsIssueAndNotesOnce is the refusal
// path: a declaration naming a repository the hive does not manage withholds
// the issue from every pass and posts ONE note naming the missing access —
// the issue is never handed to a worker that would stop at the same 403.
func TestSelectTask_FixRepoUnmanagedWithholdsIssueAndNotesOnce(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/notmanaged")
	rec := &noteRecorder{}
	hub.claimCommenter = rec

	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("expected no_matching_work, got %+v", msg)
	}
	if msg.Filtered[filterFixRepoUnavailable] != 1 {
		t.Fatalf("expected one fix_repo_unavailable filter count, got %v", msg.Filtered)
	}
	if !strings.Contains(msg.Message, "cannot start a task session") {
		t.Fatalf("the refusal should name the missing access, got %q", msg.Message)
	}
	if rec.count() != 1 {
		t.Fatalf("expected exactly one note on the issue, got %d", rec.count())
	}
	note := rec.last()
	if !strings.Contains(note, "myorg/notmanaged") || !strings.Contains(note, "cannot start a task session") {
		t.Fatalf("the note should name the repository and the missing access, got %q", note)
	}
	// A second worker is not handed the issue and the note is not repeated.
	msg = hub.selectTask(lockScopeConn(hub, "bob", "c-bob"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("expected the issue to stay withheld, got %+v", msg)
	}
	if rec.count() != 1 {
		t.Fatalf("the note must be posted once, got %d", rec.count())
	}
	// Honouring the declaration later re-offers the issue: add the
	// repository to the managed set and the filter lifts.
	s.deps.Config.Project.Repos = []string{"repo1", "vexa", "notmanaged"}
	fixRepoIssueStatusReload(s, "Fix repository: myorg/notmanaged", 102)
	hub.fixRepoNotedMu.Lock()
	hub.fixRepoNoted = nil
	hub.fixRepoNotedMu.Unlock()
	msg = hub.selectTask(lockScopeConn(hub, "carol", "c-carol"))
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected the issue to be offerable once the repository is managed, got %+v", msg)
	}
}

// fixRepoIssueStatusReload re-installs the same single-issue status under a
// fresh issue number (so the completed-task cooldown of an earlier assignment
// in the same test cannot hold it) or the same one (for tests that need the
// ITEM, not a new one).
func fixRepoIssueStatusReload(s *Server, body string, number int) {
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = []any{
		map[string]any{
			"number": float64(number),
			"title":  "Finding about another repository",
			"body":   body,
			"url":    fmt.Sprintf("https://github.com/myorg/repo1/issues/%d", number),
			"author": "someone-else",
		},
	}
	s.statusMu.Unlock()
}

// TestSelectTask_FixRepoUnmintableTargetWithholdsIssue: when the target IS
// managed but no credential can be minted for it, the issue is withheld
// while the exclusion holds — not re-offered to the next worker to fail at
// the same place.
func TestSelectTask_FixRepoUnmintableTargetWithholdsIssue(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
	rec := &noteRecorder{}
	hub.claimCommenter = rec
	hub.markRepoUnmintable("myorg/vexa", time.Now())

	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("expected no_matching_work, got %+v", msg)
	}
	if msg.Filtered[filterFixRepoUnavailable] != 1 {
		t.Fatalf("expected one fix_repo_unavailable filter count, got %v", msg.Filtered)
	}
	if rec.count() != 1 || !strings.Contains(rec.last(), "myorg/vexa") {
		t.Fatalf("expected one note naming the target, got %d notes", rec.count())
	}
	// Still withheld for the next worker, note not repeated.
	msg = hub.selectTask(lockScopeConn(hub, "bob", "c-bob"))
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("expected the issue to stay withheld, got %+v", msg)
	}
	if rec.count() != 1 {
		t.Fatalf("the note must be posted once, got %d", rec.count())
	}
}

// TestSelectTask_FixRepoNoteRetriedAfterFailedPost: a failed post does not
// mark the note delivered — the next pass retries it, so the issue never
// sits silent.
func TestSelectTask_FixRepoNoteRetriedAfterFailedPost(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/notmanaged")
	rec := &noteRecorder{failNext: true}
	hub.claimCommenter = rec

	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("expected the issue withheld, got %+v", msg)
	}
	if rec.count() != 0 {
		t.Fatalf("the failed post must not count as delivered, got %d", rec.count())
	}
	msg = hub.selectTask(lockScopeConn(hub, "bob", "c-bob"))
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("expected the issue withheld, got %+v", msg)
	}
	if rec.count() != 1 {
		t.Fatalf("the note must be retried on the next pass, got %d", rec.count())
	}
}

// TestSelectTask_FixRepoNoteNotReArmedByReasonChange: the note is one-shot
// per ITEM, not per reason — the reason embeds the issue body's declared
// value, so keying on it would let editing the body re-post the note without
// bound (review on #28886).
func TestSelectTask_FixRepoNoteNotReArmedByReasonChange(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/notmanaged")
	rec := &noteRecorder{}
	hub.claimCommenter = rec

	if msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice")); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("expected the issue withheld, got %+v", msg)
	}
	if rec.count() != 1 {
		t.Fatalf("expected exactly one note, got %d", rec.count())
	}
	// The declaration changes to a different unmanaged repository on the SAME
	// issue: a new reason for the same item must not re-arm the note.
	fixRepoIssueStatusReload(s, "Fix repository: myorg/alsonotmanaged", 101)
	if msg := hub.selectTask(lockScopeConn(hub, "bob", "c-bob")); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("expected the issue still withheld, got %+v", msg)
	}
	if rec.count() != 1 {
		t.Fatalf("a changed reason must not re-post the one-shot note, got %d notes", rec.count())
	}
}

// TestFixRepoWithheldCommentSanitizesDeclaredValue: the declared value and
// the reason both originate in issue-body text; neither may carry markdown
// into a comment posted under the hive's identity (review on #28886).
func TestFixRepoWithheldCommentSanitizesDeclaredValue(t *testing.T) {
	got := fixRepoWithheldComment(fixRepoWithheld{
		repo: "myorg/repo1", number: 101,
		declared: "x/y`@victim",
		reason:   "repository x/y`@victim is not managed: x/y`@victim",
	})
	if strings.ContainsRune(got, '`') {
		t.Fatalf("an interior backtick must not survive into the note: %q", got)
	}
	// The value stays readable (quoted, backtick neutralised) so a person can
	// still see what the issue declared.
	if !strings.Contains(got, "x/y'@victim") {
		t.Fatalf("the note should still name the declared value readably: %q", got)
	}
}

// TestTaskCredentialTargetFencesRefresh: the heartbeat refresh fence names
// the fix repository, so a re-mint targets the repository the assignment
// minted for and no other.
func TestTaskCredentialTargetFencesRefresh(t *testing.T) {
	c := &ContributorConnection{
		currentTask: &WSTaskAssign{
			TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github",
			FixRepo: "myorg/vexa", FixForge: "github",
		},
		tokenMintedAt: time.Now().Add(-wsTokenRefreshPeriod - time.Minute),
	}
	_, fence, due := tokenRefreshSnapshot(c, time.Now())
	if !due {
		t.Fatal("expected the refresh to be due")
	}
	if fence.repo != "myorg/vexa" || fence.forge != "github" {
		t.Fatalf("refresh fence = %s (%s), want myorg/vexa (github)", fence.repo, fence.forge)
	}
	// The fence matches the task it was built from…
	c.credentialDelivered = false
	c.pendingToken = "tok"
	if !credentialFenceMatches(c, fence, "tok") {
		t.Fatal("the fence must match the task it was built from")
	}
	// …and a task whose fix target moved on does not match the stale fence.
	c.currentTask.FixRepo = "myorg/other"
	if credentialFenceMatches(c, fence, "tok") {
		t.Fatal("a fence for another credential target must not match")
	}
}

// TestResumeTaskTokenMintsForLeaseFixTarget: a resumed fix-repository task
// re-mints for the repository the fix belongs to, not the issue's.
func TestResumeTaskTokenMintsForLeaseFixTarget(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	// The resume path re-mints for a task the connection already holds; arm
	// the matching currentTask exactly as the task_progress resume does.
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{
		TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github",
	}
	conn.mu.Unlock()
	lease := &taskLease{
		identity: "c-alice", taskID: "ct-1", tier: "contributor",
		repo: "myorg/repo1", forge: "github", number: 101,
		fixRepo: "myorg/vexa", fixForge: "github",
	}
	hub.resumeTaskToken(conn, lease)
	if len(*asked) != 1 || len((*asked)[0]) != 1 || (*asked)[0][0] != "vexa" {
		t.Fatalf("expected the resume to mint for [vexa], got %v", *asked)
	}
	// The refreshed credential reached the relay as a token_refresh frame.
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after resumed mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the resumed session must receive the refreshed credential")
	}
}

// TestFixRepoWithheldComment: the note names the declared repository and the
// reason, and carries the machine marker.
func TestFixRepoWithheldComment(t *testing.T) {
	got := fixRepoWithheldComment(fixRepoWithheld{
		repo: "myorg/repo1", number: 101, declared: "myorg/vexa", reason: "not managed",
	})
	for _, want := range []string{"<!-- hive:fix-repo-withheld -->", "myorg/vexa", "not managed", "No worker is offered this issue"} {
		if !strings.Contains(got, want) {
			t.Fatalf("comment missing %q: %q", want, got)
		}
	}
}

// TestRecordCompletionPRClaimAcceptsFixRepoPR: the PR a fix-repository task
// opens lives in the fix repository; the claim it backs stays on the ISSUE,
// with the PR recorded against the repository it was opened in (review on
// #28886: without this, every delivered fix-repo PR failed the ledger's
// repo comparison and the claim was not held for it).
func TestRecordCompletionPRClaimAcceptsFixRepoPR(t *testing.T) {
	hub, s := covK2Hub(t)
	var recorded []ghpkg.IssueClaim
	s.deps.RecordIssueClaim = func(c ghpkg.IssueClaim) error {
		recorded = append(recorded, c)
		return nil
	}
	task := &WSTaskAssign{
		TaskID: "t-1", Kind: "issue", SourceType: "github",
		Repo: "myorg/repo1", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github",
	}
	// A PR in the fix repository is this task's PR.
	hub.recordCompletionPRClaim(task, "https://github.com/myorg/vexa/pull/7", "alice", ghpkg.PRVerification{Verified: true})
	if len(recorded) != 1 {
		t.Fatalf("expected the fix-repo PR recorded, got %d claims", len(recorded))
	}
	c := recorded[0]
	if c.Repo != "myorg/repo1" || c.Issue != 101 || c.PRRepo != "myorg/vexa" || c.PRNumber != 7 {
		t.Fatalf("claim = %+v, want the issue claimed for a PR in myorg/vexa", c)
	}
	// A PR in the issue's repository is NOT this task's PR: the work was
	// routed elsewhere, so a PR opened where the issue lives belongs to
	// another task.
	recorded = nil
	hub.recordCompletionPRClaim(task, "https://github.com/myorg/repo1/pull/9", "alice", ghpkg.PRVerification{Verified: true})
	if len(recorded) != 0 {
		t.Fatalf("a PR in the issue's repository must not claim a fix-repo task, got %+v", recorded)
	}
}

// TestSelectTask_FixRepoTargetObeysRepoGates is the review follow-up for the
// security finding on #28829: a declaration routes the work, never the
// gates. Every repository-level gate the issue's own repository passes must
// also hold for the repository the credential is scoped to — an issue in an
// offered repository whose declared fix repository is switched off, archived
// or outside this relay's acknowledged scope is filtered under the same key
// the repository loop uses, counted for the relay, never noted on the issue
// (the gates speak for the hive's and the connection's state, not the
// declaration), and no lease or mint happens for the target.
func TestSelectTask_FixRepoTargetObeysRepoGates(t *testing.T) {
	t.Run("switched-off fix repository", func(t *testing.T) {
		hub, s := covK2Hub(t)
		fixRepoTestConfig(s)
		fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
		s.deps.Config.Hub.DisabledRepos = []string{"myorg/vexa"}
		rec := &noteRecorder{}
		hub.claimCommenter = rec
		auth, asked := recordingAppAuth(t)
		s.deps.GHAppAuth = auth

		msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
		if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
			t.Fatalf("expected no_matching_work, got %+v", msg)
		}
		if msg.Filtered[filterDisabledRepo] != 1 {
			t.Fatalf("expected one disabled_repo count for the fix repository, got %v", msg.Filtered)
		}
		if len(*asked) != 0 {
			t.Fatalf("no credential may be minted for a switched-off fix repository, got %v", *asked)
		}
		if rec.count() != 0 {
			t.Fatalf("a repository-gate refusal is counted, not noted on the issue, got %d notes", rec.count())
		}
	})

	t.Run("archived fix repository", func(t *testing.T) {
		hub, s := covK2Hub(t)
		fixRepoTestConfig(s)
		fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
		hub.noteRepoArchived("myorg/vexa")
		rec := &noteRecorder{}
		hub.claimCommenter = rec
		auth, asked := recordingAppAuth(t)
		s.deps.GHAppAuth = auth

		msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
		if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
			t.Fatalf("expected no_matching_work, got %+v", msg)
		}
		if msg.Filtered[filterArchivedRepo] != 1 {
			t.Fatalf("expected one archived_repo count for the fix repository, got %v", msg.Filtered)
		}
		if len(*asked) != 0 {
			t.Fatalf("no credential may be minted for an archived fix repository, got %v", *asked)
		}
		if rec.count() != 0 {
			t.Fatalf("a repository-gate refusal is counted, not noted on the issue, got %d notes", rec.count())
		}
	})

	t.Run("fix repository outside the relay's acknowledged scope", func(t *testing.T) {
		hub, s := covK2Hub(t)
		fixRepoTestConfig(s)
		fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
		rec := &noteRecorder{}
		hub.claimCommenter = rec
		auth, asked := recordingAppAuth(t)
		s.deps.GHAppAuth = auth

		// The relay acknowledged only the issue's repository, so the
		// credential may not be scoped to the fix repository for it.
		scoped := lockScopeConn(hub, "alice", "c-alice")
		ackScope(scoped, 1, repoScopeModeSelected, "github/github.com/myorg/repo1")
		msg := hub.selectTask(scoped)
		if msg == nil || msg.Type != "task_unavailable" {
			t.Fatalf("expected the issue withheld for the scoped relay, got %+v", msg)
		}
		if msg.Filtered[filterRepoOutOfScope] != 1 {
			t.Fatalf("expected one repo_out_of_scope count for the fix repository, got %v", msg.Filtered)
		}
		if len(*asked) != 0 {
			t.Fatalf("no credential may be minted outside the acknowledged scope, got %v", *asked)
		}
		if rec.count() != 0 {
			t.Fatalf("a per-connection gate must not post a global issue note, got %d notes", rec.count())
		}
		// The scope gate is per connection: a relay that acknowledged the
		// fix repository too is still offered the issue.
		wider := lockScopeConn(hub, "bob", "c-bob")
		ackScope(wider, 1, repoScopeModeSelected,
			"github/github.com/myorg/repo1", "github/github.com/myorg/vexa")
		msg = hub.selectTask(wider)
		if msg == nil || msg.Type != "task_assign" {
			t.Fatalf("expected the issue offered to a relay that acknowledged the fix repository, got %+v", msg)
		}
		if msg.FixRepo != "myorg/vexa" {
			t.Fatalf("expected the fix target to ride along, got %+v", msg.FixRepo)
		}
	})
}

// TestSelectTask_FixRepoArchivedForkWithholdsIssue is the #28942 review
// follow-up on #28935: the dispatch check reads the fork of the repository
// the credential is scoped to — the FIX repository — and caches the archived
// answer under that key, while the scan's repository-loop skip consults only
// the issue's own repository. Without the per-issue fix-repository gate the
// rolled-back hand-out was re-offered and rolled back again up to the retry
// cap, minting a credential each round; with it the rescan withholds the
// issue under fork_archived, the idle message names the fork of the fix
// repository, and a contributor with a writable fork is still offered the
// work.
func TestSelectTask_FixRepoArchivedForkWithholdsIssue(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	hub.forkRepoReaderHook = &stubForkReader{repos: map[string]forge.Repo{
		"walled/vexa": {FullName: "walled/vexa", Archived: true, Parent: "myorg/vexa"},
	}}

	msg := hub.selectTask(lockScopeConn(hub, "walled", "c-walled"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("expected no_matching_work, got %+v", msg)
	}
	if msg.Filtered[filterForkArchived] != 1 {
		t.Fatalf("expected one fork_archived count for the fix repository, got %v", msg.Filtered)
	}
	for _, want := range []string{"walled/vexa", "myorg/vexa", "archived", "Unarchive"} {
		if !strings.Contains(msg.Message, want) {
			t.Errorf("the message must name %q, got %q", want, msg.Message)
		}
	}
	// Exactly one hand-out was attempted: the rollback must not loop on the
	// same issue up to the retry cap.
	if len(*asked) != 1 {
		t.Fatalf("expected exactly one mint before the fork is known archived, got %d", len(*asked))
	}
	// A contributor with a writable fork of the fix repository is still
	// offered the issue.
	msg = hub.selectTask(lockScopeConn(hub, "other", "c-other"))
	if msg == nil || msg.Type != "task_assign" || msg.FixRepo != "myorg/vexa" {
		t.Fatalf("another contributor must still be offered the issue, got %+v", msg)
	}
}

// TestFixRepoSkipChangedCapDoesNotReArmNotedItem: at the dedupe cap one
// entry is evicted so a busy hive keeps the bound, but the eviction must
// run after the membership check — evicting first could evict the very item
// being asked about and re-arm its one-shot note (review on #28886).
func TestFixRepoSkipChangedCapDoesNotReArmNotedItem(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	hub.fixRepoNotedMu.Lock()
	hub.fixRepoNoted = make(map[string]struct{}, admissionSkipLogLimit)
	// admissionSkipLogLimit-1 filler entries plus the item under test put
	// the map exactly at the cap.
	for i := 0; i < admissionSkipLogLimit-1; i++ {
		hub.fixRepoNoted[fmt.Sprintf("myorg/repo1#%d", 1000+i)] = struct{}{}
	}
	// The item under test is already noted: the cap must not evict it and
	// let the note post a second time.
	const noted = "myorg/repo1#101"
	hub.fixRepoNoted[noted] = struct{}{}
	hub.fixRepoNotedMu.Unlock()

	if hub.fixRepoSkipChanged(noted) {
		t.Fatal("an item already noted must stay noted at the cap; the eviction re-armed the one-shot note")
	}
	// A fresh item at the cap still gets its first note: one entry is
	// evicted, the map is never wiped.
	if !hub.fixRepoSkipChanged("myorg/repo1#9999") {
		t.Fatal("a fresh item at the cap must still get its first note")
	}
	hub.fixRepoNotedMu.Lock()
	size := len(hub.fixRepoNoted)
	hub.fixRepoNotedMu.Unlock()
	if size != admissionSkipLogLimit {
		t.Fatalf("expected the map to hold the cap, got %d", size)
	}
}

// TestGitHubFixRepoPromptReferencesIssueForFixRepo is the GitHub half of the
// fix-repo prompt contract (review on #28886): the note's PR-body example
// must reference the issue in full — a bare repository slug is not a
// reference GitHub resolves — and, because the pull request is opened in the
// fix repository, the closing-keyword instruction must not ask for a
// short-form "Closes #N", which would point at an issue in the FIX
// repository instead of the issue's.
func TestGitHubFixRepoPromptReferencesIssueForFixRepo(t *testing.T) {
	ref := worksource.Ref{Repo: "myorg/repo1", Number: 101}
	prompt := buildTaskPromptForContributorWithIssue(ref, "Fix widgets", "", "", nil, false, "",
		taskPromptRepoHints{FixRepo: "myorg/vexa"})
	for _, want := range []string{
		"its fix belongs in myorg/vexa", // the note explains the two repositories
		"'Fixes myorg/repo1#101'",       // the note's example names the issue in full
		"gh repo fork myorg/vexa",       // the work instructions name the fix repository
		"gh pr create --repo myorg/vexa",
		"'Refs myorg/repo1#101'", // the closing instruction references, never closes
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("GitHub fix-repo prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "'Closes #101'") || strings.Contains(prompt, "'Fixes #101'") {
		t.Errorf("GitHub fix-repo prompt must not ask for a short-form closing keyword: %q", prompt)
	}
}

// TestForgejoFixRepoPromptCarriesNoteAndReference is the Forgejo half of the
// same contract (review on #28886: the note was dropped on that branch
// entirely, and no test built a Forgejo fix-repo prompt). The explanatory
// note must reach the Forgejo prompt — it names two different repositories,
// so without it the agent reads them as a mistake to correct — the work
// instructions name the fix repository while the issue read keeps naming the
// issue's, and the closing instruction references the issue rather than
// asking for a closing keyword a pull request in the fix repository cannot
// fulfil.
func TestForgejoFixRepoPromptCarriesNoteAndReference(t *testing.T) {
	ref := worksource.Ref{Repo: "myorg/repo1", Number: 101}
	prompt := buildTaskPromptForContributorWithIssue(ref, "Fix widgets", "", "", nil, false, "",
		taskPromptRepoHints{Forge: config.ForgeForgejo, Host: "https://forge.example", FixRepo: "myorg/vexa"})
	for _, want := range []string{
		"its fix belongs in myorg/vexa",          // the note explains the two repositories
		"'Fixes myorg/repo1#101'",                // the note's example names the issue in full
		"Clone https://forge.example/myorg/vexa", // the clone names the fix repository
		"/repos/myorg/vexa/pulls",                // the PR instruction names it too
		"GET /repos/myorg/repo1/issues/101",      // the issue read keeps naming the issue's
		"'Refs myorg/repo1#101'",                 // the closing instruction references, never closes
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("Forgejo fix-repo prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "'Closes #101'") {
		t.Errorf("Forgejo fix-repo prompt must not ask for a closing keyword: %q", prompt)
	}
}

// TestSelectTask_TokenRepoScopeModes covers the per-task push-token mint-scope
// gate hub.contribute_token_repo_scope on the ASSIGNMENT mint, for a
// fix-repository task (issue in myorg/repo1, fix in myorg/vexa): the absent
// key and task keep the C4 single-repo contract (the fix repository alone),
// task_and_fix_repo mints for both repositories, and all_managed mints for
// the managed set the contribute repositories endpoint serves (here
// myorg/repo1 from the status snapshot) with the credential target appended
// (hivecommons/hive#29468 follow-on).
func TestSelectTask_TokenRepoScopeModes(t *testing.T) {
	cases := []struct {
		name string
		mode string // "" leaves the key absent: the default.
		want []string
	}{
		{"absent key is the C4 single-repo default", "", []string{"vexa"}},
		{"task", config.TokenRepoScopeTask, []string{"vexa"}},
		{"task_and_fix_repo", config.TokenRepoScopeTaskAndFixRepo, []string{"vexa", "repo1"}},
		{"all_managed appends the target to the managed set", config.TokenRepoScopeAllManaged, []string{"repo1", "vexa"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, s := covK2Hub(t)
			fixRepoTestConfig(s)
			fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
			if tc.mode != "" {
				s.deps.Config.Hub.ContributeTokenRepoScope = tc.mode
			}
			auth, asked := recordingAppAuth(t)
			s.deps.GHAppAuth = auth

			msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
			if msg == nil || msg.Type != "task_assign" {
				t.Fatalf("expected task_assign, got %+v", msg)
			}
			if len(*asked) != 1 {
				t.Fatalf("expected exactly one mint, got %v", *asked)
			}
			if !slices.Equal((*asked)[0], tc.want) {
				t.Fatalf("mint scope = %v, want %v", (*asked)[0], tc.want)
			}
		})
	}
}

// TestSelectTask_TokenRepoScopeAllManagedFollowsEligibleSet: when the
// credential target is already inside the managed set the repositories
// endpoint serves, all_managed mints exactly that set — no duplicate entry
// for the target, and nothing beyond the eligible repositories.
func TestSelectTask_TokenRepoScopeAllManagedFollowsEligibleSet(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos, FrontendRepo{Name: "vexa", Full: "myorg/vexa"})
	s.statusMu.Unlock()
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeAllManaged
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth

	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %+v", msg)
	}
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"repo1", "vexa"}) {
		t.Fatalf("expected one mint over the eligible set [repo1 vexa], got %v", *asked)
	}
}

// TestSelectTask_TokenRepoScopeAllManagedIntersectsAcknowledgedScope: the
// all_managed widening is bounded by the connection's acknowledged repository
// scope (repo_scope_v1, #12805) — the security question the #29478 review
// parked. A relay that narrowed its selection to the issue and fix
// repositories is minted a credential covering exactly those, never the third
// managed repository the eligible set also serves: the selection loop's
// "before any lease or mint" filter and the mint read the same acknowledged
// scope, so the widened mode extends that contract instead of overriding it.
// The credential target is always covered even when the intersection is empty.
func TestSelectTask_TokenRepoScopeAllManagedIntersectsAcknowledgedScope(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos,
		FrontendRepo{Name: "vexa", Full: "myorg/vexa"},
		FrontendRepo{Name: "other", Full: "myorg/other"})
	s.statusMu.Unlock()
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeAllManaged
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth

	conn := lockScopeConn(hub, "alice", "c-alice")
	host := s.deps.Config.GitHub.Forge()
	ackScope(conn, 1, "selected",
		repoScopeID(repoScopeDefaultForge, host, "myorg/repo1"),
		repoScopeID(repoScopeDefaultForge, host, "myorg/vexa"))

	msg := hub.selectTask(conn)
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %+v", msg)
	}
	// The managed set is [repo1 vexa other]; the acknowledged scope drops
	// myorg/other, so the mint covers the intersection [repo1 vexa] — the
	// fix repository is the credential target and is already inside it.
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"repo1", "vexa"}) {
		t.Fatalf("expected one mint over the acknowledged intersection [repo1 vexa], got %v", *asked)
	}
}

// TestSelectTask_TokenRepoScopeAllManagedWithoutScopeCoversManagedSet: a
// connection that never sent repo_scope (an old relay, or mode "all") is
// unrestricted, so all_managed still covers the whole managed set — the
// intersection narrows only a relay that actually narrowed itself.
func TestSelectTask_TokenRepoScopeAllManagedWithoutScopeCoversManagedSet(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "")
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos,
		FrontendRepo{Name: "vexa", Full: "myorg/vexa"},
		FrontendRepo{Name: "other", Full: "myorg/other"})
	s.statusMu.Unlock()
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeAllManaged
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth

	// No repo_scope at all on the connection: the whole managed set is
	// covered, exactly as before the intersection existed.
	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %+v", msg)
	}
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"repo1", "vexa", "other"}) {
		t.Fatalf("expected one mint over the whole managed set [repo1 vexa other], got %v", *asked)
	}
}

// TestMintFixPushKeyIgnoresRepoScopeWidening: the lent rework push key keeps
// its one-repository contract (#25022) whatever hub.contribute_token_repo_scope
// is set to. The widening gate applies to issue-work task credentials; a key
// lent for one PR's rework is pinned to the task mode, so all_managed must
// not hand a rework relay a key for every managed repository.
func TestMintFixPushKeyIgnoresRepoScopeWidening(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "")
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos, FrontendRepo{Name: "vexa", Full: "myorg/vexa"})
	s.statusMu.Unlock()
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeAllManaged
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth

	tok, err := hub.mintFixPushKey("contributor", "myorg/repo1", "alice")
	if err != nil || tok == "" {
		t.Fatalf("lent key mint failed: %v (token %q)", err, tok)
	}
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"repo1"}) {
		t.Fatalf("the lent key must cover only the PR's repository [repo1] under all_managed, got %v", *asked)
	}
}

// TestResumeTaskToken_TokenRepoScopeTaskAndFixRepo: a resumed fix-repository
// task re-mints for BOTH repositories under task_and_fix_repo, so a reconnect
// cannot narrow the credential the assignment minted.
func TestResumeTaskToken_TokenRepoScopeTaskAndFixRepo(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeTaskAndFixRepo
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{
		TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github",
	}
	conn.mu.Unlock()
	lease := &taskLease{
		identity: "c-alice", taskID: "ct-1", tier: "contributor",
		repo: "myorg/repo1", forge: "github", number: 101,
		fixRepo: "myorg/vexa", fixForge: "github",
	}
	hub.resumeTaskToken(conn, lease)
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa", "repo1"}) {
		t.Fatalf("expected the resume to mint for [vexa repo1], got %v", *asked)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after resumed mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the resumed session must receive the refreshed credential")
	}
}

// TestResumeTaskToken_TokenRepoScopeAllManagedIntersectsAcknowledgedScope: a
// resumed all_managed task re-mints under the connection's CURRENT
// acknowledged repository scope, so a relay that re-acked a narrowed selection
// over the reconnect is not handed the whole managed set back; and when the
// narrowed scope no longer names the task's own credential target, the target
// still rides along — the intersection narrows the widening, never the C4
// single-repository guarantee the in-flight work needs.
func TestResumeTaskToken_TokenRepoScopeAllManagedIntersectsAcknowledgedScope(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "")
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos,
		FrontendRepo{Name: "vexa", Full: "myorg/vexa"},
		FrontendRepo{Name: "other", Full: "myorg/other"})
	s.statusMu.Unlock()
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeAllManaged
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	// The relay re-acked a selection that no longer includes the issue's
	// own repository: the intersection of the managed set [repo1 vexa
	// other] with [vexa] is [vexa], and the credential target (the fix
	// repository vexa) is inside it.
	host := s.deps.Config.GitHub.Forge()
	ackScope(conn, 1, "selected", repoScopeID(repoScopeDefaultForge, host, "myorg/vexa"))
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{
		TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github", TokenRepoScope: config.TokenRepoScopeAllManaged,
	}
	conn.mu.Unlock()
	lease := &taskLease{
		identity: "c-alice", taskID: "ct-1", tier: "contributor",
		repo: "myorg/repo1", forge: "github", number: 101,
		fixRepo: "myorg/vexa", fixForge: "github",
		scopeMode: config.TokenRepoScopeAllManaged,
	}
	hub.resumeTaskToken(conn, lease)
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa"}) {
		t.Fatalf("expected the resume to mint over the acknowledged intersection [vexa], got %v", *asked)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after resumed mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the resumed session must receive the refreshed credential")
	}
}

// TestResumeTaskToken_TokenRepoScopeAllManagedKeepsTargetOutsideScope: the
// credential target rides along even when the re-acked scope excludes it, so
// the narrowing never drops below the one repository the in-flight task must
// be able to push to.
func TestResumeTaskToken_TokenRepoScopeAllManagedKeepsTargetOutsideScope(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	fixRepoIssueStatus(s, "")
	s.statusMu.Lock()
	s.status.Repos = append(s.status.Repos,
		FrontendRepo{Name: "vexa", Full: "myorg/vexa"},
		FrontendRepo{Name: "other", Full: "myorg/other"})
	s.statusMu.Unlock()
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	// The re-acked selection names neither end of the task: the
	// intersection is empty, and the mint falls back to the credential
	// target alone rather than degrading to a broader credential.
	host := s.deps.Config.GitHub.Forge()
	ackScope(conn, 1, "selected", repoScopeID(repoScopeDefaultForge, host, "myorg/elsewhere"))
	lease := &taskLease{
		identity: "c-alice", taskID: "ct-1", tier: "contributor",
		repo: "myorg/repo1", forge: "github", number: 101,
		fixRepo: "myorg/vexa", fixForge: "github",
		scopeMode: config.TokenRepoScopeAllManaged,
	}
	hub.resumeTaskToken(conn, lease)
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa"}) {
		t.Fatalf("expected the resume to mint for the credential target alone [vexa], got %v", *asked)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after resumed mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the resumed session must receive the refreshed credential")
	}
}

// TestMaybeRefreshToken_TokenRepoScopeTaskAndFixRepo: the heartbeat re-mint
// honors the scope mode too. The refresh fence carries the issue's repository
// as the extra for a fix-repository task, so a mid-task refresh under
// task_and_fix_repo re-mints for BOTH repositories instead of quietly
// narrowing the credential back to one (the #29459 shape: a relay that
// completed cross-repo work and lost push access on refresh).
func TestMaybeRefreshToken_TokenRepoScopeTaskAndFixRepo(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeTaskAndFixRepo
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{
		TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github",
	}
	conn.tokenMintedAt = time.Now().Add(-wsTokenRefreshPeriod - time.Minute)
	conn.mu.Unlock()

	// The fence the refresh will build names the credential target and the
	// issue's repository as the extra.
	_, fence, due := tokenRefreshSnapshot(conn, time.Now())
	if !due {
		t.Fatal("expected the refresh to be due")
	}
	if fence.repo != "myorg/vexa" || fence.extraRepo != "myorg/repo1" {
		t.Fatalf("refresh fence = %s + %q, want myorg/vexa + myorg/repo1", fence.repo, fence.extraRepo)
	}

	hub.maybeRefreshToken(conn)
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa", "repo1"}) {
		t.Fatalf("expected the heartbeat refresh to mint for [vexa repo1], got %v", *asked)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after refreshed mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the refreshed credential must reach the relay")
	}
}

// TestSelectTask_PinsTokenRepoScopeOnAssignmentAndLease: the scope mode an
// assignment mints under is pinned on the assignment and recorded on the
// lease (#29478), so the heartbeat refresh fence and a post-reconnect resume
// re-mint under it rather than the live config.
func TestSelectTask_PinsTokenRepoScopeOnAssignmentAndLease(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	// Without a status snapshot selectTask cannot see the queue and answers
	// task_unavailable/hub_not_ready before the scope mode is ever read.
	fixRepoIssueStatus(s, "Fix repository: myorg/vexa")
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeTaskAndFixRepo
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth

	msg := hub.selectTask(lockScopeConn(hub, "alice", "c-alice"))
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %+v", msg)
	}
	hub.mu.RLock()
	var held *ContributorConnection
	for _, c := range hub.connections {
		if c.currentTask != nil && c.currentTask.TaskID == msg.TaskID {
			held = c
		}
	}
	hub.mu.RUnlock()
	if held == nil {
		t.Fatalf("no connection holds task %s", msg.TaskID)
	}
	held.mu.Lock()
	pinned := held.currentTask.TokenRepoScope
	held.mu.Unlock()
	if pinned != config.TokenRepoScopeTaskAndFixRepo {
		t.Fatalf("assignment pinned scope %q, want %q", pinned, config.TokenRepoScopeTaskAndFixRepo)
	}
	lease := hub.lookupLease("c-alice", msg.TaskID, "myorg/repo1", 101, msg.TaskGen, time.Now())
	if lease == nil {
		t.Fatalf("no lease for task %s", msg.TaskID)
	}
	if lease.scopeMode != config.TokenRepoScopeTaskAndFixRepo {
		t.Fatalf("lease scope mode = %q, want %q", lease.scopeMode, config.TokenRepoScopeTaskAndFixRepo)
	}
	// The mint itself ran under the pinned mode.
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa", "repo1"}) {
		t.Fatalf("expected one mint for [vexa repo1], got %v", *asked)
	}
}

// TestMaybeRefreshToken_KeepsAssignmentScopeMode: flipping
// hub.contribute_token_repo_scope back to task narrows the NEXT assignment,
// never a credential an in-flight task already holds — the heartbeat refresh
// re-mints under the mode pinned on the assignment, not the live config
// (#29478).
func TestMaybeRefreshToken_KeepsAssignmentScopeMode(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{
		TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github",
		// Assigned while the hive ran task_and_fix_repo.
		TokenRepoScope: config.TokenRepoScopeTaskAndFixRepo,
	}
	conn.tokenMintedAt = time.Now().Add(-wsTokenRefreshPeriod - time.Minute)
	conn.mu.Unlock()
	// The operator flips the mode back to task mid-flight.
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeTask

	hub.maybeRefreshToken(conn)
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa", "repo1"}) {
		t.Fatalf("the refresh must keep the assignment-time scope [vexa repo1], got %v", *asked)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after refresh mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the refreshed credential must reach the relay")
	}
}

// TestResumeTaskToken_KeepsLeaseScopeMode: a resumed task re-mints under the
// scope mode recorded on its lease, so a config flip between the assignment
// and the reconnect cannot narrow the resumed session's credential either
// (#29478).
func TestResumeTaskToken_KeepsLeaseScopeMode(t *testing.T) {
	hub, s := covK2Hub(t)
	fixRepoTestConfig(s)
	auth, asked := recordingAppAuth(t)
	s.deps.GHAppAuth = auth
	server, client := wsPair(t)
	conn := lockScopeConn(hub, "alice", "c-alice")
	conn.profile.TrustTier = "contributor"
	conn.ws = server
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{
		TaskID: "ct-1", Repo: "myorg/repo1", Forge: "github", Number: 101,
		FixRepo: "myorg/vexa", FixForge: "github",
		TokenRepoScope: config.TokenRepoScopeTaskAndFixRepo,
	}
	conn.mu.Unlock()
	lease := &taskLease{
		identity: "c-alice", taskID: "ct-1", tier: "contributor",
		repo: "myorg/repo1", forge: "github", number: 101,
		fixRepo: "myorg/vexa", fixForge: "github",
		// Assigned while the hive ran task_and_fix_repo.
		scopeMode: config.TokenRepoScopeTaskAndFixRepo,
	}
	// The live config has since been flipped back to task.
	s.deps.Config.Hub.ContributeTokenRepoScope = config.TokenRepoScopeTask

	hub.resumeTaskToken(conn, lease)
	if len(*asked) != 1 || !slices.Equal((*asked)[0], []string{"vexa", "repo1"}) {
		t.Fatalf("the resume must keep the lease's scope [vexa repo1], got %v", *asked)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatalf("read after resumed mint: %v", err)
	}
	var frame WSMessage
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal token_refresh: %v", err)
	}
	if frame.GitHubToken == "" {
		t.Fatal("the resumed session must receive the refreshed credential")
	}
}
