package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/pushbroker"
)

// Hive-side push of a session's own branch (hivecommons/hive#21732, part of
// #21597). A session holds no hive credential (usersession_workspace.go), so
// when the person asks, the HIVE pushes refs/heads/hive-session/<id> of the
// shared clone to the session's workspace repository with a short-lived
// scoped token. The token must never be reachable by a session uid, and the
// clone, its git config and the session's worktree are all writable by
// session uids (objects, refs and worktrees/ are group-writable; the
// worktree and its config.worktree belong to the session). So the hive never
// runs an authenticated git inside them, and never runs git as root there:
//
//  1. the SESSION uid writes a bundle of exactly that one ref to its stdout
//     (userSessionPushBundleScript). No token exists yet, the only channel
//     back is that pipe, and its size is capped, so whatever the session
//     planted (hooks, config, alternates, symlinks, a hostile bundle) can only
//     change the bytes of its own branch;
//  2. the hive, as its own uid, fetches that one ref from the bundle into a
//     fresh bare repository in a 0700 directory of its own, with object
//     checks on. Nothing of the session's repository, config or hooks is read;
//  3. when the caller asks for the Workflows tier, the hive next shows that
//     the session's branch and worktree are its own uid's work alone
//     (userSessionPushWorkflowsOwnScript and ...CleanScript). The sessions
//     group shares the clone, so another session's uid can write this
//     session's ref and worktree, and without this check a read-write user
//     with their own session on the same repository could repoint the owner's
//     session ref or edit the owner's worktree and ride the owner's next
//     publish (#26983 review). When the hive cannot show it, the tier is
//     refused and the push continues as a contributor push, whose token
//     GitHub fences workflow files with;
//  4. only then is the token minted (pushbroker.TokenMinter, scoped to the
//     one repository), written to a 0600 file in that private directory for a
//     one-shot `credential.helper=store` (the path is in argv, the token never
//     is), and the private repository pushes ONE fixed, non-force refspec
//     refs/heads/hive-session/<id>:refs/heads/hive-session/<id> to the fixed
//     forge URL of the repository. The directory, token file included, is
//     removed before this returns, on success and on failure.
//
// The shared clone's config and remotes are never touched: its origin stays
// the plain https URL and the session still has no credential.
const (
	// userSessionPushTimeout bounds one whole push (bundle, fetch, push).
	userSessionPushTimeout = 10 * time.Minute
	// userSessionPushMaxBundleBytes caps the bundle a session can make the
	// hive store (GitHub refuses pushes over 2 GiB anyway).
	userSessionPushMaxBundleBytes int64 = 2 << 30
	// userSessionPushMaxStderrBytes caps what the bundle step's stderr can
	// put into an error message.
	userSessionPushMaxStderrBytes = 4 << 10
	// userSessionPushDirPrefix names the hive's private working directory
	// under the workspace root. Its leading dot keeps it apart from every
	// <org> (userSessionRepoPartPattern never starts with one).
	userSessionPushDirPrefix = ".hive-push-"
)

// userSessionWorkflowRefusalPattern matches GitHub's refusal of an App-token
// push that changes .github/workflows/. It is the same pattern as pkg/github's
// WorkflowPermissionRefusalPattern, which crux cannot import.
var userSessionWorkflowRefusalPattern = regexp.MustCompile("(?i)refusing to allow a github app to create or update workflow|without [`']?workflows[`']? permission")

// userSessionPushBundleScript (run as the session uid:sessions gid) writes a
// bundle of the session's own branch of the shared clone to stdout: $1 the
// clone, $2 the session branch. It runs no hook and no fsmonitor and holds no
// credential; its stdout is the hive's only input from the session.
const userSessionPushBundleScript = `set -e
clone=$1; b=$2
cd /
[ -d "$clone/.git" ]
exec git -c safe.directory="$clone" -c core.hooksPath=/dev/null -c core.fsmonitor=false -C "$clone" bundle create - "refs/heads/$b"`

// userSessionCommitPattern is a full SHA-1 or SHA-256 object name.
var userSessionCommitPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

var errUserSessionBundleTooLarge = fmt.Errorf("the session branch bundle is larger than %d bytes", userSessionPushMaxBundleBytes)

// userSessionPushWorkflowsOwnScript (run as root) is one half of the Workflows
// tier's provenance check: $1 the clone, $2 the session's ref, $3 the session
// uid, $4 the commit the hive fetched from the session's bundle, $5 the
// worktree. It runs no git, reads no config and executes nothing the session
// wrote; it reads plain file metadata and the one ref, and fails unless it can
// show the branch and the worktree are the session's own uid's work alone:
//
//   - the ref is a loose file (session branches are never packed, and no
//     session uid can write packed-refs), a regular file owned by the session
//     uid, closed to group and world writes, and still naming exactly the
//     commit that was bundled. Replacing a ref leaves the replacing uid on
//     the new inode and only root can change an inode's owner, so a ref the
//     session uid owns, naming the bundled commit, was not repointed by
//     another session's uid;
//   - the worktree and everything under it is owned by the session uid, and
//     no regular file in it is group- or world-writable. The worktree
//     directory is group-writable by design (the sessions group shares the
//     clone), so another session can put files in it or replace the owner's,
//     but every inode it writes carries its own uid, which it can neither
//     forge nor shed, and it cannot edit the owner's files in place unless
//     the owner made them group-writable.
const userSessionPushWorkflowsOwnScript = `set -e
c=$1; ref=$2; u=$3; commit=$4; ws=$5
gd=$c/.git
[ -d "$c" ] && [ ! -L "$c" ]
[ -d "$ws" ] && [ ! -L "$ws" ]
f="$gd/$ref"
[ -f "$f" ] && [ ! -L "$f" ]
[ "$(stat -c %u -- "$f")" = "$u" ]
[ -z "$(find "$f" -perm /022 -print -quit)" ]
[ "$(cat -- "$f")" = "$commit" ]
[ -z "$(find "$ws" -xdev ! -user "$u" -print -quit)" ]
[ -z "$(find "$ws" -xdev -type f -perm /022 -print -quit)" ]`

// userSessionPushWorkflowsCleanScript (run as the session uid:sessions gid) is
// the other half: $1 the clone, $2 the worktree, $3 the session branch. It
// re-establishes through the worktree scripts' owned check that this is the
// session's own worktree of that clone, then that the session's own branch is
// checked out and no tracked file has an uncommitted change: a file another
// session planted and removed after the owner's session committed it leaves
// no foreign inode behind, only a change the owner has not committed. The
// status is captured first, so a git that cannot read the worktree fails the
// check instead of reading as clean.
const userSessionPushWorkflowsCleanScript = `set -e
clone=$1; ws=$2; b=$3
` + userSessionWorktreeGit + `
[ -d "$clone/.git" ]
owned
[ "$(g -C "$ws" symbolic-ref -q HEAD)" = "refs/heads/$b" ]
s=$(g -C "$ws" status --porcelain) || exit 1
if printf '%s\n' "$s" | grep -q '^[^?]'; then
  echo "hive: $ws has uncommitted changes to tracked files" >&2
  exit 1
fi`

// sessionBranchWorkflowsOwn reports whether the hive can show that session
// id's branch and worktree are its own uid's work alone, the runtime's
// condition for minting the Workflows tier (#26983 review): the sessions group
// shares the clone, so without this a read-write user with their own session
// on the same repository could repoint the owner's session ref or edit the
// owner's worktree and ride the owner's next publish. Both halves fail closed;
// any doubt refuses the tier, and the caller falls back to the contributor
// tier, whose token GitHub fences workflow files with.
func (r *UserSessionRuntime) sessionBranchWorkflowsOwn(ctx context.Context, org, name, id string, uid int, branch, commit string) bool {
	clone := userSessionWorkspaceDir(org, name)
	ws := userSessionWorktreeDir(id, org, name)
	ref := "refs/heads/" + branch
	if out, err := r.priv(ctx, userSessionRootSpec, nil, "sh", "-c", userSessionPushWorkflowsOwnScript, "sh", clone, ref, strconv.Itoa(uid), commit, ws); err != nil {
		r.logger.Warn("session branch push: Workflows tier refused: the session's branch or worktree is not its own uid's work alone", "id", id, "repo", org+"/"+name, "error", outputErr("checking who wrote the session's branch and worktree", err, out).Error())
		return false
	}
	if out, err := r.priv(ctx, userSessionSpec(uid), nil, "sh", "-c", userSessionPushWorkflowsCleanScript, "sh", clone, ws, branch); err != nil {
		r.logger.Warn("session branch push: Workflows tier refused: the session's worktree is not clean on its own branch", "id", id, "repo", org+"/"+name, "error", outputErr("checking the session's worktree", err, out).Error())
		return false
	}
	return true
}

// privStreamFunc runs argv as a session identity through su-exec with its
// stdout written to stdout, and returns its (bounded) stderr. It is the test
// seam of the bundle step.
type privStreamFunc func(ctx context.Context, user string, stdout io.Writer, argv ...string) ([]byte, error)

func execUserSessionPrivStream(ctx context.Context, user string, stdout io.Writer, argv ...string) ([]byte, error) {
	if user == userSessionRootSpec {
		return nil, errors.New("refusing to stream a privileged child's output as root")
	}
	cmd, err := newUserSessionPrivCmd(ctx, user, nil, argv...)
	if err != nil {
		return nil, err
	}
	stderr := &userSessionTailBuffer{max: userSessionPushMaxStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	return stderr.buf, err
}

// userSessionCappedWriter fails once more than left bytes are written, which
// ends the copy and so the child (its stdout pipe closes).
type userSessionCappedWriter struct {
	w    io.Writer
	left int64
}

func (c *userSessionCappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, errUserSessionBundleTooLarge
	}
	n, err := c.w.Write(p)
	c.left -= int64(n)
	return n, err
}

// userSessionTailBuffer keeps the first max bytes written and drops the rest
// without failing the writer.
type userSessionTailBuffer struct {
	buf []byte
	max int
}

func (b *userSessionTailBuffer) Write(p []byte) (int, error) {
	if room := b.max - len(b.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		b.buf = append(b.buf, p[:room]...)
	}
	return len(p), nil
}

// PushSessionBranch pushes session id's own hive-session/<id> branch of the
// shared clone of repo to repo on its forge, hive-side (see the top of this
// file), and returns the commit it pushed. It never force-pushes and pushes
// no other ref; the target is always repo's own forge URL. Authorization
// (the opt-in, who may ask, that repo is the session's own) is the caller's:
// the dashboard's authorizeSessionPublish. Without a token minter it fails
// before anything runs.
//
// workflows lets the push carry changes under .github/workflows/: it mints a
// trusted-tier token instead of a contributor one. The caller passes true only
// for a hive owner publishing a session that was never shared, and the runtime
// itself then refuses the tier unless it can show the session's branch and
// worktree are its own uid's work alone (sessionBranchWorkflowsOwn), because
// every session of one repository shares its clone; a refused tier falls back
// to the contributor one.
func (r *UserSessionRuntime) PushSessionBranch(ctx context.Context, id, repo string, workflows bool) (string, error) {
	if err := checkUserSessionID(id); err != nil {
		return "", err
	}
	org, name, err := splitUserSessionRepo(repo)
	if err != nil {
		return "", err
	}
	repo = org + "/" + name
	r.workspaceMu.Lock()
	base, minter, err := r.workspaceRemote(repo)
	r.workspaceMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("session branch push for %s: %w", repo, err)
	}
	if minter == nil {
		return "", errors.New("this hive has no token minter to push a session branch with")
	}
	if r.privStream == nil {
		return "", errors.New("this hive cannot read a session branch")
	}
	url := pushbroker.ForgeRepoURL(base, repo)
	if url == "" {
		return "", fmt.Errorf("no forge URL for %s", repo)
	}
	uid, err := r.sessionUID(id)
	if err != nil {
		return "", err
	}
	branch := userSessionWorktreeBranch(id)
	ref := "refs/heads/" + branch
	refspec := ref + ":" + ref

	ctx, cancel := context.WithTimeout(ctx, userSessionPushTimeout)
	defer cancel()
	work, err := os.MkdirTemp(userSessionWorkspaceRoot(), userSessionPushDirPrefix)
	if err != nil {
		return "", fmt.Errorf("creating the push directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := os.Chmod(work, 0o700); err != nil {
		return "", fmt.Errorf("securing the push directory: %w", err)
	}

	// 1. The session uid bundles its own branch; no token exists yet.
	bundle := filepath.Join(work, "session.bundle")
	f, err := os.OpenFile(bundle, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("creating the bundle file: %w", err)
	}
	stderr, err := r.privStream(ctx, userSessionSpec(uid), &userSessionCappedWriter{w: f, left: userSessionPushMaxBundleBytes}, "sh", "-c", userSessionPushBundleScript, "sh", userSessionWorkspaceDir(org, name), branch)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", outputErr("bundling "+branch, err, stderr)
	}

	// 2. The hive's own fresh repository takes exactly that ref from it.
	env := append(pushbroker.PushEnv(os.Environ()), "GIT_TERMINAL_PROMPT=0")
	bare := filepath.Join(work, "repo.git")
	hiveGit := func(dir string, args ...string) ([]byte, error) {
		return r.git(ctx, dir, env, append(append([]string{}, userSessionHiveGitArgs...), args...)...)
	}
	if out, err := hiveGit("", "init", "-q", "--bare", "--template=", "--", bare); err != nil {
		return "", outputErr("git init", err, out)
	}
	if out, err := hiveGit(bare, "-c", "transfer.fsckObjects=true", "fetch", "-q", "--no-tags", "--", bundle, refspec); err != nil {
		return "", outputErr("reading "+branch+" from the session's bundle", err, out)
	}
	out, err := hiveGit(bare, "rev-parse", "--verify", "-q", ref+"^{commit}")
	commit := strings.TrimSpace(string(out))
	if err != nil || !userSessionCommitPattern.MatchString(commit) {
		return "", fmt.Errorf("%s is not a commit in the session's bundle", branch)
	}
	_ = os.Remove(bundle)

	// 3. The Workflows tier needs more than the caller's say-so (see the top
	//    of this file): the runtime refuses it unless it can show the branch
	//    and the worktree it came from are the session's own uid's work
	//    alone, and the push then continues at the contributor tier.
	if workflows && !r.sessionBranchWorkflowsOwn(ctx, org, name, id, uid, branch, commit) {
		workflows = false
	}

	// 4. Only now the token: minted, stored in the private directory, used
	//    by one push of one fixed non-force refspec, removed.
	if workflows {
		// The trusted tier asks GitHub for `workflows: write`. The mint falls
		// back to a token without it when the App lacks the permission.
		minter = pushbroker.WithTier(minter, agentmode.TokenTierTrusted)
	}
	token, err := minter.MintPushToken(ctx, repo)
	if err == nil && strings.TrimSpace(token) == "" {
		err = errors.New("empty token")
	}
	if err != nil {
		return "", fmt.Errorf("minting a push token for %s: %w", repo, err)
	}
	line, err := pushbroker.CredentialStoreLine(base, token)
	if err != nil {
		return "", fmt.Errorf("push token for %s unusable: %w", repo, err)
	}
	cred := filepath.Join(work, userSessionWorkspaceCredPrefix+"push")
	defer func() { _ = os.Remove(cred) }()
	if err := os.WriteFile(cred, []byte(line), userSessionWorkspaceCredMode); err != nil {
		return "", fmt.Errorf("writing the push credential file: %w", err)
	}
	out, err = hiveGit(bare, "-c", "credential.helper=", "-c", "credential.helper=store --file="+cred,
		"push", "-q", "--no-verify", "--no-follow-tags", "--recurse-submodules=no", "--", url, refspec)
	_ = os.Remove(cred)
	if err != nil {
		err = outputErr("git push "+branch+" to "+repo, err, out)
		if userSessionWorkflowRefusalPattern.Match(out) {
			err = fmt.Errorf("%s changes files under .github/workflows/, and the hive's token may not push those. The hive pushes them only when a hive owner publishes a session that was never shared, whose branch and worktree the session's own uid alone wrote (a clean worktree on its own branch, a loose ref that uid owns naming the commit pushed), and its GitHub App has the Workflows: write permission. Commit or clean uncommitted work first, or push the branch yourself with a login that may change workflows, then publish again: %w", branch, err)
		}
		return "", err
	}
	r.logger.Info("session branch pushed by the hive", "id", id, "repo", repo, "branch", branch, "commit", commit)
	return commit, nil
}
