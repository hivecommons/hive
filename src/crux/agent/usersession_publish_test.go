package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Hive-side push of a session's own branch (#21732): the session uid only
// produces a bundle, the hive pushes from a private repository of its own with
// a one-shot credential, one fixed non-force refspec, and nothing of the
// token ever lands in argv, the clone or a path a session can read.

const (
	testPushToken  = "ghs_session_push_token"
	testPushCommit = "0123456789abcdef0123456789abcdef01234567"
	testPushBundle = "# v2 git bundle\nfake bundle bytes\n"
)

type pushGitCall struct {
	dir  string
	env  []string
	args []string
}

// pushFixture is a runtime whose bundle step and hive-side git are fakes.
type pushFixture struct {
	r          *UserSessionRuntime
	priv       *fakePriv
	minter     *fakeWorkspaceMinter
	gitCalls   []pushGitCall
	streams    []fakePrivCall
	credSeen   string
	credPath   string
	bundleSeen string
	failPush   bool
	failBundle bool
	// minted is set when the token was minted before the session's bundle
	// step ran.
	minted bool
	// mintedByCheck is set when the token was minted before the Workflows
	// provenance check ran.
	mintedByCheck bool
}

func newPushFixture(t *testing.T) *pushFixture {
	t.Helper()
	r, p := newTestSessionRuntimeWithPriv(t, sessionLifecycleTmux(""), sessionSecretEnv)
	t.Setenv(userSessionWorkspaceDirEnv, filepath.Join(t.TempDir(), "workspace"))
	if err := os.MkdirAll(userSessionWorkspaceRoot(), userSessionWorkspaceParentMode); err != nil {
		t.Fatal(err)
	}
	f := &pushFixture{r: r, priv: p, minter: &fakeWorkspaceMinter{token: testPushToken}}
	r.cloneMinter = f.minter
	p.handler = func(c fakePrivCall) (bool, []byte, error) {
		if len(c.argv) > 2 && (c.argv[2] == userSessionPushWorkflowsOwnScript || c.argv[2] == userSessionPushWorkflowsCleanScript) && len(f.minter.repos) != 0 {
			f.mintedByCheck = true
		}
		return false, nil, nil
	}
	r.privStream = func(_ context.Context, user string, stdout io.Writer, argv ...string) ([]byte, error) {
		f.streams = append(f.streams, fakePrivCall{user: user, argv: argv})
		if len(f.minter.repos) != 0 {
			f.minted = true
		}
		if f.failBundle {
			return []byte("fatal: Refusing to create empty bundle."), errors.New("exit 128")
		}
		_, err := io.WriteString(stdout, testPushBundle)
		return nil, err
	}
	r.git = func(_ context.Context, dir string, env []string, args ...string) ([]byte, error) {
		f.gitCalls = append(f.gitCalls, pushGitCall{dir: dir, env: env, args: args})
		sub := pushSubcommand(args)
		switch sub {
		case "init":
			return nil, os.MkdirAll(args[len(args)-1], 0o700)
		case "fetch":
			b, err := os.ReadFile(args[len(args)-2])
			if err != nil {
				return nil, err
			}
			f.bundleSeen = string(b)
		case "ls-remote":
			return []byte(testPushCommit + "\tHEAD\n"), nil
		case "rev-parse":
			return []byte(testPushCommit + "\n"), nil
		case "push":
			for _, a := range args {
				if p, ok := strings.CutPrefix(a, "credential.helper=store --file="); ok {
					f.credPath = p
					b, err := os.ReadFile(p)
					if err != nil {
						return nil, err
					}
					f.credSeen = string(b)
				}
			}
			if f.failPush {
				return []byte("! [rejected] (non-fast-forward)"), errors.New("exit 1")
			}
		}
		return nil, nil
	}
	return f
}

// pushSubcommand is the git subcommand of args (after the -c pairs).
func pushSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

func (f *pushFixture) call(sub string) (pushGitCall, bool) {
	for _, c := range f.gitCalls {
		if pushSubcommand(c.args) == sub {
			return c, true
		}
	}
	return pushGitCall{}, false
}

func (f *pushFixture) assertNoTokenAnywhere(t *testing.T) {
	t.Helper()
	for _, c := range f.gitCalls {
		if strings.Contains(strings.Join(c.args, " "), testPushToken) || strings.Contains(strings.Join(c.env, " "), testPushToken) {
			t.Errorf("token in a git argv or env: %v", c.args)
		}
	}
	for _, c := range f.streams {
		if strings.Contains(strings.Join(c.argv, " "), testPushToken) {
			t.Errorf("token in the session's bundle argv: %v", c.argv)
		}
	}
	if f.credPath != "" {
		if _, err := os.Lstat(f.credPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("credential file %s left behind (err=%v)", f.credPath, err)
		}
	}
	left, _ := filepath.Glob(filepath.Join(userSessionWorkspaceRoot(), userSessionPushDirPrefix+"*"))
	if len(left) != 0 {
		t.Errorf("push working directories left behind: %v", left)
	}
}

func TestUserSessionPushSessionBranchPushesOneFixedRefspec(t *testing.T) {
	f := newPushFixture(t)
	clone := userSessionWorkspaceDir("acme", "widgets")
	cfg := filepath.Join(clone, ".git", "config")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgBefore := []byte("[remote \"origin\"]\n\turl = https://github.com/acme/widgets.git\n")
	if err := os.WriteFile(cfg, cfgBefore, 0o644); err != nil {
		t.Fatal(err)
	}

	commit, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if commit != testPushCommit {
		t.Errorf("commit = %q, want %q", commit, testPushCommit)
	}

	// The session's only part: its own uid bundles exactly its own branch.
	if len(f.streams) != 1 {
		t.Fatalf("bundle steps = %d, want 1", len(f.streams))
	}
	s := f.streams[0]
	if s.user != userSessionSpec(testSessionUID) {
		t.Errorf("bundle ran as %q, want the session uid %q (never root, never the hive)", s.user, userSessionSpec(testSessionUID))
	}
	if len(s.argv) != 6 || s.argv[2] != userSessionPushBundleScript || s.argv[4] != clone || s.argv[5] != "hive-session/"+testSessionID {
		t.Errorf("bundle argv = %q, want the fixed script on the clone and the session's branch", s.argv)
	}
	if f.minted {
		t.Error("the token was minted before the session's bundle step finished")
	}
	if f.bundleSeen != testPushBundle {
		t.Errorf("fetched bundle = %q, want what the session wrote", f.bundleSeen)
	}

	ref := "refs/heads/hive-session/" + testSessionID
	push, ok := f.call("push")
	if !ok {
		t.Fatalf("no push: %v", f.gitCalls)
	}
	dash := indexOf(push.args, "--")
	if dash < 0 || len(push.args) != dash+3 {
		t.Fatalf("push args = %q, want `-- <url> <one refspec>`", push.args)
	}
	if push.args[dash+1] != "https://github.com/acme/widgets.git" {
		t.Errorf("push target = %q, want the session repository's fixed URL", push.args[dash+1])
	}
	if push.args[dash+2] != ref+":"+ref {
		t.Errorf("refspec = %q, want exactly %s:%s", push.args[dash+2], ref, ref)
	}
	for _, a := range push.args {
		switch {
		case strings.HasPrefix(a, "+"), a == "-f", strings.HasPrefix(a, "--force"), a == "--mirror", a == "--all", a == "--tags", a == "--delete", a == "--follow-tags", a == "--prune":
			t.Errorf("push carries %q; it must never force or push other refs", a)
		}
	}
	if indexOf(push.args, "credential.helper=") < 0 {
		t.Error("push does not reset inherited credential helpers")
	}
	if f.credSeen == "" || !strings.Contains(f.credSeen, testPushToken) || !strings.HasPrefix(f.credSeen, "https://") {
		t.Errorf("credential store line = %q, want the minted token for the forge", f.credSeen)
	}
	if !strings.HasPrefix(f.credPath, userSessionWorkspaceRoot()+string(filepath.Separator)+userSessionPushDirPrefix) {
		t.Errorf("credential file %q is not in the hive's private push directory", f.credPath)
	}
	if len(f.minter.repos) != 1 || f.minter.repos[0] != testWorkspaceRepo {
		t.Errorf("minted for %v, want only %s", f.minter.repos, testWorkspaceRepo)
	}

	// The hive's git never runs in the session's clone or worktree, always
	// with hooks and fsmonitor off, and never edits a config or remote.
	ws := userSessionWorktreeDir(testSessionID, "acme", "widgets")
	for _, c := range f.gitCalls {
		joined := strings.Join(c.args, " ")
		if c.dir == clone || c.dir == ws || strings.Contains(joined, clone) || strings.Contains(c.dir, ".sessions") {
			t.Errorf("hive git touched the session's repository: dir=%q args=%q", c.dir, c.args)
		}
		if len(c.args) < len(userSessionHiveGitArgs) || strings.Join(c.args[:len(userSessionHiveGitArgs)], " ") != strings.Join(userSessionHiveGitArgs, " ") {
			t.Errorf("git %q runs without the no-hooks, no-fsmonitor flags", c.args)
		}
		switch pushSubcommand(c.args) {
		case "config", "remote", "clone":
			t.Errorf("hive git ran %q", c.args)
		}
	}
	if after, err := os.ReadFile(cfg); err != nil || !bytes.Equal(after, cfgBefore) {
		t.Errorf("the clone's config changed: %q (err=%v)", after, err)
	}
	f.assertNoTokenAnywhere(t)
}

func TestUserSessionPushSessionBranchRemovesCredentialOnFailure(t *testing.T) {
	f := newPushFixture(t)
	f.failPush = true
	if _, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, nil, nil); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("err = %v, want the push failure", err)
	}
	if f.credSeen == "" {
		t.Fatal("the push never used the credential")
	}
	f.assertNoTokenAnywhere(t)
}

func TestUserSessionPushSessionBranchFailedBundleMintsNothing(t *testing.T) {
	f := newPushFixture(t)
	f.failBundle = true
	if _, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, nil, nil); err == nil {
		t.Fatal("a failed bundle step still pushed")
	}
	if len(f.minter.repos) != 0 {
		t.Errorf("minted %v after the bundle step failed", f.minter.repos)
	}
	if _, ok := f.call("push"); ok {
		t.Error("pushed after the bundle step failed")
	}
	f.assertNoTokenAnywhere(t)
}

func TestUserSessionPushSessionBranchRefusesBadInput(t *testing.T) {
	for name, tc := range map[string]struct{ id, repo string }{
		"malformed id":      {"../" + testSessionID, testWorkspaceRepo},
		"id with a ref":     {"refs/heads/main", testWorkspaceRepo},
		"repo traversal":    {testSessionID, "acme/../x"},
		"repo with a path":  {testSessionID, "acme/widgets/extra"},
		"repo with a url":   {testSessionID, "https://evil.example/acme/widgets"},
		"repo without org":  {testSessionID, "widgets"},
		"repo leading dash": {testSessionID, "acme/-widgets"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPushFixture(t)
			if _, _, err := f.r.PushSessionBranch(context.Background(), tc.id, tc.repo, nil, nil); err == nil {
				t.Fatal("refused nothing")
			}
			if len(f.streams) != 0 || len(f.gitCalls) != 0 || len(f.minter.repos) != 0 {
				t.Errorf("ran something for a refused push: streams=%v git=%v minted=%v", f.streams, f.gitCalls, f.minter.repos)
			}
		})
	}
}

func TestUserSessionPushSessionBranchWithoutMinterIsRefused(t *testing.T) {
	f := newPushFixture(t)
	f.r.cloneMinter = nil
	if _, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, nil, nil); err == nil {
		t.Fatal("pushed without a minter")
	}
	if len(f.streams) != 0 || len(f.gitCalls) != 0 {
		t.Errorf("ran something without a minter: streams=%v git=%v", f.streams, f.gitCalls)
	}
}

func TestUserSessionPushSessionBranchRefusesForeignHomeOwner(t *testing.T) {
	f := newPushFixture(t)
	f.r.statUID = func(string) (int, error) { return 0, nil }
	if _, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, nil, nil); err == nil {
		t.Fatal("bundled as a uid outside the session range")
	}
	if len(f.streams) != 0 {
		t.Errorf("bundle ran: %v", f.streams)
	}
}

func TestUserSessionCappedWriterStopsAtTheCap(t *testing.T) {
	var buf bytes.Buffer
	w := &userSessionCappedWriter{w: &buf, left: 4}
	if _, err := w.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("de")); !errors.Is(err, errUserSessionBundleTooLarge) {
		t.Fatalf("err = %v, want the bundle cap", err)
	}
	if buf.String() != "abc" {
		t.Errorf("wrote %q past the cap", buf.String())
	}
}

func TestUserSessionPrivStreamRefusesRoot(t *testing.T) {
	if _, err := execUserSessionPrivStream(context.Background(), userSessionRootSpec, io.Discard, "true"); err == nil {
		t.Fatal("streamed a root child")
	}
}
