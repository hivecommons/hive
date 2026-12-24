package dashboard

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Early head comparison on the stage tracker (hivecommons/hive#26250).
//
// The merge train (stage_tracker_merge_train.go) starts at the merge queue.
// head_overlap is the earlier view: for every open pull request whose head
// the hive has compared, the other open pull requests it shares code with,
// its place in the merge train those relations form, and which merge will
// force it to rebase. A pull request that relates to no other is in no
// train and waits behind nothing. The comparison is cmd/hive's (pkg/proverlap, fed by the
// automerge lanes' file-list reads); this file hands it the rows' facts and
// prints the answer. It changes no stage, gate, caption or count.

// HeadOverlapPR is what the tracker tells the source about one open PR row.
type HeadOverlapPR struct {
	Number int
	Head   string
	Base   string
	// Ready is true at the merge gate (080 and beyond, not under repair): a
	// ready pull request leads its train.
	Ready bool
	// Priority ranks a priority item above an ordinary one.
	Priority   int
	CreatedAt  time.Time
	Issues     []int
	AuthorKind string
}

// HeadOverlapMerged is one recently merged pull request.
type HeadOverlapMerged struct {
	Number   int
	MergedAt time.Time
}

// HeadOverlapSource is what cmd/hive installs. HeadOverlaps compares the
// open pull requests of one repository (repo is "owner/name") and returns
// the answer per pull request number and the repository's summary; ok is
// false when the comparison is switched off.
type HeadOverlapSource interface {
	HeadOverlaps(repo string, prs []HeadOverlapPR, merged []HeadOverlapMerged) (rows map[int]*StageTrackerHeadOverlap, summary StageTrackerHeadOverlapRepo, ok bool)
}

// StageTrackerHeadOverlap is a PR row's head_overlap.
type StageTrackerHeadOverlap struct {
	// Head is the head commit the comparison was made for.
	Head string `json:"head"`
	// With lists the other open pull requests on the same base that change
	// the same files, by number.
	With []StageTrackerHeadOverlapPair `json:"with,omitempty"`
	// Train is this pull request's place in its early train; absent when no
	// relation of the grouping level ties it to another pull request.
	Train *StageTrackerHeadOverlapSeat `json:"train,omitempty"`
	// RebaseAfter are the train members ahead whose merge is expected to
	// make this head conflict; MayRebaseAfter those ahead where the changed
	// lines are not known; ForcesRebaseOf the members behind that this
	// pull request's merge is expected to make conflict.
	RebaseAfter    []int `json:"rebase_after,omitempty"`
	MayRebaseAfter []int `json:"may_rebase_after,omitempty"`
	ForcesRebaseOf []int `json:"forces_rebase_of,omitempty"`
	// Heads is how many heads the hive has listed for this pull request,
	// SiblingRebases how many of them followed the merge of a pull request
	// changing the same lines, FirstHeadAt when the first was listed.
	Heads          int        `json:"heads,omitempty"`
	SiblingRebases int        `json:"sibling_rebases,omitempty"`
	FirstHeadAt    *time.Time `json:"first_head_at,omitempty"`
	// Truncated is true when the head changes more files than were read,
	// so With is a lower bound.
	Truncated bool `json:"truncated,omitempty"`
	// Note is the one line a row shows.
	Note string `json:"note"`
	// Handout says, on a train member, how the hand-out treats it
	// (merge_train_handout.go); absent on a row in no train.
	Handout *StageTrackerHeadOverlapHandout `json:"handout,omitempty"`
}

// StageTrackerHeadOverlapPair is one related pull request.
type StageTrackerHeadOverlapPair struct {
	Number int `json:"number"`
	// Level is conflict, same-lines, same-file-unknown-lines or same-file.
	Level string `json:"level"`
	// Measured is true when Level is a trial merge's answer (git's own,
	// against the base tip the mirror last fetched) rather than a
	// prediction from the file lists.
	Measured bool `json:"measured,omitempty"`
	// Files are the first shared paths, the ones behind Level first;
	// FilesTotal counts them all.
	Files      []string `json:"files,omitempty"`
	FilesTotal int      `json:"files_total"`
}

// StageTrackerHeadOverlapSeat is a row's place in an early train.
type StageTrackerHeadOverlapSeat struct {
	ID       string `json:"id"`
	Position int    `json:"position"`
	Size     int    `json:"size"`
	// ConsolidationCandidate repeats the train's consolidation signal.
	ConsolidationCandidate bool `json:"consolidation_candidate,omitempty"`
}

// StageTrackerHeadOverlapSummary is the payload's head_overlap.
type StageTrackerHeadOverlapSummary struct {
	Repos []StageTrackerHeadOverlapRepo `json:"repos"`
}

// StageTrackerHeadOverlapRepo is one repository's comparison.
type StageTrackerHeadOverlapRepo struct {
	Repo string `json:"repo"`
	// Compared counts the open pull requests whose current head has been
	// compared and Pending those still waiting for their file list.
	Compared int `json:"compared"`
	Pending  int `json:"pending"`
	// Trains are the early trains, members in merge order.
	Trains []StageTrackerHeadOverlapTrain `json:"trains,omitempty"`
	// MergedInTrain and MergedSolo aggregate the pull requests merged
	// within the store's retention window, split by whether they merged
	// out of a train.
	MergedInTrain StageTrackerHeadOverlapOutcomes `json:"merged_in_train"`
	MergedSolo    StageTrackerHeadOverlapOutcomes `json:"merged_solo"`
}

// StageTrackerHeadOverlapOutcomes aggregates merged pull requests.
type StageTrackerHeadOverlapOutcomes struct {
	Merged                  int     `json:"merged"`
	HeadsPerPR              float64 `json:"heads_per_pr"`
	SiblingRebases          int     `json:"sibling_rebases"`
	MinutesFirstHeadToMerge float64 `json:"minutes_first_head_to_merge"`
}

// StageTrackerHeadOverlapTrain is one early train.
type StageTrackerHeadOverlapTrain struct {
	ID      string                          `json:"id"`
	Base    string                          `json:"base"`
	Members []StageTrackerHeadOverlapMember `json:"members"`
	// Heads and SiblingRebases total the members'; FirstHeadAt is the
	// earliest of theirs.
	Heads          int                                  `json:"heads"`
	SiblingRebases int                                  `json:"sibling_rebases"`
	FirstHeadAt    *time.Time                           `json:"first_head_at,omitempty"`
	Consolidation  StageTrackerHeadOverlapConsolidation `json:"consolidation"`
}

// StageTrackerHeadOverlapMember is one train member, in merge order.
type StageTrackerHeadOverlapMember struct {
	Number         int        `json:"number"`
	Ready          bool       `json:"ready,omitempty"`
	Priority       int        `json:"priority,omitempty"`
	Heads          int        `json:"heads"`
	SiblingRebases int        `json:"sibling_rebases,omitempty"`
	FirstHeadAt    *time.Time `json:"first_head_at,omitempty"`
}

// StageTrackerHeadOverlapConsolidation says whether a train's members look
// like one change in several pull requests. A signal for a person: nothing
// in the hive acts on it.
type StageTrackerHeadOverlapConsolidation struct {
	Candidate          bool     `json:"candidate"`
	Reasons            []string `json:"reasons,omitempty"`
	Members            int      `json:"members"`
	Files              int      `json:"files"`
	SharedFiles        int      `json:"shared_files"`
	SharedFileSharePct int      `json:"shared_file_share_pct"`
	Pairs              int      `json:"pairs"`
	SameLinePairs      int      `json:"same_line_pairs"`
	SameIssues         []int    `json:"same_issues,omitempty"`
	SameAuthorKind     string   `json:"same_author_kind,omitempty"`
	// TrialMerge is "clean" or "conflict" when the members were merged
	// together on the local mirror (a trial measured against the base tip
	// the mirror last fetched), "not-run" until one is.
	TrialMerge string `json:"trial_merge"`
}

// headOverlapState holds the installed comparison (Server.mergeTrains
// embeds it).
type headOverlapState struct {
	headOverlapMu     sync.RWMutex
	headOverlapSource HeadOverlapSource
	// mergeTrainHandoutState is what the build leaves for the hand-out
	// points (merge_train_handout.go), under headOverlapMu.
	mergeTrainHandoutState
}

// SetHeadOverlapSource installs the comparison; nil removes it.
func (s *Server) SetHeadOverlapSource(src HeadOverlapSource) {
	if s == nil {
		return
	}
	s.mergeTrains.headOverlapMu.Lock()
	s.mergeTrains.headOverlapSource = src
	s.mergeTrains.headOverlapMu.Unlock()
}

func (s *Server) headOverlapSourceRef() HeadOverlapSource {
	if s == nil {
		return nil
	}
	s.mergeTrains.headOverlapMu.RLock()
	defer s.mergeTrains.headOverlapMu.RUnlock()
	return s.mergeTrains.headOverlapSource
}

// stageTrackerHeadOverlapReady reports whether a row is at the merge gate on
// its current head: 080 or beyond, nobody's to repair, checks not red.
func stageTrackerHeadOverlapReady(it *StageTrackerItem) bool {
	return !stageTrackerBelowMergeQueue(it.Stage) && it.Stage != stagelabels.NeedsDecision.Number() && stageTrackerTrainUnderRepair(it.Stage, it.Reason) == "" && !it.ciRed
}

// stageTrackerHeadOverlapPriority is a row's rank among the members of a
// train that are equally ready: a priority item leads an ordinary one.
// "Priority item" has one definition in the hive, github.PriorityItemClassifier
// (hivecommons/hive#26224), whose reasons stageTrackerApplyPriority has
// written on the row: starred by a counted user, opened by a listed end
// user, or carrying a high-priority label. All three are one class.
func stageTrackerHeadOverlapPriority(it *StageTrackerItem) int {
	if len(it.PriorityReasons) > 0 {
		return 1
	}
	return 0
}

// stageTrackerApplyHeadOverlap asks the source about each repository's open
// PR rows and writes head_overlap on the rows and the payload.
func (s *Server) stageTrackerApplyHeadOverlap(resp *StageTrackerResponse, qualify func(string) string) {
	src := s.headOverlapSourceRef()
	if src == nil || resp == nil {
		return
	}
	var repos []string
	prs := map[string][]HeadOverlapPR{}
	rows := map[string]map[int]int{}
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Kind != "pr" || it.Number <= 0 || strings.TrimSpace(it.Head) == "" {
			continue
		}
		repo := qualify(it.Repo)
		if _, ok := rows[repo]; !ok {
			repos = append(repos, repo)
			rows[repo] = map[int]int{}
		}
		rows[repo][it.Number] = i
		pr := HeadOverlapPR{Number: it.Number, Head: it.Head, Base: it.BaseRef, Ready: stageTrackerHeadOverlapReady(it),
			Priority: stageTrackerHeadOverlapPriority(it), AuthorKind: it.AuthorKind}
		if it.CreatedAt != nil {
			pr.CreatedAt = *it.CreatedAt
		}
		for _, issue := range it.LinkedIssues {
			pr.Issues = append(pr.Issues, issue.Number)
		}
		prs[repo] = append(prs[repo], pr)
	}
	merged := map[string][]HeadOverlapMerged{}
	for _, m := range resp.RecentlyMerged {
		repo := qualify(m.Repo)
		merged[repo] = append(merged[repo], HeadOverlapMerged{Number: m.Number, MergedAt: m.MergedAt})
	}
	summary := &StageTrackerHeadOverlapSummary{Repos: []StageTrackerHeadOverlapRepo{}}
	for _, repo := range repos {
		answers, repoSummary, ok := src.HeadOverlaps(repo, prs[repo], merged[repo])
		if !ok {
			continue
		}
		repoSummary.Repo = repo
		summary.Repos = append(summary.Repos, repoSummary)
		for number, answer := range answers {
			i, found := rows[repo][number]
			if !found || answer == nil || !strings.EqualFold(answer.Head, resp.Items[i].Head) {
				continue
			}
			answer.Note = stageTrackerHeadOverlapNote(answer)
			resp.Items[i].HeadOverlap = answer
		}
	}
	if len(summary.Repos) > 0 {
		resp.HeadOverlap = summary
	}
}

// stageTrackerHeadOverlapNoteMax bounds how many pull requests one clause of
// the note names before it says "and N more".
const stageTrackerHeadOverlapNoteMax = 4

// stageTrackerHeadOverlapNumbers prints "#1, #2 and 3 more".
func stageTrackerHeadOverlapNumbers(numbers []int) string {
	names := make([]string, 0, stageTrackerHeadOverlapNoteMax)
	for i, n := range numbers {
		if i == stageTrackerHeadOverlapNoteMax {
			break
		}
		names = append(names, "#"+strconv.Itoa(n))
	}
	out := strings.Join(names, ", ")
	if extra := len(numbers) - len(names); extra > 0 {
		out += " and " + strconv.Itoa(extra) + " more"
	}
	return out
}

// stageTrackerHeadOverlapNote is the row's one line: who it overlaps, its
// place in the train, and what a merge ahead of it or its own merge costs.
func stageTrackerHeadOverlapNote(o *StageTrackerHeadOverlap) string {
	if o == nil || len(o.With) == 0 {
		return "no open pull request changes the same files"
	}
	with := make([]int, 0, len(o.With))
	for _, p := range o.With {
		with = append(with, p.Number)
	}
	parts := []string{"overlaps " + stageTrackerHeadOverlapNumbers(with)}
	if o.Train != nil {
		seat := "position " + strconv.Itoa(o.Train.Position) + " of " + strconv.Itoa(o.Train.Size) + " in merge train " + o.Train.ID
		if o.Train.ConsolidationCandidate {
			seat += " (consolidation candidate)"
		}
		parts = append(parts, seat)
	}
	switch {
	case len(o.RebaseAfter) > 0:
		parts = append(parts, "merging "+stageTrackerHeadOverlapNumbers(o.RebaseAfter)+" will require this PR to rebase")
	case len(o.MayRebaseAfter) > 0:
		parts = append(parts, "merging "+stageTrackerHeadOverlapNumbers(o.MayRebaseAfter)+" may require this PR to rebase")
	}
	if len(o.ForcesRebaseOf) > 0 {
		parts = append(parts, "merging this PR will require "+stageTrackerHeadOverlapNumbers(o.ForcesRebaseOf)+" to rebase")
	}
	return strings.Join(parts, "; ")
}
