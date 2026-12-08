package dashboard

import (
	"context"
	pathpkg "path"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// ACMM "hive recommends" (#21515): for each criterion a repository fails, a
// deterministic recommend / skip verdict and a one-line reason, so an
// operator choosing which gap issues to file does not have to work out by
// hand which ones are already covered, duplicated or pointless here.
//
// It is advice only. It changes no score, no level and no default selection
// in the "Open Issues" picker; the picker's "Apply recommendations" button is
// the only thing that ticks or unticks to match it.
//
// Every input is data the evaluation already holds: the directory listings
// and the recursive tree it fetched (acmmTreeCacheKey, present when the
// nested test-suite check ran), and the live hive config. Computing a
// recommendation makes no GitHub call, so without that tree the per-project
// check does not run. The one exception is addACMMBranchRules: a single
// read of the default branch's rules, made only when the merge-queue
// criterion fails and the native queue does not already answer it.
//
// Not checked: whether the repository has the Actions secret a criterion's
// workflow needs. Listing secret names takes a separate API call and the
// secrets:read permission, which the evaluation does not have.

// ACMMRecommendation is the verdict for one failing criterion.
type ACMMRecommendation string

const (
	ACMMRecommend     ACMMRecommendation = "recommend"
	ACMMRecommendSkip ACMMRecommendation = "skip"
)

// ACMMRecommendKind names the check that decided the verdict.
type ACMMRecommendKind string

const (
	// ACMMRecommendAlreadyThere: a file matching the criterion's patterns
	// exists, at the root or per project in subfolders.
	ACMMRecommendAlreadyThere ACMMRecommendKind = "already_there"
	// ACMMRecommendEquivalentExists: something other than a file already
	// does the job (GitHub's native merge queue).
	ACMMRecommendEquivalentExists ACMMRecommendKind = "equivalent_exists"
	// ACMMRecommendHiveProvides: the capability is a hive feature that is on
	// for this repository.
	ACMMRecommendHiveProvides ACMMRecommendKind = "hive_provides"
	// ACMMRecommendWouldConflict: the file would override or duplicate
	// something in place.
	ACMMRecommendWouldConflict ACMMRecommendKind = "would_conflict"
	// ACMMRecommendDuplicate: another failing criterion at an earlier level
	// is satisfied by the same files.
	ACMMRecommendDuplicate ACMMRecommendKind = "duplicate"
	// ACMMRecommendOtherToolUnused: an other_tool criterion (#21514) for a
	// tool this repository shows no sign of using.
	ACMMRecommendOtherToolUnused ACMMRecommendKind = "other_tool_unused"
	// ACMMRecommendNoBlocker: no check found a reason to skip.
	ACMMRecommendNoBlocker ACMMRecommendKind = "no_blocker"
)

// acmmRecommendFacts is what the checks read for one repository.
type acmmRecommendFacts struct {
	// FullRepo is owner/repo.
	FullRepo string
	// Paths holds every path the directory listings saw, files as
	// "dir/name" and directories also as "dir/name/".
	Paths map[string]bool
	// Tree holds the recursive tree's paths, or nil when it was not
	// fetched or came back truncated.
	Tree map[string]bool

	// NativeMergeQueue: auto_merge.native_merge_queue hands this
	// repository's PRs to GitHub's merge queue.
	NativeMergeQueue bool
	// RulesBranch is the default branch whose rules addACMMBranchRules
	// read; empty when they were not read or the read failed.
	RulesBranch string
	// RulesMergeQueue: a ruleset on RulesBranch requires GitHub's merge
	// queue.
	RulesMergeQueue bool
	// RulesRequiredChecks are the status checks rulesets on RulesBranch
	// require before a merge under the strict policy (the branch must be up
	// to date). Checks from non-strict rules are left out: they may have
	// passed against an older base.
	RulesRequiredChecks []string
	// MergeTrain: the hive's own merge train is on.
	MergeTrain bool
	// Reviewer: at least one enabled agent receives review kicks.
	Reviewer bool
	// StageLabels: the hive's stage label reconciler is on.
	StageLabels bool
	// Scanner: the scanner agent is active (see ActiveAgents).
	Scanner bool
	// ActiveAgents counts enabled, kick-driven base agents: paused,
	// on-demand and replica entries do not count.
	ActiveAgents int
	// KnowledgeNotIndexed: the hive does not index this repository's
	// docs/knowledge/ (#22276), so cross-session knowledge is not read here.
	KnowledgeNotIndexed bool
}

// acmmRecommendFactsFor collects the facts for one repository from the
// evaluation's directory cache and the config. It makes no API call.
func acmmRecommendFactsFor(cfg *config.Config, fullRepo string, dirCache map[string]map[string]bool) acmmRecommendFacts {
	f := acmmRecommendFacts{FullRepo: fullRepo, Paths: map[string]bool{}}
	for dir, entries := range dirCache {
		if dir == acmmTreeCacheKey {
			if len(entries) > 0 {
				f.Tree = entries
			}
			continue
		}
		for name, ok := range entries {
			if !ok {
				continue
			}
			if dir == "" {
				f.Paths[name] = true
			} else {
				f.Paths[dir+"/"+name] = true
			}
		}
	}
	if cfg == nil {
		return f
	}
	f.NativeMergeQueue = cfg.AutoMerge.NativeMergeQueue.EnabledFor(fullRepo)
	f.MergeTrain = cfg.AutoMerge.MergeTrain.IsEnabled()
	f.Reviewer = cfg.HasDispatchedReviewer()
	f.StageLabels = cfg.Governor.Labels.Stage.IsEnabled()
	active := cfg.KickedBaseAgents()
	f.ActiveAgents = len(active)
	_, f.Scanner = active["scanner"]
	f.KnowledgeNotIndexed = !acmmKnowledgeIndexed(cfg, fullRepo)
	return f
}

// acmmMergeQueueID is the criterion the branch rules can answer.
const acmmMergeQueueID = "acmm:merge-queue"

// acmmNeedsBranchRules reports whether reading the branch rules can change
// a verdict: the merge-queue criterion fails and the native queue does not
// already answer it. Every other repository costs no extra call.
func acmmNeedsBranchRules(results []CriterionResult, f acmmRecommendFacts) bool {
	if f.NativeMergeQueue {
		return false
	}
	for _, r := range results {
		if r.ID == acmmMergeQueueID && !r.Passed {
			return true
		}
	}
	return false
}

// addACMMBranchRules reads the rules GitHub enforces on the default branch
// (GET /repos/{o}/{r}/rules/branches/{b}, metadata read only) into f. It
// sees rulesets, including organisation ones, but not classic branch
// protection, whose endpoint needs administration:read. The default branch
// comes from the client's process-wide cache. On any error f is left as it
// was, so the verdict is the one the repo would get without this read.
func (s *Server) addACMMBranchRules(ctx context.Context, owner, repo string, f *acmmRecommendFacts) {
	if s.deps == nil || s.deps.GHClient == nil {
		return
	}
	ghClient := s.deps.GHClient.GoGitHub()
	if ghClient == nil {
		return
	}
	branch, err := s.deps.GHClient.DefaultBranch(ctx, owner, repo)
	if err != nil {
		return
	}
	rules, _, err := ghClient.Repositories.GetRulesForBranch(github.WithRESTCaller(ctx, "hive:acmm_rules"), owner, repo, branch, nil)
	if err != nil || rules == nil {
		return
	}
	f.RulesBranch = branch
	f.RulesMergeQueue = len(rules.MergeQueue) > 0
	for _, sc := range rules.RequiredStatusChecks {
		if sc == nil || !sc.Parameters.StrictRequiredStatusChecksPolicy {
			continue
		}
		for _, ck := range sc.Parameters.RequiredStatusChecks {
			if ck != nil && ck.Context != "" {
				f.RulesRequiredChecks = append(f.RulesRequiredChecks, ck.Context)
			}
		}
	}
}

// has reports whether a known path matches pattern. A trailing "/" marks a
// directory; a glob in the last segment matches against every known path.
func (f acmmRecommendFacts) has(pattern string) (string, bool) {
	clean := strings.TrimSuffix(pattern, "/")
	if strings.ContainsAny(clean, "*?[") {
		// The smallest match, so the reason is the same on every run.
		best := ""
		for _, set := range []map[string]bool{f.Paths, f.Tree} {
			for p := range set {
				p = strings.TrimSuffix(p, "/")
				if m, _ := pathpkg.Match(clean, p); m && (best == "" || p < best) {
					best = p
				}
			}
		}
		return best, best != ""
	}
	if f.Paths[clean] || f.Paths[clean+"/"] || f.Tree[clean] {
		return clean, true
	}
	return "", false
}

// acmmNestedSampleDirs hold test data and samples: a file there is not a
// project's own setup, so it must not stand in for a root one.
var acmmNestedSampleDirs = map[string]bool{
	"testdata": true, "fixtures": true, "__fixtures__": true, "examples": true,
}

// nested reports a path below the root whose trailing segments equal
// pattern, for example web/go.mod for go.mod, within the nested depth cap
// and outside vendored, test-data and example trees. Patterns under .github/ are skipped because
// GitHub reads those only at the root, and globs are skipped like the
// evaluation's own nested check.
func (f acmmRecommendFacts) nested(pattern string) (string, bool) {
	clean := strings.TrimSuffix(pattern, "/")
	if clean == "" || strings.HasPrefix(clean, ".github/") || strings.ContainsAny(clean, "*?[") {
		return "", false
	}
	best := ""
	for p := range f.Tree {
		if !strings.HasSuffix(p, "/"+clean) {
			continue
		}
		segs := strings.Split(p, "/")
		if len(segs) > acmmNestedMaxDepth {
			continue
		}
		excluded := false
		for _, s := range segs {
			if acmmNestedExcludedDirs[s] || acmmNestedSampleDirs[s] {
				excluded = true
				break
			}
		}
		if !excluded && (best == "" || p < best) {
			best = p
		}
	}
	return best, best != ""
}

// acmmToolSigns lists, for other_tool criteria tied to one tool family, the
// paths whose presence shows the repository uses that tool. Criteria not
// listed (CI, linters, editors, policy engines) are not judged by this check.
var (
	acmmClaudeSigns  = []string{".claude/", "CLAUDE.md", ".github/workflows/claude.yml", ".github/workflows/claude-code-review.yml"}
	acmmCopilotSigns = []string{".github/copilot-instructions.md", ".github/prompts/", ".github/agents/"}
	acmmCursorSigns  = []string{".cursorrules", ".cursor/"}

	acmmToolSignsByID = map[string]struct {
		tool  string
		signs []string
	}{
		"acmm:prompts-catalog":        {"Copilot, Cursor or Claude Code", acmmJoinSigns(acmmCopilotSigns, acmmCursorSigns, acmmClaudeSigns)},
		"acmm:correction-capture":     {"Claude Code", acmmClaudeSigns},
		"acmm:layered-safety":         {"Claude Code", acmmClaudeSigns},
		"acmm:mechanical-enforcement": {"Claude Code", acmmClaudeSigns},
		"acmm:session-summary":        {"Claude Code", acmmClaudeSigns},
		"acmm:structural-gates":       {"Claude Code", acmmClaudeSigns},
		"acmm:session-continuity":     {"Claude Code", acmmClaudeSigns},
		"acmm:github-actions-ai":      {"Claude Code", acmmClaudeSigns},
		"acmm:copilot-review-apply":   {"Copilot", acmmCopilotSigns},
	}
)

func acmmJoinSigns(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

// acmmRecommendFor decides one criterion for one repository. failing holds
// the IDs of every criterion this repository fails, for the duplicate check.
// A passed criterion gets no recommendation.
func acmmRecommendFor(c ACMMCriterion, passed bool, failing map[string]bool, f acmmRecommendFacts) (ACMMRecommendation, ACMMRecommendKind, string) {
	if passed {
		return "", "", ""
	}
	skip := func(kind ACMMRecommendKind, reason string) (ACMMRecommendation, ACMMRecommendKind, string) {
		return ACMMRecommendSkip, kind, reason
	}

	// Already there: a file the evaluation's own check missed (it reads
	// fixed directory listings, the tree sees everything), then per-project
	// copies in a monorepo.
	for _, p := range c.Patterns {
		if found, ok := f.has(p); ok {
			return skip(ACMMRecommendAlreadyThere, "already there: "+found+" exists; the evaluation's file check missed it")
		}
	}
	for _, p := range c.Patterns {
		if found, ok := f.nested(p); ok {
			return skip(ACMMRecommendAlreadyThere, "already there per project: "+found+" exists; a root copy would override the per-project setup")
		}
	}

	// Equivalents, hive features and conflicts, per criterion.
	switch c.ID {
	case acmmMergeQueueID:
		if f.NativeMergeQueue {
			return skip(ACMMRecommendEquivalentExists, "equivalent exists: the hive hands this repo's PRs to GitHub's native merge queue (auto_merge.native_merge_queue); a merge-queue file would interfere")
		}
		if f.RulesMergeQueue {
			return skip(ACMMRecommendEquivalentExists, "equivalent exists: a ruleset on "+f.RulesBranch+" requires GitHub's merge queue; a merge-queue file would interfere")
		}
		if n := len(f.RulesRequiredChecks); n > 0 {
			return skip(ACMMRecommendEquivalentExists, "equivalent exists: rulesets on "+f.RulesBranch+" require "+strconv.Itoa(n)+" status checks ("+strings.Join(f.RulesRequiredChecks, ", ")+") on an up-to-date branch before a merge, so nothing merges untested")
		}
		if found, ok := f.has("OWNERS"); ok {
			return skip(ACMMRecommendWouldConflict, "would conflict: "+found+" marks a Prow repo, where Tide merges from Prow's own config; an in-repo merge-queue or tide file would compete with it")
		}
		if f.MergeTrain {
			return skip(ACMMRecommendHiveProvides, "the hive provides it: its merge train orders approved PRs and merges them one at a time (auto_merge.merge_train)")
		}
	case acmmReviewApplyID:
		if f.Reviewer {
			return skip(ACMMRecommendHiveProvides, "the hive provides it: its reviewers request changes and its agents apply them on this repo's PRs")
		}
	case "acmm:auto-label":
		if f.StageLabels {
			return skip(ACMMRecommendHiveProvides, "the hive provides it: it labels this repo's issues and PRs (governor.labels.stage); a labeling workflow would compete with hive-owned labels")
		}
	case "acmm:ai-fix-workflow":
		if f.ActiveAgents > 0 {
			return skip(ACMMRecommendWouldConflict, "would conflict: the hive's agents work issues labelled ai-fix-requested on this repo; a workflow would be a second handler for a hive-owned label")
		}
	case acmmGitHubActionsAIID:
		if f.ActiveAgents > 0 {
			return skip(ACMMRecommendHiveProvides, "the hive provides it: its agents already work this repo's issues and PRs; an AI workflow in Actions would run a second agent loop and needs its own API key secret")
		}
	case "acmm:auto-issue-gen":
		if f.Scanner {
			return skip(ACMMRecommendHiveProvides, "the hive provides it: its scanner agent finds and files work on this repo")
		}
	case "acmm:multi-agent-orchestration":
		if f.ActiveAgents > 1 {
			return skip(ACMMRecommendHiveProvides, "the hive provides it: it orchestrates "+strconv.Itoa(f.ActiveAgents)+" active agents on this repo")
		}
	}

	// Duplicate: an earlier failing criterion that is itself recommended is
	// met by the same files.
	if other, shared, ok := acmmDuplicateOf(c, failing, f); ok {
		return skip(ACMMRecommendDuplicate, "duplicate: "+shared+" would also satisfy \""+other.Name+"\" (L"+strconv.Itoa(other.Level)+"); file that one instead")
	}

	use, _ := c.HiveUse()
	if c.ID == acmmCrossSessionKnowledgeID && f.KnowledgeNotIndexed {
		use = ACMMHiveUseInformational
	}
	if use == ACMMHiveUseOtherTool {
		if t, ok := acmmToolSignsByID[c.ID]; ok {
			used := false
			for _, s := range t.signs {
				if _, ok := f.has(s); ok {
					used = true
					break
				}
			}
			if !used {
				return skip(ACMMRecommendOtherToolUnused, "other tool not in use: this is for "+t.tool+", and the repo shows no sign of using it")
			}
		}
	}

	switch use {
	case ACMMHiveUseUsed:
		return ACMMRecommend, ACMMRecommendNoBlocker, "the hive reads this file"
	case ACMMHiveUseOtherTool:
		return ACMMRecommend, ACMMRecommendNoBlocker, "nothing in place covers it; another tool reads the file"
	default:
		return ACMMRecommend, ACMMRecommendNoBlocker, "nothing in place covers it; it is documentation for people"
	}
}

// acmmDuplicateOf finds the earliest failing criterion before c in the
// catalogue (lower level first) that shares one of c's patterns and is
// itself recommended, so "file that one instead" never points at a skip.
// The recursion ends because it only looks earlier in the catalogue.
func acmmDuplicateOf(c ACMMCriterion, failing map[string]bool, f acmmRecommendFacts) (ACMMCriterion, string, bool) {
	mine := make(map[string]bool, len(c.Patterns))
	for _, p := range c.Patterns {
		mine[p] = true
	}
	for _, o := range universalCriteria {
		if o.ID == c.ID {
			return ACMMCriterion{}, "", false
		}
		if !failing[o.ID] || o.Level > c.Level {
			continue
		}
		for _, p := range o.Patterns {
			if !mine[p] {
				continue
			}
			if rec, _, _ := acmmRecommendFor(o, false, failing, f); rec == ACMMRecommend {
				return o, p, true
			}
		}
	}
	return ACMMCriterion{}, "", false
}

// annotateACMMRecommendations stamps the recommendation on every failing
// row of one repository's results.
func annotateACMMRecommendations(results []CriterionResult, f acmmRecommendFacts) {
	failing := make(map[string]bool, len(results))
	for _, r := range results {
		if !r.Passed {
			failing[r.ID] = true
		}
	}
	byID := make(map[string]ACMMCriterion, len(universalCriteria))
	for _, c := range universalCriteria {
		byID[c.ID] = c
	}
	for i := range results {
		c, ok := byID[results[i].ID]
		if !ok {
			continue
		}
		results[i].Recommend, results[i].RecommendKind, results[i].RecommendReason = acmmRecommendFor(c, results[i].Passed, failing, f)
	}
}

// annotateACMMAggregateRecommendations stamps the fleet-wide rows from the
// per-repo ones. A failing aggregate row fails in every repo, so it is
// recommended when any repo recommends it and skipped only when every repo
// skips it. With several repos the reason names the repo it came from.
func annotateACMMAggregateRecommendations(agg []CriterionResult, repos []RepoEvaluation) {
	for i := range agg {
		if agg[i].Passed {
			continue
		}
		var chosen *CriterionResult
		var chosenRepo string
		for _, re := range repos {
			for j := range re.CriteriaResults {
				r := &re.CriteriaResults[j]
				if r.ID != agg[i].ID || r.Recommend == "" {
					continue
				}
				if chosen == nil || (chosen.Recommend == ACMMRecommendSkip && r.Recommend == ACMMRecommend) {
					chosen, chosenRepo = r, re.Repo
				}
			}
		}
		if chosen == nil {
			continue
		}
		agg[i].Recommend, agg[i].RecommendKind, agg[i].RecommendReason = chosen.Recommend, chosen.RecommendKind, chosen.RecommendReason
		if len(repos) > 1 {
			agg[i].RecommendReason = chosenRepo + ": " + chosen.RecommendReason
		}
	}
}
