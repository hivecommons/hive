package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Panel 6 (#12366, #12517, RFC #12062): the work-balance panel needs issue
// opens and closes for EVERY author, not just the writes the hive mediated.
// The metrics collector asks GitHub for every issue updated in the last
// issueActivityLookback (opening and closing both bump updated_at) and folds
// the answer into a durable rollup under /data, so the panel reads a file,
// never GitHub, and an issue seen once stays known after it ages out of the
// lookback. Record-only.

// issueActivityPath is the durable rollup. Under /data (the PVC) so it
// survives restarts, next to the write counters. A var so tests can point
// the summary at a fixture.
var issueActivityPath = "/data/hive-metrics/issue-activity.json"

const (
	// issueActivityLookback is how far back each GitHub fetch reaches; the
	// first fetch therefore covers issues opened or closed this far back and
	// the rollup's Since is first fetch minus this.
	issueActivityLookback = 42 * 24 * time.Hour
	// issueActivityRefresh bounds GitHub calls: the collector ticks every
	// five minutes, the rollup is refreshed at most this often.
	issueActivityRefresh = time.Hour
	// issueActivityRetention prunes issues closed longer ago than this; open
	// issues are kept regardless of age.
	issueActivityRetention = 180 * 24 * time.Hour
)

// IssueActivityRollup is the on-disk schema of issueActivityPath.
type IssueActivityRollup struct {
	// Since is the earliest instant the rollup covers completely: every issue
	// opened or closed at or after it has been seen (first fetch minus the
	// lookback). Weeks before it fall back to the audit log.
	Since time.Time `json:"since"`
	// FetchedAt is the last successful fetch; Repos the repos it covered.
	FetchedAt time.Time `json:"fetched_at"`
	Repos     []string  `json:"repos,omitempty"`
	// Covered is, per lower-cased repository, from when to when the rollup
	// holds every issue (coverIssueActivity). Unlike Since it survives a page
	// cap or a gap in the fetches honestly. Missing until the first fetch
	// that records it.
	Covered map[string]IssueActivityCoverage `json:"covered,omitempty"`
	// JourneySince is from when on every issue's Merged and Stage are stamped;
	// before it they may be missing. Zero until the first stamp.
	JourneySince time.Time `json:"journey_since,omitzero"`
	// Fill is, per lower-cased repository, the listing page the background
	// fill reads next (fillIssueActivity), or issueActivityFilled. It is on
	// disk so that a restart goes on where the last process stopped.
	Fill map[string]int `json:"fill,omitempty"`
	// Facts is the version of what is read of each issue
	// (issueActivityFacts). An older one starts the fill again, so that issues
	// already on record get the new facts too.
	Facts int `json:"facts,omitempty"`
	// LinksSince is from when on every issue that was updated has its parent
	// on record. Issues left alone since before it may lack theirs.
	LinksSince time.Time `json:"links_since,omitzero"`
	// PeopleSince is from when on every issue's Workers and MergedBy are
	// stamped, like JourneySince.
	PeopleSince time.Time `json:"people_since,omitzero"`
	// Issues is keyed by ghpkg.IssueActivityKey.
	Issues map[string]ghpkg.IssueActivity `json:"issues"`
}

// IssueActivityCoverage is one repository's complete stretch: every issue
// opened or closed in [Since, At] is in the rollup.
type IssueActivityCoverage struct {
	Since time.Time `json:"since"`
	At    time.Time `json:"at"`
}

// coverIssueActivity extends each listed repository's coverage by a listing
// started at now. A listing that reaches back to the previous one continues
// it; one that does not leaves a gap, so coverage starts again at the listing.
// A repository no longer configured is dropped; one whose fetch failed keeps
// what it had.
func coverIssueActivity(prev map[string]IssueActivityCoverage, listings []ghpkg.IssueActivityListing, configured []string, now time.Time) map[string]IssueActivityCoverage {
	out := map[string]IssueActivityCoverage{}
	for _, repo := range configured {
		if c, ok := prev[strings.ToLower(repo)]; ok {
			out[strings.ToLower(repo)] = c
		}
	}
	for _, l := range listings {
		key := strings.ToLower(l.Repo)
		next := IssueActivityCoverage{Since: l.CompleteSince.UTC(), At: now.UTC()}
		if c, ok := out[key]; ok && !l.CompleteSince.After(c.At) && c.Since.Before(next.Since) {
			next.Since = c.Since
		}
		out[key] = next
	}
	return out
}

// loadIssueActivityRollup reads the rollup at path; a missing or unreadable
// file is an empty rollup, never an error (the panel degrades to audit-only).
func loadIssueActivityRollup(path string) IssueActivityRollup {
	r := IssueActivityRollup{Issues: map[string]ghpkg.IssueActivity{}}
	data, err := os.ReadFile(path)
	if err != nil {
		return r
	}
	var f IssueActivityRollup
	if json.Unmarshal(data, &f) != nil {
		return r
	}
	if f.Issues == nil {
		f.Issues = map[string]ghpkg.IssueActivity{}
	}
	f.coverOlderReads()
	return f
}

// coverOlderReads gives the reads of earlier versions, which did not note what
// they covered, their coverage (hivecommons/hive#28271). They read every hour
// too, each back over days, so together they hold every issue since the first
// of them. Only the last lookback is claimed: a repository added later was read
// that far back, and no further.
func (r *IssueActivityRollup) coverOlderReads() {
	if r.Since.IsZero() || r.FetchedAt.IsZero() {
		return
	}
	first := r.Since.Add(issueActivityLookback)
	reach := func(last time.Time) time.Time {
		if since := last.Add(-issueActivityLookback); since.After(first) {
			return since
		}
		return first
	}
	if len(r.Covered) == 0 {
		r.Covered = map[string]IssueActivityCoverage{}
		for _, repo := range r.Repos {
			r.Covered[strings.ToLower(repo)] = IssueActivityCoverage{Since: reach(r.FetchedAt).UTC(), At: r.FetchedAt.UTC()}
		}
		return
	}
	if r.JourneySince.IsZero() {
		return
	}
	// The first version that noted coverage began it at its own first read. The
	// first stamp was made in that read; it continued the older ones unless
	// coverage has started again since.
	noted := r.JourneySince.Add(ghpkg.IssuePRHistoryRetention())
	for key, c := range r.Covered {
		if since := reach(noted); c.Since.Before(noted) && since.Before(c.Since) {
			c.Since = since.UTC()
			r.Covered[key] = c
		}
	}
}

// mergeIssueActivity folds a fresh fetch into the rollup: newer records win
// per issue, Since is set on the first fetch and only ever moves earlier,
// and closed issues older than the retention are pruned.
func mergeIssueActivity(r IssueActivityRollup, fetched []ghpkg.IssueActivity, repos []string, now time.Time) IssueActivityRollup {
	if r.Issues == nil {
		r.Issues = map[string]ghpkg.IssueActivity{}
	}
	coverage := now.Add(-issueActivityLookback).UTC()
	if r.Since.IsZero() || coverage.Before(r.Since) {
		r.Since = coverage
	}
	for _, a := range fetched {
		key := ghpkg.IssueActivityKey(a.Repo, a.Number)
		// GitHub does not know the hive's own stamps: a re-read keeps them.
		if prev, ok := r.Issues[key]; ok {
			a.Merged, a.Stage, a.Workers, a.MergedBy = prev.Merged, prev.Stage, prev.Workers, prev.MergedBy
		}
		r.Issues[key] = a
	}
	cutoff := now.Add(-issueActivityRetention)
	for k, a := range r.Issues {
		if !a.ClosedAt.IsZero() && a.ClosedAt.Before(cutoff) {
			delete(r.Issues, k)
		}
	}
	r.FetchedAt = now.UTC()
	r.Repos = append([]string(nil), repos...)
	sort.Strings(r.Repos)
	return r
}

func saveIssueActivityRollup(path string, r IssueActivityRollup) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// issueActivityDue reports whether the rollup at path is old enough to
// refresh, or was last written by a version that did not know the fill: such a
// hive reads at once after its upgrade.
func issueActivityDue(path string, now time.Time) bool {
	r := loadIssueActivityRollup(path)
	return r.FetchedAt.IsZero() || len(r.Fill) == 0 || now.Sub(r.FetchedAt) >= issueActivityRefresh
}

// collectIssueActivity refreshes the durable issue rollup from GitHub for
// every counted repo, at most once per issueActivityRefresh. A failed or
// shed fetch keeps the previous rollup untouched: the panel would rather
// show last hour's truth than a hole.
func (mc *MetricsCollector) collectIssueActivity(ctx context.Context) {
	gh := mc.client()
	repos := mc.countRepos()
	if gh == nil || len(repos) == 0 {
		return
	}
	path := mc.issueActivityPath()
	now := time.Now()
	if !issueActivityDue(path, now) {
		mc.fillIssueActivity(ctx, gh.MoreIssueActivity, repos, now)
		return
	}
	since := now.Add(-issueActivityLookback)
	var fetched []ghpkg.IssueActivity
	var covered []string
	var listings []ghpkg.IssueActivityListing
	for i, repo := range repos {
		if i > 0 && !mc.pauseBetweenRepos(ctx) {
			break
		}
		got, err := gh.ListIssueActivity(ctx, repo, since)
		if err != nil {
			mc.logger.Warn("issue activity fetch skipped", "repo", repo, "error", err)
			continue
		}
		fetched = append(fetched, got.Issues...)
		listings = append(listings, got)
		covered = append(covered, repo)
	}
	if len(covered) == 0 {
		return
	}
	r := mergeIssueActivity(loadIssueActivityRollup(path), fetched, covered, now)
	before := r.Covered
	r.Covered = coverIssueActivity(before, listings, repos, now)
	if r.Facts < issueActivityFacts {
		r.Fill, r.Facts = nil, issueActivityFacts
	}
	if r.LinksSince.IsZero() {
		r.LinksSince = since.UTC()
	}
	r.Fill = planIssueActivityFill(r.Fill, before, listings, repos)
	mc.stampIssueJourneys(&r, now)
	if err := saveIssueActivityRollup(path, r); err != nil {
		mc.logger.Warn("issue activity rollup not saved", "path", path, "error", err)
		return
	}
	mc.logger.Info("issue activity rollup refreshed", "repos", len(covered), "fetched", len(fetched), "known", len(r.Issues))
}

// issueActivityFacts is raised when an issue's record gains a fact GitHub has to
// be asked for again. 1: the parent issue and the rfc label.
const issueActivityFacts = 1

// issueActivityFilled marks a repository whose listing was read to its end.
const issueActivityFilled = -1

// planIssueActivityFill notes, for each listing the page cap cut short, where
// the background fill goes on. A repository read to its end once needs no
// other fill: the hourly reads continue it. A gap in those starts it again.
func planIssueActivityFill(prev map[string]int, before map[string]IssueActivityCoverage, listings []ghpkg.IssueActivityListing, configured []string) map[string]int {
	out := map[string]int{}
	for _, repo := range configured {
		if page, ok := prev[strings.ToLower(repo)]; ok {
			out[strings.ToLower(repo)] = page
		}
	}
	for _, l := range listings {
		key := strings.ToLower(l.Repo)
		if l.NextPage == 0 {
			out[key] = issueActivityFilled
			continue
		}
		c, known := before[key]
		if gap := known && l.CompleteSince.After(c.At); out[key] == 0 || gap {
			out[key] = l.NextPage
		}
	}
	return out
}

// fillIssueActivity reads a few more pages of one repository whose listing the
// page cap cut short, between two hourly reads. It completes the records of an
// earlier version, which name no producer and no close reason, and the first
// days of a busy repository. Nothing waits for it: the chart draws what is on
// record. A failed read leaves the page for the next pass.
func (mc *MetricsCollector) fillIssueActivity(ctx context.Context, more func(context.Context, string, time.Time, int) (ghpkg.IssueActivityListing, error), repos []string, now time.Time) {
	path := mc.issueActivityPath()
	r := loadIssueActivityRollup(path)
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if r.Fill[key] <= 0 {
			continue
		}
		since := now.Add(-issueActivityLookback)
		got, err := more(ctx, repo, since, r.Fill[key])
		if err != nil {
			mc.logger.Warn("issue activity fill skipped", "repo", repo, "page", r.Fill[key], "error", err)
			return
		}
		fetchedAt, read := r.FetchedAt, r.Repos
		r = mergeIssueActivity(r, got.Issues, read, now)
		r.FetchedAt = fetchedAt // the hourly read keeps its own clock
		if r.Fill[key] = got.NextPage; got.NextPage == 0 {
			r.Fill[key] = issueActivityFilled
			if c, ok := r.Covered[key]; ok && since.Before(c.Since) {
				c.Since = since.UTC()
				r.Covered[key] = c
			}
		}
		mc.stampIssueJourneys(&r, now)
		if err := saveIssueActivityRollup(path, r); err != nil {
			mc.logger.Warn("issue activity rollup not saved", "path", path, "error", err)
			return
		}
		mc.logger.Info("issue activity fill", "repo", repo, "fetched", len(got.Issues), "next_page", r.Fill[key])
		return
	}
}

// issueStamp is what the hive's shorter-lived records say about one issue.
type issueStamp struct {
	merged            bool
	stage             string
	workers, mergedBy []string
}

type issueJourney func(a ghpkg.IssueActivity) issueStamp

// SetIssueJourneyProvider lets the collector stamp each issue with whether a
// merged pull request worked on it, how far it came and who did it, while the
// records that know are still there (hivecommons/hive#28087). fn is asked once per pass.
func (mc *MetricsCollector) SetIssueJourneyProvider(fn func() issueJourney) {
	if mc == nil {
		return
	}
	mc.scopeMu.Lock()
	defer mc.scopeMu.Unlock()
	mc.issueJourneyFn = fn
}

// stampIssueJourneys stamps every issue the short-lived records may still
// know. A stamp is only ever added to: a record that has since forgotten the
// issue takes nothing away.
func (mc *MetricsCollector) stampIssueJourneys(r *IssueActivityRollup, now time.Time) {
	mc.scopeMu.RLock()
	provider := mc.issueJourneyFn
	mc.scopeMu.RUnlock()
	if provider == nil {
		return
	}
	journey := provider()
	reach := now.Add(-ghpkg.IssuePRHistoryRetention())
	for key, a := range r.Issues {
		if !a.ClosedAt.IsZero() && a.ClosedAt.Before(reach) {
			continue
		}
		stamp := journey(a)
		a.Merged = a.Merged || stamp.merged
		a.Stage = workFlowFurther(a.Stage, stamp.stage)
		a.Workers = workFlowAddPeople(a.Workers, stamp.workers...)
		a.MergedBy = workFlowAddPeople(a.MergedBy, stamp.mergedBy...)
		r.Issues[key] = a
	}
	if r.JourneySince.IsZero() {
		r.JourneySince = reach.UTC()
	}
	if r.PeopleSince.IsZero() {
		r.PeopleSince = reach.UTC()
	}
}

func (mc *MetricsCollector) issueActivityPath() string {
	if mc != nil && mc.issueActivityCachePath != "" {
		return mc.issueActivityCachePath
	}
	return issueActivityPath
}
