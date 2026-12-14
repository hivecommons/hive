package upstreamwatch

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// ChangedFile is one file of a pull request's diff, as GitHub's files API
// reports it.
type ChangedFile struct {
	// Path is the file's path after the change.
	Path string
	// PreviousPath is the path before a rename; empty otherwise.
	PreviousPath string
	// Status is GitHub's file status: added, removed, modified, renamed,
	// copied, changed or unchanged.
	Status string
	// Patch is the unified diff of the file. GitHub leaves it empty for a
	// binary file, a diff too large to show, and a rename without changes.
	Patch string
	// Changes counts added plus removed lines.
	Changes int
	// SHA is the blob SHA after the change.
	SHA string
}

// GitHub file statuses the apply check understands.
const (
	fileAdded    = "added"
	fileRemoved  = "removed"
	fileModified = "modified"
	fileChanged  = "changed"
	fileRenamed  = "renamed"
)

// fixTypes are the Conventional Commits types that mark a fix.
var fixTypes = map[string]bool{"fix": true, "bugfix": true, "hotfix": true}

// leadingLaneRE matches a leading "[lane] " tag on a PR title.
var leadingLaneRE = regexp.MustCompile(`^\[[A-Za-z0-9_-]+\]\s*`)

// isFixTitle reports whether a PR title has the fix type: a leading 🐛 (or
// its :bug: shortcode), or a Conventional Commits "fix:" / "bugfix:" /
// "hotfix:" header, with an optional scope and "!", after an optional lane
// tag and emoji.
func isFixTitle(title string) bool {
	t := strings.TrimSpace(title)
	for range 2 {
		t = strings.TrimSpace(leadingLaneRE.ReplaceAllString(t, ""))
		if strings.HasPrefix(t, "🐛") || strings.HasPrefix(strings.ToLower(t), ":bug:") {
			return true
		}
		t = strings.TrimLeftFunc(t, func(r rune) bool {
			return unicode.Is(unicode.So, r) || r == '\uFE0F' || r == '\u200D' || unicode.IsSpace(r)
		})
	}
	return fixTypes[conventionalPrefix(t)]
}

// linkedIssueRE matches a closing keyword and the issue it closes.
var linkedIssueRE = regexp.MustCompile(`(?i)\b(?:fix(?:e[sd])?|close[sd]?|resolve[sd]?)\s*:?\s+(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#(\d+)\b`)

// linkedIssue returns the first fork issue body closes with a GitHub closing
// keyword: a bare "#N" or one qualified with the fork's own owner/repo.
func linkedIssue(body, fork string) int {
	for _, m := range linkedIssueRE.FindAllStringSubmatch(body, -1) {
		if m[1] != "" && !strings.EqualFold(m[1], fork) {
			continue
		}
		if n, err := strconv.Atoi(m[2]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// docNames are base names (before the extension) of documentation files.
var docNames = map[string]bool{
	"readme": true, "changelog": true, "changes": true, "news": true, "authors": true,
	"contributors": true, "license": true, "copying": true, "contributing": true, "notice": true,
}

// docExts are documentation file extensions.
var docExts = map[string]bool{".md": true, ".markdown": true, ".rst": true, ".adoc": true, ".asciidoc": true}

// docDirs and testDirs are path segments that hold documentation and tests.
var (
	docDirs  = map[string]bool{"doc": true, "docs": true, "documentation": true, "changelog.d": true}
	testDirs = map[string]bool{"test": true, "tests": true, "testdata": true, "__tests__": true, "__snapshots__": true}
)

// forkOnlyPrefixes are paths of the fork's own CI and agent tooling, which an
// upstream has no use for.
var forkOnlyPrefixes = []string{
	".github/", ".gitlab/", ".circleci/", ".buildkite/", ".woodpecker/", ".forgejo/", ".gitea/", ".claude/",
}

// forkOnlyFiles are single files of the fork's own CI.
var forkOnlyFiles = map[string]bool{
	".gitlab-ci.yml": true, ".travis.yml": true, ".drone.yml": true, ".woodpecker.yml": true, ".cirrus.yml": true,
	"appveyor.yml": true, ".appveyor.yml": true, "azure-pipelines.yml": true, "jenkinsfile": true,
}

// isCodePath reports whether p belongs in the code-only diff: it is not
// documentation, a test, or the fork's own CI or agent tooling.
func isCodePath(p string) bool {
	lower := strings.ToLower(strings.TrimPrefix(p, "/"))
	if forkOnlyFiles[lower] {
		return false
	}
	for _, prefix := range forkOnlyPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	segments := strings.Split(lower, "/")
	for _, dir := range segments[:len(segments)-1] {
		if docDirs[dir] || testDirs[dir] {
			return false
		}
	}
	base := segments[len(segments)-1]
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if docExts[ext] || docNames[stem] || docNames[base] {
		return false
	}
	switch {
	case strings.HasSuffix(stem, "_test"), strings.HasSuffix(stem, ".test"), strings.HasSuffix(stem, ".spec"),
		strings.HasSuffix(stem, "_spec"), strings.HasPrefix(base, "test_") && ext == ".py":
		return false
	}
	return true
}

// codeOnly keeps the files of a diff that belong in the code-only check.
func codeOnly(files []ChangedFile) []ChangedFile {
	var out []ChangedFile
	for _, f := range files {
		if isCodePath(f.Path) {
			out = append(out, f)
		}
	}
	return out
}

// hunk is one "@@ -a,b +c,d @@" section of a unified diff.
type hunk struct {
	oldStart, oldLines int
	newStart, newLines int
	// lines are the hunk body: op is ' ', '-' or '+'.
	lines []hunkLine
}

type hunkLine struct {
	op   byte
	text string
}

var hunkHeaderRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parseHunks parses the hunks of one file's unified diff. A "\ No newline at
// end of file" marker is ignored: lines are compared without their newline.
func parseHunks(patch string) ([]hunk, error) {
	var hunks []hunk
	var cur *hunk
	oldLeft, newLeft := 0, 0
	for _, line := range strings.Split(patch, "\n") {
		if m := hunkHeaderRE.FindStringSubmatch(line); m != nil {
			if cur != nil && (oldLeft != 0 || newLeft != 0) {
				return nil, fmt.Errorf("hunk @@ -%d +%d @@ is shorter than its header says", cur.oldStart, cur.newStart)
			}
			h := hunk{oldStart: atoi(m[1]), oldLines: countOr1(m[2]), newStart: atoi(m[3]), newLines: countOr1(m[4])}
			hunks = append(hunks, h)
			cur = &hunks[len(hunks)-1]
			oldLeft, newLeft = cur.oldLines, cur.newLines
			continue
		}
		if cur == nil || strings.HasPrefix(line, `\`) || (oldLeft == 0 && newLeft == 0) {
			continue
		}
		op := byte(' ')
		text := line
		if line != "" {
			op, text = line[0], line[1:]
		}
		switch op {
		case ' ':
			oldLeft--
			newLeft--
		case '-':
			oldLeft--
		case '+':
			newLeft--
		default:
			return nil, fmt.Errorf("unexpected diff line %q", line)
		}
		if oldLeft < 0 || newLeft < 0 {
			return nil, fmt.Errorf("hunk @@ -%d +%d @@ is longer than its header says", cur.oldStart, cur.newStart)
		}
		cur.lines = append(cur.lines, hunkLine{op: op, text: text})
	}
	if cur != nil && (oldLeft != 0 || newLeft != 0) {
		return nil, fmt.Errorf("hunk @@ -%d +%d @@ is shorter than its header says", cur.oldStart, cur.newStart)
	}
	return hunks, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func countOr1(s string) int {
	if s == "" {
		return 1
	}
	return atoi(s)
}

// reversed returns the hunk with its old and new sides swapped, so applying
// it undoes the original.
func (h hunk) reversed() hunk {
	r := hunk{oldStart: h.newStart, oldLines: h.newLines, newStart: h.oldStart, newLines: h.oldLines}
	r.lines = make([]hunkLine, len(h.lines))
	for i, l := range h.lines {
		switch l.op {
		case '-':
			l.op = '+'
		case '+':
			l.op = '-'
		}
		r.lines[i] = l
	}
	return r
}

// splitLines splits file content into lines without their newline.
func splitLines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}

// applyHunks applies hunks to src with `git apply` semantics and no fuzz:
// every context and removed line must match exactly (whitespace included),
// searched outward from the hunk's own position; a hunk starting at line 0 or
// 1 must match at the start of the file, and one without trailing context at
// its end. It returns the patched lines, or the 1-based number of the first
// hunk that does not match.
func applyHunks(src []string, hunks []hunk) ([]string, int) {
	image := append([]string(nil), src...)
	for n, h := range hunks {
		var pre, post []string
		trailing := 0
		for _, l := range h.lines {
			switch l.op {
			case ' ':
				pre = append(pre, l.text)
				post = append(post, l.text)
				trailing++
			case '-':
				pre = append(pre, l.text)
				trailing = 0
			case '+':
				post = append(post, l.text)
				trailing = 0
			}
		}
		matchBeginning := h.oldStart <= 1
		matchEnd := trailing == 0
		pos := h.newStart - 1
		if h.newStart == 0 {
			pos = 0
		}
		at := findHunk(image, pre, pos, matchBeginning, matchEnd)
		if at < 0 {
			return nil, n + 1
		}
		next := make([]string, 0, len(image)-len(pre)+len(post))
		next = append(next, image[:at]...)
		next = append(next, post...)
		next = append(next, image[at+len(pre):]...)
		image = next
	}
	return image, 0
}

// findHunk returns where pre matches image, trying pos first and then
// alternately one line earlier and later, or -1.
func findHunk(image, pre []string, pos int, matchBeginning, matchEnd bool) int {
	last := len(image) - len(pre)
	if last < 0 {
		return -1
	}
	matches := func(at int) bool {
		if at < 0 || at > last {
			return false
		}
		if matchBeginning && at != 0 {
			return false
		}
		if matchEnd && at != last {
			return false
		}
		for i, l := range pre {
			if image[at+i] != l {
				return false
			}
		}
		return true
	}
	switch {
	case matchBeginning:
		if matches(0) {
			return 0
		}
		return -1
	case matchEnd:
		if matches(last) {
			return last
		}
		return -1
	}
	pos = min(max(pos, 0), last)
	for d := 0; pos-d >= 0 || pos+d <= last; d++ {
		if matches(pos - d) {
			return pos - d
		}
		if d > 0 && matches(pos+d) {
			return pos + d
		}
	}
	return -1
}

// upstreamFile is one file as the upstream holds it at the checked commit.
type upstreamFile struct {
	content string
	exists  bool
}

// fileVerdict is the apply check of one file in both directions.
type fileVerdict struct {
	// forward is true when the fork's change applies cleanly upstream.
	forward bool
	// reverse is true when it applies in reverse: the upstream already
	// holds the changed side.
	reverse bool
	// why explains a forward failure.
	why string
}

// checkFile runs the apply check of f in both directions. read returns the
// upstream copy of a path.
func checkFile(f ChangedFile, read func(path string) (upstreamFile, error)) (fileVerdict, error) {
	var v fileVerdict
	var hunks []hunk
	switch {
	case f.Patch != "":
		var err error
		if hunks, err = parseHunks(f.Patch); err != nil {
			v.why = f.Path + ": " + err.Error()
			return v, nil
		}
	case f.Status == fileModified || f.Status == fileChanged || (f.Status == fileRenamed && f.Changes > 0):
		// GitHub shows no patch for a binary file or a diff too large to
		// render, so there is nothing to apply.
		v.why = f.Path + ": no textual diff (binary or too large to check)"
		return v, nil
	}
	reverse := make([]hunk, len(hunks))
	for i, h := range hunks {
		reverse[i] = h.reversed()
	}
	switch f.Status {
	case fileAdded:
		cur, err := read(f.Path)
		if err != nil {
			return v, err
		}
		if cur.exists {
			v.why = f.Path + ": already exists upstream"
			rest, bad := applyHunks(splitLines(cur.content), reverse)
			v.reverse = bad == 0 && len(rest) == 0
			return v, nil
		}
		v.forward = true
		return v, nil
	case fileRemoved:
		cur, err := read(f.Path)
		if err != nil {
			return v, err
		}
		if !cur.exists {
			v.why = f.Path + ": does not exist upstream"
			v.reverse = true
			return v, nil
		}
		if len(hunks) == 0 {
			v.forward = true
			return v, nil
		}
		rest, bad := applyHunks(splitLines(cur.content), hunks)
		v.forward = bad == 0 && len(rest) == 0
		if !v.forward {
			v.why = f.Path + ": upstream copy differs from the removed file"
		}
		return v, nil
	case fileModified, fileChanged, fileRenamed:
		from := f.Path
		if f.Status == fileRenamed && f.PreviousPath != "" {
			from = f.PreviousPath
		}
		old, err := read(from)
		if err != nil {
			return v, err
		}
		if from != f.Path {
			cur, err := read(f.Path)
			if err != nil {
				return v, err
			}
			if cur.exists {
				_, bad := applyHunks(splitLines(cur.content), reverse)
				v.reverse = bad == 0 && !old.exists
				v.why = f.Path + ": already exists upstream"
				return v, nil
			}
		}
		if !old.exists {
			v.why = from + ": does not exist upstream"
			return v, nil
		}
		if _, bad := applyHunks(splitLines(old.content), hunks); bad != 0 {
			v.why = fmt.Sprintf("%s: hunk %d does not apply", from, bad)
		} else {
			v.forward = true
		}
		if from == f.Path {
			_, bad := applyHunks(splitLines(old.content), reverse)
			v.reverse = bad == 0
		}
		return v, nil
	default:
		v.why = fmt.Sprintf("%s: file status %q is not checked", f.Path, f.Status)
		return v, nil
	}
}
