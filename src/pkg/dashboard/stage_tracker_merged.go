package dashboard

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
)

// The tracker's merged rows: which pull requests merged recently, by
// whom, and — since the post-merge follow (stage_tracker_postmerge.go,
// hivecommons/hive#28725) — what their bound workflows' post-merge runs
// say about them. Split verbatim from stage_tracker.go for its file-size
// ratchet.

// StageTrackerMerged is one recently merged pull request.
type StageTrackerMerged struct {
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	MergedAt time.Time `json:"merged_at"`
	// MergedBy is MergedByHive when the hive performed the merge, else the merger's login.
	// It powers the SPA's merge toast and is empty until known.
	MergedBy  string                 `json:"merged_by,omitempty"`
	PostMerge *StageTrackerPostMerge `json:"post_merge,omitempty"`
}

// StageTrackerClosed is one recently closed, unmerged pull request.
type StageTrackerClosed struct {
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	ClosedAt time.Time `json:"closed_at"`
}

// stageTrackerMergedWindow bounds RecentlyMerged (and RecentlyClosed). It is deliberately much
// longer than the cache TTL plus the SPA's 30 s poll: a tab that missed a
// few polls (throttled in the background) still sees the merge it was
// watching for, and the SPA dedupes per PR so a longer list never replays.
const stageTrackerMergedWindow = 30 * time.Minute

// stageTrackerMergedDayWindow bounds Merged24h.
const stageTrackerMergedDayWindow = 24 * time.Hour

var stageTrackerAuditNumberRe = regexp.MustCompile(`(?:^|[,\s])number=(\d+)`)

// stageTrackerRepoQualifier maps the short repo name a configured repo
// goes by in audit entries (the PR poller's terminal observations record
// `repo=hive`) to the owner/name Items carry (`hivecommons/hive`), so the
// SPA's merge detector can match the two. Names already qualified, and
// short names no configured repo accounts for, pass through unchanged.
func stageTrackerRepoQualifier(status *StatusPayload) func(string) string {
	full := map[string]string{}
	if status != nil {
		for _, repo := range status.Repos {
			name := overviewRepoName(repo)
			if short := name[strings.LastIndex(name, "/")+1:]; short != "" && short != name {
				if prev, dup := full[short]; dup && prev != name {
					full[short] = "" // ambiguous across owners: leave as is
					continue
				}
				full[short] = name
			}
		}
	}
	return func(repo string) string {
		if strings.Contains(repo, "/") {
			return repo
		}
		if q := full[repo]; q != "" {
			return q
		}
		return repo
	}
}

// stageTrackerRecentlyMerged lists the PRs merged within
// now-stageTrackerMergedWindow, by anyone: the pr_merged audit entries in
// the in-memory ring united with the merged ledger's entries over the same
// window, newest first, one entry per (repo, number) after qualify has
// mapped short repo names onto the owner/name Items use. The ring holds
// auditRingCap entries and is the only audit source consulted — a window
// this short never needs the on-disk log, and reading files on every
// tracker build would defeat its cache.
func (s *Server) stageTrackerRecentlyMerged(now time.Time, qualify func(string) string) []StageTrackerMerged {
	return s.stageTrackerMergedSince(now, stageTrackerMergedWindow, qualify)
}

// stageTrackerMergedSince is stageTrackerRecentlyMerged over any window.
func (s *Server) stageTrackerMergedSince(now time.Time, window time.Duration, qualify func(string) string) []StageTrackerMerged {
	if s == nil {
		return nil
	}
	if qualify == nil {
		qualify = func(repo string) string { return repo }
	}
	index := map[string]int{}
	var out []StageTrackerMerged
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	// An audit entry whose short repo name no configured repo accounts for
	// stays short, while the ledger qualified the same merge with the
	// configured org: match the two on the short name so one merge is
	// listed once.
	short := func(repo string) string { return strings.ToLower(repo[strings.LastIndex(repo, "/")+1:]) }
	shortIndex := map[string]int{}
	// Audit entries first: the hive's own merge writes one the instant the
	// merge call returns, so its merged_at is the sharpest.
	if s.audit != nil {
		for _, e := range s.audit.RecentWithPrefixSince(now.Add(-window), github.AuditActionPRMerged) {
			if e.Action != github.AuditActionPRMerged {
				continue
			}
			repo, ok := collect.AuditEntryRepo(e)
			if !ok {
				continue
			}
			repo = qualify(repo)
			attrs := parseAuditDetailAttrs(e.Detail)
			number := e.Target
			if number == 0 {
				if m := stageTrackerAuditNumberRe.FindStringSubmatch(e.Detail); m != nil {
					number, _ = strconv.Atoi(m[1])
				}
			}
			if number <= 0 {
				continue
			}
			k := key(repo, number)
			if i, dup := index[k]; dup {
				if out[i].MergedBy == "" {
					out[i].MergedBy = mergedByFromAudit(attrs)
				}
				continue
			}
			at, err := time.Parse(time.RFC3339, e.Timestamp)
			if err != nil {
				at = now
			}
			index[k] = len(out)
			if !strings.Contains(repo, "/") {
				shortIndex[key(short(repo), number)] = len(out)
			}
			out = append(out, StageTrackerMerged{Repo: repo, Number: number, MergedAt: at.UTC(), MergedBy: mergedByFromAudit(attrs)})
		}
	}
	// Then the ledger: a merge GitHub reported through a webhook, its
	// confirming read or the closed sweep, by whoever performed it, is a
	// terminal fact for the SPA the moment the row leaves — it must not
	// wait for the PR poller's settle scan to write an audit line.
	for _, e := range s.mergedLedger().Since(now.Add(-window), now) {
		repo := qualify(e.Repo)
		k := key(repo, e.Number)
		i, dup := index[k]
		if !dup {
			i, dup = shortIndex[key(short(repo), e.Number)]
		}
		if dup {
			if out[i].MergedBy == "" {
				out[i].MergedBy = e.MergedBy
			}
			continue
		}
		index[k] = len(out)
		out = append(out, StageTrackerMerged{Repo: repo, Number: e.Number, MergedAt: e.MergedAt.UTC(), MergedBy: e.MergedBy})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].MergedAt.Equal(out[j].MergedAt) {
			return out[i].MergedAt.After(out[j].MergedAt)
		}
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Number < out[j].Number
	})
	return out
}
