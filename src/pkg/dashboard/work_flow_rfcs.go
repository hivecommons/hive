package dashboard

import (
	"errors"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/rfcnotify"
)

// Which RFC an issue belongs to (hivecommons/hive#28299): the RFC it is a
// sub-issue of, directly or through other issues. Three records hold the link
// and none is a guess: GitHub's own parent, the marker the hive writes into a
// split issue (both read into the issue record), and the hive's record of the
// splits it made. A title or a text that only mentions an RFC is not a link.

const (
	// workFlowTreeDepth bounds the walk from an issue up to its RFC, so that a
	// circle of links ends.
	workFlowTreeDepth = 12

	workFlowOutcomeSplit = "split"
)

// workFlowSplit is an outcome of the RFC view only: under an RFC, an issue
// that was split is a step, and its parts are counted beside it.
var workFlowSplit = WorkFlowBand{Key: workFlowOutcomeSplit, Group: workFlowGroupOther, Label: "Split into smaller issues", Definition: "Open or closed, with no merge of its own. Its work moved to the issues under it, and each of those is counted by itself."}

// WorkFlowRFC is one choice of the RFC filter. Count is how many issues under
// it the window and the repositories chosen hold, Total how many are on
// record, the first of them opened at FirstOpened.
type WorkFlowRFC struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	URL         string     `json:"url"`
	Count       int        `json:"count"`
	Total       int        `json:"total"`
	FirstOpened *time.Time `json:"first_opened,omitempty"`
}

// parseWorkFlowRFC checks rfc=owner/name#number.
func parseWorkFlowRFC(q url.Values) (string, error) {
	raw := strings.TrimSpace(q.Get("rfc"))
	if raw == "" {
		return "", nil
	}
	repo, n, ok := cutIssueRef(raw)
	if !ok || !validPRThroughputRepo(repo) {
		return "", errors.New("rfc must be owner/name#number")
	}
	return workFlowKey(repo, n), nil
}

func cutIssueRef(ref string) (repo string, number int, ok bool) {
	repo, num, _ := strings.Cut(ref, "#")
	n, err := strconv.Atoi(num)
	return repo, n, err == nil && n > 0 && repo != ""
}

// workFlowTree is who is whose sub-issue, by workFlowKey.
type workFlowTree struct {
	parent map[string]string
	split  map[string]bool
}

func newWorkFlowTree(in workFlowInputs) workFlowTree {
	t := workFlowTree{parent: map[string]string{}, split: map[string]bool{}}
	link := func(child, parentRepo string, parent int) {
		if key := workFlowKey(parentRepo, parent); key != child {
			t.parent[child] = key
		}
	}
	for ref, p := range in.Splits {
		repo, n, ok := cutIssueRef(ref)
		if !ok || p.Parent <= 0 {
			continue
		}
		link(workFlowKey(in.Qualify(repo), n), in.Qualify(nonEmpty(p.ParentRepo, repo)), p.Parent)
	}
	// GitHub's own link is the newer word.
	for _, a := range in.Rollup.Issues {
		if repo, n, ok := cutIssueRef(a.Parent); ok {
			link(workFlowKey(in.Qualify(a.Repo), a.Number), in.Qualify(repo), n)
		}
	}
	for _, p := range t.parent {
		t.split[p] = true
	}
	return t
}

// above lists what key is under, nearest first.
func (t workFlowTree) above(key string) []string {
	var out []string
	for range workFlowTreeDepth {
		parent := t.parent[key]
		if parent == "" || slices.Contains(out, parent) {
			break
		}
		out = append(out, parent)
		key = parent
	}
	return out
}

// splitOutcome is the outcome of an issue in the RFC view.
func (k *workFlowRecords) splitOutcome(key, outcome string) string {
	if k.in.RFC == "" || !k.tree.split[key] {
		return outcome
	}
	switch outcome {
	case workFlowOutcomeInFlight, workFlowOutcomeDoneNoPR, workFlowOutcomeUnread:
		return workFlowOutcomeSplit
	}
	return outcome
}

// outcomeBands is every outcome the selection can have, in drawing order.
func (in workFlowInputs) outcomeBands() []WorkFlowBand {
	if in.RFC == "" {
		return workFlowOutcomes
	}
	at := 1 + slices.IndexFunc(workFlowOutcomes, func(b WorkFlowBand) bool { return b.Key == workFlowOutcomeUnread })
	return slices.Insert(slices.Clone(workFlowOutcomes), at, workFlowSplit)
}

// rfcOptions lists the RFCs that have issues under them, and how many have
// none on record.
func (k *workFlowRecords) rfcOptions(from, to time.Time) (list []WorkFlowRFC, unlinked int) {
	byKey := map[string]*WorkFlowRFC{}
	note := func(repo string, number int, title string) {
		key := workFlowKey(repo, number)
		if byKey[key] == nil {
			byKey[key] = &WorkFlowRFC{ID: key, Title: title, URL: overviewItemURL("", repo, number, "issue", k.in.BaseURL)}
		}
	}
	for ref, rfc := range k.in.RFCs {
		if repo, n, ok := cutIssueRef(ref); ok {
			note(k.in.Qualify(repo), n, rfc.Title)
		}
	}
	for _, a := range k.in.Rollup.Issues {
		if a.Detailed() && rfcnotify.IsRFC(a.Title, a.Labels) {
			note(k.in.Qualify(a.Repo), a.Number, a.Title)
		}
	}
	if repo, n, ok := cutIssueRef(k.in.RFC); ok {
		note(repo, n, "")
	}
	seen := map[string]bool{}
	for _, a := range k.in.Rollup.Issues {
		repo := k.in.Qualify(a.Repo)
		key := workFlowKey(repo, a.Number)
		if _, covered := k.in.Rollup.Covered[strings.ToLower(a.Repo)]; !covered || seen[key] {
			continue
		}
		seen[key] = true
		for _, above := range k.tree.above(key) {
			rfc := byKey[above]
			if rfc == nil {
				continue
			}
			rfc.Total++
			if rfc.FirstOpened == nil || a.CreatedAt.Before(*rfc.FirstOpened) {
				opened := a.CreatedAt
				rfc.FirstOpened = &opened
			}
			if k.in.selected(repo) && !a.CreatedAt.Before(from) && a.CreatedAt.Before(to) {
				rfc.Count++
			}
		}
	}
	list = []WorkFlowRFC{}
	for _, rfc := range byKey {
		if rfc.Total == 0 && rfc.ID != k.in.RFC {
			unlinked++
			continue
		}
		list = append(list, *rfc)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.ID < b.ID
	})
	return list, unlinked
}

// workFlowRFCNotes says that links are still being read.
func workFlowRFCNotes(in workFlowInputs) []string {
	if in.RFC == "" {
		return nil
	}
	reading := in.Rollup.Facts < issueActivityFacts
	for _, page := range in.Rollup.Fill {
		reading = reading || page > 0
	}
	if !reading {
		return nil
	}
	return []string{"The hive is still reading from GitHub which issues belong to which RFC, so more may appear."}
}

// workFlowRFCRecords reads the hive's record of splits and the RFCs it
// watches. One that cannot be read leaves the links GitHub gave.
func workFlowRFCRecords() (map[string]ghpkg.SplitParent, map[string]rfcnotify.Tracked) {
	splits, err := ghpkg.LoadSplitParents("")
	if err != nil {
		splits = nil
	}
	watched, err := rfcnotify.Load(rfcnotify.StatePath)
	if err != nil {
		return splits, nil
	}
	return splits, watched.TrackedIssues()
}
