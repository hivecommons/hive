// Package patchid computes a patch-id-like digest of a change from the file
// list GitHub's REST API returns for a commit or a compare, so two commits
// can be recognised as the same change without a checkout. GitHub exposes no
// patch-id of its own.
package patchid

import (
	"fmt"
	"sort"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// maxFiles is GitHub's per-response file cap for a commit or a compare; a
// list that reaches it may be truncated.
const maxFiles = 300

// FromFiles returns a patch-id-like digest of files: per file, its name and
// status and the added and removed lines with whitespace and line numbers
// dropped, so the same change at shifted line numbers keeps it. ok is false
// when the patch is missing or may be truncated.
func FromFiles(files []*gh.CommitFile) (string, bool) {
	if len(files) >= maxFiles {
		return "", false
	}
	entries := make([]string, 0, len(files))
	for _, f := range files {
		var b strings.Builder
		fmt.Fprintf(&b, "%s\x00%s\x00%s\x00", f.GetFilename(), f.GetPreviousFilename(), f.GetStatus())
		patch := f.GetPatch()
		if patch == "" {
			// Binary, too large, or a rename without changes: compare the blob.
			if f.GetSHA() == "" && f.GetChanges() > 0 {
				return "", false
			}
			b.WriteString("blob:" + f.GetSHA())
		}
		for _, line := range strings.Split(patch, "\n") {
			if line == "" || (line[0] != '+' && line[0] != '-') {
				continue
			}
			b.WriteByte(line[0])
			b.WriteString(strings.Join(strings.Fields(line[1:]), ""))
			b.WriteByte('\n')
		}
		entries = append(entries, b.String())
	}
	sort.Strings(entries)
	return strings.Join(entries, "\x01"), true
}
