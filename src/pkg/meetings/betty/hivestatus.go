package betty

import (
	"context"
	"regexp"
	"strconv"
	"strings"
)

// Hive status questions (hivecommons/hive#18590 finding 9). "Betty, how
// many open issues are there?" is about the hive itself: it is answered from
// the hive's live dashboard state, in-process, and never sent to the
// research agents, which only see the public web.

// HiveStatusSource is the Snippet.Source of the hive's live state.
const HiveStatusSource = "hive live status"

// maxHiveStatusRunes bounds the live status snippet; it is longer than an
// ordinary snippet because it carries every count at once.
const maxHiveStatusRunes = 2000

// maxHiveItemRunes bounds the snippet for one issue or PR looked up by
// number (a summary of its description, state, review, CI and what blocks
// it), so the spoken answer stays under about 12 seconds.
const maxHiveItemRunes = 900

// HiveStatusRetriever returns the hive's live state for a question about
// the hive's own work: open issues and PRs, actionable, held and blocked
// counts, agents, merges and what is in progress.
type HiveStatusRetriever struct {
	// Brief is the dashboard's status summary (dashboard.Server.HiveStatusBrief).
	Brief func(ctx context.Context) (string, error)
	// Item describes one open issue or PR by number
	// (dashboard.Server.HiveItemBrief); optional.
	Item func(ctx context.Context, number int) (string, bool)
	// Repos lists the repositories the hive manages with their open items
	// (dashboard.Server.HiveReposBrief); optional, answered beside the brief
	// for a question about the hive's repos.
	Repos func(ctx context.Context) (string, error)
	// Merge words the merge pipeline, which PRs are eligible and which are
	// held back (dashboard.Server.HiveMergeBrief); optional.
	Merge func(ctx context.Context) (string, error)
	// Issues lists the actionable open issues (dashboard.Server.
	// HiveIssuesBrief); optional, answered for a question that asks which
	// issues are open rather than how many.
	Issues func(ctx context.Context) (string, error)
}

// Name implements Retriever.
func (HiveStatusRetriever) Name() string { return "hive-status" }

// Retrieve implements Retriever.
func (h HiveStatusRetriever) Retrieve(ctx context.Context, query string, _ []string, _ int) []Snippet {
	if h.Brief == nil || !IsHiveStatusQuestion(query) {
		return nil
	}
	var out []Snippet
	if n := itemNumber(NormalizeDomain(query)); n > 0 && h.Item != nil {
		if text, ok := h.Item(ctx, n); ok {
			out = append(out, Snippet{Source: HiveStatusSource, Title: "Open item " + strconv.Itoa(n), Text: clip(text, maxHiveItemRunes)})
		} else {
			out = append(out, Snippet{Source: HiveStatusSource, Title: "Open item " + strconv.Itoa(n),
				Text: "No open issue or PR numbered " + strconv.Itoa(n) + " in the hive's repos right now (it may be closed or merged, or in a repo the hive does not track)."})
		}
	}
	if h.Repos != nil && IsHiveReposQuestion(query) {
		if text, err := h.Repos(ctx); err == nil && strings.TrimSpace(text) != "" {
			out = append(out, Snippet{Source: HiveStatusSource, Title: "The hive's repositories", Text: clip(text, maxHiveStatusRunes)})
		}
	}
	if h.Merge != nil && IsMergePipelineQuestion(query) {
		if text, err := h.Merge(ctx); err == nil && strings.TrimSpace(text) != "" {
			out = append(out, Snippet{Source: HiveStatusSource, Title: "The merge pipeline", Text: clip(text, maxHiveStatusRunes)})
		}
	}
	if h.Issues != nil && IsHiveIssuesListQuestion(query) {
		if text, err := h.Issues(ctx); err == nil && strings.TrimSpace(text) != "" {
			out = append(out, Snippet{Source: HiveStatusSource, Title: "Open issues", Text: clip(text, maxHiveStatusRunes)})
		}
	}
	text, err := h.Brief(ctx)
	if err == nil && strings.TrimSpace(text) != "" {
		out = append(out, Snippet{Source: HiveStatusSource, Title: "The hive right now", Text: clip(text, maxHiveStatusRunes)})
	}
	return out
}

// itemRef finds an issue or PR number in a question: "pull request 18689",
// "PR #18689", "issue 12", "#18689".
var itemRef = regexp.MustCompile(`(?i)(?:\bpull\s+requests?|\bprs?|\bissues?|\bnumber)\s*#?\s*(\d{1,7})\b|#(\d{1,7})\b`)

// itemNumber is the issue or PR number a question names, or 0.
func itemNumber(text string) int {
	m := itemRef.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	for _, g := range m[1:] {
		if n, err := strconv.Atoi(g); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// sttDomainFixes are speech-to-text mishearings of the hive's vocabulary
// seen in live tests ("full requests", "pool request"), normalised before a
// line is matched or answered.
var sttDomainFixes = []struct {
	re  *regexp.Regexp
	out string
}{
	{regexp.MustCompile(`(?i)\b(?:full|pool|poll|bull|pull)[\s-]+requests\b`), "pull requests"},
	{regexp.MustCompile(`(?i)\b(?:full|pool|poll|bull)[\s-]+request\b`), "pull request"},
	{regexp.MustCompile(`(?i)\b(?:bored|bord|board)\s+press(?:ure|er|ures)\b`), "board pressure"},
	// STT writes "pull request 18,689": an item number has no separators.
	{regexp.MustCompile(`(?i)(\b(?:pull\s+requests?|prs?|issues?|number)\s*#?\s*)(\d{1,3}),(\d{3})\b`), "${1}${2}${3}"},
}

// NormalizeDomain fixes known mishearings of the hive's vocabulary.
func NormalizeDomain(text string) string {
	for _, f := range sttDomainFixes {
		text = f.re.ReplaceAllString(text, f.out)
	}
	return text
}

// hiveStateWords name what the hive's live state counts. hiveStrongWords
// are unambiguous on their own; the rest need the hive (or "the repo")
// named in the question.
var (
	hiveStrongWords = []string{
		"open issues", "open prs", "open pull requests", "actionable", "recent merges", "recently merged",
		"board pressure", "bp", "pull request", "pull requests", "prs", "how many issues", "total issues",
		"which agents", "agents running", "agents are running", "agents working", "agents are working",
		"merge pipeline", "merge queue", "ready to merge", "eligible to merge", "merge eligibility",
		"can be merged", "can we merge", "can you merge", "what can merge", "issues are open", "issues open",
	}
	hiveStateWords = []string{
		"issue", "issues", "pr", "prs", "pull request", "pull requests", "agent", "agents", "merge", "merges",
		"merged", "status", "held", "on hold", "blocked", "in progress", "backlog", "working on", "queue",
		"doing", "busy", "happening", "going on", "right now", "pressure", "board", "coverage", "health",
		"stale", "metrics", "numbers", "dashboard", "repos", "repositories", "manage", "manages", "managed",
	}
	hiveNames = []string{"hive", "the repo", "this repo", "our repo"}
)

// hiveBuildWords name a build or its checks; hiveBranchWords name the
// default branch. A build question needs one of each, so "what's the
// latest build of Chrome" is not one. A hive name can stand in for the
// branch only with one of hiveBuildStateWords, since "build" is also a verb
// ("how the hive should build images").
var (
	hiveBuildWords = []string{
		"build", "builds", "ci", "checks", "build status", "ci status", "tests passing", "tests failing",
	}
	hiveBranchWords = []string{
		"on main", "of main", "for main", "in main", "main branch", "main green", "main red",
		"main broken", "main is green", "main is red", "main is broken", "default branch",
		"on master", "of master", "master branch", "on trunk", "on v5", "of v5",
	}
	hiveBuildStateWords = []string{
		"status", "latest", "last", "current", "green", "red", "broken",
		"passing", "passed", "failing", "failed",
	}
)

// hiveRepoWords name the repositories; hiveManageWords ask which ones the
// hive works. A repos question needs one of each (or a hive name beside a
// repo word), so "how does a Git repository work" is not one.
var (
	hiveRepoWords   = []string{"repo", "repos", "repository", "repositories"}
	hiveManageWords = []string{
		"manage", "manages", "managed", "managing", "watch", "watches", "watching",
		"track", "tracks", "tracking", "work on", "works on", "working on", "cover", "covers", "covering",
	}
	// hiveMergePipelineWords ask about the merge pipeline; they are strong
	// words too, so such a question is always the hive's own state.
	hiveMergePipelineWords = []string{
		"merge pipeline", "merge queue", "ready to merge", "eligible to merge", "merge eligibility",
		"can be merged", "can we merge", "can you merge", "what can merge",
	}
)

// IsHiveReposQuestion reports whether text asks which repositories the
// hive manages.
func IsHiveReposQuestion(text string) bool {
	plain := plainText(NormalizeDomain(text))
	if !hasPhrase(plain, hiveRepoWords) {
		return false
	}
	return hasPhrase(plain, hiveManageWords) || hasPhrase(plain, hiveNames)
}

// IsMergePipelineQuestion reports whether text asks about the merge
// pipeline: what is eligible to merge or what is holding PRs back.
func IsMergePipelineQuestion(text string) bool {
	return hasPhrase(plainText(NormalizeDomain(text)), hiveMergePipelineWords)
}

// hiveIssueListVerbs ask for the issues themselves; hiveIssueListScope
// says the question is about the open backlog. A list question needs an
// issue word, one of each, so "what issues do you see with the design" is
// not one.
var (
	hiveIssueListVerbs = []string{"what", "which", "list", "show", "name", "give me"}
	hiveIssueListScope = []string{
		"open", "opened", "actionable", "backlog", "working on", "right now", "queue", "there",
	}
)

// IsHiveIssuesListQuestion reports whether text asks which issues are open
// (the list), not how many (the count the brief carries).
func IsHiveIssuesListQuestion(text string) bool {
	plain := plainText(NormalizeDomain(text))
	if !hasPhrase(plain, []string{"issue", "issues"}) {
		return false
	}
	return hasPhrase(plain, hiveIssueListVerbs) && hasPhrase(plain, hiveIssueListScope)
}

// attentionPhrases ask what is waiting on the speaker; attentionSubjects
// say it is about work items. Both are needed, so "pay attention to the
// demo" and "any issues with the audio" are not hive questions.
var (
	attentionPhrases = []string{
		"need my attention", "needs my attention", "needing my attention", "need attention", "needs attention",
		"waiting on me", "waiting for me", "awaiting me", "awaiting my review", "need me", "needs me",
		"need my review", "needs my review", "need my decision", "needs my decision", "need a decision", "needs a decision",
		"needs a human", "need a human", "needs human", "for me to review", "for me to look at",
	}
	attentionSubjects = []string{
		"issue", "issues", "pr", "prs", "pull request", "pull requests", "item", "items", "anything", "something",
		"things", "work", "review", "reviews", "decision", "decisions",
	}
)

// IsHiveStatusQuestion reports whether text asks about the hive's own
// state.
func IsHiveStatusQuestion(text string) bool {
	if itemNumber(NormalizeDomain(text)) > 0 && itemRefWord.MatchString(text) {
		return true
	}
	t := " " + strings.Join(strings.FieldsFunc(strings.ToLower(NormalizeDomain(text)), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}), " ") + " "
	has := func(words []string) bool {
		for _, w := range words {
			if strings.Contains(t, " "+w+" ") {
				return true
			}
		}
		return false
	}
	if has(hiveStrongWords) {
		return true
	}
	// "what's the latest build on main?" (hivecommons/hive#21585): the
	// hive's own branch and CI, not the meeting's other topics.
	if has(hiveBuildWords) && (has(hiveBranchWords) || has(hiveNames) && has(hiveBuildStateWords)) {
		return true
	}
	// "are there any issues that need my attention": about the hive's own
	// work waiting on the asker, never a web search or a research kick.
	if has(attentionPhrases) && has(attentionSubjects) {
		return true
	}
	return has(hiveNames) && has(hiveStateWords)
}

// itemRefWord is an explicit issue or PR word (a bare "#12" alone is not
// enough to call a line a hive question).
var itemRefWord = regexp.MustCompile(`(?i)\b(?:pull\s+requests?|prs?|issues?)\b`)

// hasHiveStatus reports whether the snippets carry the live state.
func hasHiveStatus(snips []Snippet) bool {
	for _, s := range snips {
		if s.Source == HiveStatusSource {
			return true
		}
	}
	return false
}
