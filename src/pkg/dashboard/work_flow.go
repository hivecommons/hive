package dashboard

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The Throughput section's "Where the work went" chart
// (hivecommons/hive#28087). It follows one fixed cohort, the issues OPENED in
// a window, to where each stands now, and draws nothing the hive did not
// record. Four records are read, none of them written for it:
//
//   - the issue rollup (issue_activity_rollup.go): which issues were opened,
//     by whom, and whether and why each closed. It decides the cohort.
//   - the pull request history of the claim ledger and the merged ledger:
//     which issues a merged pull request worked on.
//   - the Activity monitor's rows: where each open issue stands, in the
//     monitor's own words (StageTrackerSimple).
//   - the stage store: how far an issue that closed without a merge had come.
//
// Every issue gets exactly one source and one outcome in one pass, so the
// left, the middle and the right of the chart are the same number.

const (
	// workFlowExamplesMax is how many example items a band lists.
	workFlowExamplesMax = 5

	workFlowGroupGood    = "good"
	workFlowGroupWaiting = "waiting"
	workFlowGroupLost    = "lost"
	workFlowGroupOther   = "other"

	workFlowOutcomeMerged     = "merged"
	workFlowOutcomeDuplicate  = "closed-duplicate"
	workFlowOutcomeNotPlanned = "closed-not-planned"
	workFlowOutcomeSuperseded = "superseded"
	workFlowOutcomeDoneNoPR   = "closed-done"
	workFlowOutcomeSecurity   = "waiting-security"
	workFlowOutcomeUntrusted  = "waiting-untrusted-author"
	workFlowOutcomePerson     = "waiting-person"
	workFlowOutcomeRedCI      = "red-ci"
	workFlowOutcomeReview     = "in-review"
	workFlowOutcomeInFlight   = "in-flight"

	workFlowStageMerged = "Merged"

	workFlowSourceRole       = "role:"
	workFlowSourceHive       = "hive:"
	workFlowSourceMaintainer = "maintainers"
	workFlowSourceOutside    = "outside"
	workFlowSourceBot        = "bots"
	workFlowSourceUnnamed    = "unnamed"

	issueClosedDuplicate  = "duplicate"
)

// workFlowOutcomes is every right-hand band in the order it is drawn, with
// the words the chart shows for it.
var workFlowOutcomes = []WorkFlowBand{
	{Key: workFlowOutcomeMerged, Group: workFlowGroupGood, Label: "Merged", Definition: "Closed, and a merged pull request worked on it."},
	{Key: workFlowOutcomeDoneNoPR, Group: workFlowGroupOther, Label: "Closed as done, no merge on record", Definition: "Closed as completed. The hive has no merged pull request on record for it: somebody closed it by hand, or the link is older than the hive keeps."},
	{Key: workFlowOutcomeInFlight, Group: workFlowGroupOther, Label: "Still in flight", Definition: "Open, and nothing below holds it: not started, being worked on, on hold, or on its way to a merge."},
	{Key: workFlowOutcomeReview, Group: workFlowGroupWaiting, Label: "Held in review", Definition: "Open. Its pull request waits for a review or for an answer to one."},
	{Key: workFlowOutcomeRedCI, Group: workFlowGroupWaiting, Label: "Stuck on red CI", Definition: "Open. The checks on its pull request are red."},
	{Key: workFlowOutcomeSecurity, Group: workFlowGroupWaiting, Label: "Waiting for a person: security", Definition: "Open. A person has to answer a security question."},
	{Key: workFlowOutcomeUntrusted, Group: workFlowGroupWaiting, Label: "Waiting for a person: untrusted author", Definition: "Open. An outside contributor wrote the pull request, and a maintainer has to allow it."},
	{Key: workFlowOutcomePerson, Group: workFlowGroupWaiting, Label: "Waiting for a person: other", Definition: "Open. A person owes triage, a choice, a merge or a step only they can take."},
	{Key: workFlowOutcomeSuperseded, Group: workFlowGroupLost, Label: "Superseded", Definition: "Closed because something else replaced it."},
	{Key: workFlowOutcomeDuplicate, Group: workFlowGroupLost, Label: "Closed as duplicate", Definition: "Closed because another issue already covers it."},
	{Key: workFlowOutcomeNotPlanned, Group: workFlowGroupLost, Label: "Closed as not planned", Definition: "Closed without doing the work."},
}

// workFlowStages is the "By stage" ladder: the Simple view's columns, with
// Actionable counted under Open.
var workFlowStages = []string{simpleStageOpen, simpleStageClaimed, simpleStagePR, simpleStageCI, simpleStageReview, simpleStageMerge, workFlowStageMerged}

// workFlowSourceNames are the producers that are not an agent role.
var workFlowSourceNames = map[string]string{
	config.OriginSourceSelfReport:  "Hive self-reports",
	config.OriginSourceGovernor:    "Hive governor",
	config.OriginSourceDashboard:   "Filed from the dashboard",
	config.OriginSourceForge:       "Hive, other filings",
	config.OriginSourceConvergence: "Hive convergence findings",
	config.OriginSourceIntake:      "Chat intake",
}

// WorkFlowExample is one item a band lists.
type WorkFlowExample struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
}

// WorkFlowBand is one band of the chart.
type WorkFlowBand struct {
	Key        string            `json:"key"`
	Label      string            `json:"label"`
	Group      string            `json:"group,omitempty"`
	Definition string            `json:"definition"`
	Count      int               `json:"count"`
	Examples   []WorkFlowExample `json:"examples,omitempty"`
}

// WorkFlowStage is one step of the "By stage" view. Entered is everything that
// got at least this far; Waiting is open and stands here now; Closed left
// here without a merge. Entered less both is what went on.
type WorkFlowStage struct {
	Label           string            `json:"label"`
	Entered         int               `json:"entered"`
	Waiting         int               `json:"waiting"`
	Closed          int               `json:"closed"`
	WaitingExamples []WorkFlowExample `json:"waiting_examples,omitempty"`
	ClosedExamples  []WorkFlowExample `json:"closed_examples,omitempty"`
}

// WorkFlow is the GET /api/work-flow response.
type WorkFlow struct {
	// Hours is the window asked for, Windows the ones on offer.
	Hours   int    `json:"hours"`
	Windows []int  `json:"windows"`
	Repo    string `json:"repo,omitempty"`
	// From and To bound the cohort: issues opened in between. To is when the
	// issue record was last read. From is later than the window's start when
	// the record does not reach back that far, and Complete is then false.
	From     *time.Time `json:"from,omitempty"`
	To       *time.Time `json:"to,omitempty"`
	Complete bool       `json:"complete"`
	// Ready is false while there is no issue record to draw from.
	Ready bool `json:"ready"`
	// Notes are the limits of the records, for the caption.
	Notes    []string        `json:"notes,omitempty"`
	Total    int             `json:"total"`
	Sources  []WorkFlowBand  `json:"sources"`
	Outcomes []WorkFlowBand  `json:"outcomes"`
	Stages   []WorkFlowStage `json:"stages"`
}

// workFlowInputs is everything buildWorkFlow reads.
type workFlowInputs struct {
	Now     time.Time
	Hours   int
	Windows []int
	Repo    string
	Rollup  IssueActivityRollup
	// Board is the Activity monitor's rows; BoardRead is false before the
	// first build after a start.
	Board     []StageTrackerItem
	BoardRead bool
	Merged    []MergedLedgerEntry
	// PRs is the claim ledger's pull request history of one issue.
	PRs func(repo string, number int) (ghpkg.IssueChurn, bool)
	// Stage is the stage store's record of one item.
	Stage          func(repo string, number int) (stagelabels.Record, bool)
	Qualify        func(string) string
	IsClankerOwner func(string) bool
	BaseURL        string
}

func workFlowKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// workFlowCohortBounds is the stretch the rollup covers completely for every
// repository in scope, cut to the window. missing counts repositories with no
// coverage yet.
func workFlowCohortBounds(in workFlowInputs) (from, to time.Time, complete bool, missing int) {
	var since time.Time
	for repo, c := range in.Rollup.Covered {
		if in.Repo != "" && !strings.EqualFold(in.Qualify(repo), in.Repo) {
			continue
		}
		if to.IsZero() || c.At.Before(to) {
			to = c.At
		}
		if c.Since.After(since) {
			since = c.Since
		}
	}
	for _, repo := range in.Rollup.Repos {
		if _, ok := in.Rollup.Covered[strings.ToLower(repo)]; !ok && (in.Repo == "" || strings.EqualFold(in.Qualify(repo), in.Repo)) {
			missing++
		}
	}
	if to.IsZero() {
		return from, to, false, missing
	}
	from = to.Add(-time.Duration(in.Hours) * time.Hour)
	if since.After(from) {
		return since, to, false, missing
	}
	return from, to, missing == 0, missing
}

// buildWorkFlow sorts the cohort into sources, outcomes and stages.
func buildWorkFlow(in workFlowInputs) WorkFlow {
	out := WorkFlow{Hours: in.Hours, Windows: in.Windows, Repo: in.Repo, Sources: []WorkFlowBand{}, Outcomes: []WorkFlowBand{}, Stages: []WorkFlowStage{}}
	from, to, complete, missing := workFlowCohortBounds(in)
	if to.IsZero() {
		return out
	}
	out.Ready, out.From, out.To, out.Complete = true, &from, &to, complete
	out.Notes = workFlowNotes(in, from, missing)

	issues, prs := map[string]*StageTrackerItem{}, map[string]*StageTrackerItem{}
	for i := range in.Board {
		it := &in.Board[i]
		if it.Kind == "pr" {
			prs[workFlowKey(in.Qualify(it.Repo), it.Number)] = it
		} else {
			issues[workFlowKey(in.Qualify(it.Repo), it.Number)] = it
		}
	}
	merged, titles := map[string]bool{}, map[string]string{}
	for _, e := range in.Merged {
		if e.Issue > 0 {
			merged[workFlowKey(in.Qualify(e.Repo), e.Issue)] = true
		}
	}

	cohort := make([]ghpkg.IssueActivity, 0, len(in.Rollup.Issues))
	seen := map[string]bool{}
	for _, a := range in.Rollup.Issues {
		if _, covered := in.Rollup.Covered[strings.ToLower(a.Repo)]; !covered || a.CreatedAt.Before(from) || a.CreatedAt.After(to) {
			continue
		}
		a.Repo = in.Qualify(a.Repo)
		key := workFlowKey(a.Repo, a.Number)
		if seen[key] || in.Repo != "" && !strings.EqualFold(a.Repo, in.Repo) {
			continue
		}
		seen[key] = true
		cohort = append(cohort, a)
	}
	// Newest first, so the examples are the recent ones and do not depend on
	// map order.
	sort.Slice(cohort, func(i, j int) bool {
		if !cohort[i].CreatedAt.Equal(cohort[j].CreatedAt) {
			return cohort[i].CreatedAt.After(cohort[j].CreatedAt)
		}
		return workFlowKey(cohort[i].Repo, cohort[i].Number) < workFlowKey(cohort[j].Repo, cohort[j].Number)
	})
	for key, it := range issues {
		titles[key] = it.Title
	}

	sources, outcomes := map[string]*WorkFlowBand{}, map[string]*WorkFlowBand{}
	for i := range workFlowOutcomes {
		b := workFlowOutcomes[i]
		outcomes[b.Key] = &b
	}
	stages := make([]WorkFlowStage, len(workFlowStages))
	for i, label := range workFlowStages {
		stages[i].Label = label
	}
	for _, a := range cohort {
		key := workFlowKey(a.Repo, a.Number)
		row := issues[key]
		example := WorkFlowExample{Repo: a.Repo, Number: a.Number, Title: titles[key], URL: overviewItemURL("", a.Repo, a.Number, "issue", in.BaseURL)}

		src := workFlowSource(a, row, in.IsClankerOwner)
		if sources[src.Key] == nil {
			sources[src.Key] = &src
		}
		sources[src.Key].add(example)

		var outcome string
		var stage int
		if a.ClosedAt.IsZero() {
			outcome, stage = workFlowOpen(row, prs, in.Qualify)
		} else {
			outcome, stage = workFlowClosed(a, merged[key], in)
		}
		outcomes[outcome].add(example)
		for s := 0; s <= stage; s++ {
			stages[s].Entered++
		}
		switch {
		case outcome == workFlowOutcomeMerged:
		case a.ClosedAt.IsZero():
			stages[stage].Waiting++
			stages[stage].WaitingExamples = workFlowAddExample(stages[stage].WaitingExamples, example)
		default:
			stages[stage].Closed++
			stages[stage].ClosedExamples = workFlowAddExample(stages[stage].ClosedExamples, example)
		}
	}

	out.Total, out.Stages = len(cohort), stages
	for _, b := range sources {
		out.Sources = append(out.Sources, *b)
	}
	sort.Slice(out.Sources, func(i, j int) bool {
		if out.Sources[i].Count != out.Sources[j].Count {
			return out.Sources[i].Count > out.Sources[j].Count
		}
		return out.Sources[i].Key < out.Sources[j].Key
	})
	for _, b := range workFlowOutcomes {
		out.Outcomes = append(out.Outcomes, *outcomes[b.Key])
	}
	return out
}

func (b *WorkFlowBand) add(e WorkFlowExample) {
	b.Count++
	b.Examples = workFlowAddExample(b.Examples, e)
}

func workFlowAddExample(list []WorkFlowExample, e WorkFlowExample) []WorkFlowExample {
	if len(list) >= workFlowExamplesMax {
		return list
	}
	return append(list, e)
}

// workFlowSource names who opened the issue. The board's provenance
// (itemOpenedFrom) answers it, from the board's row while the issue has one and
// from the same facts in the rollup once it has left the board. An agent lane
// label on a person's issue is routing, not its producer, so a person's issue
// always counts for the person.
func workFlowSource(a ghpkg.IssueActivity, row *StageTrackerItem, isClankerOwner func(string) bool) WorkFlowBand {
	if row == nil {
		row = &StageTrackerItem{Kind: "issue", Author: a.Author, Origin: stageTrackerIssueOrigin(a.Labels)}
		row.AuthorKind, row.AuthorKindSource = stageTrackerIssueAuthorKind(a.Author, a.Human, isClankerOwner)
	}
	opened := itemOpenedFrom(row)
	if opened == nil {
		opened = &itemOpened{}
	}
	filedByAgent := !a.Human || a.Kind == authorKindSourceAgent
	switch {
	case filedByAgent && opened.Agent != "":
		if name, ok := workFlowSourceNames[opened.Agent]; ok {
			return WorkFlowBand{Key: workFlowSourceHive + opened.Agent, Label: name, Definition: "Filed by the hive itself, not by one of its agent roles."}
		}
		return WorkFlowBand{Key: workFlowSourceRole + opened.Agent, Label: workFlowRoleLabel(opened.Agent), Definition: "Filed by this agent role."}
	case a.Human && a.Trusted:
		return WorkFlowBand{Key: workFlowSourceMaintainer, Label: "Maintainers", Definition: "Opened under the account of somebody the hive trusts in this repository, by hand or by their own agent."}
	case a.Human:
		return WorkFlowBand{Key: workFlowSourceOutside, Label: "Outside contributors", Definition: "Opened under any other person's account, by hand or by their own agent."}
	case a.Trusted:
		return WorkFlowBand{Key: workFlowSourceUnnamed, Label: "Hive, role not recorded", Definition: "Filed under the hive's own account, with no role on the issue."}
	}
	return WorkFlowBand{Key: workFlowSourceBot, Label: "Other bots", Definition: "Opened by a bot that is not this hive."}
}

// authorKindSourceAgent is IssueActivity.Kind for an issue whose body carries
// an agent's signature.
const authorKindSourceAgent = "agent"

// workFlowRoleLabel writes a role's name as a label: "ci-maintainer" is
// "Ci maintainer".
func workFlowRoleLabel(role string) string {
	role = strings.ReplaceAll(role, "-", " ")
	return strings.ToUpper(role[:1]) + role[1:]
}

// workFlowClosed is the outcome of a closed issue and the last stage on record
// for it.
func workFlowClosed(a ghpkg.IssueActivity, merged bool, in workFlowInputs) (string, int) {
	churn, _ := in.PRs(a.Repo, a.Number)
	has := func(label string) bool {
		return slices.ContainsFunc(a.Labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), label) })
	}
	refused := a.StateReason == issueStateReasonNotPlanned || a.StateReason == issueClosedDuplicate
	switch {
	case !refused && (merged || len(churn.Merged) > 0):
		return workFlowOutcomeMerged, len(workFlowStages) - 1
	case has(ghpkg.SupersededLabel):
		return workFlowOutcomeSuperseded, workFlowFurthest(a, churn, in)
	case a.StateReason == issueClosedDuplicate || has(ghpkg.DuplicateLabel):
		return workFlowOutcomeDuplicate, workFlowFurthest(a, churn, in)
	case refused:
		return workFlowOutcomeNotPlanned, workFlowFurthest(a, churn, in)
	}
	return workFlowOutcomeDoneNoPR, workFlowFurthest(a, churn, in)
}

// workFlowFurthest is the furthest stage on record for an issue that closed
// without a merge: its own stage record and those of its pull requests.
func workFlowFurthest(a ghpkg.IssueActivity, churn ghpkg.IssueChurn, in workFlowInputs) int {
	far := 0
	note := func(label string) { far = max(far, slices.Index(workFlowStages, label)) }
	read := func(repo string, number int) {
		rec, ok := in.Stage(repo, number)
		if !ok {
			return
		}
		note(workFlowStageOf(rec.Stage))
		for _, hop := range rec.History {
			note(workFlowStageOf(hop.Stage))
		}
	}
	read(a.Repo, a.Number)
	for _, group := range [][]ghpkg.IssuePRRecord{churn.Open, churn.ClosedUnmerged, churn.Merged} {
		for _, pr := range group {
			note(simpleStagePR)
			read(in.Qualify(nonEmpty(pr.PRRepo, a.Repo)), pr.PRNumber)
		}
	}
	return far
}

// workFlowStageOf is the ladder step of a stage record. A pull request waits
// for CI before its review starts, so 050 is CI and the review's own stages
// are Review.
func workFlowStageOf(stage stagelabels.Stage) string {
	switch stageTrackerColumn(stage) {
	case trackerColumnClaimed:
		return simpleStageClaimed
	case trackerColumnPR:
		return simpleStagePR
	case trackerColumnReview:
		if stage == stagelabels.ReviewPending {
			return simpleStageCI
		}
		return simpleStageReview
	case trackerColumnMergeGate:
		return simpleStageMerge
	}
	return simpleStageOpen
}

// workFlowOpen is what holds an open issue, and where, read from the row the
// Activity monitor draws. An issue the monitor does not list is in flight at
// Open.
func workFlowOpen(row *StageTrackerItem, prs map[string]*StageTrackerItem, qualify func(string) string) (string, int) {
	if row == nil || row.Simple == nil {
		return workFlowOutcomeInFlight, 0
	}
	simple := row.Simple
	stage := max(0, slices.Index(workFlowStages, simple.Stage))
	ask, asks := "", simple.NeedsDecision
	if o := simple.Outcome; o != nil {
		ask = o.Ask
		asks = o.State == string(askpolicy.StateAsks) || o.State == string(askpolicy.StateOwnerWait)
	}
	if asks {
		switch askpolicy.AskKind(ask) {
		case askpolicy.AskPRSecurity:
			return workFlowOutcomeSecurity, stage
		case askpolicy.AskPRUntrustedAuthor:
			return workFlowOutcomeUntrusted, stage
		}
		if ask == "" && simple.Security {
			return workFlowOutcomeSecurity, stage
		}
		return workFlowOutcomePerson, stage
	}
	red := simple.Fact == simpleFactRed || simple.stuckOn == simpleFactRed
	if pr := prs[workFlowKey(qualify(row.Repo), simple.PR)]; pr != nil {
		red = red || pr.ciRed
	}
	switch {
	case red && (simple.Stage == simpleStageCI || simple.Stage == simpleStagePR):
		return workFlowOutcomeRedCI, stage
	case simple.Stage == simpleStageReview:
		return workFlowOutcomeReview, stage
	}
	return workFlowOutcomeInFlight, stage
}

// workFlowNotes says, in the reader's words, what the records cannot show.
func workFlowNotes(in workFlowInputs, from time.Time, missing int) []string {
	var notes []string
	if missing == 1 {
		notes = append(notes, "One repository has no issue record yet and is not counted.")
	} else if missing > 1 {
		notes = append(notes, fmt.Sprintf("%d repositories have no issue record yet and are not counted.", missing))
	}
	if !in.BoardRead {
		notes = append(notes, "The hive is still reading the board, so open issues show as still in flight.")
	}
	const day = 24 * time.Hour
	if keep := ghpkg.IssuePRHistoryRetention(); in.Now.Sub(from) > keep {
		notes = append(notes, fmt.Sprintf("Links from an issue to its pull requests and stages are kept for %d days. For older items a merge can show as closed as done, and a closed item as leaving at Open.", int(keep/day)))
	}
	return notes
}
