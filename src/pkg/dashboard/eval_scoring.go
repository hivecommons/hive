package dashboard

import (
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Automated scoring of stored eval results (hivecommons/hive#22357, family
// #22316).
//
// Scoring uses ONLY what the relay returned plus the merged PR diff the
// operator pinned at enqueue time: the hub does not run repo CI for eval
// diffs in this pass (a recorded limit - the relay's own test run on the
// patched tree is the test signal). Every rule is deterministic so week-over-
// week comparisons mean something.

// evalSimilarityTieThreshold is the fix_similarity difference below which a
// pairwise comparison is a tie (#22357). Below 0.05 the two diffs are
// effectively the same distance from the known fix.
const evalSimilarityTieThreshold = 0.05

// evalScoredResult is one eval result with its automated scores attached.
type evalScoredResult struct {
	EvalRunRecord
	// TestsPassed is true when the relay reported tests AND none failed.
	// False when tests ran and failed. The pointer is nil when no test
	// report arrived: missing results make the pair a TIE on this criterion,
	// never a loss (#22357).
	TestsPassed *bool `json:"tests_passed"`
	// FixSimilarity is the 0..1 similarity to the merged fix, when the eval
	// entry has one; nil for open issues (no similarity, tests-only).
	FixSimilarity *float64 `json:"fix_similarity"`
}

// evalDiffFileRe matches both spellings of a diff's file headers: the
// unified `+++ b/path` line and the git `diff --git a/x b/x` line.
var evalDiffFileRe = regexp.MustCompile(`(?:^\+\+\+ b/(.+)$)|(?:^diff --git a/\S+ b/(.+)$)`)

// evalDiffAddedLineRe matches an added line in a unified diff (but not the
// +++ header, which carries no trailing content check issue because it is
// filtered by the file regex above being line-anchored separately).
var evalDiffAddedLineRe = regexp.MustCompile(`^\+([^+].*)?$`)

// evalChangedFiles extracts the sorted set of files a diff touches. Parsing
// is header-based only: hunks can be truncated (the storage cap) and the
// file SET is the robust signal.
func evalChangedFiles(diff string) []string {
	seen := map[string]bool{}
	for _, line := range strings.Split(diff, "\n") {
		if m := evalDiffFileRe.FindStringSubmatch(line); m != nil {
			f := m[1]
			if f == "" {
				f = m[2]
			}
			f = strings.TrimSpace(f)
			if f != "" && !strings.HasPrefix(f, "/dev/null") {
				seen[f] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// evalChangedLines extracts the set of "file\x00line-content" keys for lines
// a diff ADDS. Content-keyed (not position-keyed) so a fix that adds the same
// guard in a slightly different place still overlaps the merged fix.
func evalChangedLines(diff string) map[string]bool {
	out := map[string]bool{}
	file := ""
	for _, line := range strings.Split(diff, "\n") {
		if m := evalDiffFileRe.FindStringSubmatch(line); m != nil {
			f := m[1]
			if f == "" {
				f = m[2]
			}
			file = strings.TrimSpace(f)
			continue
		}
		if file == "" {
			continue
		}
		if m := evalDiffAddedLineRe.FindStringSubmatch(line); m != nil {
			out[file+"\x00"+strings.TrimSpace(m[1])] = true
		}
	}
	return out
}

// evalJaccard is the overlap of two sets, 0 when both are empty.
func evalJaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// evalFixSimilarity scores one eval diff against the merged fix's diff:
// the mean of the changed-FILE Jaccard and the changed-LINE overlap. Both
// halves are needed: file-only rewards touching the same files with
// unrelated edits, line-only ignores a fix that refactored into a new file.
func evalFixSimilarity(diff, mergedDiff string) float64 {
	if strings.TrimSpace(mergedDiff) == "" {
		return 0
	}
	filesA := map[string]bool{}
	for _, f := range evalChangedFiles(diff) {
		filesA[f] = true
	}
	filesB := map[string]bool{}
	for _, f := range evalChangedFiles(mergedDiff) {
		filesB[f] = true
	}
	fileJ := evalJaccard(filesA, filesB)
	lineJ := evalJaccard(evalChangedLines(diff), evalChangedLines(mergedDiff))
	return (fileJ + lineJ) / 2
}

// scoreEvalResults attaches the automated scores to stored eval results.
// mergedFixDiffFor supplies the pinned merged fix diff for an eval id (nil
// return or empty string means open issue: no similarity).
func scoreEvalResults(recs []EvalRunRecord, mergedFixDiffFor func(evalID string) string) []evalScoredResult {
	out := make([]evalScoredResult, 0, len(recs))
	for _, rec := range recs {
		scored := evalScoredResult{EvalRunRecord: rec}
		if rec.Tests != nil {
			passed := rec.Tests.Failed == 0 && (rec.Tests.Passed > 0 || rec.Tests.ExitCode == 0)
			scored.TestsPassed = &passed
		}
		merged := ""
		if mergedFixDiffFor != nil {
			merged = mergedFixDiffFor(rec.EvalID)
		}
		if strings.TrimSpace(merged) != "" {
			s := evalFixSimilarity(rec.Diff, merged)
			scored.FixSimilarity = &s
		}
		out = append(out, scored)
	}
	return out
}

// evalPairOutcome is one pairwise comparison: which configuration won.
// Outcome is "a", "b" or "tie".
type evalPairOutcome struct {
	EvalID    string `json:"eval_id"`
	A         string `json:"a"` // configuration key
	B         string `json:"b"` // configuration key
	Outcome   string `json:"outcome"`
	Criterion string `json:"criterion,omitempty"`
}

// evalConfigKey is the row identity: model x effort x run configuration,
// using the same RunConfig identity production stats use (#22354).
func evalConfigKey(r EvalRunRecord) string {
	model := r.Model
	effort := r.Effort
	cfg := ""
	if r.RunConfig != nil {
		cfg = r.RunConfig.current().ID
		if model == "" {
			model = r.RunConfig.ExecutorModel
		}
		if effort == "" {
			effort = r.RunConfig.ExecutorEffort
		}
	}
	return strings.Join([]string{model, effort, cfg}, "\x00")
}

// evalConfigLabel renders the configuration key for a person.
func evalConfigLabel(r EvalRunRecord) string {
	model := r.Model
	effort := r.Effort
	if model == "" && r.RunConfig != nil {
		model = r.RunConfig.ExecutorModel
	}
	if effort == "" && r.RunConfig != nil {
		effort = r.RunConfig.ExecutorEffort
	}
	if model == "" {
		model = "unknown model"
	}
	if effort == "" {
		return model
	}
	return model + " · " + effort
}

// compareEvalPair applies the deterministic pairwise rules (#22351/#22357):
// tests first (pass beats fail; missing report is a tie on the criterion),
// then fix similarity when both have one and the difference clears the tie
// threshold. Violating or failed runs lose to completed, non-violating runs.
func compareEvalPair(a, b evalScoredResult) (outcome, criterion string) {
	// A run that broke the sandbox, or never completed, loses outright.
	aLive := a.Outcome == evalOutcomeCompleted && !a.Violation
	bLive := b.Outcome == evalOutcomeCompleted && !b.Violation
	switch {
	case aLive && !bLive:
		return "a", "run_completed"
	case bLive && !aLive:
		return "b", "run_completed"
	case !aLive && !bLive:
		return "tie", "both_incomplete"
	}
	if a.TestsPassed != nil && b.TestsPassed != nil {
		if *a.TestsPassed != *b.TestsPassed {
			if *a.TestsPassed {
				return "a", "tests"
			}
			return "b", "tests"
		}
		// Equal test outcomes: fall through to similarity.
	}
	// Missing test results on one or both sides: tie on this criterion
	// (#22357), never a loss - no report is no evidence, in either
	// direction.
	if a.FixSimilarity != nil && b.FixSimilarity != nil {
		d := *a.FixSimilarity - *b.FixSimilarity
		if d > evalSimilarityTieThreshold {
			return "a", "fix_similarity"
		}
		if d < -evalSimilarityTieThreshold {
			return "b", "fix_similarity"
		}
	}
	return "tie", ""
}

// buildEvalPairs compares every pair of results within each eval entry,
// ordered deterministically (by config key, then record order) so the pair
// list is stable across reads.
func buildEvalPairs(scored []evalScoredResult) []evalPairOutcome {
	byEntry := map[string][]evalScoredResult{}
	var order []string
	for _, s := range scored {
		if _, ok := byEntry[s.EvalID]; !ok {
			order = append(order, s.EvalID)
		}
		byEntry[s.EvalID] = append(byEntry[s.EvalID], s)
	}
	sort.Strings(order)
	out := []evalPairOutcome{}
	for _, id := range order {
		recs := byEntry[id]
		// Deduplicate by configuration: when one configuration ran an entry
		// more than once (it should not, dispatch prevents it), the LAST run
		// is the one compared.
		best := map[string]evalScoredResult{}
		for _, r := range recs {
			best[evalConfigKey(r.EvalRunRecord)] = r
		}
		keys := make([]string, 0, len(best))
		for k := range best {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				a, b := best[keys[i]], best[keys[j]]
				outcome, criterion := compareEvalPair(a, b)
				out = append(out, evalPairOutcome{
					EvalID:    id,
					A:         keys[i],
					B:         keys[j],
					Outcome:   outcome,
					Criterion: criterion,
				})
			}
		}
	}
	return out
}

// handleContributeEvalResults serves GET /api/contribute/eval-results: the
// stored eval results with their automated scores and pairwise outcomes
// (#22357). Operator and read-only viewers - the diff payloads are large, so
// the response carries scores and pair outcomes, with diffs only on request
// (?include_diffs=1, owner/read-write only).
func (s *Server) handleContributeEvalResults(w http.ResponseWriter, r *http.Request) {
	hub := s.contributeHub
	if hub == nil {
		http.Error(w, "contribute hub unavailable", http.StatusServiceUnavailable)
		return
	}
	role := r.Header.Get("X-Hive-Role")
	if !config.ValidRole(role) {
		http.Error(w, "authenticated viewers only", http.StatusForbidden)
		return
	}
	days := evalResultsWindowDays(r)
	recs, err := readEvalRuns(hub.evalRunLogPath(), time.Duration(days)*24*time.Hour)
	if err != nil {
		http.Error(w, "eval log unreadable", http.StatusInternalServerError)
		return
	}
	// No merged-fix provider: v6's eval queue (#22369) carries no enqueue-time
	// fix snapshot, so scoring is tests-only until the queue grows one.
	scored := scoreEvalResults(recs, nil)
	pairs := buildEvalPairs(scored)
	includeDiffs := r.URL.Query().Get("include_diffs") == "1" &&
		(role == config.RoleOwner || role == config.RoleReadWrite || role == config.RoleMerger)
	if !includeDiffs {
		for i := range scored {
			scored[i].Diff = ""
		}
	}
	jsonResponse(w, map[string]any{
		"window_days": days,
		"source":      "eval",
		"results":     scored,
		"pairs":       pairs,
	})
}

// evalResultsWindowDays parses ?days=, defaulting to 30 and clamping to
// [0, 365] like the sibling contribute endpoints.
func evalResultsWindowDays(r *http.Request) int {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 365 {
			days = n
		}
	}
	return days
}
