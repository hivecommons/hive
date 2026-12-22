package proverlap

import (
	"strconv"
	"strings"
)

// hunkPrefix opens a unified-diff hunk header: "@@ -<start>[,<count>] +…".
const hunkPrefix = "@@ -"

// PatchRanges reads the base-side line ranges out of a unified diff of one
// file (the `patch` field of GitHub's pull-request files API). ok is false
// when the patch carries no hunk header that can be read, which is how an
// absent patch (binary file, oversized diff) and a malformed one both
// report "ranges unknown".
//
// A hunk "@@ -10,4 +10,6 @@" replaces base lines 10 to 13. A hunk with a
// count of zero ("@@ -10,0 +11,2 @@") inserts after line 10 and yields the
// range 10 to 10. A hunk's leading and trailing context lines are part of
// its header range, so two hunks whose context touches already relate at
// Options.AdjacentLines zero.
func PatchRanges(patch string) (ranges []LineRange, ok bool) {
	for _, line := range strings.Split(patch, "\n") {
		if !strings.HasPrefix(line, hunkPrefix) {
			continue
		}
		spec := line[len(hunkPrefix):]
		if end := strings.IndexByte(spec, ' '); end >= 0 {
			spec = spec[:end]
		}
		startText, countText, hasCount := strings.Cut(spec, ",")
		start, err := strconv.Atoi(startText)
		if err != nil || start < 0 {
			return nil, false
		}
		count := 1
		if hasCount {
			if count, err = strconv.Atoi(countText); err != nil || count < 0 {
				return nil, false
			}
		}
		end := start
		if count > 0 {
			end = start + count - 1
		}
		ranges = append(ranges, LineRange{Start: start, End: end})
	}
	return ranges, len(ranges) > 0
}
