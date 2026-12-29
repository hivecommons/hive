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
	// workFlowItemsMax bounds the list behind a band.
	workFlowItemsMax = 200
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

	issueClosedDuplicate = "duplicate"
)

// workFlowOutcomes is every right-hand band in the order it is drawn, with
// the words the chart shows for it.
var workFlowOutcomes = []WorkFlowBand{
	{Key: workFlowOutcomeMerged, Group: workFlowGroupGood, Label: "Merged", Definition: "Closed, and a merged pull request worked on it."},
	{Key: workFlowOutcomeDoneNoPR, Group: workFlowGroupOther, Label: "Closed as done, no merge on record", Definition: "Closed as completed. The hive has no merged pull request on record for it: somebody closed it by hand, or the link is older than the hive keeps."},
	{Key: workFlowOutcomeInFlight, Group: workFlowGroupOther, Label: "Still in flight", Definition: "Open, and nothing below holds it: not started, being worked on, on hold, or on its way to a merge."},
	{Key: workFlowOutcomeReview, Group: workFlowGroupWaiting, Label: "Held in review", Definition: "Open. Its pull request waits for a review or for an answer to one."},
	{Key: workFlowOutcomeRedCI, Group: workFlowGroupWaiting, Label: "Stuck on red CI", Definition: "Open. The checks on its pull request are red."},
	{Key: workFlowOutcomeSecurity, Group: workFlowGroupWaiting, Label: "Needs a person: security", Definition: "Open. A person has to answer a security question."},
	{Key: workFlowOutcomeUntrusted, Group: workFlowGroupWaiting, Label: "Needs a person: untrusted author", Definition: "Open. An outside contributor wrote the pull request, and a maintainer has to allow it."},
	{Key: workFlowOutcomePerson, Group: workFlowGroupWaiting, Label: "Needs a person: other", Definition: "Open. A person owes triage, a choice, a merge or a step only they can take."},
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
	Key        string `json:"key"`
	Label      string `json:"label"`
	Group      string `json:"group,omitempty"`
	Definition string `json:"definition"`
	Count      int    `json:"count"`
	// MedianHours is, for merged and closed bands, the median time from opened
	// to closed; for open ones and for sources, the median age now.
	MedianHours *float64 `json:"median_h,omitempty"`
	// Previous is the same band one period earlier; nil when it is not known
	// (WorkFlow.Previous).
	Previous *int              `json:"previous,omitempty"`
	Examples []WorkFlowExample `json:"examples,omitempty"`

	hours []float64
}

// WorkFlowPrevious is the cohort one period earlier, seen at the same age: an
// item that closed later than the current cohort has had time to counts as
// still open. What an open item waited for back then is not on record, so only
// the total of the open ones is known.
type WorkFlowPrevious struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Known is false when the issue record does not reach back far enough;
	// Outcomes is false when only the links to pull requests do not, so
	// sources and the total compare and outcomes do not.
	Known    bool `json:"known"`
	Outcomes bool `json:"outcomes"`
	Total    int  `json:"total"`
	Open     int  `json:"open"`
}

// WorkFlowItem is one row of GET /api/work-flow/items.
type WorkFlowItem struct {
	WorkFlowExample
	OpenedAt time.Time  `json:"opened_at"`
	ClosedAt *time.Time `json:"closed_at,omitempty"`
	Source   string     `json:"source"`
	Outcome  string     `json:"outcome"`
	Stage    string     `json:"stage"`

	sourceKey, outcomeKey string
	stage                 int
	waiting               bool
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
	// Hours is the window asked for, 0 for a picked range (Custom). Windows is
	// what the card offers.
	Hours   int   `json:"hours"`
	Custom  bool  `json:"custom,omitempty"`
	Windows []int `json:"windows"`
	// Repos is the selection, empty for all; Watched every repository with an
	// issue record, for the card's picker.
	Repos   []string `json:"repos"`
	Watched []string `json:"watched"`
	// AskedFrom and AskedTo are the window; From and To what the issue record
	// covers of it: issues opened at or after From and before To. Complete is
	// false when that is less. AsOf is when the record was last read.
	AskedFrom *time.Time `json:"asked_from,omitempty"`
	AskedTo   *time.Time `json:"asked_to,omitempty"`
	From      *time.Time `json:"from,omitempty"`
	To        *time.Time `json:"to,omitempty"`
	AsOf      *time.Time `json:"as_of,omitempty"`
	Complete  bool       `json:"complete"`
	// Ready is false while there is no issue record to draw from.
	Ready bool `json:"ready"`
	// Notes are the limits of the records, for the caption.
	Notes    []string        `json:"notes,omitempty"`
	Total    int             `json:"total"`
	Sources  []WorkFlowBand  `json:"sources"`
	Outcomes []WorkFlowBand  `json:"outcomes"`
	Stages   []WorkFlowStage `json:"stages"`
	// Flows is how many issues of each source reached each outcome, and
	// SourceStages the stage view of each source alone: one click on a source
	// follows its issues through either view.
	Flows        map[string]map[string]int  `json:"flows"`
	SourceStages map[string][]WorkFlowStage `json:"source_stages"`
	Previous     *WorkFlowPrevious          `json:"previous,omitempty"`

	items []WorkFlowItem
}

// workFlowInputs is everything buildWorkFlow reads.
type workFlowInputs struct {
	Now time.Time
	// Hours is a rolling window that ends when the record was last read; with
	// Hours 0 the window is [From, To).
	Hours    int
	From, To time.Time
	Windows  []int
	// Repos is the selection as owner/name; empty means all.
	Repos   []string
	Compare bool
	Rollup  IssueActivityRollup
	// Board is the Activity monitor's rows; BoardRead is false before the
	// first build after a start.
	Board     []StageTrackerItem
	BoardRead bool
	Merged    []MergedLedgerEntry
	// PRs is the claim ledger's pull request history of one issue, Stage the
	// stage store's record of one item. Either is nil when it cannot be read.
	PRs            func(repo string, number int) (ghpkg.IssueChurn, bool)
	Stage          func(repo string, number int) (stagelabels.Record, bool)
	Qualify        func(string) string
	IsClankerOwner func(string) bool
	BaseURL        string
}

func workFlowKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

func (in workFlowInputs) selected(repo string) bool {
	return len(in.Repos) == 0 || slices.ContainsFunc(in.Repos, func(r string) bool { return strings.EqualFold(r, repo) })
}

// workFlowScope is what the record holds for the selection: complete in
// [since, asOf), with missing repositories that have no record yet.
type workFlowScope struct {
	since, asOf time.Time
	missing     int
	watched     []string
}

func workFlowScopeOf(in workFlowInputs) workFlowScope {
	var sc workFlowScope
	have := map[string]bool{}
	for repo, c := range in.Rollup.Covered {
		name := in.Qualify(repo)
		have[strings.ToLower(name)] = true
		if !in.selected(name) {
			continue
		}
		if sc.asOf.IsZero() || c.At.Before(sc.asOf) {
			sc.asOf = c.At
		}
		if c.Since.After(sc.since) {
			sc.since = c.Since
		}
	}
	names := map[string]string{}
	for _, repo := range in.Rollup.Repos {
		name := in.Qualify(repo)
		names[strings.ToLower(name)] = name
		if !have[strings.ToLower(name)] && len(in.Repos) == 0 {
			sc.missing++
		}
	}
	for _, repo := range in.Repos {
		if !have[strings.ToLower(repo)] {
			sc.missing++
		}
	}
	for low := range have {
		if names[low] == "" {
			names[low] = low
		}
	}
	for _, name := range names {
		sc.watched = append(sc.watched, name)
	}
	sort.Strings(sc.watched)
	return sc
}

// buildWorkFlow sorts the cohort into sources, outcomes and stages.
func buildWorkFlow(in workFlowInputs) WorkFlow {
	out := WorkFlow{Hours: in.Hours, Custom: in.Hours == 0, Windows: in.Windows, Repos: append([]string{}, in.Repos...),
		Sources: []WorkFlowBand{}, Outcomes: []WorkFlowBand{}, Stages: []WorkFlowStage{},
		Flows: map[string]map[string]int{}, SourceStages: map[string][]WorkFlowStage{}}
	sc := workFlowScopeOf(in)
	out.Watched = append([]string{}, sc.watched...)
	if sc.asOf.IsZero() {
		if len(out.Watched) > 0 && sc.missing > 0 {
			out.Notes = workFlowNotes(in, in.Now, sc.missing)
		}
		return out
	}
	askedFrom, askedTo := in.From, in.To
	if in.Hours > 0 {
		askedFrom, askedTo = sc.asOf.Add(-time.Duration(in.Hours)*time.Hour), sc.asOf
	}
	from, to := askedFrom, askedTo
	if sc.since.After(from) {
		from = sc.since
	}
	if sc.asOf.Before(to) {
		to = sc.asOf
	}
	if to.Before(from) {
		from = to
	}
	asOf := sc.asOf
	out.Ready, out.AskedFrom, out.AskedTo, out.From, out.To, out.AsOf = true, &askedFrom, &askedTo, &from, &to, &asOf
	// A range that ends today is as whole as it can be: the caption carries
	// the "as of". Only a start before the record is a gap.
	out.Complete = !sc.since.After(askedFrom) && sc.missing == 0
	out.Notes = workFlowNotes(in, from, sc.missing)

	know := newWorkFlowRecords(in)
	placed := know.place(from, to, time.Time{})
	sources, outcomes := map[string]*WorkFlowBand{}, map[string]*WorkFlowBand{}
	for i := range workFlowOutcomes {
		b := workFlowOutcomes[i]
		outcomes[b.Key] = &b
	}
	out.Stages = newWorkFlowStages()
	for _, p := range placed {
		it := p.item
		if sources[it.sourceKey] == nil {
			src := p.source
			sources[it.sourceKey] = &src
			out.Flows[it.sourceKey] = map[string]int{}
			out.SourceStages[it.sourceKey] = newWorkFlowStages()
		}
		sources[it.sourceKey].add(it.WorkFlowExample, asOf.Sub(it.OpenedAt))
		spent := asOf.Sub(it.OpenedAt)
		if it.ClosedAt != nil {
			spent = it.ClosedAt.Sub(it.OpenedAt)
		}
		outcomes[it.outcomeKey].add(it.WorkFlowExample, spent)
		out.Flows[it.sourceKey][it.outcomeKey]++
		workFlowAddStage(out.Stages, it, true)
		workFlowAddStage(out.SourceStages[it.sourceKey], it, false)
		out.items = append(out.items, it)
	}
	out.Total = len(placed)
	for _, b := range sources {
		b.MedianHours = workFlowMedian(b.hours)
		out.Sources = append(out.Sources, *b)
	}
	sort.Slice(out.Sources, func(i, j int) bool {
		if out.Sources[i].Count != out.Sources[j].Count {
			return out.Sources[i].Count > out.Sources[j].Count
		}
		return out.Sources[i].Key < out.Sources[j].Key
	})
	for _, b := range workFlowOutcomes {
		o := outcomes[b.Key]
		o.MedianHours = workFlowMedian(o.hours)
		out.Outcomes = append(out.Outcomes, *o)
	}
	if in.Compare {
		workFlowCompare(&out, know, sc, askedFrom, askedTo)
	}
	return out
}

// workFlowCompare adds the cohort one period earlier. It is read as it stood
// when it was as old as the current one is now: today's state would credit the
// earlier items with a whole extra period to finish in.
func workFlowCompare(out *WorkFlow, know *workFlowRecords, sc workFlowScope, askedFrom, askedTo time.Time) {
	length := askedTo.Sub(askedFrom)
	prev := WorkFlowPrevious{From: askedFrom.Add(-length), To: askedFrom}
	out.Previous = &prev
	if length <= 0 || sc.since.After(prev.From) || sc.missing > 0 {
		return
	}
	prev.Known = true
	prev.Outcomes = !know.linksSince().After(prev.From)
	sources, outcomes := map[string]int{}, map[string]int{}
	labels := map[string]WorkFlowBand{}
	for _, p := range know.place(prev.From, prev.To, sc.asOf.Add(-length)) {
		prev.Total++
		sources[p.item.sourceKey]++
		labels[p.item.sourceKey] = p.source
		if p.item.waiting {
			prev.Open++
			continue
		}
		outcomes[p.item.outcomeKey]++
	}
	for i := range out.Sources {
		n := sources[out.Sources[i].Key]
		out.Sources[i].Previous = &n
		delete(labels, out.Sources[i].Key)
	}
	// A source that filed only in the earlier period stays in the table, with
	// no issues now.
	gone := make([]string, 0, len(labels))
	for key := range labels {
		gone = append(gone, key)
	}
	sort.Strings(gone)
	for _, key := range gone {
		b, n := labels[key], sources[key]
		b.Previous = &n
		out.Sources = append(out.Sources, b)
	}
	if !prev.Outcomes {
		return
	}
	for i := range out.Outcomes {
		b := &out.Outcomes[i]
		if workFlowIsClosed(b.Key) {
			n := outcomes[b.Key]
			b.Previous = &n
		}
	}
}

func workFlowIsClosed(outcome string) bool {
	switch outcome {
	case workFlowOutcomeMerged, workFlowOutcomeDuplicate, workFlowOutcomeNotPlanned, workFlowOutcomeSuperseded, workFlowOutcomeDoneNoPR:
		return true
	}
	return false
}

// workFlowRecords is the hive's records, indexed for placing issues.
type workFlowRecords struct {
	in          workFlowInputs
	issues, prs map[string]*StageTrackerItem
	merged      map[string]bool
}

func newWorkFlowRecords(in workFlowInputs) *workFlowRecords {
	k := &workFlowRecords{in: in, issues: map[string]*StageTrackerItem{}, prs: map[string]*StageTrackerItem{}, merged: map[string]bool{}}
	for i := range in.Board {
		it := &in.Board[i]
		rows := k.issues
		if it.Kind == "pr" {
			rows = k.prs
		}
		rows[workFlowKey(in.Qualify(it.Repo), it.Number)] = it
	}
	for _, e := range in.Merged {
		if e.Issue > 0 {
			k.merged[workFlowKey(in.Qualify(e.Repo), e.Issue)] = true
		}
	}
	return k
}

// linksSince is from when on a merge is certain to be linked to its issue.
func (k *workFlowRecords) linksSince() time.Time {
	live := k.in.Now.Add(-ghpkg.IssuePRHistoryRetention())
	if s := k.in.Rollup.JourneySince; !s.IsZero() && s.Before(live) {
		return s
	}
	return live
}

type workFlowPlaced struct {
	item   WorkFlowItem
	source WorkFlowBand
}

// place gives every issue opened in [from, to) its one source, one outcome and
// one stage, newest first. With at set, an issue closed after it is still
// open.
func (k *workFlowRecords) place(from, to, at time.Time) []workFlowPlaced {
	in := k.in
	var out []workFlowPlaced
	seen := map[string]bool{}
	for _, a := range in.Rollup.Issues {
		if _, covered := in.Rollup.Covered[strings.ToLower(a.Repo)]; !covered || a.CreatedAt.Before(from) || !a.CreatedAt.Before(to) {
			continue
		}
		a.Repo = in.Qualify(a.Repo)
		key := workFlowKey(a.Repo, a.Number)
		if seen[key] || !in.selected(a.Repo) {
			continue
		}
		seen[key] = true
		if !at.IsZero() && a.ClosedAt.After(at) {
			a.ClosedAt = time.Time{}
		}
		row := k.issues[key]
		p := workFlowPlaced{source: workFlowSource(a, row, in.IsClankerOwner)}
		var outcome string
		var stage int
		if a.ClosedAt.IsZero() {
			outcome, stage = workFlowOpen(row, k.prs, in.Qualify)
		} else {
			outcome, stage = workFlowClosed(a, k.merged[key], in)
		}
		title := a.Title
		if row != nil && row.Title != "" {
			title = row.Title
		}
		p.item = WorkFlowItem{OpenedAt: a.CreatedAt, Source: p.source.Label, Outcome: workFlowOutcomeLabel(outcome), Stage: workFlowStages[stage],
			WorkFlowExample: WorkFlowExample{Repo: a.Repo, Number: a.Number, Title: title, URL: overviewItemURL("", a.Repo, a.Number, "issue", in.BaseURL)},
			sourceKey:       p.source.Key, outcomeKey: outcome, stage: stage, waiting: a.ClosedAt.IsZero()}
		if !p.item.waiting {
			closed := a.ClosedAt
			p.item.ClosedAt = &closed
		}
		out = append(out, p)
	}
	// Newest first, so the examples are the recent ones and do not depend on
	// map order.
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].item, out[j].item
		if !a.OpenedAt.Equal(b.OpenedAt) {
			return a.OpenedAt.After(b.OpenedAt)
		}
		return workFlowKey(a.Repo, a.Number) < workFlowKey(b.Repo, b.Number)
	})
	return out
}

func workFlowOutcomeLabel(key string) string {
	for _, b := range workFlowOutcomes {
		if b.Key == key {
			return b.Label
		}
	}
	return key
}

func newWorkFlowStages() []WorkFlowStage {
	stages := make([]WorkFlowStage, len(workFlowStages))
	for i, label := range workFlowStages {
		stages[i].Label = label
	}
	return stages
}

func workFlowAddStage(stages []WorkFlowStage, it WorkFlowItem, examples bool) {
	for s := 0; s <= it.stage; s++ {
		stages[s].Entered++
	}
	if it.outcomeKey == workFlowOutcomeMerged {
		return
	}
	s := &stages[it.stage]
	list := &s.ClosedExamples
	if it.waiting {
		s.Waiting++
		list = &s.WaitingExamples
	} else {
		s.Closed++
	}
	if examples {
		*list = workFlowAddExample(*list, it.WorkFlowExample)
	}
}

// workFlowMedian is nil for an empty band.
func workFlowMedian(hours []float64) *float64 {
	if len(hours) == 0 {
		return nil
	}
	sorted := slices.Sorted(slices.Values(hours))
	mid := len(sorted) / 2
	m := sorted[mid]
	if len(sorted)%2 == 0 {
		m = (sorted[mid-1] + sorted[mid]) / 2
	}
	return &m
}

// workFlowItemsOf lists the issues behind a band: "all", "source:<key>",
// "outcome:<key>" or "stage:<n>:waiting|closed|entered", of one source when
// source is set. ok is false for a band that does not parse.
func workFlowItemsOf(dto WorkFlow, band, source string) (items []WorkFlowItem, ok bool) {
	kind, key, _ := strings.Cut(band, ":")
	var want func(WorkFlowItem) bool
	switch kind {
	case "all":
		want = func(WorkFlowItem) bool { return true }
	case "source":
		want = func(it WorkFlowItem) bool { return it.sourceKey == key }
	case "outcome":
		want = func(it WorkFlowItem) bool { return it.outcomeKey == key }
	case "stage":
		n, part, _ := strings.Cut(key, ":")
		stage, err := strconv.Atoi(n)
		if err != nil {
			return nil, false
		}
		want = func(it WorkFlowItem) bool {
			merged := it.outcomeKey == workFlowOutcomeMerged
			if part == "entered" {
				return it.stage >= stage
			}
			return it.stage == stage && !merged && it.waiting == (part == "waiting")
		}
	default:
		return nil, false
	}
	items = []WorkFlowItem{}
	for _, it := range dto.items {
		if want(it) && (source == "" || it.sourceKey == source) {
			items = append(items, it)
		}
	}
	return items, true
}

func (b *WorkFlowBand) add(e WorkFlowExample, spent time.Duration) {
	b.Count++
	b.hours = append(b.hours, spent.Hours())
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
	churn := in.churn(a)
	has := func(label string) bool {
		return slices.ContainsFunc(a.Labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), label) })
	}
	refused := a.StateReason == issueStateReasonNotPlanned || a.StateReason == issueClosedDuplicate
	switch {
	case !refused && (merged || a.Merged || len(churn.Merged) > 0):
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

// churn is the pull request history of an issue, empty when it cannot be read.
func (in workFlowInputs) churn(a ghpkg.IssueActivity) ghpkg.IssueChurn {
	if in.PRs == nil {
		return ghpkg.IssueChurn{}
	}
	churn, _ := in.PRs(a.Repo, a.Number)
	return churn
}

// workFlowFurther is the later of two stage names; a name that is not a stage
// is before all of them.
func workFlowFurther(a, b string) string {
	if slices.Index(workFlowStages, b) > slices.Index(workFlowStages, a) {
		return b
	}
	return a
}

// workFlowJourney is what the collector stamps on an issue of the rollup.
func workFlowJourney(a ghpkg.IssueActivity, in workFlowInputs) (merged bool, stage string) {
	churn := in.churn(a)
	return len(churn.Merged) > 0, workFlowStages[workFlowFurthest(a, churn, in)]
}

// workFlowFurthest is the furthest stage on record for an issue that closed
// without a merge: what the collector stamped, its own stage record and those of
// its pull requests.
func workFlowFurthest(a ghpkg.IssueActivity, churn ghpkg.IssueChurn, in workFlowInputs) int {
	far := max(0, slices.Index(workFlowStages, a.Stage))
	note := func(label string) { far = max(far, slices.Index(workFlowStages, label)) }
	read := func(repo string, number int) {
		if in.Stage == nil {
			return
		}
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

// workFlowNotes says, in the reader's words, what the records cannot show. A
// record that cannot be read costs its own bands a note, never the chart.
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
	if in.PRs == nil {
		notes = append(notes, "The links from issues to pull requests cannot be read right now, so a merge can show as closed as done.")
	}
	if since := newWorkFlowRecords(workFlowInputs{Now: in.Now, Rollup: IssueActivityRollup{JourneySince: in.Rollup.JourneySince}}).linksSince(); from.Before(since) {
		notes = append(notes, fmt.Sprintf("The hive has the links from issues to pull requests and stages since %s only. For items closed before that, a merge can show as closed as done, and a closed item as leaving at Open.", since.UTC().Format("2 Jan 2006")))
	}
	return notes
}
