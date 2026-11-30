package pushbroker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentmode"
)

// scriptedGit answers git invocations from a table keyed on the joined argv,
// so the broker's decision tree (which base ref it diffs against, what it does
// when a step fails) can be driven without building a repository shaped for
// each branch. Any invocation the test did not script is an error rather than
// an empty success, so a change in the command sequence surfaces here instead
// of silently passing.
type scriptedGit struct {
	replies map[string]string
	fails   map[string]error
	calls   []string
	pushErr error
	// pushOut, when set, is what the push returns instead of "ok": the
	// stdout+stderr ExecRunner hands back from a failed git push.
	pushOut string
	pushed  bool
}

func (g *scriptedGit) Run(_ context.Context, _ string, _ []string, name string, args ...string) ([]byte, error) {
	key := strings.Join(args, " ")
	if slices.Contains(args, "push") {
		g.pushed = true
		g.calls = append(g.calls, "push")
		if g.pushOut != "" {
			return []byte(g.pushOut), g.pushErr
		}
		return []byte("ok"), g.pushErr
	}
	g.calls = append(g.calls, key)
	if err, ok := g.fails[key]; ok {
		return []byte("fatal: scripted failure"), err
	}
	if out, ok := g.replies[key]; ok {
		return []byte(out), nil
	}
	if strings.HasPrefix(key, "rev-list --reverse ") {
		return nil, nil
	}
	if strings.HasPrefix(key, "rev-list --parents -n 1 ") {
		commit := args[len(args)-1]
		return []byte(commit + " parent\n"), nil
	}
	switch {
	case key == "config --list -z --show-scope":
		// The repository-scoped config of a fresh clone: nothing outside the
		// broker's allowlist, so the hostile-config gate lets Run proceed.
		return []byte("local\x00core.bare\nfalse\x00local\x00remote.origin.url\nhttps://github.com/hivecommons/hive.git\x00"), nil
	case key == "var GIT_AUTHOR_IDENT":
		return []byte("Hive Test <hive@example.com> 1700000000 +0000\n"), nil
	case strings.HasPrefix(key, "log --no-merges --format=%H%x00%an%x00%ae%x00%cn%x00%ce%x00%B%x1e "):
		return nil, nil
	case strings.HasPrefix(key, "log -1 --no-merges --format=%H%x00%an%x00%ae%x00%cn%x00%ce%x00%B%x1e "):
		return nil, nil
	case key == "merge-base --is-ancestor origin/main HEAD" || strings.HasPrefix(key, "merge-base --is-ancestor refs/remotes/"):
		return nil, nil
	case strings.HasPrefix(key, "ls-tree -r -z --name-only HEAD -- "):
		// A fake workspace has no files on disk, so an empty HEAD tree keeps
		// the normaliser out of these scenarios exactly as before.
		return nil, nil
	}
	return nil, errors.New("unscripted git invocation: " + name + " " + key)
}

// fakeGitWorkspace is a directory that passes validate()'s repository check
// without a real git repo behind it — the scripted runner supplies the answers
// git would have given.
func fakeGitWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestValidateRejectsUnusableConfigurations(t *testing.T) {
	repoDir := fakeGitWorkspace(t)
	plainDir := t.TempDir()
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		broker  Broker
		wantErr string
	}{
		{"no workspace", Broker{Branch: "work", Repo: "o/r", Minter: fakeMinter{"t"}}, "workspace, branch, and repo are required"},
		{"no branch", Broker{Workspace: repoDir, Repo: "o/r", Minter: fakeMinter{"t"}}, "workspace, branch, and repo are required"},
		{"no repo", Broker{Workspace: repoDir, Branch: "work", Minter: fakeMinter{"t"}}, "workspace, branch, and repo are required"},
		{"no minter", Broker{Workspace: repoDir, Branch: "work", Repo: "o/r"}, "token minter is required"},
		{"workspace missing", Broker{Workspace: filepath.Join(plainDir, "absent"), Branch: "work", Repo: "o/r", Minter: fakeMinter{"t"}}, "workspace is not a directory"},
		{"workspace is a file", Broker{Workspace: file, Branch: "work", Repo: "o/r", Minter: fakeMinter{"t"}}, "workspace is not a directory"},
		{"workspace is not a repo", Broker{Workspace: plainDir, Branch: "work", Repo: "o/r", Minter: fakeMinter{"t"}}, "workspace is not a git repository"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := tc.broker
			res, err := b.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Run error = %v, want it to mention %q", err, tc.wantErr)
			}
			// The Result is the audit record; a rejection that leaves Error
			// empty tells the operator nothing about why nothing was pushed.
			if res.Error == "" {
				t.Fatal("Result.Error is empty for a rejected run")
			}
			if res.Pushed {
				t.Fatal("Pushed=true for a rejected run")
			}
		})
	}
}

// An explicit BaseRef is what the caller passes when the PR is against
// something other than the tracked remote branch; it has to win over the
// remote-ref default or the broker diffs the wrong range and can miss a
// secret or a protected path introduced earlier in the branch.
func TestRunPrefersAnExplicitBaseRef(t *testing.T) {
	fixed := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	git := &scriptedGit{replies: map[string]string{
		"rev-parse HEAD":                                             "cafebabe\n",
		"rev-parse --verify origin/main":                             "deadbeef\n",
		"diff --no-renames --name-only -z origin/main...HEAD":        "pkg/safe.go\x00",
		"diff --text --no-textconv --no-ext-diff origin/main...HEAD": "+// harmless\n",
	}}
	res, err := (&Broker{
		Workspace: fakeGitWorkspace(t), Branch: "work", BaseRef: "origin/main",
		Repo: "hivecommons/hive", Minter: fakeMinter{"ghs_tok"}, Runner: git,
		Now: func() time.Time { return fixed },
	}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v (res=%+v)", err, res)
	}
	if !res.Pushed || res.Commit != "cafebabe" {
		t.Fatalf("res = %+v, want a push at cafebabe", res)
	}
	if slices.Contains(git.calls, "diff --no-renames --name-only -z refs/remotes/origin/work...HEAD") {
		t.Fatalf("broker diffed against the remote ref despite an explicit BaseRef: %v", git.calls)
	}
	if !res.StartedAt.Equal(fixed) || !res.FinishedAt.Equal(fixed) {
		t.Fatalf("timestamps = %v/%v, want the injected clock %v", res.StartedAt, res.FinishedAt, fixed)
	}
}

// With no BaseRef and no tracked remote branch (the first push of a new
// branch), the broker falls back to the HEAD commit itself — otherwise a brand
// new branch would scan nothing and push unreviewed.
func TestRunFallsBackToHeadCommitWhenNoBaseExists(t *testing.T) {
	noBase := errors.New("unknown revision")
	git := &scriptedGit{
		replies: map[string]string{
			"rev-parse HEAD": "abc123\n",
			"diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": "pkg/new.go\x00\x00",
			"show --text --no-textconv --format= --no-ext-diff HEAD":              "+// new file\n",
		},
		fails: map[string]error{"rev-parse --verify refs/remotes/origin/work": noBase},
	}
	res, err := (&Broker{
		Workspace: fakeGitWorkspace(t), Branch: "work", Repo: "hivecommons/hive",
		Minter: fakeMinter{"ghs_tok"}, Runner: git,
	}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v (res=%+v)", err, res)
	}
	if !slices.Equal(res.ChangedFiles, []string{"pkg/new.go"}) {
		t.Fatalf("ChangedFiles = %v, want the empty records dropped", res.ChangedFiles)
	}
}

// A BaseRef that no longer resolves (a rebased or deleted base branch) must
// not abort the push: the broker falls back to the tracked remote ref so the
// scan still happens against a real range rather than being skipped.
func TestRunFallsBackToRemoteRefWhenBaseRefIsGone(t *testing.T) {
	git := &scriptedGit{
		replies: map[string]string{
			"rev-parse HEAD": "abc123\n",
			"rev-parse --verify refs/remotes/origin/work":                             "999888\n",
			"diff --no-renames --name-only -z refs/remotes/origin/work...HEAD":        "pkg/safe.go\x00",
			"diff --text --no-textconv --no-ext-diff refs/remotes/origin/work...HEAD": "+// harmless\n",
		},
		fails: map[string]error{"rev-parse --verify origin/deleted": errors.New("unknown revision")},
	}
	res, err := (&Broker{
		Workspace: fakeGitWorkspace(t), Branch: "work", BaseRef: "origin/deleted",
		Repo: "hivecommons/hive", Minter: fakeMinter{"ghs_tok"}, Runner: git,
	}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v (res=%+v)", err, res)
	}
	if !res.Pushed {
		t.Fatalf("res = %+v, want the push to proceed via the remote ref", res)
	}
}

func TestRunRejectsNonFastForwardPush(t *testing.T) {
	git := &scriptedGit{
		replies: map[string]string{
			"rev-parse HEAD": "abc123\n",
			"rev-parse --verify refs/remotes/origin/work":       "def456\n",
			"rev-list --reverse refs/remotes/origin/work..HEAD": "abc123\n",
		},
		fails: map[string]error{
			"merge-base --is-ancestor refs/remotes/origin/work HEAD": errors.New("not an ancestor"),
		},
	}
	res, err := (&Broker{
		Workspace: fakeGitWorkspace(t), Branch: "work", Repo: "hivecommons/hive",
		Minter: fakeMinter{"ghs_tok"}, Runner: git,
	}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing non-fast-forward push") {
		t.Fatalf("Run error = %v, want non-fast-forward rejection", err)
	}
	if res.Pushed || git.pushed {
		t.Fatalf("broker pushed after non-fast-forward rejection: res=%+v calls=%v", res, git.calls)
	}
}

func TestRunRejectsNonFastForwardPushEvenWithExplicitBaseRef(t *testing.T) {
	git := &scriptedGit{
		replies: map[string]string{
			"rev-parse HEAD":                              "abc123\n",
			"rev-parse --verify origin/main":              "base00\n",
			"rev-parse --verify refs/remotes/origin/work": "old999\n",
			"rev-list --reverse origin/main..HEAD":        "abc123\n",
		},
		fails: map[string]error{
			"merge-base --is-ancestor refs/remotes/origin/work HEAD": errors.New("not an ancestor"),
		},
	}
	res, err := (&Broker{
		Workspace: fakeGitWorkspace(t), Branch: "work", BaseRef: "origin/main",
		Repo: "hivecommons/hive", Minter: fakeMinter{"ghs_tok"}, Runner: git,
	}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing non-fast-forward push") {
		t.Fatalf("Run error = %v, want non-fast-forward rejection against destination branch", err)
	}
	if res.Pushed || git.pushed {
		t.Fatalf("broker pushed after non-fast-forward rejection: res=%+v calls=%v", res, git.calls)
	}
}

func TestRunSurfacesEachFailureStage(t *testing.T) {
	head := map[string]string{"rev-parse HEAD": "abc123\n"}
	clean := map[string]string{
		"rev-parse HEAD": "abc123\n",
		"diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": "pkg/safe.go\x00",
		"show --text --no-textconv --format= --no-ext-diff HEAD":              "+// harmless\n",
	}
	noBase := map[string]error{"rev-parse --verify refs/remotes/origin/work": errors.New("unknown revision")}

	cases := []struct {
		name    string
		git     *scriptedGit
		minter  TokenMinter
		wantErr string
	}{
		{
			name:    "HEAD unreadable",
			git:     &scriptedGit{fails: map[string]error{"rev-parse HEAD": errors.New("not a repository")}},
			minter:  fakeMinter{"ghs_tok"},
			wantErr: "reading HEAD",
		},
		{
			name:    "diff enumeration fails",
			git:     &scriptedGit{replies: head, fails: mergeErrs(noBase, map[string]error{"diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": errors.New("broken index")})},
			minter:  fakeMinter{"ghs_tok"},
			wantErr: "broken index",
		},
		{
			name: "nothing committed",
			git: &scriptedGit{
				replies: map[string]string{"rev-parse HEAD": "abc123\n", "diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": ""},
				fails:   noBase,
			},
			minter:  fakeMinter{"ghs_tok"},
			wantErr: "no committed changes to push",
		},
		{
			name: "diff read fails",
			git: &scriptedGit{
				replies: map[string]string{"rev-parse HEAD": "abc123\n", "diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": "pkg/safe.go\x00"},
				fails:   mergeErrs(noBase, map[string]error{"show --text --no-textconv --format= --no-ext-diff HEAD": errors.New("bad object")}),
			},
			minter:  fakeMinter{"ghs_tok"},
			wantErr: "bad object",
		},
		{
			name:    "minting fails",
			git:     &scriptedGit{replies: clean, fails: noBase},
			minter:  errMinter{errors.New("installation suspended")},
			wantErr: "minting push token",
		},
		{
			// An empty token would authenticate as nobody and produce a
			// confusing server-side 403 instead of a broker-side rejection.
			name:    "minter returns nothing",
			git:     &scriptedGit{replies: clean, fails: noBase},
			minter:  fakeMinter{"   "},
			wantErr: "minter returned empty token",
		},
		{
			name:    "push rejected",
			git:     &scriptedGit{replies: clean, fails: noBase, pushErr: errors.New("protected branch")},
			minter:  fakeMinter{"ghs_tok"},
			wantErr: "git push failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := (&Broker{
				Workspace: fakeGitWorkspace(t), Branch: "work", Repo: "hivecommons/hive",
				Minter: tc.minter, Runner: tc.git, Logger: slog.New(slog.DiscardHandler),
			}).Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Run error = %v, want it to mention %q", err, tc.wantErr)
			}
			if res.Pushed {
				t.Fatal("Pushed=true after a failure")
			}
			if res.Error != err.Error() {
				t.Fatalf("Result.Error = %q, want it to match the returned error %q", res.Error, err)
			}
			if res.FinishedAt.IsZero() {
				t.Fatal("FinishedAt is zero — the audit record has no end time")
			}
		})
	}
}

// The overridable knobs exist so callers can target a non-default remote,
// tighten the protected set, and make the audit timestamps deterministic; each
// has to actually reach the Result and the git argv.
func TestBrokerHonorsRemoteProtectedPathAndClockOverrides(t *testing.T) {
	fixed := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	git := &scriptedGit{
		replies: map[string]string{
			"rev-parse HEAD": "abc123\n",
			"diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": "docs/notes.md\x00",
			// A clone whose push remote is "upstream": the default scripted
			// reply names remote.origin, which the hostile-config gate would
			// reject as a key outside the allowlist for this remote.
			"config --list -z --show-scope": "local\x00core.bare\nfalse\x00local\x00remote.upstream.url\nhttps://github.com/hivecommons/hive.git\x00",
		},
		fails: map[string]error{"rev-parse --verify refs/remotes/upstream/work": errors.New("unknown revision")},
	}
	res, err := (&Broker{
		Workspace: fakeGitWorkspace(t), Branch: "work", Repo: "hivecommons/hive",
		Remote: "upstream", ProtectedPaths: []string{"docs/"},
		Minter: fakeMinter{"ghs_tok"}, Runner: git, Now: func() time.Time { return fixed },
	}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "protected paths changed") {
		t.Fatalf("Run error = %v, want the custom protected path to reject the push", err)
	}
	if res.Remote != "upstream" {
		t.Fatalf("Remote = %q, want the override", res.Remote)
	}
	if !slices.Equal(res.ProtectedReject, []string{"docs/notes.md"}) {
		t.Fatalf("ProtectedReject = %v, want docs/notes.md", res.ProtectedReject)
	}
	if !res.StartedAt.Equal(fixed) || !res.FinishedAt.Equal(fixed) {
		t.Fatalf("timestamps = %v/%v, want the injected clock %v", res.StartedAt, res.FinishedAt, fixed)
	}
}

func TestGitHubAppMinterRequiresAuth(t *testing.T) {
	if _, err := (GitHubAppMinter{}).MintPushToken(context.Background(), "hivecommons/hive"); err == nil {
		t.Fatal("MintPushToken: expected an error with nil App auth")
	}
}

// scopeRecorder is the TokenScoper the minter tests drive: it records what
// the broker asked for so the test can assert the scope, not GitHub's reply.
type scopeRecorder struct {
	tier  agentmode.TokenTier
	repos []string
	token string
}

func (r *scopeRecorder) ScopedTokenForRepos(_ context.Context, tier agentmode.TokenTier, repos []string) (string, error) {
	r.tier, r.repos = tier, repos
	return r.token, nil
}

// The point of minting per push is that the credential cannot reach any other
// repository the installation covers, and that an unspecified tier lands on the
// least-privileged default rather than on whatever the installation grants.
func TestGitHubAppMinterScopesTokenToTheSingleRepo(t *testing.T) {
	rec := &scopeRecorder{token: "ghs_scoped"}
	token, err := (GitHubAppMinter{Auth: rec}).MintPushToken(context.Background(), " hivecommons/hive ")
	if err != nil {
		t.Fatalf("MintPushToken: %v", err)
	}
	if token != "ghs_scoped" {
		t.Fatalf("token = %q, want the minted token", token)
	}
	if len(rec.repos) != 1 || rec.repos[0] != "hive" {
		t.Fatalf("repositories = %v, want exactly [hive]", rec.repos)
	}
	if rec.tier != DefaultTier {
		t.Fatalf("tier = %q, want the default %q", rec.tier, DefaultTier)
	}
}

// The read-only tier must reach the scoper by name so the host maps it to
// read permissions; the repo narrowing is the same as for the default tier.
// (The permission table itself lives in the root module's github package and
// is covered there.)
func TestGitHubAppMinterReadOnlyTierScopesRepoAndPermissions(t *testing.T) {
	rec := &scopeRecorder{token: "ghs_readonly"}
	token, err := (GitHubAppMinter{Auth: rec, Tier: ReadOnlyTier}).MintPushToken(context.Background(), "hivecommons/hive")
	if err != nil {
		t.Fatalf("MintPushToken: %v", err)
	}
	if token != "ghs_readonly" {
		t.Fatalf("token = %q, want the minted token", token)
	}
	if len(rec.repos) != 1 || rec.repos[0] != "hive" {
		t.Fatalf("repositories = %v, want exactly [hive]", rec.repos)
	}
	if rec.tier != ReadOnlyTier {
		t.Fatalf("tier = %q, want %q", rec.tier, ReadOnlyTier)
	}
}

// A repo string with no owner cannot be narrowed to a single repository, so the
// minter must leave the scope unrestricted rather than send a bogus name that
// GitHub would reject.
func TestGitHubAppMinterLeavesScopeOpenForAnUnqualifiedRepo(t *testing.T) {
	rec := &scopeRecorder{token: "ghs_open"}
	if _, err := (GitHubAppMinter{Auth: rec, Tier: "newcomer"}).MintPushToken(context.Background(), "hive"); err != nil {
		t.Fatalf("MintPushToken: %v", err)
	}
	if rec.repos != nil {
		t.Fatalf("repositories = %v, want the field omitted", rec.repos)
	}
	if rec.tier != "newcomer" {
		t.Fatalf("tier = %q, want the explicit newcomer tier", rec.tier)
	}
}

// ExecRunner is the production runner; the interface contract it has to honor
// is that a non-zero exit surfaces as an error with both streams kept for the
// error text, while a successful command yields stdout only.
func TestExecRunnerReturnsCombinedOutputAndExitError(t *testing.T) {
	out, err := ExecRunner{}.Run(context.Background(), t.TempDir(), []string{"PATH=" + os.Getenv("PATH")}, "sh", "-c", "echo hello; echo bad 1>&2; exit 3")
	if err == nil {
		t.Fatal("Run: expected an error for a non-zero exit")
	}
	if !strings.Contains(string(out), "hello") || !strings.Contains(string(out), "bad") {
		t.Fatalf("output = %q, want both streams", out)
	}
}

// Successful output is treated as data by callers (the normaliser commits
// `git show HEAD:<path>` output as file content), so stderr written by an
// exit-0 command must not leak into it.
func TestExecRunnerDropsStderrOnSuccess(t *testing.T) {
	out, err := ExecRunner{}.Run(context.Background(), t.TempDir(), []string{"PATH=" + os.Getenv("PATH")}, "sh", "-c", "echo 'warning: noise' 1>&2; echo hello")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(out) != "hello\n" {
		t.Fatalf("output = %q, want stdout only", out)
	}
}

func mergeErrs(maps ...map[string]error) map[string]error {
	out := map[string]error{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

type errMinter struct{ err error }

func (m errMinter) MintPushToken(context.Context, string) (string, error) { return "", m.err }
