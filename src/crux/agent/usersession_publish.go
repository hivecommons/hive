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

	"github.com/hivecommons/hive/crux"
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
//     the session's branch was moved only from the session's own worktree,
//     which no other session can write (userSessionPushWorkflowsOwnScript and
//     ...CleanScript). The sessions group shares the clone, so another
//     session's uid can write this session's ref, and without this check a
//     read-write user with their own session could repoint the owner's session
//     ref and ride the owner's next publish (#26983 review). When the hive cannot show it, the tier is
//     refused and the push continues as a contributor push, whose token
//     GitHub fences workflow files with;
//  4. for a Workflows push, the hive checks the outgoing commits in that
//     private repository and requires the owner's confirmation of the commit
//     and workflow paths before minting the push token (#27675);
//  5. only then is the token minted (pushbroker.TokenMinter, scoped to the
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

// userSessionPushTierName maps the tier decision to its audit name.
func userSessionPushTierName(workflows bool) string {
	if workflows {
		return crux.UserSessionPushTierWorkflows
	}
	return crux.UserSessionPushTierContributor
}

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
// tier's check: $1 the clone, $2 the session's ref, $3 the session uid, $4 the
// commit the hive fetched from the session's bundle, $5 the worktree. It runs
// no git, reads no config and executes nothing the session wrote; it reads
// plain file metadata and the one ref, and fails unless:
//
//   - the ref is a loose, regular file owned by the session uid that still
//     names the bundled commit. It is opened once, and the path, the owner and
//     the content are all read from that one descriptor, so it cannot be
//     swapped between two of the tests; a symlink anywhere on the path makes
//     the descriptor's own path differ. Its mode is not tested: git writes it
//     group-writable on every commit (the clone's sharedRepository=group), so
//     another session can write it in place. The reflog test of the other half
//     is what catches that;
//   - the worktree directory is closed to group and world writes, and nothing
//     in it is owned by another uid. The modes inside it do not matter while
//     the directory is closed (the hive's own hand-over scripts make files
//     there group-writable).
const userSessionPushWorkflowsOwnScript = `set -e
c=$1; ref=$2; u=$3; commit=$4; ws=$5
[ ! -L "$c" ]
[ -d "$c/.git" ]
[ ! -L "$ws" ]
[ -d "$ws" ]
gd=$(cd -P -- "$c/.git" && pwd -P)
f="$gd/$ref"
[ ! -L "$f" ]
[ -f "$f" ]
exec 3< "$f"
[ "$(readlink /proc/self/fd/3)" = "$f" ]
[ "$(stat -L -c '%u %F' /proc/self/fd/3)" = "$u regular file" ]
[ "$(cat <&3)" = "$commit" ]
exec 3<&-
s=$(find "$ws" -maxdepth 0 -perm /022)
[ -z "$s" ]
s=$(find "$ws" -xdev ! -user "$u" -print -quit)
[ -z "$s" ]`

// userSessionPushWorkflowsCleanScript (run as the session uid:sessions gid) is
// the other half: $1 the clone, $2 the worktree, $3 the session branch, $4 the
// bundled commit. It re-establishes through the worktree scripts' owned check
// that this is the session's own worktree of that clone, then that:
//
//   - the worktree's entry in the clone is closed to every other uid, so its
//     index and its HEAD reflog are this uid's work;
//   - that reflog runs without a gap from the branch's creation to the bundled
//     commit: it starts at nothing, and each move starts where the last ended.
//     Git adds a line for every move this worktree makes (commit, amend,
//     rebase, merge, reset, switch). When another session writes the branch,
//     no line is added here, so the bundled commit is not the last one, or the
//     session's next commit starts from a commit the log never reached. While
//     HEAD is on another branch a write leaves no gap, so the log must also
//     find the branch where it left it: a switch back to any other commit, and
//     a log that does not end on the branch, are refused. (A branch the
//     session itself moved from elsewhere is refused too.) Object names are
//     compared as strings; awk would take some for numbers;
//   - the session's own branch is checked out and no tracked file has an
//     uncommitted change. The status is captured first, so a git that cannot
//     read the worktree fails the check instead of reading as clean.
const userSessionPushWorkflowsCleanScript = `set -e
clone=$1; ws=$2; b=$3; commit=$4
` + userSessionWorktreeGit + `
[ -d "$clone/.git" ]
owned
s=$(find "$a" -maxdepth 0 -perm /077)
if [ -n "$s" ]; then echo "hive: $a is open to other sessions" >&2; exit 1; fi
if ! awk -v want="$commit" -v to=" to $b" '
  BEGIN { FS = "\t"; on = 1 }
  { split($1, f, " "); old = f[1] ""; new = f[2] "" }
  (NR == 1 && old !~ /^0+$/) || (NR > 1 && old != last "") { bad = 1; exit }
  { last = new }
  $2 ~ /^checkout: moving from / {
    on = (substr($2, length($2) - length(to) + 1) == to)
    if (on && new != tip "") { bad = 1; exit }
  }
  on { tip = new }
  END { exit (bad || NR == 0 || !on || tip != want "") }' "$a/logs/HEAD"; then
  echo "hive: $b was moved outside this worktree, or its reflog is incomplete" >&2
  exit 1
fi
[ "$(g -C "$ws" symbolic-ref -q HEAD)" = "refs/heads/$b" ]
s=$(g -C "$ws" status --porcelain) || exit 1
if printf '%s\n' "$s" | grep -q '^[^?]'; then
  echo "hive: $ws has uncommitted changes to tracked files" >&2
  exit 1
fi`

// sessionBranchWorkflowsOwn reports whether the hive can show that session
// id's branch was moved only from its own worktree, and that no other session
// could write that worktree: the runtime's condition for minting the Workflows
// tier (#26983 review). The sessions group shares the clone, so without this a
// read-write user with their own session could repoint the owner's session ref
// and ride the owner's next publish. It says nothing about the commit the
// branch started from or merged; the caller's session ledger covers that. Both halves fail closed; any doubt refuses
// the tier, and the caller falls back to the contributor tier, whose token
// GitHub fences workflow files with.
func (r *UserSessionRuntime) sessionBranchWorkflowsOwn(ctx context.Context, org, name, id string, uid int, branch, commit string) bool {
	clone := userSessionWorkspaceDir(org, name)
	ws := userSessionWorktreeDir(id, org, name)
	ref := "refs/heads/" + branch
	if out, err := r.priv(ctx, userSessionRootSpec, nil, "sh", "-c", userSessionPushWorkflowsOwnScript, "sh", clone, ref, strconv.Itoa(uid), commit, ws); err != nil {
		r.logger.Warn("session branch push: Workflows tier refused: another session could have written the session's branch or worktree", "id", id, "repo", org+"/"+name, "error", outputErr("checking who wrote the session's branch and worktree", err, out).Error())
		return false
	}
	if out, err := r.priv(ctx, userSessionSpec(uid), nil, "sh", "-c", userSessionPushWorkflowsCleanScript, "sh", clone, ws, branch, commit); err != nil {
		r.logger.Warn("session branch push: Workflows tier refused: the session's branch was not moved by its own worktree alone, or the worktree is not clean on it", "id", id, "repo", org+"/"+name, "error", outputErr("checking the session's worktree", err, out).Error())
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
// file), and returns the commit it pushed and the token tier the push used
// (crux.UserSessionPushTierWorkflows or crux.UserSessionPushTierContributor).
// It never force-pushes and pushes no other ref; the target is always repo's
// own forge URL. Authorization (the opt-in, who may ask, that repo is the session's
// own) is the caller's: the dashboard's authorizeSessionPublish. Without a
// token minter it fails before anything runs.
//
// workflows lets the push carry changes under .github/workflows/: it mints a
// trusted-tier token instead of a contributor one. It returns true only for a
// hive owner publishing a session that was never shared, from a clone no
// session but an owner's ever used. Nil means no. It is asked once, when the
// hive already holds the commit it will push. If the session was shared, or
// another person's session started, before that moment, the answer shows it;
// afterwards neither can change the commit.
//
// Even when workflows returns true, the runtime refuses the tier unless it can
// show the session's branch was moved only from its own worktree
// (sessionBranchWorkflowsOwn). A refused tier falls back to the contributor
// one. A Workflows push that changes workflow files requires confirmed to
// match the private commit and its outgoing paths. Otherwise the error is a
// *crux.UserSessionWorkflowConfirmation and nothing is pushed.
func (r *UserSessionRuntime) PushSessionBranch(ctx context.Context, id, repo string, workflows func() bool, confirmed *crux.UserSessionWorkflowConfirmation) (string, string, error) {
	if err := checkUserSessionID(id); err != nil {
		return "", "", err
	}
	org, name, err := splitUserSessionRepo(repo)
	if err != nil {
		return "", "", err
	}
	repo = org + "/" + name
	r.workspaceMu.Lock()
	base, minter, err := r.workspaceRemote(repo)
	r.workspaceMu.Unlock()
	if err != nil {
		return "", "", fmt.Errorf("session branch push for %s: %w", repo, err)
	}
	if minter == nil {
		return "", "", errors.New("this hive has no token minter to push a session branch with")
	}
	if r.privStream == nil {
		return "", "", errors.New("this hive cannot read a session branch")
	}
	url := pushbroker.ForgeRepoURL(base, repo)
	if url == "" {
		return "", "", fmt.Errorf("no forge URL for %s", repo)
	}
	uid, err := r.sessionUID(id)
	if err != nil {
		return "", "", err
	}
	branch := userSessionWorktreeBranch(id)
	ref := "refs/heads/" + branch
	refspec := ref + ":" + ref

	ctx, cancel := context.WithTimeout(ctx, userSessionPushTimeout)
	defer cancel()
	work, err := os.MkdirTemp(userSessionWorkspaceRoot(), userSessionPushDirPrefix)
	if err != nil {
		return "", "", fmt.Errorf("creating the push directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := os.Chmod(work, 0o700); err != nil {
		return "", "", fmt.Errorf("securing the push directory: %w", err)
	}

	// 1. The session uid bundles its own branch; no token exists yet.
	bundle := filepath.Join(work, "session.bundle")
	f, err := os.OpenFile(bundle, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", fmt.Errorf("creating the bundle file: %w", err)
	}
	stderr, err := r.privStream(ctx, userSessionSpec(uid), &userSessionCappedWriter{w: f, left: userSessionPushMaxBundleBytes}, "sh", "-c", userSessionPushBundleScript, "sh", userSessionWorkspaceDir(org, name), branch)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", "", outputErr("bundling "+branch, err, stderr)
	}

	// 2. The hive's own fresh repository takes exactly that ref from it.
	env := append(pushbroker.PushEnv(os.Environ()), "GIT_TERMINAL_PROMPT=0")
	bare := filepath.Join(work, "repo.git")
	hiveGit := func(dir string, args ...string) ([]byte, error) {
		return r.git(ctx, dir, env, append(append([]string{}, userSessionHiveGitArgs...), args...)...)
	}
	if out, err := hiveGit("", "init", "-q", "--bare", "--template=", "--", bare); err != nil {
		return "", "", outputErr("git init", err, out)
	}
	if out, err := hiveGit(bare, "-c", "transfer.fsckObjects=true", "fetch", "-q", "--no-tags", "--", bundle, refspec); err != nil {
		return "", "", outputErr("reading "+branch+" from the session's bundle", err, out)
	}
	out, err := hiveGit(bare, "rev-parse", "--verify", "-q", ref+"^{commit}")
	commit := strings.TrimSpace(string(out))
	if err != nil || !userSessionCommitPattern.MatchString(commit) {
		return "", "", fmt.Errorf("%s is not a commit in the session's bundle", branch)
	}
	_ = os.Remove(bundle)

	// 3. The Workflows tier needs more than the caller's say-so (see the top
	//    of this file): the runtime refuses it unless it can show the branch
	//    was moved only from the session's own worktree, and the push then continues at the contributor tier.
	//    The caller is asked only now that the commit is in the hive's hands.
	trusted := workflows != nil && workflows() && r.sessionBranchWorkflowsOwn(ctx, org, name, id, uid, branch, commit)

	// 4. Only GitHub's trusted tier grants Workflows. Use a separate read-only
	// credential to locate the upstream base, never a push token.
	if trusted && base == pushbroker.DefaultForgeBaseURL {
		auth, cleanup := r.workspaceCloneAuth(ctx, base, pushbroker.WithTier(minter, pushbroker.ReadOnlyTier), repo, work)
		defer cleanup()
		files, err := sessionWorkflowFiles(func(args ...string) ([]byte, error) {
			return hiveGit(bare, args...)
		}, auth, url, ref, commit)
		cleanup()
		if err != nil {
			return "", "", fmt.Errorf("checking workflow changes: %w", err)
		}
		changes := &crux.UserSessionWorkflowConfirmation{Commit: commit, Files: files}
		if err := changes.RequireConfirmation(confirmed); err != nil {
			return "", "", err
		}
	}

	// 5. Only now the token: minted, stored in the private directory, used
	//    by one push of one fixed non-force refspec, removed.
	if trusted {
		// The trusted tier asks GitHub for `workflows: write`. The mint falls
		// back to a token without it when the App lacks the permission.
		minter = pushbroker.WithTier(minter, agentmode.TokenTierTrusted)
	}
	token, err := minter.MintPushToken(ctx, repo)
	if err == nil && strings.TrimSpace(token) == "" {
		err = errors.New("empty token")
	}
	if err != nil {
		return "", "", fmt.Errorf("minting a push token for %s: %w", repo, err)
	}
	line, err := pushbroker.CredentialStoreLine(base, token)
	if err != nil {
		return "", "", fmt.Errorf("push token for %s unusable: %w", repo, err)
	}
	cred := filepath.Join(work, userSessionWorkspaceCredPrefix+"push")
	defer func() { _ = os.Remove(cred) }()
	if err := os.WriteFile(cred, []byte(line), userSessionWorkspaceCredMode); err != nil {
		return "", "", fmt.Errorf("writing the push credential file: %w", err)
	}
	out, err = hiveGit(bare, "-c", "credential.helper=", "-c", "credential.helper=store --file="+cred,
		"push", "-q", "--no-verify", "--no-follow-tags", "--recurse-submodules=no", "--", url, refspec)
	_ = os.Remove(cred)
	if err != nil {
		err = outputErr("git push "+branch+" to "+repo, err, out)
		if userSessionWorkflowRefusalPattern.Match(out) {
			err = fmt.Errorf("%s changes files under .github/workflows/, and the hive's token may not push those. The hive pushes them only when a hive owner publishes a session that was never shared, this hive has never had a session but hive owners' and made its clone of the repository after it began recording them, the session's branch was moved only from its own clean worktree, and the hive's GitHub App has the Workflows: write permission, and the owner confirms the changes. Commit or clean uncommitted work first, or push the branch yourself with a login that may change workflows, then publish again: %w", branch, err)
		}
		return "", "", err
	}
	r.logger.Info("session branch pushed by the hive", "id", id, "repo", repo, "branch", branch, "commit", commit, "tier", userSessionPushTierName(trusted))
	return commit, userSessionPushTierName(trusted), nil
}
