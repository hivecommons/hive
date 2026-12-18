package gfi

import (
	"regexp"
	"strings"
)

// Ready-branch issues (hivecommons/hive#24890, hivecommons/hive#24891).
//
// A lane that files an issue while it already has the fix on a pushed branch
// stamps ReadyBranchMarker on the body. The issue is then the filer's own
// next step, not newcomer work: an outside contributor invited to it would
// redo finished work. The sweep skips such an issue and withdraws an
// advertisement that landed anyway; the issue-request watcher files it
// without the filed-for-help marker so the filer's claim is admitted.
const (
	// ReadyBranchMarkerPrefix opens the structured body marker.
	ReadyBranchMarkerPrefix = "<!-- hive:ready-branch "

	// SkipReadyBranch is the Decision.Skip reason for an issue whose filer
	// has posted a ready branch.
	SkipReadyBranch = "ready-branch"
)

var (
	readyBranchMarkerRE = regexp.MustCompile(`<!--\s*hive:ready-branch\s+([^\s<>]+)\s*-->`)
	readyBranchNameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
)

// ReadyBranchMarker is the body marker naming the filer's pushed branch.
func ReadyBranchMarker(branch string) string {
	return ReadyBranchMarkerPrefix + branch + " -->"
}

// ValidReadyBranch reports whether branch is a name the marker can carry.
func ValidReadyBranch(branch string) bool {
	return readyBranchNameRE.MatchString(branch)
}

// ReadyBranch returns the branch named by body's ready-branch marker, or "".
// A marker inside a code span or fence is only documentation and does not
// count.
func ReadyBranch(body string) string {
	m := readyBranchMarkerRE.FindStringSubmatch(codeSpanRE.ReplaceAllString(body, ""))
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}
