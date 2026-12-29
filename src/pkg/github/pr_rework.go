package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/review"
)

const maxPRReviewPages = 3
const PRReworkCacheFile = "pr-rework-cache.json"

// prReworkCacheSchemaVersion is bumped whenever PRReworkStats gains a field a
// cached row cannot carry: 3 adds FirstPushCIPassed and MaintainerCommitsKnown
// (#22347); 4 adds FixCommitAuthors, HiveFixerCommits, HiveFixerCommitsKnown,
// and ReviewerPauseDelayed (#24046).
// FirstPassChecked needs no bump: a row without it is checked again by
// recheckStoredFirstPass.
const prReworkCacheSchemaVersion = 4

var (
	PRReworkCachePath = filepath.Join(ReviewLinksDir, PRReworkCacheFile)
	prReworkCacheMu   sync.Mutex
)

var (
	fixAttemptRE        = regexp.MustCompile(`(?i)\battempt\s+(\d+)\s*(?:/|of)\s*\d+`)
	fixAttemptTrailerRE = regexp.MustCompile(`(?im)^Hive-Fix-Attempt:\s*(\d+)\s*(?:/|of)\s*\d+\s*$`)
)

type prReviewEvent struct {
	State       string
	Author      string
	AuthorType  string
	CommitID    string
	Body        string
	SubmittedAt time.Time
}

type prCommentEvent struct {
	Author     string
	AuthorType string
	Body       string
	CreatedAt  time.Time
}

// enrichAttributedPRRework stamps each attributed PR's rework stats, from the
// rework cache or a fetch, and returns the cache as updated so the caller can
// reuse it without reading the file again.
func (c *Client) enrichAttributedPRRework(ctx context.Context, prs []PullRequest) map[string]PRReworkStats {
	if c == nil {
		return nil
	}
	cache := loadPRReworkCache()
	changed := false
	for i := range prs {
		if !prs[i].HiveAttributed {
			continue
		}
		key := ReviewLinkKey(prs[i].Repo, prs[i].Number)
		if cached, ok := cache[key]; ok {
			prs[i].Rework = cached
			continue
		}
		rework, err := c.fetchPRRework(ctx, prs[i])
		if err != nil {
			continue
		}
		prs[i].Rework = rework
		if !prs[i].MergedAt.IsZero() || !prs[i].ClosedAt.IsZero() || strings.EqualFold(prs[i].State, "closed") {
			cache[key] = rework
			changed = true
		}
	}
	if changed {
		storePRReworkCache(cache)
	}
	return cache
}

// MergedPRReworkCommits returns the number of commits pushed after the first
// review of a merged PR, from the same measurement (and cache) the dashboard
// uses. ok is false when the measurement could not be taken.
func (c *Client) MergedPRReworkCommits(ctx context.Context, repo string, number int, mergedAt time.Time) (int, bool) {
	if c == nil || repo == "" || number <= 0 {
		return 0, false
	}
	rework, err := c.cachedPRRework(ctx, repo, number, mergedAt)
	if err != nil {
		return 0, false
	}
	return rework.FollowUpCommits, true
}

// cachedPRRework returns the rework measurement for repo#number from the
// rework cache, computing it once with the existing rework fetch (and caching
// it) on a miss.
func (c *Client) cachedPRRework(ctx context.Context, repo string, number int, mergedAt time.Time) (PRReworkStats, error) {
	key := ReviewLinkKey(repo, number)
	cache := loadPRReworkCache()
	if cached, ok := cache[key]; ok {
		return cached, nil
	}
	rework, err := c.fetchPRRework(ctx, c.prReworkSubject(ctx, repo, number, mergedAt))
	if err != nil {
		return PRReworkStats{}, err
	}
	cache[key] = rework
	storePRReworkCache(cache)
	return rework, nil
}

// prReworkSubject returns the PR the rework measurement reads, with the
// author and creation time the quality columns need: without them the
// maintainer-edit count is unknown and the first-push head cannot be told
// apart (#22347). A failed read leaves them empty, as before.
func (c *Client) prReworkSubject(ctx context.Context, repo string, number int, mergedAt time.Time) PullRequest {
	pr := PullRequest{Repo: repo, Number: number, MergedAt: mergedAt}
	if c == nil || c.client == nil {
		return pr
	}
	owner, repoName := c.splitRepo(repo)
	got, _, err := c.client.PullRequests.Get(ctx, owner, repoName, number)
	if err != nil || got == nil {
		return pr
	}
	pr.Author = safeGetLogin(got.GetUser())
	pr.CreatedAt = got.GetCreatedAt().Time
	return pr
}

func (c *Client) fetchPRRework(ctx context.Context, pr PullRequest) (PRReworkStats, error) {
	reviews, err := c.listPRReviewEvents(ctx, pr.Repo, pr.Number)
	if err != nil {
		return PRReworkStats{}, err
	}
	commits, err := c.ListPRCommits(ctx, pr.Repo, pr.Number)
	if err != nil {
		return PRReworkStats{}, err
	}
	comments, err := c.listPRCommentEvents(ctx, pr.Repo, pr.Number)
	if err != nil {
		return PRReworkStats{}, err
	}
	stats := BuildPRReworkStatsWithComments(pr, reviews, comments, commits)
	if stats.FirstPass {
		// A failed read keeps the review-based answer; recheckStoredFirstPass
		// tries again later.
		if fixes, err := c.fixCommitsWhileReady(ctx, pr, commits); err == nil {
			stats.FirstPass, stats.FirstPassChecked = fixes == 0, true
		}
	}
	stats.FirstPushCIPassed = c.firstPushCIPassed(ctx, pr, commits)
	return stats, nil
}

func (c *Client) listPRReviewEvents(ctx context.Context, repo string, number int) ([]prReviewEvent, error) {
	owner, repoName := c.splitRepo(repo)
	opts := &gh.ListOptions{PerPage: 100}
	var out []prReviewEvent
	for page := 0; page < maxPRReviewPages; page++ {
		reviews, resp, err := c.client.PullRequests.ListReviews(ctx, owner, repoName, number, opts)
		if err != nil {
			return nil, fmt.Errorf("listing reviews for %s/%s#%d: %w", owner, repoName, number, err)
		}
		for _, r := range reviews {
			if r == nil {
				continue
			}
			user := r.GetUser()
			out = append(out, prReviewEvent{
				State:       strings.ToUpper(strings.TrimSpace(r.GetState())),
				Author:      safeGetLogin(user),
				AuthorType:  strings.TrimSpace(user.GetType()),
				CommitID:    strings.TrimSpace(r.GetCommitID()),
				Body:        strings.TrimSpace(r.GetBody()),
				SubmittedAt: r.GetSubmittedAt().Time,
			})
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}

func BuildPRReworkStats(pr PullRequest, reviews []prReviewEvent, commits []PRCommit) PRReworkStats {
	return BuildPRReworkStatsWithComments(pr, reviews, nil, commits)
}

func BuildPRReworkStatsWithComments(pr PullRequest, reviews []prReviewEvent, comments []prCommentEvent, commits []PRCommit) PRReworkStats {
	changeHeads := map[string]bool{}
	var firstReview time.Time
	humanChanges := 0
	for _, r := range reviews {
		if r.SubmittedAt.IsZero() {
			continue
		}
		if firstReview.IsZero() || r.SubmittedAt.Before(firstReview) {
			firstReview = r.SubmittedAt
		}
		if !reviewEventRequestsChanges(r) {
			continue
		}
		if isHumanReviewAuthor(r.Author, r.AuthorType) {
			humanChanges++
			continue
		}
		head := r.CommitID
		if head == "" {
			head = r.SubmittedAt.Format(time.RFC3339Nano)
		}
		changeHeads[head] = true
	}
	for _, c := range comments {
		if c.CreatedAt.IsZero() || !commentLooksLikeReviewSignal(c.Body) {
			continue
		}
		if firstReview.IsZero() || c.CreatedAt.Before(firstReview) {
			firstReview = c.CreatedAt
		}
		if commentRequestsChanges(c.Body) {
			if isHumanReviewAuthor(c.Author, c.AuthorType) {
				humanChanges++
				continue
			}
			changeHeads["comment:"+c.CreatedAt.Format(time.RFC3339Nano)] = true
		}
	}
	fixAttempts := 0
	followUpCommits := 0
	fixerModels := map[string]bool{}
	fixerBackends := map[string]bool{}
	fixCommitAuthors := map[string]bool{}
	hiveFixerCommits := 0
	prAuthor := strings.ToLower(strings.TrimSpace(pr.Author))
	for _, c := range commits {
		if c.ParentCount > 1 {
			continue
		}
		if !pr.MergedAt.IsZero() && !c.AuthoredAt.IsZero() && c.AuthoredAt.After(pr.MergedAt) {
			continue
		}
		afterReview := commitAfterFirstReview(firstReview, pr.MergedAt, c.AuthoredAt)
		if afterReview {
			followUpCommits++
		}
		attempt := commitFixAttempt(c.Message)
		if attempt > fixAttempts {
			fixAttempts = attempt
		}
		meta, hasTrailer := ParseAttributionTrailer(c.Message)
		login := strings.ToLower(strings.TrimSpace(c.Author))
		isBot := strings.HasSuffix(login, "[bot]")
		isHiveFixer := isHiveFixerCommit(pr, prAuthor, login, isBot, meta, hasTrailer, attempt, afterReview)
		if isHiveFixer {
			hiveFixerCommits++
			if afterReview || attempt > 0 || (login != "" && login != prAuthor) {
				fixCommitAuthors[FixCommitAuthorHiveFixer] = true
			}
			if hasTrailer {
				model := NormalizeAttributionModel(meta.Model)
				if model != "unknown" {
					fixerModels[model] = true
				}
				backend := NormalizeAttributionValue(meta.Backend)
				if backend != "unknown" {
					fixerBackends[backend] = true
				}
			}
			continue
		}
		if afterReview || attempt > 0 {
			switch {
			case login != "" && login != prAuthor && !isBot && !hasTrailer:
				fixCommitAuthors[FixCommitAuthorMaintainer] = true
			case login != "" && login == prAuthor && !isBot:
				fixCommitAuthors[FixCommitAuthorContributor] = true
			}
		}
	}
	if followUpCommits > fixAttempts {
		fixAttempts = followUpCommits
	}
	if dispatched := dispatchedFixAttemptsForPR(pr.Repo, pr.Number); dispatched > fixAttempts {
		fixAttempts = dispatched
	}
	for _, meta := range OpenPRAuthorLookup("").log.fixers(pr.Repo, pr.Number) {
		if model := NormalizeAttributionModel(meta.Model); model != prAuthorUnknownModel {
			fixerModels[model] = true
		}
		if backend := NormalizeAttributionValue(meta.Backend); backend != "" && backend != prAuthorUnknownModel {
			fixerBackends[backend] = true
		}
	}
	var models []string
	for model := range fixerModels {
		models = append(models, model)
	}
	sort.Strings(models)
	var backends []string
	for backend := range fixerBackends {
		backends = append(backends, backend)
	}
	sort.Strings(backends)
	var fixAuthors []string
	for authorClass := range fixCommitAuthors {
		fixAuthors = append(fixAuthors, authorClass)
	}
	sort.Strings(fixAuthors)
	stats := PRReworkStats{
		ReviewRounds:          len(changeHeads),
		FixAttempts:           fixAttempts,
		HumanChangeRequests:   humanChanges,
		FollowUpCommits:       followUpCommits,
		FirstReviewAt:         firstReview,
		FixerModels:           models,
		FixerBackends:         backends,
		FixCommitAuthors:      fixAuthors,
		HiveFixerCommits:      hiveFixerCommits,
		HiveFixerCommitsKnown: prAuthor != "" && len(commits) > 0,
	}
	if !pr.MergedAt.IsZero() && !pr.CreatedAt.IsZero() {
		stats.TimeToMergeMinutes = int(pr.MergedAt.Sub(pr.CreatedAt).Minutes())
	}
	stats.FirstPass = !pr.MergedAt.IsZero() && stats.ReviewRounds == 0 && stats.FixAttempts == 0 && stats.FollowUpCommits == 0 && stats.HiveFixerCommits == 0
	applyPRQualityStats(&stats, pr, commits)
	return stats
}

func isHiveFixerCommit(pr PullRequest, prAuthor, login string, isBot bool, meta InvocationMeta, hasTrailer bool, attempt int, afterReview bool) bool {
	if hasTrailer {
		otherAuthor := login != "" && prAuthor != "" && login != prAuthor
		agent := strings.TrimSpace(meta.Agent)
		prAgent := strings.TrimSpace(pr.HiveAgent)
		isContributorAgent := strings.EqualFold(agent, "contributor")
		isFixerAgent := strings.EqualFold(agent, "fixer")
		otherAgent := agent != "" && !isContributorAgent && (isFixerAgent || (prAgent != "" && !strings.EqualFold(agent, prAgent)))
		if otherAuthor || attempt > 0 || (afterReview && otherAgent) {
			return true
		}
	}
	return isBot && attempt > 0
}

func commitAfterFirstReview(firstReview, mergedAt, authoredAt time.Time) bool {
	if firstReview.IsZero() || authoredAt.IsZero() || !authoredAt.After(firstReview) {
		return false
	}
	if !mergedAt.IsZero() && authoredAt.After(mergedAt) {
		return false
	}
	return true
}

type prReworkCacheFile struct {
	SchemaVersion int                      `json:"schema_version"`
	GeneratedAt   time.Time                `json:"generated_at"`
	Items         map[string]PRReworkStats `json:"items"`
}

func loadPRReworkCache() map[string]PRReworkStats {
	prReworkCacheMu.Lock()
	defer prReworkCacheMu.Unlock()
	data, err := os.ReadFile(PRReworkCachePath)
	if err != nil {
		return map[string]PRReworkStats{}
	}
	var file prReworkCacheFile
	if err := json.Unmarshal(data, &file); err != nil || file.Items == nil {
		return map[string]PRReworkStats{}
	}
	if file.SchemaVersion != prReworkCacheSchemaVersion {
		return map[string]PRReworkStats{}
	}
	return file.Items
}

func storePRReworkCache(items map[string]PRReworkStats) {
	prReworkCacheMu.Lock()
	defer prReworkCacheMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(PRReworkCachePath), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(prReworkCacheFile{SchemaVersion: prReworkCacheSchemaVersion, GeneratedAt: time.Now().UTC(), Items: items}, "", "  ")
	if err != nil {
		return
	}
	tmp := PRReworkCachePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, PRReworkCachePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(tmp)
	}
}

func isHumanReviewAuthor(login, userType string) bool {
	if strings.EqualFold(userType, "Bot") {
		return false
	}
	return !strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

func commitFixAttempt(message string) int {
	m := fixAttemptTrailerRE.FindStringSubmatch(message)
	if len(m) != 2 {
		m = fixAttemptRE.FindStringSubmatch(message)
	}
	if len(m) != 2 {
		return 0
	}
	n := 0
	for _, r := range m[1] {
		n = n*10 + int(r-'0')
	}
	return n
}

func (c *Client) listPRCommentEvents(ctx context.Context, repo string, number int) ([]prCommentEvent, error) {
	owner, repoName := c.splitRepo(repo)
	comments, err := c.listIssueComments(ctx, owner, repoName, number)
	if err != nil {
		return nil, err
	}
	out := make([]prCommentEvent, 0, len(comments))
	for _, comment := range comments {
		if comment == nil {
			continue
		}
		user := comment.GetUser()
		out = append(out, prCommentEvent{
			Author:     safeGetLogin(user),
			AuthorType: strings.TrimSpace(user.GetType()),
			Body:       strings.TrimSpace(comment.GetBody()),
			CreatedAt:  comment.GetCreatedAt().Time,
		})
	}
	return out, nil
}

func reviewEventRequestsChanges(r prReviewEvent) bool {
	switch strings.ToUpper(strings.TrimSpace(r.State)) {
	case "CHANGES_REQUESTED":
		return true
	case "COMMENTED":
		return !isHumanReviewAuthor(r.Author, r.AuthorType) && commentRequestsChanges(r.Body)
	default:
		return false
	}
}

func commentLooksLikeReviewSignal(body string) bool {
	return commentRequestsChanges(body) || strings.Contains(strings.ToLower(body), "**reviewed**")
}

func commentRequestsChanges(body string) bool {
	lower := strings.ToLower(strings.TrimSpace(body))
	if lower == "" {
		return false
	}
	markers := []string{
		`"verdict":"changes_requested"`,
		`"verdict": "changes_requested"`,
		`"verdict":"requires_human"`,
		`"verdict": "requires_human"`,
		`"verdict":"reject"`,
		`"verdict": "reject"`,
		"verdict: changes_requested",
		"verdict: requires_human",
		"changes_requested",
		"request changes",
		"requested changes",
		"**human decision needed**",
		"blocking ci failure",
		"blocking failure",
		"severity: high",
		"severity: critical",
		`"severity":"high"`,
		`"severity": "high"`,
		`"severity":"critical"`,
		`"severity": "critical"`,
	}
	for _, marker := range markers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func dispatchedFixAttemptsForPR(repo string, number int) int {
	state, err := review.LoadDispatchState("")
	if err != nil {
		return 0
	}
	maxAttempt := 0
	for _, f := range state.FixAttempts {
		if strings.EqualFold(strings.TrimSpace(f.Repo), strings.TrimSpace(repo)) && f.Number == number && f.Attempts > maxAttempt {
			maxAttempt = f.Attempts
		}
	}
	return maxAttempt
}
