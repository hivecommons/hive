package github

import (
	"sort"
	"strings"
)

// parkedAskSharedRefsMin is how many issue or pull request references two
// decision parks that cite no files must share before the later one is
// treated as the same owner ask (#28007). One shared reference is
// ordinary; two asks from one lane about the same two items are one ask.
const parkedAskSharedRefsMin = 2

// citedItemRefs returns the issues and pull requests text cites, as
// lower-case "owner/repo#N". A bare "#N" belongs to repo ("owner/name").
func citedItemRefs(repo, text string) map[string]bool {
	out := make(map[string]bool)
	for _, m := range parkRefRE.FindAllStringSubmatch(text, -1) {
		ref := repo
		if m[1] != "" {
			ref = m[1]
		}
		out[strings.ToLower(ref)+"#"+m[2]] = true
	}
	return out
}

// sharedItemRefs returns the references in both sets, sorted.
func sharedItemRefs(a, b map[string]bool) []string {
	var out []string
	for ref := range a {
		if b[ref] {
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return out
}

// repeatedAskComment renders a repeated owner ask folded into the parked
// issue that already asks it (#28007).
func repeatedAskComment(title, body string, shared []string) string {
	return hiveFindingFoldedMarker + "\n" +
		"**Repeated ask.** This was filed as a separate issue; it asks for the same decision as this one (both cite " +
		strings.Join(shared, ", ") + "), so it was added here instead. One answer on this issue covers both.\n\n### " +
		title + "\n\n" + stripFiledForHelpMarker(body)
}
