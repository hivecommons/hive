package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/gitidentity"
)

// ErrExemptPushIdentity indicates that a commit's author or committer is not a hive lane.
var ErrExemptPushIdentity = errors.New("not authored and committed by a hive lane")

// ExemptForcePushRefusal is the refusal for a force push (--force-with-lease)
// onto an exempt person's PR head that does not fast-forward it. It fails
// closed: a history that cannot be read counts as not a fast-forward.
const ExemptForcePushRefusal = "exempt person's PR: a force push that does not fast-forward the PR head is refused, because it could rewind the branch and drop the person's commits (or the ancestry could not be read, so it fails closed); push new commits on top of the current head instead"

// ExemptPushIdentityCheck checks all commits added to an exempt person's PR.
// The caller must bind the subsequent push to the returned remote head with
// an explicit lease, and separately preserve its non-force push policy.
// exec runs git with the isolated git directory and its authenticated env.
// Any later history read, such as the caller's fast-forward check, must use
// ExemptPushHistoryEnv too.
func ExemptPushIdentityCheck(ctx context.Context, dir string, env []string, remote, branch, head string, lane gitidentity.SignoffLane, exec func(context.Context, string, []string, ...string) (string, error)) (string, error) {
	env = ExemptPushHistoryEnv(env)
	ref := "refs/heads/" + branch
	remoteHead, err := exec(ctx, dir, env, "ls-remote", "--refs", remote, ref)
	if err != nil {
		return "", fmt.Errorf("reading remote PR head: %w", err)
	}
	// ls-remote matches ref by its name tail, so a remote branch such as
	// x/refs/heads/<branch> is listed too; only an exact ref name counts.
	var fields []string
	for _, line := range strings.Split(remoteHead, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == ref {
			if fields != nil {
				return "", fmt.Errorf("remote PR head is listed more than once")
			}
			fields = f
		}
	}
	if fields == nil || (len(fields[0]) != 40 && len(fields[0]) != 64) || !pushBranchSHAPattern.MatchString(fields[0]) || !pushBranchSHAPattern.MatchString(head) || len(fields[0]) != len(head) {
		return "", fmt.Errorf("remote PR head is missing or unreadable")
	}
	old := fields[0]
	shallow, err := exec(ctx, dir, env, "rev-parse", "--is-shallow-repository")
	if err != nil || strings.TrimSpace(shallow) != "false" {
		return "", fmt.Errorf("cannot check complete history in a shallow or unreadable repository")
	}
	// --max-count bounds work and detects truncation rather than allowing a
	// partial walk. Missing old/new objects also make git log fail closed.
	const maxCommits = 10000
	log, err := exec(ctx, dir, env, "log", "-z", "--max-count=10001", "--format=%H%x00%an%x00%ae%x00%cn%x00%ce", old+".."+head, "--")
	if err != nil {
		return "", fmt.Errorf("reading added commits: %w", err)
	}
	if log == "" {
		return old, nil
	}
	if !strings.HasSuffix(log, "\x00") {
		return "", fmt.Errorf("truncated commit history")
	}
	parts := strings.Split(strings.TrimSuffix(log, "\x00"), "\x00")
	if len(parts)%5 != 0 || len(parts)/5 > maxCommits {
		return "", fmt.Errorf("truncated or excessive commit history")
	}
	for i := 0; i < len(parts); i += 5 {
		if !pushBranchSHAPattern.MatchString(parts[i]) {
			return "", fmt.Errorf("invalid commit ID in history")
		}
		if !gitidentity.ExemptLaneIdentity(lane, parts[i+1], parts[i+2]) || !gitidentity.ExemptLaneIdentity(lane, parts[i+3], parts[i+4]) {
			return "", fmt.Errorf("commit %s is %w", parts[i], ErrExemptPushIdentity)
		}
	}
	return old, nil
}

// ExemptPushHistoryEnv returns a copy of env for reading history from the
// agent-writable object store: it ignores replace refs and any commit-graph
// file, so parents come from the commit objects themselves and a crafted
// graph cannot narrow the old..head walk or fake an ancestry check.
func ExemptPushHistoryEnv(env []string) []string {
	return withGitConfig(append(append([]string(nil), env...), "GIT_NO_REPLACE_OBJECTS=1"), "core.commitGraph", "false")
}

// withGitConfig adds one command-scope git config pair after any pairs env
// already carries through GIT_CONFIG_COUNT, so it takes precedence.
func withGitConfig(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+3)
	count := 0
	for _, e := range env {
		if n, ok := strings.CutPrefix(e, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(n)
			continue
		}
		out = append(out, e)
	}
	return append(out,
		fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", count, key),
		fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", count, value),
		"GIT_CONFIG_COUNT="+strconv.Itoa(count+1))
}
