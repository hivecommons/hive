package agent

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// sessionWorkflowFiles checks the commits the hive is about to publish, even
// when a later commit reverted an edit. For a first push, exclude history
// already on the remote default branch. On subsequent pushes, exclude history
// already on the session branch. Neither the session's origin nor its choice
// of a base ref is authoritative. git runs only in the hive's private repo.
func sessionWorkflowFiles(git func(...string) ([]byte, error), auth []string, url, ref, commit string) ([]string, error) {
	remote := func(args ...string) ([]byte, error) {
		options := append([]string{"-c", "credential.helper="}, auth...)
		return git(append(options, args...)...)
	}
	out, err := remote("ls-remote", "--", url, "HEAD", ref)
	if err != nil {
		return nil, fmt.Errorf("reading remote refs: %w", err)
	}
	var head, branch string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		sha, name, ok := strings.Cut(line, "\t")
		if !ok || !userSessionCommitPattern.MatchString(sha) {
			return nil, errors.New("invalid remote ref")
		}
		switch name {
		case "HEAD":
			head = sha
		case ref:
			branch = sha
		}
	}
	base := branch
	if base == "" {
		base = head
	}
	if base == "" {
		return nil, errors.New("no remote base for checking workflow files")
	}
	// The default branch may have advanced since the session started. Fetch
	// only the missing base, and never update the ref that will be pushed.
	if _, err := git("cat-file", "-e", base+"^{commit}"); err != nil {
		if _, err := remote("fetch", "-q", "--no-tags", "--no-recurse-submodules", "--", url, base); err != nil {
			return nil, fmt.Errorf("fetching the remote base: %w", err)
		}
	}

	// NUL delimiters preserve exact names. Disabling rename detection exposes
	// both sides of a move, including moves out of the workflows directory.
	const prefix = ".github/workflows/"
	out, err = git("log", "--format=", "--name-only", "-z", "--no-renames", "--full-history",
		"--diff-merges=first-parent", "--root", base+".."+commit, "--", prefix)
	if err != nil {
		return nil, fmt.Errorf("reading outgoing workflow changes: %w", err)
	}
	if len(out) > 0 && out[len(out)-1] != 0 {
		return nil, errors.New("incomplete workflow path list")
	}
	var files []string
	for path := range strings.SplitSeq(string(out), "\x00") {
		if path == "" {
			continue
		}
		if !strings.HasPrefix(path, prefix) || !utf8.ValidString(path) ||
			strings.IndexFunc(path, unicode.IsControl) >= 0 || strings.ContainsAny(path, "\u2028\u2029") {
			return nil, errors.New("cannot safely display a changed workflow path")
		}
		files = append(files, path)
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}
