package adminmcp

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Activity monitor filters stage_tracker_read applies besides repo, kind,
// number, q, stage and the three flags. Each one is the Go twin of a control
// in the monitor toolbar (stageTrackerMatches in tracker-filter.js), tested on
// one item at a time: a pull request drawn on its issue row is its own item here.

var (
	stageTrackerChips        = []string{"Open", "Actionable", "Claimed", "PR in progress", "CI", "Review", "Merge queue", "Needs decision", "On hold"}
	stageTrackerAuthorKinds  = []string{"human", "clanker", "hive"}
	stageTrackerAges         = []string{"1h", "1d", "1w", "stage-1h", "stage-1d", "stale"}
	stageTrackerDecisionArgs = []string{"awaiting", "acted", "stuck"}
	stageTrackerSortArgs     = []string{"furthest", "progress", "waiting", "newest", "number", "finisher", "column"}
	stageTrackerGroupArgs    = []string{"repo", "contributor"}
	stageTrackerDirArgs      = []string{"desc", "asc"}
	stageTrackerYourTurnArgs = []string{"decisions", "triage", "review-merge", "release"}

	// stageTrackerYourTurnKinds is STAGE_TRACKER_YOUR_TURN_FILTERS.
	stageTrackerYourTurnKinds = map[string][]string{
		"decisions":    {"needs-decision"},
		"triage":       {"triage"},
		"review-merge": {"ready-for-human-merge", "re-review-requested", "approve-needed"},
		"release":      {"returned-to-contributor", "returned-to-contributor-offline"},
	}
	stageTrackerAgeWindows = map[string]time.Duration{
		"1h": time.Hour, "1d": 24 * time.Hour, "1w": 7 * 24 * time.Hour,
		"stage-1h": time.Hour, "stage-1d": 24 * time.Hour,
	}
	// stageTrackerLabelFamilies is STAGE_TRACKER_LABEL_FAMILIES: labels of one
	// family OR together, families AND.
	stageTrackerLabelFamilies = []string{"stage/", "needs-", "author/", "role/", "hold", "on-hold", "do-not-merge", "hive-pause/"}
	// stageTrackerAttentionStages is STAGE_TRACKER_ATTENTION_STAGES.
	stageTrackerAttentionStages = []int{45, 71, 72, 85, 90}
	// stageTrackerHumanMods is STAGE_TRACKER_HUMAN_MODS.
	stageTrackerHumanMods = []string{"hold", "unauthorized", "needs-human", "needs-decision", "needs-rebase", "blocked", "stalled"}
	// stageTrackerActedStates is STAGE_TRACKER_ACTED_STATES.
	stageTrackerActedStates = []string{"waiting", "addressed", "stuck", "pending", "failed", "executing", "blocked"}
)

// stageTrackerStarredKey is where StageTrackerWithStars puts the caller's
// starred items: lowercase owner/repo#N keys.
const stageTrackerStarredKey = "caller_starred"

// stageTrackerActedStuckDefault is STAGE_TRACKER_ACTED_STUCK_DEFAULT_S.
const stageTrackerActedStuckDefault = 30 * time.Minute

type stageTrackerFilter struct {
	stages, labels, stars                                      []string
	authorKind, filedBy, age, yourTurn, decisions, sortBy, dir string
	column, group                                              string
	openedSince                                                time.Time
	attention, hasAttention, starred, hasStarred               bool
}

func parseStageTrackerFilter(args map[string]any, now time.Time) (stageTrackerFilter, error) {
	var f stageTrackerFilter
	stages, _, err := stringSliceArg(args, "stages")
	if err != nil {
		return f, err
	}
	for _, s := range stages {
		i := slices.IndexFunc(stageTrackerChips, func(c string) bool { return strings.EqualFold(c, s) })
		if i < 0 {
			return f, fmt.Errorf("unknown stages value %q; valid values: %s", s, strings.Join(stageTrackerChips, ", "))
		}
		f.stages = append(f.stages, stageTrackerChips[i])
	}
	labels, _, err := stringSliceArg(args, "labels")
	if err != nil {
		return f, err
	}
	for _, l := range labels {
		f.labels = append(f.labels, strings.ToLower(l))
	}
	for _, e := range []struct {
		key   string
		dst   *string
		valid []string
	}{
		{"author_kind", &f.authorKind, stageTrackerAuthorKinds},
		{"age", &f.age, stageTrackerAges},
		{"your_turn", &f.yourTurn, stageTrackerYourTurnArgs},
		{"decisions", &f.decisions, stageTrackerDecisionArgs},
		{"sort", &f.sortBy, stageTrackerSortArgs},
		{"dir", &f.dir, stageTrackerDirArgs},
		{"group", &f.group, stageTrackerGroupArgs},
	} {
		v, err := stageTrackerStringArg(args, e.key)
		if err != nil {
			return f, err
		}
		v = strings.ToLower(v)
		if v != "" && !slices.Contains(e.valid, v) {
			return f, fmt.Errorf("unknown %s %q; valid values: %s", e.key, v, strings.Join(e.valid, ", "))
		}
		*e.dst = v
	}
	if f.dir != "" && f.sortBy == "" {
		return f, fmt.Errorf("dir needs sort")
	}
	if f.column, err = parseStageTrackerColumn(args); err != nil {
		return f, err
	}
	if (f.sortBy == "column") != (f.column != "") {
		return f, fmt.Errorf("sort=column and column go together: one of %s", strings.Join(stageTrackerColumns, ", "))
	}
	filedBy, err := stageTrackerStringArg(args, "filed_by")
	if err != nil {
		return f, err
	}
	f.filedBy = strings.TrimPrefix(filedBy, "@")
	since, err := stageTrackerStringArg(args, "opened_since")
	if err != nil {
		return f, err
	}
	if since != "" {
		if f.openedSince, err = parseOpenedSince(since, now); err != nil {
			return f, err
		}
	}
	if v, ok := args["needs_attention"]; ok && v != nil {
		if f.attention, f.hasAttention = v.(bool); !f.hasAttention {
			return f, fmt.Errorf("needs_attention must be true or false")
		}
	}
	if v, ok := args["starred"]; ok && v != nil {
		if f.starred, f.hasStarred = v.(bool); !f.hasStarred {
			return f, fmt.Errorf("starred must be true or false")
		}
	}
	return f, nil
}

func stageTrackerStringArg(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	return strings.TrimSpace(s), nil
}

// parseOpenedSince reads an RFC3339 time, or a duration back from now such as
// 90m, 24h or 7d.
func parseOpenedSince(s string, now time.Time) (time.Time, error) {
	bad := fmt.Errorf("opened_since must be an RFC3339 time or a duration back from now such as 90m, 24h or 7d, got %q", s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 || n > 36500 {
			return time.Time{}, bad
		}
		return now.Add(-time.Duration(n) * 24 * time.Hour), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return time.Time{}, bad
	}
	return now.Add(-d), nil
}

// matches is one item against every filter that is set. board is every item
// (an issue covered by a pull request is as old as that pull request) and
// dwell is each stage number to its dwell.
func (f stageTrackerFilter) matches(item map[string]any, board []any, dwell map[int]time.Duration, now time.Time) bool {
	if len(f.stages) > 0 && !slices.Contains(f.stages, stageTrackerChipOf(item)) {
		return false
	}
	if len(f.labels) > 0 && !stageTrackerLabelsMatch(stageTrackerStrings(item["labels"]), f.labels) {
		return false
	}
	if f.authorKind != "" && stringField(item, "author_kind") != f.authorKind {
		return false
	}
	if f.filedBy != "" && !strings.EqualFold(stringField(item, "author"), f.filedBy) {
		return false
	}
	if f.hasAttention && (stageTrackerNeedsDecision(item) || stageTrackerNeedsAttention(item)) != f.attention {
		return false
	}
	if f.hasStarred && slices.Contains(f.stars, stageTrackerStarKey(item)) != f.starred {
		return false
	}
	if f.yourTurn != "" {
		if waiting, _ := item["waiting_on_you"].(bool); !waiting || !slices.Contains(stageTrackerYourTurnKinds[f.yourTurn], stringField(item, "wait_kind")) {
			return false
		}
	}
	if f.decisions != "" && !stageTrackerDecisionMatches(item, f.decisions, now) {
		return false
	}
	if !f.openedSince.IsZero() {
		at := timeField(item, "created_at")
		if at.IsZero() || at.Before(f.openedSince) || at.After(now) {
			return false
		}
	}
	return f.age == "" || stageTrackerAgeMatches(item, f.age, board, dwell, now)
}

// stageTrackerStarKey is hamStarKey: how the star store names an item.
func stageTrackerStarKey(item map[string]any) string {
	return strings.ToLower(stringField(item, "repo")) + "#" + strconv.Itoa(intField(item, "number"))
}

// stageTrackerChipOf is stageTrackerRowStage: the one stage chip an item is
// in, On hold first, then Needs decision, then its lit chevron.
func stageTrackerChipOf(item map[string]any) string {
	simple, _ := item["simple"].(map[string]any)
	switch {
	case stringField(simple, "marker") == "hold":
		return "On hold"
	case stageTrackerNeedsDecision(item):
		return "Needs decision"
	case stringField(simple, "stage") != "":
		return stringField(simple, "stage")
	}
	return "Open"
}

func stageTrackerNeedsDecision(item map[string]any) bool {
	simple, _ := item["simple"].(map[string]any)
	need, _ := simple["needs_decision"].(bool)
	return need
}

// stageTrackerNeedsAttention is the monitor function of the same name.
func stageTrackerNeedsAttention(item map[string]any) bool {
	if item["advisory"] != nil {
		return false
	}
	mods := stageTrackerStrings(item["modifiers"])
	atGate := slices.Contains(stageTrackerAttentionStages, intField(item, "stage"))
	// A regression the hive is already handling is not attention.
	if slices.Contains(mods, "regressed") && !atGate && !slices.ContainsFunc(mods, func(m string) bool { return slices.Contains(stageTrackerHumanMods, m) }) {
		return false
	}
	return len(mods) > 0 || atGate
}

func stageTrackerLabelsMatch(have, want []string) bool {
	family := func(l string) string {
		for _, p := range stageTrackerLabelFamilies {
			if strings.HasPrefix(l, p) {
				return p
			}
		}
		return l
	}
	ok := map[string]bool{}
	for _, w := range want {
		has := slices.ContainsFunc(have, func(h string) bool { return strings.EqualFold(h, w) })
		ok[family(w)] = ok[family(w)] || has
	}
	for _, matched := range ok {
		if !matched {
			return false
		}
	}
	return true
}

// stageTrackerDecisionMatches is stageTrackerActedMatches: whether a person
// has acted on the item and what became of it.
func stageTrackerDecisionMatches(item map[string]any, mode string, now time.Time) bool {
	action, _ := item["last_operator_action"].(map[string]any)
	if linked, _ := item["linked_prs"].([]any); action == nil && stringField(item, "kind") == "issue" && len(linked) == 1 {
		pr, _ := linked[0].(map[string]any)
		action, _ = pr["last_operator_action"].(map[string]any)
	}
	state := ""
	if action != nil {
		if state = stringField(action, "state"); !slices.Contains(stageTrackerActedStates, state) {
			state = "waiting"
		}
		window := time.Duration(intField(action, "stuck_after_seconds")) * time.Second
		if window <= 0 {
			window = stageTrackerActedStuckDefault
		}
		if at := timeField(action, "at"); state == "waiting" && !at.IsZero() && now.Sub(at) >= window {
			state = "stuck"
		}
	}
	switch mode {
	case "acted":
		return action != nil
	case "stuck":
		return state == "stuck"
	default: // awaiting
		return stageTrackerNeedsDecision(item) && !slices.Contains([]string{"waiting", "pending", "executing"}, state)
	}
}

// stageTrackerAgeMatches is the Since control. The clocks are those of the
// pull request a covered issue stands for (stageTrackerSimpleSubject).
func stageTrackerAgeMatches(item map[string]any, age string, board []any, dwell map[int]time.Duration, now time.Time) bool {
	subject := stageTrackerSubject(item, board)
	if age == "stale" {
		if slices.Contains(stageTrackerStrings(item["modifiers"]), "stalled") {
			return true
		}
		since := timeField(subject, "stage_since")
		if since.IsZero() {
			since = timeField(subject, "created_at")
		}
		d := dwell[intField(subject, "stage")]
		return d > 0 && !since.IsZero() && now.Sub(since) > d
	}
	var at time.Time
	if strings.HasPrefix(age, "stage-") {
		at = timeField(subject, "stage_since")
	} else {
		if stringField(subject, "kind") == "pr" {
			at = timeField(subject, "first_commit_at")
		}
		if at.IsZero() {
			at = timeField(subject, "created_at")
		}
	}
	return !at.IsZero() && now.Sub(at) > stageTrackerAgeWindows[age]
}

func stageTrackerSubject(item map[string]any, board []any) map[string]any {
	simple, _ := item["simple"].(map[string]any)
	n := intField(simple, "pr")
	if stringField(item, "kind") != "issue" || n == 0 {
		return item
	}
	for _, raw := range board {
		if pr, ok := raw.(map[string]any); ok && stringField(pr, "kind") == "pr" && intField(pr, "number") == n && stringField(pr, "repo") == stringField(item, "repo") {
			return pr
		}
	}
	linked, _ := item["linked_prs"].([]any)
	for _, raw := range linked {
		if pr, ok := raw.(map[string]any); ok && intField(pr, "number") == n {
			return pr
		}
	}
	return item
}

// order sorts items in place the way the Sort menu does (stageTrackerSort).
// Without sort the board order stays: furthest along first.
func (f stageTrackerFilter) order(items []map[string]any, board []any) {
	switch f.sortBy {
	case "":
		return
	case "furthest", "progress", "finisher", "column":
		f.orderByStage(items, board)
		return
	}
	sign := 1
	if f.dir == "asc" {
		sign = -1
	}
	byRepoNumber := func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(stringField(a, "repo"), stringField(b, "repo")), cmp.Compare(intField(a, "number"), intField(b, "number")))
	}
	slices.SortStableFunc(items, func(a, b map[string]any) int {
		switch f.sortBy {
		case "newest":
			return sign * cmp.Or(timeField(b, "created_at").Compare(timeField(a, "created_at")), byRepoNumber(b, a))
		case "waiting":
			return cmp.Or(cmp.Compare(stageTrackerTier(a), stageTrackerTier(b)), sign*cmp.Or(stageTrackerWaitCompare(a, b), byRepoNumber(a, b)))
		default: // number
			return sign * byRepoNumber(b, a)
		}
	})
}

// stageTrackerTier is stageTrackerAttentionTier: attention, then plain, then
// held and draft rows and pull requests standing for a closed issue.
func stageTrackerTier(item map[string]any) int {
	mods := stageTrackerStrings(item["modifiers"])
	closed, _ := item["closed_issue"].(map[string]any)
	switch {
	case slices.Contains(mods, "hold"), slices.Contains(mods, "draft"), intField(closed, "number") > 0:
		return 2
	case stageTrackerNeedsAttention(item):
		return 0
	}
	return 1
}

// stageTrackerWaitCompare puts the longest wait first and an item with no
// readable date last.
func stageTrackerWaitCompare(a, b map[string]any) int {
	since := func(item map[string]any) time.Time {
		if t := timeField(item, "stage_since"); !t.IsZero() {
			return t
		}
		return timeField(item, "created_at")
	}
	x, y := since(a), since(b)
	if x.IsZero() != y.IsZero() {
		if x.IsZero() {
			return 1
		}
		return -1
	}
	return x.Compare(y)
}

func stageTrackerDwells(rawStages any) map[int]time.Duration {
	out := map[int]time.Duration{}
	stages, _ := rawStages.([]any)
	for _, raw := range stages {
		if st, ok := raw.(map[string]any); ok {
			out[intField(st, "number")] = time.Duration(intField(st, "dwell_seconds")) * time.Second
		}
	}
	return out
}

func stageTrackerStrings(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func timeField(m map[string]any, key string) time.Time {
	t, err := time.Parse(time.RFC3339, stringField(m, key))
	if err != nil {
		return time.Time{}
	}
	return t
}
