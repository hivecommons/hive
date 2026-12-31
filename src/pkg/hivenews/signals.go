package hivenews

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"
)

// The signals a story is grouped by, strongest first (hivecommons/hive#28897):
// items linked to the same issue are one story; after that a shared label,
// then a shared folder, then the words of the titles decide.

const (
	// minSignalItems is how many items must share a label or a folder before
	// it names a story. A label or a folder is a firmer sign than a word, so
	// two are enough.
	minSignalItems = 2
	// folderDepth is how many path segments name a folder: deep enough to
	// tell src/pkg/forge from src/pkg/dashboard, short enough that work on
	// one part of a project meets.
	folderDepth = 3
	// maxFolders is how many folders a change is grouped by.
	maxFolders = 3
)

// TopFolders is where most of a change's files are: each path's folder, cut
// to folderDepth segments, the busiest first and then by name, at most
// maxFolders of them. Files at the top of the repository have no folder.
// The same paths in any order give the same folders.
func TopFolders(paths []string) []string {
	count := map[string]int{}
	for _, p := range paths {
		p = strings.Trim(strings.TrimSpace(strings.ReplaceAll(p, "\\", "/")), "/")
		if p == "" {
			continue
		}
		dir := path.Dir(path.Clean(p))
		if dir == "." || dir == "/" || strings.HasPrefix(dir, "..") {
			continue
		}
		if parts := strings.Split(dir, "/"); len(parts) > folderDepth {
			dir = strings.Join(parts[:folderDepth], "/")
		}
		count[dir]++
	}
	out := make([]string, 0, len(count))
	for d := range count {
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(count[b]-count[a], strings.Compare(a, b)) })
	if len(out) > maxFolders {
		out = out[:maxFolders]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// processLabelPrefixes mark labels that say where an item is in the review
// process or how big it is, not what it is about. They never name a story.
var processLabelPrefixes = []string{
	"hive/", "hive:", "hive-pause", "stage/", "do-not-merge", "size/", "lgtm", "approved", "dco", "cncf-", "needs-", "ok-to-test",
	"release-note", "lifecycle/", "priority/", "triage", "kind/", "type/", "tide/", "help wanted",
	"good first issue", "good-first-issue", "hold", "auto-merge", "automerge", "blocked", "wip", "work-in-progress",
}

// groupLabels are the labels that can name a story, without repeats: a label
// that sets the kind of work (labelThemes) or the item's place in the
// process is left out.
func groupLabels(labels []string) []term {
	var out []term
	for _, l := range labels {
		shown := strings.Join(strings.Fields(l), " ")
		key := strings.ToLower(shown)
		if key == "" || labelThemes[key] != "" || slices.ContainsFunc(out, func(t term) bool { return t.key == key }) {
			continue
		}
		if slices.ContainsFunc(processLabelPrefixes, func(p string) bool { return strings.HasPrefix(key, p) }) {
			continue
		}
		out = append(out, term{key: key, shown: shown})
	}
	return out
}

// groupFolders are an item's folders as terms, without repeats.
func groupFolders(folders []string) []term {
	var out []term
	for _, f := range folders {
		f = strings.Trim(strings.TrimSpace(f), "/")
		if f != "" && !slices.ContainsFunc(out, func(t term) bool { return t.key == f }) {
			out = append(out, term{key: f, shown: f})
		}
	}
	return out
}

// linkedIssues are the issues an item is linked to, a reported issue's own
// number included, without repeats.
func linkedIssues(it Item) []int {
	var out []int
	add := func(n int) {
		if n > 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if it.State == StateReported {
		add(it.Number)
	}
	for _, n := range it.Issues {
		add(n)
	}
	return out
}

// linkedGroup is the items of one repository that are linked, directly or
// through each other, to the same issues.
type linkedGroup struct {
	issue int
	title string
	items []buildItem
}

// takeLinked pulls out the items that share an issue with another item of
// the same repository. It runs before every other grouping, so work on one
// issue is told together whatever kind of work each part is.
func takeLinked(items []buildItem) (rest []buildItem, groups []linkedGroup) {
	parent := make([]int, len(items))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	first := map[string]int{}
	for i, it := range items {
		for _, n := range it.issues {
			k := strings.ToLower(it.Repo) + "#" + strconv.Itoa(n)
			j, ok := first[k]
			if !ok {
				first[k] = i
				continue
			}
			// The lower index is the root, so a group is found in the order
			// of its first item.
			a, b := find(i), find(j)
			if a > b {
				a, b = b, a
			}
			parent[b] = a
		}
	}
	members := map[int][]int{}
	var roots []int
	for i := range items {
		r := find(i)
		if members[r] == nil {
			roots = append(roots, r)
		}
		members[r] = append(members[r], i)
	}
	for _, r := range roots {
		idx := members[r]
		if len(idx) < 2 {
			rest = append(rest, items[idx[0]])
			continue
		}
		g := linkedGroup{}
		count := map[int]int{}
		for _, i := range idx {
			g.items = append(g.items, items[i])
			for _, n := range items[i].issues {
				count[n]++
			}
		}
		for n, c := range count {
			if c > count[g.issue] || c == count[g.issue] && (g.issue == 0 || n < g.issue) {
				g.issue = n
			}
		}
		for _, it := range g.items {
			if it.State == StateReported && it.Number == g.issue {
				g.title = it.Title
			}
		}
		groups = append(groups, g)
	}
	// A lone item's root is itself and roots are in the order of their first
	// item, so rest keeps the items' own order.
	return rest, groups
}
