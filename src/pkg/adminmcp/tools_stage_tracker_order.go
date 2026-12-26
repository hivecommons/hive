package adminmcp

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The Activity monitor sorts that go by stage, and its Group control, for
// stage_tracker_read. They read the stage the server resolved for each item
// (simple.stage) and keep the board order, furthest along first, for ties.

// stageTrackerColumns is STAGE_TRACKER_SIMPLE_COLUMNS, the monitor's columns
// from first to last.
var stageTrackerColumns = stageTrackerChips[:7]

func parseStageTrackerColumn(args map[string]any) (string, error) {
	v, err := stageTrackerStringArg(args, "column")
	if err != nil || v == "" {
		return "", err
	}
	for _, c := range stageTrackerColumns {
		if strings.EqualFold(c, v) {
			return c, nil
		}
	}
	return "", fmt.Errorf("unknown column %q; valid values: %s", v, strings.Join(stageTrackerColumns, ", "))
}

// orderByStage sorts items, which arrive in board order, in place.
func (f stageTrackerFilter) orderByStage(items []map[string]any, board []any) {
	sign := 1
	if f.dir == "asc" {
		sign = -1
	}
	switch f.sortBy {
	case "furthest":
		if sign < 0 {
			slices.Reverse(items)
		}
	case "finisher":
		slices.SortStableFunc(items, func(a, b map[string]any) int {
			return sign * cmp.Compare(stageTrackerFinisherRank(a), stageTrackerFinisherRank(b))
		})
	case "column":
		lit := func(item map[string]any) int {
			if stageTrackerColumnOf(item) == f.column {
				return 0
			}
			return 1
		}
		slices.SortStableFunc(items, func(a, b map[string]any) int {
			if c := cmp.Compare(lit(a), lit(b)); c != 0 || lit(a) == 1 {
				return c
			}
			return cmp.Or(cmp.Compare(stageTrackerTier(a), stageTrackerTier(b)), sign*stageTrackerWaitCompare(a, b))
		})
	case "progress":
		// Held items are last in both directions; dir turns only the stages.
		held := func(item map[string]any) int {
			if stageTrackerChipOf(item) == "On hold" {
				return 1
			}
			return 0
		}
		stage := func(item map[string]any) int { return slices.Index(stageTrackerColumns, stageTrackerColumnOf(item)) }
		slices.SortStableFunc(items, func(a, b map[string]any) int {
			return cmp.Or(
				cmp.Compare(held(a), held(b)),
				sign*cmp.Compare(stage(b), stage(a)),
				cmp.Compare(stageTrackerTrainPlace(a), stageTrackerTrainPlace(b)),
				stageTrackerDateCompare(stageTrackerStarted(a, board), stageTrackerStarted(b, board)),
				cmp.Compare(intField(a, "number"), intField(b, "number")),
			)
		})
	}
}

// stageTrackerColumnOf is the column an item is lit in, held or not.
func stageTrackerColumnOf(item map[string]any) string {
	simple, _ := item["simple"].(map[string]any)
	if s := stringField(simple, "stage"); s != "" {
		return s
	}
	return stageTrackerColumns[0]
}

// stageTrackerFinisherRank is the monitor's: 0 the hive, 1 unknown, 2 someone
// else, 3 a person. An issue ranks as the pull requests that cover it.
func stageTrackerFinisherRank(item map[string]any) int {
	rank := func(m map[string]any) int {
		switch stringField(m, "finisher") {
		case "hive":
			return 0
		case "elsewhere":
			return 2
		case "person":
			return 3
		}
		return 1
	}
	var linked []map[string]any
	if stringField(item, "kind") == "issue" {
		raw, _ := item["linked_prs"].([]any)
		for _, x := range raw {
			pr, _ := x.(map[string]any)
			under := intField(pr, "drawn_under")
			if pr != nil && stringField(pr, "state") != "closed" && (under == 0 || under == intField(item, "number")) {
				linked = append(linked, pr)
			}
		}
	}
	switch {
	case len(linked) == 1 && stringField(linked[0], "finisher") != "":
		return rank(linked[0])
	case len(linked) > 1:
		most := 0
		for _, pr := range linked {
			most = max(most, rank(pr))
		}
		return most
	}
	return rank(item)
}

// stageTrackerTrainPlace is an item's place in the merge train while it is in
// the Merge queue column; anything else goes after the train.
func stageTrackerTrainPlace(item map[string]any) int {
	const last = 1 << 30
	if stageTrackerColumnOf(item) != "Merge queue" {
		return last
	}
	train, _ := item["merge_train"].(map[string]any)
	if n := intField(train, "position"); n > 0 {
		return n
	}
	return last
}

// stageTrackerStarted is the date the age at the end of a row counts from: a
// pull request's first commit, else when it was opened; for an issue a pull
// request covers, that pull request's.
func stageTrackerStarted(item map[string]any, board []any) time.Time {
	subject := stageTrackerSubject(item, board)
	if stringField(subject, "kind") == "pr" {
		if at := timeField(subject, "first_commit_at"); !at.IsZero() {
			return at
		}
	}
	return timeField(subject, "created_at")
}

// stageTrackerDateCompare is oldest first, with no date last.
func stageTrackerDateCompare(a, b time.Time) int {
	if a.IsZero() != b.IsZero() {
		if a.IsZero() {
			return 1
		}
		return -1
	}
	return a.Compare(b)
}

// groupRows brings the items of one group together, largest group first, and
// describes the groups. nil without group.
func (f stageTrackerFilter) groupRows(items []map[string]any) []map[string]any {
	if f.group == "" {
		return nil
	}
	nameOf := func(item map[string]any) string { return stringField(item, "repo") }
	if f.group == "contributor" {
		nameOf = stageTrackerContributor
	}
	count, attention := map[string]int{}, map[string]int{}
	names := []string{}
	for _, item := range items {
		name := nameOf(item)
		if count[name] == 0 {
			names = append(names, name)
		}
		count[name]++
		if stageTrackerNeedsAttention(item) {
			attention[name]++
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		if (a == "") != (b == "") { // nobody goes last
			return cmp.Compare(b, a)
		}
		return cmp.Or(cmp.Compare(count[b], count[a]), cmp.Compare(a, b))
	})
	slices.SortStableFunc(items, func(a, b map[string]any) int {
		return cmp.Compare(slices.Index(names, nameOf(a)), slices.Index(names, nameOf(b)))
	})
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		out = append(out, map[string]any{"name": name, "count": count[name], "needs_attention": attention[name]})
	}
	return out
}

// stageTrackerContributor is stageTrackerRowPerson: a pull request's author;
// for an issue its covering pull request's author, else its claim holder,
// else its filer.
func stageTrackerContributor(item map[string]any) string {
	login := stringField(item, "author")
	if stringField(item, "kind") == "issue" {
		claimant, _ := item["claimant"].(map[string]any)
		login = cmp.Or(stringField(claimant, "login"), login)
		if linked, _ := item["linked_prs"].([]any); len(linked) > 0 {
			pr, _ := linked[0].(map[string]any)
			login = cmp.Or(stringField(pr, "author"), login)
		}
	}
	return strings.ToLower(strings.TrimPrefix(login, "@"))
}
