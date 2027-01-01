// Package derivedconflict merges a base branch into a conflicted pull
// request head, resolving only derived files, without an agent
// (hivecommons/hive#28957).
//
// The resolver itself is the target repository's own
// .github/scripts/derived-conflict-merge.sh (landed as the resolver step,
// hivecommons/hive#29021): it merges the base into a checkout of the PR head
// and resolves only conflicts with a known deterministic step — the generated
// dashboard index and the line-break docs pages — declining anything else
// (API reference citations cite files without line numbers, so an
// api-reference conflict is always declined) and leaving the tree untouched. This
// package is the caller that step was left open for: it materialises the two
// checkouts the script needs, runs the script from the BASE branch's tree in
// a step that holds no credential, and commits and pushes the resolved merge
// so the required checks run on the new head as for any push.
//
// Security shape, mirroring the script's own contract: every script and the
// Go generator run from the trusted base checkout, never from the PR, so a
// pull request cannot make this step execute its own code; the PR's tree only
// supplies data. The git commands that touch PR content run with the same
// hardened, credential-free environment the push-branch relay uses
// (github.PushBranchGitEnv with an empty token: no prompts, no hooks, no
// system or global config, no credential helpers), and every token-shaped
// variable is stripped from the resolver's environment on top of the script's
// own unset. Only the fetch and the push — which touch no PR content — run
// with the credential, and the push is a fast-forward of the head the request
// named, so a branch that moved in the meantime is rejected by git itself.
package derivedconflict

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Exit statuses of the resolver step's contract
// (.github/scripts/derived-conflict-merge.sh): 0 resolved and staged, 1
// declined with the tree untouched, 2 the merge is clean and there is nothing
// derived to resolve.
const (
	scriptResolved = 0
	scriptDeclined = 1
	scriptClean    = 2
)

// DefaultScriptPath is the resolver's repository-relative path, looked up in
// the trusted base checkout.
const DefaultScriptPath = ".github/scripts/derived-conflict-merge.sh"

// DefaultMirrorRoot is where the persistent bare mirrors live, one per
// repository, so a cold clone is paid once per repository and later attempts
// fetch incrementally.
const DefaultMirrorRoot = "/data/derived-conflict-mirror"

// CommandTimeout bounds one git or bash command; FetchTimeout bounds the
// mirror fetch, which on a cold mirror clones the whole repository (the same
// split as pkg/proverlap's trial-merge runner).
const (
	DefaultCommandTimeout = 2 * time.Minute
	DefaultFetchTimeout   = 20 * time.Minute
)

// Signature is the identity the merge commit is authored and signed off as.
type Signature struct {
	Name  string
	Email string
}

// Request is one mechanical merge attempt.
type Request struct {
	// Repo is the repository as "owner/name"; it only names the mirror.
	Repo string
	// Number is the pull request, for the commit message.
	Number int
	// HeadRef is the PR's head branch IN THE SAME REPOSITORY as the mirror
	// remote (a fork's branch cannot be pushed through the base remote).
	HeadRef string
	// HeadSHA is the head the classification saw; a branch that moved before
	// the fetch declines, so the attempt never merges a stale head.
	HeadSHA string
	// BaseRef is the base branch to merge.
	BaseRef string
	// Remote is the HTTPS remote URL (a local path in tests).
	Remote string
	// CredEnv builds the credentialed git pairs for a command run in dir
	// (github.Client.GitReadEnv): the token as an http extraHeader on
	// exactly the remote, plus the hardened config pairs. It is used only
	// for the fetch and the push, never for a command that reads PR
	// content; the runner appends its pairs to the process environment,
	// which those two commands may see. Nil means no credential (tests,
	// local remotes).
	CredEnv func(dir string) []string
	// Committer is the merge commit's author and sign-off.
	Committer Signature
	// Message overrides the default commit message when non-empty.
	Message string
}

// Outcome statuses.
const (
	StatusResolved = "resolved"
	StatusDeclined = "declined"
	StatusClean    = "clean"
	StatusError    = "error"
)

// Outcome is one attempt's result. NewHead, TreeSHA and BaseTip are set only
// on StatusResolved: the pushed merge commit, its tree, and the base tip that
// was merged in (the merge commit's second parent), which is what the review
// carry proves against.
type Outcome struct {
	Status  string
	Reason  string
	NewHead string
	TreeSHA string
	BaseTip string
}

// commandRunner runs one command in dir and returns its combined output, its
// exit status and the error for a command that could not run at all. An exit
// status of 1 is a completed command — the resolver's "declined" — not an
// error. A test replaces it.
type commandRunner func(ctx context.Context, dir string, env []string, name string, args ...string) (output string, code int, err error)

// Runner runs the mechanical merges. Zero fields take their defaults; it is
// safe for one goroutine at a time, like the sweep that drives it.
type Runner struct {
	// MirrorRoot is the directory holding one bare mirror per repository
	// (DefaultMirrorRoot).
	MirrorRoot string
	// ScriptPath is the resolver's repository-relative path
	// (DefaultScriptPath).
	ScriptPath string
	// Run replaces the command invocation (tests).
	Run commandRunner
	// Log receives one line per declined or failed step.
	Log func(msg string, args ...any)
}

func (r *Runner) log(msg string, args ...any) {
	if r != nil && r.Log != nil {
		r.Log(msg, args...)
	}
}

// run runs one command with the runner's default or injected invocation.
func (r *Runner) run(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
	run := r.Run
	if run == nil {
		run = runCommand
	}
	return run(ctx, dir, env, name, args...)
}

// runCommand is the default commandRunner. env is the command's WHOLE
// environment — nil inherits the process environment — bounded by the
// command timeout (the fetch by the longer fetch timeout). The list is
// authoritative, never a suffix on the unfiltered process environment:
// that would hand back every variable plainEnv strips (for a duplicated
// name the first, unfiltered occurrence is the one the child reads), so
// only credEnv — the fetch and the push, which carry the credential by
// contract — builds on the process environment itself.
func runCommand(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
	timeout := DefaultCommandTimeout
	if name == "git" && len(args) > 0 && args[0] == "fetch" {
		timeout = DefaultFetchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- name and args are built by this package from validated inputs, never from the pull request
	cmd.Dir = dir
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code, err = ee.ExitCode(), nil
		}
	}
	return out.String(), code, err
}

// git runs git in dir with env.
func (r *Runner) git(ctx context.Context, dir string, env []string, args ...string) (string, int, error) {
	return r.run(ctx, dir, env, "git", args...)
}

// repoPart is one character an owner or name may carry, as in
// pkg/proverlap: the mirror layout is built from validated parts only.
func repoPart(part string) bool {
	if part == "" || part == "." || part == ".." {
		return false
	}
	for _, c := range part {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

// mirrorDir is the bare mirror of repo ("owner/name") under the root.
func (r *Runner) mirrorDir(repo string) (string, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || !repoPart(owner) || !repoPart(name) {
		return "", fmt.Errorf("derived conflict: %q is not an owner/name repository", repo)
	}
	root := r.MirrorRoot
	if strings.TrimSpace(root) == "" {
		root = DefaultMirrorRoot
	}
	return filepath.Join(root, owner, name+".git"), nil
}

// plainEnv is the environment for every command that touches PR content: the
// process environment with every credential-shaped variable stripped, plus the
// hardened git pairs of the push-branch relay with NO credential
// (github.PushBranchGitEnv with an empty token). The resolver script also
// unsets the GitHub tokens it knows; stripping them here covers the rest
// (job-scoped runner credentials, any future *TOKEN* or *SECRET*) before the
// script ever runs. The strip matches the NAME, not the value, and is
// deliberately broad: a build-cache access key (CACHEPROG_S3_ACCESS_KEY_SECRET)
// is as much a credential as a token, and the resolver step holds none by
// contract, so a false positive only removes something the script must not
// have anyway.
func plainEnv(dir, remote string) []string {
	filtered := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(name)
		if credentialShapedEnvName(up) {
			continue
		}
		filtered = append(filtered, kv)
	}
	return append(filtered, github.PushBranchGitEnv(dir, remote, "")...)
}

// credentialShapedEnvName reports whether an upper-cased variable NAME looks
// like a credential: it carries TOKEN, SECRET, PASSWORD, PASSWD, CREDENTIAL,
// AUTHORIZATION, API_KEY or ACCESS_KEY (cloud access keys, AWS_ACCESS_KEY_ID
// included), or sits under the GH_/GITHUB_ namespaces (which hold the
// runner's job token even when the name says otherwise).
func credentialShapedEnvName(up string) bool {
	for _, marker := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "AUTHORIZATION", "API_KEY", "ACCESS_KEY"} {
		if strings.Contains(up, marker) {
			return true
		}
	}
	return strings.HasPrefix(up, "GH_") || strings.HasPrefix(up, "GITHUB_")
}

// mergeIdentEnv is the git identity for the merge the resolver script starts
// and for the commit the caller makes of it: the request's committer when
// fully set, else a neutral default. It is an author name, never a
// credential, so it may ride along with plainEnv; without it git cannot
// merge or commit under that config-free environment.
func mergeIdentEnv(req Request) []string {
	name, email := req.Committer.Name, req.Committer.Email
	if name == "" {
		name = "derived-conflict"
	}
	if email == "" {
		email = "dc@hive"
	}
	return []string{
		"GIT_AUTHOR_NAME=" + name,
		"GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name,
		"GIT_COMMITTER_EMAIL=" + email,
	}
}

// credEnv is the complete environment for the fetch and the push in dir:
// the process environment — these are the two commands that carry the
// credential by contract, and git needs PATH and the like — plus the
// hardened git pairs and, through req.CredEnv, the token header.
func credEnv(req Request, dir string) []string {
	base := os.Environ()
	if req.CredEnv == nil {
		return append(base, github.PushBranchGitEnv(dir, req.Remote, "")...)
	}
	return append(base, req.CredEnv(dir)...)
}

// firstLine is a command's first output line, trimmed.
func firstLine(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(line)
}

// lastLines is a command's last n non-empty output lines, for decline
// reasons.
func lastLines(out string, n int) string {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	var picked []string
	for i := len(lines) - 1; i >= 0 && len(picked) < n; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			picked = append([]string{trimmed}, picked...)
		}
	}
	return strings.Join(picked, "; ")
}

// decline is the outcome for a refused merge.
func decline(reason string) Outcome {
	return Outcome{Status: StatusDeclined, Reason: reason}
}

// fail is the outcome for a step that could not complete; the caller may
// retry it later, unlike a decline.
func fail(reason string) Outcome {
	return Outcome{Status: StatusError, Reason: reason}
}

// Attempt runs one mechanical merge for req. It never partially pushes: the
// push is the last step, and every earlier failure leaves the remote
// untouched (the resolver script itself aborts its merge on a decline).
func (r *Runner) Attempt(ctx context.Context, req Request) Outcome {
	if r == nil {
		return fail("no runner")
	}
	if req.HeadSHA == "" || req.BaseRef == "" || strings.TrimSpace(req.Remote) == "" {
		return decline("the request names no head, base or remote")
	}
	if !github.ValidPushBranchName(req.HeadRef) {
		return decline(fmt.Sprintf("head ref %q is not a branch this runner may push", req.HeadRef))
	}
	// Defense-in-depth on the fetch refspec (its + prefix already blocks
	// option injection): the base ref is pull-request-supplied like the
	// head ref, so it gets the same branch-name refusal.
	if !github.ValidPushBranchName(req.BaseRef) {
		return decline(fmt.Sprintf("base ref %q is not a branch this runner may merge", req.BaseRef))
	}
	if strings.HasPrefix(strings.TrimSpace(req.Remote), "-") {
		return decline("refusing the remote URL")
	}
	mirror, err := r.mirrorDir(req.Repo)
	if err != nil {
		return decline(err.Error())
	}
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		return fail(fmt.Sprintf("mirror directory: %v", err))
	}

	// The mirror holds the two refs this attempt needs under fixed local
	// names, so the PR-supplied branch name never reaches a refspec's
	// left side. Re-running init on an existing mirror is a no-op.
	if _, code, err := r.git(ctx, filepath.Dir(mirror), nil, "init", "--bare", mirror); err != nil || code != 0 {
		return fail(fmt.Sprintf("mirror init: %v (exit %d)", err, code))
	}
	if _, code, err := r.git(ctx, mirror, credEnv(req, mirror), "fetch", "--no-tags", req.Remote,
		"+"+req.HeadRef+":refs/heads/pr-head", "+"+req.BaseRef+":refs/heads/base-tip"); err != nil || code != 0 {
		return fail(fmt.Sprintf("mirror fetch: %v (exit %d)", err, code))
	}
	out, code, err := r.git(ctx, mirror, nil, "rev-parse", "--verify", "refs/heads/pr-head")
	if err != nil || code != 0 {
		return fail(fmt.Sprintf("head ref not fetched: %v", err))
	}
	if head := firstLine(out); !strings.EqualFold(head, req.HeadSHA) {
		return decline(fmt.Sprintf("the head moved before the attempt (%s, classified at %s)", head, req.HeadSHA))
	}
	out, code, err = r.git(ctx, mirror, nil, "rev-parse", "--verify", "refs/heads/base-tip")
	if err != nil || code != 0 {
		return fail(fmt.Sprintf("base ref not fetched: %v", err))
	}
	baseTip := firstLine(out)

	// Two worktrees off the one mirror: the PR head the script merges into,
	// and the trusted base checkout every script and the generator run from.
	scratch, err := os.MkdirTemp("", "derived-conflict-")
	if err != nil {
		return fail(fmt.Sprintf("scratch directory: %v", err))
	}
	// Defers run last-in-first-out, so the prune is registered first to run
	// last, after RemoveAll has deleted both worktree directories: pruning
	// while they still exist is a no-op, and the mirror is persistent, so
	// every attempt would leave two stale entries under <mirror>/worktrees/.
	// Registering before the adds also covers a worktree whose add failed.
	defer r.git(context.Background(), mirror, nil, "worktree", "prune")
	defer os.RemoveAll(scratch)
	prDir := filepath.Join(scratch, "pr")
	trustedDir := filepath.Join(scratch, "trusted")
	for _, w := range []struct{ dir, commit string }{{prDir, req.HeadSHA}, {trustedDir, baseTip}} {
		if _, code, err := r.git(ctx, mirror, plainEnv(mirror, req.Remote), "worktree", "add", "--detach", w.dir, w.commit); err != nil || code != 0 {
			return fail(fmt.Sprintf("worktree %s: %v (exit %d)", w.dir, err, code))
		}
	}

	script := filepath.Join(trustedDir, r.scriptPath())
	if _, err := os.Stat(script); err != nil {
		return decline("the base branch carries no derived-conflict resolver at " + r.scriptPath())
	}

	// The resolver step: base-branch code, PR data, no credential. The merge
	// the script starts needs a git identity to get as far as recording its
	// conflicts: plainEnv turns system and global config off, and `git merge
	// --no-commit` fails with "Committer identity unknown" before any conflict
	// reaches the index — every attempt would decline on an empty unmerged
	// list. mergeIdentEnv supplies the request's committer (a neutral default
	// when unset); it is an author name, not a credential, and the script
	// leaves the commit itself to the caller.
	out, code, err = r.run(ctx, prDir, append(plainEnv(prDir, req.Remote), mergeIdentEnv(req)...), "bash", script, baseTip, trustedDir)
	if err != nil {
		return fail(fmt.Sprintf("resolver could not run: %v", err))
	}
	switch code {
	case scriptResolved:
	case scriptDeclined:
		reason := lastLines(out, 2)
		if reason == "" {
			reason = "the resolver declined"
		}
		return decline(reason)
	case scriptClean:
		return Outcome{Status: StatusClean, Reason: "the merge is clean; there is nothing derived to resolve"}
	default:
		return fail(fmt.Sprintf("resolver exited %d: %s", code, lastLines(out, 2)))
	}

	// Commit the staged merge under the request's identity, signed off by
	// its own committer (the DCO checks read every commit, merges included).
	message := req.Message
	if strings.TrimSpace(message) == "" {
		message = fmt.Sprintf("Merge %s into %s for #%d (derived conflicts resolved)\n\n"+
			"Resolved by the base branch's derived-conflict-merge.sh: only derived files\n"+
			"with a deterministic resolution step were touched (hivecommons/hive#28957).",
			req.BaseRef, req.HeadRef, req.Number)
	}
	if _, code, err := r.git(ctx, prDir, append(plainEnv(prDir, req.Remote), mergeIdentEnv(req)...), "commit", "-s", "-m", message); err != nil || code != 0 {
		return fail(fmt.Sprintf("committing the resolved merge: %v (exit %d)", err, code))
	}
	out, code, err = r.git(ctx, prDir, plainEnv(prDir, req.Remote), "rev-parse", "HEAD")
	if err != nil || code != 0 {
		return fail(fmt.Sprintf("reading the new head: %v", err))
	}
	newHead := firstLine(out)
	out, code, err = r.git(ctx, prDir, plainEnv(prDir, req.Remote), "rev-parse", "HEAD^{tree}")
	if err != nil || code != 0 {
		return fail(fmt.Sprintf("reading the new tree: %v", err))
	}
	treeSHA := firstLine(out)

	// The push: a fast-forward of the classified head, so a branch that
	// moved meanwhile is rejected by the remote rather than overwritten.
	if _, code, err := r.git(ctx, prDir, credEnv(req, prDir), "push", req.Remote, "HEAD:refs/heads/"+req.HeadRef); err != nil || code != 0 {
		return fail(fmt.Sprintf("pushing the resolved merge: %v (exit %d)", err, code))
	}
	r.log("derived conflict: resolved mechanically", "repo", req.Repo, "number", req.Number,
		"head", req.HeadSHA, "new_head", newHead, "base_tip", baseTip, "tree", treeSHA)
	return Outcome{Status: StatusResolved, NewHead: newHead, TreeSHA: treeSHA, BaseTip: baseTip}
}

// scriptPath is the resolver's repository-relative path with the default.
func (r *Runner) scriptPath() string {
	if p := strings.TrimSpace(r.ScriptPath); p != "" {
		return p
	}
	return DefaultScriptPath
}

// AttemptTimeout is the bound the caller wraps one attempt in, sized from
// the fetch timeout — the cold mirror fetch is the long pole and is paid
// once per repository — plus a command budget for the worktrees, the
// resolver, the commit and the push. It must exceed DefaultFetchTimeout:
// an attempt bound below the fetch timeout cuts off every slow cold clone
// before the fetch's own bound, erroring it to an hourly retry, so the
// fetch timeout could never take effect.
const AttemptTimeout = DefaultFetchTimeout + 4*DefaultCommandTimeout

// String renders an outcome for logs and ledgers.
func (o Outcome) String() string {
	if o.Reason == "" {
		return o.Status
	}
	return o.Status + ": " + o.Reason
}
