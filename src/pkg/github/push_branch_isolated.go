package github

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The push itself runs from a hive-owned GIT_DIR (hivecommons/hive#19959).
//
// Refusing a redirecting config (pushBranchConfigRefusal) alone leaves a race:
// the agent still owns its checkout and can rewrite .git/config, or a file it
// includes, between the relay's listing and the push, and every git process
// re-reads it. So the push never reads the agent's repository at all, only
// its object store: git runs with GIT_DIR set to a fresh directory the hive
// writes (a minimal config, HEAD and the one branch ref, at the sha the relay
// already resolved) and GIT_OBJECT_DIRECTORY pointing at the checkout's
// objects. With system and global config also off, the only config the push
// reads is the hive's own plus the command-scope pins. The shallow list, when
// the checkout has one, is copied so a shallow clone still pushes.

// pushBranchRepoInfoArgs ask git for the checkout's common git dir (where
// the objects live, also for a linked worktree) and its object format, one
// per line.
var pushBranchRepoInfoArgs = []string{"rev-parse", "--path-format=absolute", "--git-common-dir", "--show-object-format"}

// pushBranchShallowMaxBytes caps the shallow list copied from the checkout.
// One line per shallow commit; a real list is far smaller.
const pushBranchShallowMaxBytes = 8 << 20

// pushBranchIsolatedDirMode keeps the hive-owned GIT_DIR private to the hive.
const pushBranchIsolatedDirMode = 0o700

// pushBranchIsolatedFileMode is the mode of the files written into it.
const pushBranchIsolatedFileMode = 0o600

// pushBranchSHAPattern is the shape of the object id written into the
// hive-owned ref: hex only, so it can never carry a newline or a path.
var pushBranchSHAPattern = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// pushBranchIsolatedGitDir builds the hive-owned GIT_DIR for pushing branch
// at sha from a checkout whose rev-parse output (pushBranchRepoInfoArgs) is
// repoInfo. It returns the directory, the environment to add to the push
// (after pushBranchGitEnv), and a cleanup that removes the directory. When
// ownerUID > 0 the checkout's object store must be owned by that UID, the
// same rule validatePushBranchDir applies to the checkout itself.
func pushBranchIsolatedGitDir(repoInfo, branch, sha string, ownerUID int) (string, []string, func(), error) {
	commonDir, format, objects, err := pushBranchObjectStore(repoInfo, ownerUID)
	if err != nil {
		return "", nil, nil, err
	}
	if !pushBranchSHAPattern.MatchString(sha) {
		return "", nil, nil, fmt.Errorf("resolved commit %q is not an object id", sha)
	}
	dir, cleanup, err := pushBranchHiveGitDir("hive-push-*", commonDir, format, map[string]string{
		"HEAD":                 "ref: refs/heads/" + branch + "\n",
		"refs/heads/" + branch: sha + "\n",
	})
	if err != nil {
		return "", nil, nil, err
	}
	env := []string{
		"GIT_DIR=" + dir,
		"GIT_OBJECT_DIRECTORY=" + objects,
	}
	return dir, env, cleanup, nil
}

// pushBranchHiveGitDir writes a fresh hive-owned bare GIT_DIR (a temp dir
// named by pattern) for a checkout whose common git dir and object format are
// commonDir and format: the config for that format, the given files (slash
// paths relative to the dir, at least HEAD), the checkout's shallow list when
// it has one, and empty objects/ and refs/ directories. git only accepts a
// GIT_DIR that has a valid HEAD, objects/ and refs/; without them every
// command dies with "not a git repository" (#23108). The shallow list tells
// git where the checkout's history ends, so walking it from this dir does not
// stop at a parent the checkout never had.
func pushBranchHiveGitDir(pattern, commonDir, format string, files map[string]string) (string, func(), error) {
	if _, ok := files["HEAD"]; !ok {
		return "", nil, errors.New("hive-owned git dir has no HEAD")
	}
	shallow, _, err := readUntrustedFile(filepath.Join(commonDir, "shallow"), pushBranchShallowMaxBytes)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("checkout shallow list: %w", err)
	}

	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	config := "[core]\n\trepositoryformatversion = 0\n\tbare = true\n"
	if format == "sha256" {
		config = "[core]\n\trepositoryformatversion = 1\n\tbare = true\n[extensions]\n\tobjectformat = sha256\n"
	}
	all := map[string]string{"config": config}
	for name, content := range files {
		all[name] = content
	}
	if len(shallow) > 0 {
		all["shallow"] = string(shallow)
	}
	for name, content := range all {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), pushBranchIsolatedDirMode); err != nil {
			cleanup()
			return "", nil, err
		}
		if err := os.WriteFile(path, []byte(content), pushBranchIsolatedFileMode); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	for _, sub := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), pushBranchIsolatedDirMode); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return dir, cleanup, nil
}

// pushBranchObjectStore splits pushBranchRepoInfoArgs output and validates the
// checkout's common git dir and object store: absolute, a supported object
// format, an object store that exists and (when ownerUID > 0) is owned by the
// requesting agent. It is the shared gate for every hive-owned git dir the
// push relay builds from the agent's checkout.
func pushBranchObjectStore(repoInfo string, ownerUID int) (commonDir, format, objects string, err error) {
	lines := strings.Split(strings.TrimSpace(repoInfo), "\n")
	if len(lines) != 2 {
		return "", "", "", fmt.Errorf("unexpected rev-parse output for the checkout's git dir: %q", firstOutputLines(repoInfo, 3))
	}
	commonDir, format = strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	if !filepath.IsAbs(commonDir) {
		return "", "", "", fmt.Errorf("checkout git dir %q is not absolute", commonDir)
	}
	if format != "sha1" && format != "sha256" {
		return "", "", "", fmt.Errorf("checkout object format %q is not supported", format)
	}
	objects = filepath.Join(commonDir, "objects")
	fi, err := os.Lstat(objects)
	if err != nil {
		return "", "", "", fmt.Errorf("checkout object store: %w", err)
	}
	if !fi.IsDir() {
		return "", "", "", fmt.Errorf("checkout object store %q is not a directory", objects)
	}
	if ownerUID > 0 {
		if owner := fileOwnerUID(fi); owner != ownerUID {
			return "", "", "", fmt.Errorf("checkout object store %q is owned by uid %d, not by the requesting agent (uid %d)", objects, owner, ownerUID)
		}
	}
	return commonDir, format, objects, nil
}

// pushBranchLeaseHEAD is the lease scratch repo's HEAD. git requires a valid
// HEAD to accept the dir as GIT_DIR at all; the recovery only ever names its
// scratch ref and commit ids explicitly, so HEAD stays an unborn branch.
const pushBranchLeaseHEAD = "ref: refs/heads/hive-push-lease\n"

// pushBranchLeaseGitDir builds the hive-owned scratch GIT_DIR the push relay
// fetches into when it recovers from a stale --force-with-lease (#21225). The
// fetch writes its objects into hive-owned storage and reads the checkout's
// objects through GIT_ALTERNATE_OBJECT_DIRECTORIES, so refreshing the remote
// branch never writes into the agent-owned object store, and the fetched head
// and the local commit can still be compared (merge-base, log) in one repo.
// It is a complete repository to git (pushBranchHiveGitDir); without HEAD and
// refs/ every refresh died with "not a git repository" (#23108).
func pushBranchLeaseGitDir(repoInfo string, ownerUID int) (string, []string, func(), error) {
	commonDir, format, objects, err := pushBranchObjectStore(repoInfo, ownerUID)
	if err != nil {
		return "", nil, nil, err
	}
	// GIT_ALTERNATE_OBJECT_DIRECTORIES is a path-LIST variable: a ':' in the
	// path would split it into two entries, so a crafted checkout path could
	// name a second object store. Refuse rather than take that path apart.
	if strings.ContainsRune(objects, os.PathListSeparator) {
		return "", nil, nil, fmt.Errorf("checkout object store %q contains the path-list separator %q", objects, string(os.PathListSeparator))
	}
	dir, cleanup, err := pushBranchHiveGitDir("hive-push-lease-*", commonDir, format, map[string]string{
		"HEAD": pushBranchLeaseHEAD,
	})
	if err != nil {
		return "", nil, nil, err
	}
	env := []string{
		"GIT_DIR=" + dir,
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(dir, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects,
	}
	return dir, env, cleanup, nil
}
