package dashboard

import (
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
)

// The merged ledger is the Activity Monitor's server-side record of every
// pull request the hive tracked that reached merged — whoever merged it
// (hivecommons/hive#15147, #15096). Before it, the toolbar's "Merged today" chip was
// accumulated in the tab from rows vanishing as merged and seeded from the
// in-memory audit ring on reload, so a refresh, a new tab or a roll of the
// pod reset it (the operator watched 4 become 0, and 33 become 4).
//
// Sources, all funnelled through recordMerged and deduplicated per PR:
//
//   - the audit log's pr_merged entries — the hive's own merges on every path
//     (RecordPRMergedAudit) and the PR poller's observations of human and
//     third-party-bot merges (the PRTerminalObservedHook in cmd/hive);
//   - webhook / closed-sweep snapshots of a PR GitHub reports merged
//     (applyWebhookItemSnapshots), which arrive minutes before the poller's
//     settle scan and carry the title and the merger's login.
//
// The file under /data survives a roll; entries are kept for
// mergedLedgerRetention (≥ 30 days) while the all-time total is a counter
// that only ever grows. On first boot with this feature the ledger seeds
// itself from the on-disk audit history and the durable PR throughput
// counters, so the chip does not start again from zero.

// mergedLedgerPath is where the ledger persists; tests point it elsewhere.
var mergedLedgerPath = "/data/merged-ledger.json"

// mergedLedgerNow is the clock for recording merges and for the stage
// tracker's "today" boundary; tests pin it so both share one instant.
var mergedLedgerNow = time.Now

const (
	// mergedLedgerRetention bounds how long an entry stays listed. The
	// 30-day window the API reports needs 30; 90 matches the audit log's
	// own MaxAge so the two never disagree about the recent past.
	mergedLedgerRetention = 90 * 24 * time.Hour
	// mergedLedgerMaxEntries caps the file on a very busy hive.
	mergedLedgerMaxEntries = 5000
	// mergedLedgerRecentMax is how many entries the API's recent list carries.
	mergedLedgerRecentMax = 20
	mergedLedgerVersion   = 1
	// mergedLedgerVelocityWindow is the rolling window the merge velocity
	// (StageTrackerMergedSummary.VelocityPerHour) is measured over: the
	// trailing 60 minutes. One hour keeps the number honest at low volume —
	// it is simply "merges in the last hour" — instead of smoothing a
	// quiet hive's single merge into a misleading all-time average. The
	// window is published with the value (VelocityWindowMinutes) so every
	// surface's tooltip names it rather than assuming.
	mergedLedgerVelocityWindow = 60 * time.Minute
	// mergedLedgerAverageHours is the window of the average shown beside the
	// velocity (StageTrackerMergedSummary.AveragePerHour).
	mergedLedgerAverageHours = 24
	// mergedLedgerProjectionHoursPerWeek is the number of hours in a week
	// used to project weekly merges from the hourly velocity.
	mergedLedgerProjectionHoursPerWeek = 168
	// mergedLedgerProjectionHoursPerYear is the number of hours in a year
	// used to project yearly merges from the hourly velocity.
	mergedLedgerProjectionHoursPerYear = 8760
	// mergedLedgerVelocitySeriesBuckets is the number of hourly buckets in
	// the velocity series: one merge count per hour over the trailing day.
	mergedLedgerVelocitySeriesBuckets = hourlySeriesBuckets
	// MergedByHive is the merged_by value for a merge the hive performed
	// itself (sweep, queue, relay or forge path). Any other value is the
	// merger's GitHub login; "" means not known.
	MergedByHive = github.PRMergeAttributionHive
)

// MergedLedgerEntry is one merged pull request.
type MergedLedgerEntry struct {
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	Title    string    `json:"title,omitempty"`
	URL      string    `json:"url,omitempty"`
	MergedAt time.Time `json:"merged_at"`
	// MergedBy is MergedByHive or the merger's login ("" unknown).
	MergedBy string `json:"merged_by,omitempty"`
	// Lane is the tracker lane the PR was on when it merged (issue, hive,
	// contributor), Issue the issue it was nested under; both best effort.
	Lane  string `json:"lane,omitempty"`
	Issue int    `json:"issue,omitempty"`
	// Author is the PR author's login and AuthorKind what kind of author
	// that is (MergedAuthorAgent, MergedAuthorBot, MergedAuthorHuman),
	// recorded at merge time from what the merge path already had: the
	// tracker's last row for the PR, else the webhook / sweep snapshot.
	// "" on both means unknown, as on every entry recorded before these
	// fields existed.
	Author     string `json:"author,omitempty"`
	AuthorKind string `json:"author_kind,omitempty"`
	// ApprovedBy lists the people whose approval the hive recorded on the
	// merged head: the trusted merger whose Approve settled a human gate
	// (the tracker row's human_approver) and the operator whose Approve
	// admitted the head (admitted_by). Other Approve reviews are not
	// recorded: no merge path reads the PR's reviews. ApprovalsKnown is
	// true when the tracker row was read at merge time, so an empty
	// ApprovedBy means "no human approval recorded" rather than unknown.
	ApprovedBy     []string `json:"approved_by,omitempty"`
	ApprovalsKnown bool     `json:"approvals_known,omitempty"`
	// Labels are the PR's labels and LinkedIssues the issues in its repo it
	// is linked to (closing or referenced), both as the tracker last saw
	// them; Folders are the top folders it changed, read once through the
	// forge's optional ChangedPathsReader after the merge is recorded.
	// Hive News groups merged work by them (hivecommons/hive#28897). Each
	// is empty when not known, as on every entry recorded before they
	// existed; an entry is never refused for lacking them.
	Labels       []string `json:"labels,omitempty"`
	LinkedIssues []int    `json:"linked_issues,omitempty"`
	Folders      []string `json:"folders,omitempty"`
}

// Author kinds on MergedLedgerEntry.AuthorKind.
const (
	// MergedAuthorAgent is a PR an AI agent wrote: the hive's own agents
	// (App-authored or hive-attributed) or a contributor relay's agent.
	MergedAuthorAgent = "agent"
	// MergedAuthorBot is a PR another bot opened (Renovate, Dependabot, …).
	MergedAuthorBot = "bot"
	// MergedAuthorHuman is a PR a person opened.
	MergedAuthorHuman = "human"
)

// mergedAuthorKind classifies a PR author. trackerKind is the tracker
// row's author_kind (hive / clanker / human, "" unknown); appAuthored and
// hiveAttributed are the snapshot's flags. "" when nothing says.
func mergedAuthorKind(author, trackerKind string, appAuthored, hiveAttributed bool) string {
	switch strings.ToLower(strings.TrimSpace(trackerKind)) {
	case "hive", "clanker":
		return MergedAuthorAgent
	}
	if appAuthored || hiveAttributed {
		return MergedAuthorAgent
	}
	login := strings.ToLower(strings.TrimSpace(author))
	if login == "" {
		return ""
	}
	if strings.HasSuffix(login, "[bot]") || strings.HasPrefix(login, "app/") {
		return MergedAuthorBot
	}
	return MergedAuthorHuman
}

func (e MergedLedgerEntry) key() string { return mergedLedgerKey(e.Repo, e.Number) }

func mergedLedgerKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// StageTrackerMergedSummary is the `merged` block of /api/stage-tracker.
type StageTrackerMergedSummary struct {
	// Today counts merges since midnight in TZ; Total7d / Total30d the
	// rolling windows; AllTime the counter that survives everything.
	Today    int `json:"today"`
	Total7d  int `json:"total_7d"`
	Total30d int `json:"total_30d"`
	AllTime  int `json:"all_time"`
	// Recent lists the newest mergedLedgerRecentMax entries, newest first.
	Recent []MergedLedgerEntry `json:"recent"`
	// VelocityPerHour is the merge rate over the trailing
	// VelocityWindowMinutes (mergedLedgerVelocityWindow): merges whose
	// MergedAt falls inside the window, divided by the window in hours.
	// With the one-hour window it is the count of merges in the last 60
	// minutes, so a quiet hive reads an honest 0 rather than an all-time
	// average. A nil pointer means the payload predates the field (an older
	// hive); a genuine 0.0 is emitted as 0 so the chip prints "0.0/hr".
	// The pointer + omitempty lets every surface distinguish absence from zero.
	VelocityPerHour *float64 `json:"velocity_per_hour,omitempty"`
	// VelocityWindowMinutes is the width of that rolling window (60), so
	// a reader's tooltip can say "trailing 60 min" without hard-coding it.
	VelocityWindowMinutes int `json:"velocity_window_minutes,omitempty"`
	// AveragePerHour is the average merges per hour over the trailing
	// AverageHours, from the same entries as VelocityPerHour. Nil when no
	// merge has ever been recorded, or on an older hive.
	AveragePerHour *float64 `json:"average_per_hour,omitempty"`
	// AverageHours is 24, or fewer while the ledger does not reach back that
	// far: the whole hours it covers. Nothing is extrapolated.
	AverageHours int `json:"average_hours,omitempty"`
	// MergedPerWeek is the projected merges per week, derived from
	// VelocityPerHour * 168. Nil when velocity is absent (older hive);
	// 0.0 when velocity is a genuine zero. Omitted when nil.
	MergedPerWeek *float64 `json:"merged_per_week,omitempty"`
	// MergedPerYear is the projected merges per year, derived from
	// VelocityPerHour * 8760. Nil when velocity is absent; 0.0 when zero.
	MergedPerYear *float64 `json:"merged_per_year,omitempty"`
	// VelocitySeries is an hourly merges-per-hour series over the trailing
	// 24 hours (24 buckets, newest last), built from the ledger entries.
	// A live ledger always publishes it (all zeros for a quiet day, so the
	// chip's sparkline is empty-but-present next to a measured 0.0/hr);
	// nil only for an older hive's payload, which never carries the field.
	// Omitted when nil.
	VelocitySeries []float64 `json:"velocity_series,omitempty"`
	// TZ names the zone "today" is computed in; DayStart is that midnight.
	TZ       string    `json:"tz"`
	DayStart time.Time `json:"day_start"`
}

// mergedLedgerAverageWindow is how many hours the average covers: 24, or, when
// the oldest listed merge is younger than that, the hours since it, rounded up
// so the window always holds that merge. 0 when nothing was ever merged. A
// ledger whose entries have all aged out is old, not new: it covers 24 hours.
func mergedLedgerAverageWindow(entries []MergedLedgerEntry, allTime int, now time.Time) int {
	if len(entries) == 0 {
		if allTime > 0 {
			return mergedLedgerAverageHours
		}
		return 0
	}
	oldest := entries[0].MergedAt
	for i := range entries {
		if entries[i].MergedAt.Before(oldest) {
			oldest = entries[i].MergedAt
		}
	}
	covered := int(math.Ceil(now.Sub(oldest).Hours()))
	return min(max(covered, 1), mergedLedgerAverageHours)
}

// mergedLedgerVelocity is the single velocity definition every projection
// uses: entries merged within the trailing window ending at now, divided by
// that window in hours. The window is closed at both ends — a merge exactly
// window old is counted, one a minute older is not — and the same one-minute
// future skew Summary tolerates is ignored.
// Entries outside the window (much of the retention history) are skipped,
// so the answer never depends on how long the ledger has been running.
func mergedLedgerVelocity(entries []MergedLedgerEntry, now time.Time, window time.Duration) float64 {
	if window <= 0 {
		return 0
	}
	since := now.Add(-window)
	latest := now.Add(time.Minute)
	merges := 0
	for i := range entries {
		at := entries[i].MergedAt
		if at.Before(since) || at.After(latest) {
			continue
		}
		merges++
	}
	return float64(merges) / window.Hours()
}

// mergedLedgerProjections computes the weekly and yearly merge projections
// from the given hourly velocity. It returns (week, year) as floats, or
// (nil, nil) when velocity is nil (absence), and (0.0, 0.0) when velocity
// is a genuine zero. The projections are simple extrapolations:
// week = velocity * hoursPerWeek, year = velocity * hoursPerYear.
func mergedLedgerProjections(velocity *float64) (*float64, *float64) {
	if velocity == nil {
		return nil, nil
	}
	v := *velocity
	week := v * mergedLedgerProjectionHoursPerWeek
	year := v * mergedLedgerProjectionHoursPerYear
	return &week, &year
}

// mergedLedgerVelocitySeries builds an hourly merge-count series over the
// trailing 24 hours from the ledger entries. Each bucket is the number of
// merges in that hour, so the series represents merges-per-hour for each of
// the last 24 hours (newest last). If the ledger is nil or has no entries in
// the window, it returns nil (absence) rather than a synthesized series.
func mergedLedgerVelocitySeries(entries []MergedLedgerEntry, now time.Time) []float64 {
	buckets, found := hourlyEventSeries(len(entries), func(i int) time.Time { return entries[i].MergedAt }, now)
	if !found {
		return nil
	}
	return buckets
}

type mergedLedgerFile struct {
	Version int                 `json:"version"`
	AllTime int                 `json:"all_time"`
	Entries []MergedLedgerEntry `json:"entries"`
}

// MergedLedger is the persistent record; the zero value is unusable, use
// newMergedLedger.
type MergedLedger struct {
	mu      sync.Mutex
	path    string
	allTime int
	entries []MergedLedgerEntry // oldest first
	index   map[string]int
	// fromDisk is true when the constructor found a file: the ledger has
	// history and must not be seeded again.
	fromDisk bool
	// backfill is true from Seed until the first closed sweep has looked
	// back over GitHub's merge history for this hive (Backfilled clears
	// it): a first boot has only what the audit log remembered.
	backfill bool
	// onNew is called (without the lock) after a PR is recorded for the
	// first time; the server uses it to drop the tracker cache.
	onNew func(MergedLedgerEntry)
}

// newMergedLedger loads the ledger at path ("" keeps it in memory only).
func newMergedLedger(path string) *MergedLedger {
	l := &MergedLedger{path: path, index: map[string]int{}}
	if path == "" {
		return l
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return l
	}
	var f mergedLedgerFile
	if json.Unmarshal(data, &f) != nil {
		return l
	}
	l.fromDisk = true
	l.allTime = f.AllTime
	for _, e := range f.Entries {
		if e.Repo == "" || e.Number <= 0 {
			continue
		}
		l.upsertLocked(e)
	}
	l.sortLocked()
	return l
}

// Seeded reports whether the ledger already has history (a file was found
// or Seed ran), so a boot seeds at most once.
func (l *MergedLedger) Seeded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fromDisk
}

// Seed folds existing merge history in on first boot: the entries are
// recorded (deduplicated) and the all-time total becomes at least floor —
// the durable PR throughput counter, which may remember merges whose audit
// lines have rotated away. It persists and marks the ledger seeded.
func (l *MergedLedger) Seed(entries []MergedLedgerEntry, floor int, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range entries {
		if e.Repo == "" || e.Number <= 0 {
			continue
		}
		if _, dup := l.index[e.key()]; !dup {
			l.allTime++
		}
		l.upsertLocked(e)
	}
	if l.allTime < floor {
		l.allTime = floor
	}
	l.fromDisk = true
	l.backfill = true
	l.sortLocked()
	l.pruneLocked(now)
	l.persistLocked()
}

// NeedsBackfill reports whether this boot seeded the ledger from the
// audit log alone, so the next closed sweep should look back over
// GitHub's merge history (mergedLedgerBackfillLookback) instead of one
// day. Backfilled clears it once a sweep has read every repo.
func (l *MergedLedger) NeedsBackfill() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.backfill
}

// Backfilled records that a sweep has read GitHub's merge history.
func (l *MergedLedger) Backfilled() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.backfill = false
}

// Record adds a merged PR, or fills in what an earlier record of the same
// PR did not know (title, merger, lane, issue). It reports whether the PR
// was new to the ledger; only a new PR bumps the all-time total.
func (l *MergedLedger) Record(e MergedLedgerEntry, now time.Time) bool {
	if l == nil || e.Repo == "" || e.Number <= 0 {
		return false
	}
	if e.MergedAt.IsZero() {
		e.MergedAt = now
	}
	l.mu.Lock()
	_, dup := l.index[e.key()]
	if !dup {
		l.allTime++
	}
	l.upsertLocked(e)
	l.sortLocked()
	l.pruneLocked(now)
	l.persistLocked()
	onNew := l.onNew
	l.mu.Unlock()
	if !dup && onNew != nil {
		onNew(e)
	}
	return !dup
}

// upsertLocked inserts e or merges it into the existing entry for the same
// PR: blank fields are filled, a known field is never overwritten, except
// that the earliest merge time wins (a snapshot's updated_at can trail the
// real merge).
func (l *MergedLedger) upsertLocked(e MergedLedgerEntry) {
	e.Repo = strings.TrimSpace(e.Repo)
	e.MergedAt = e.MergedAt.UTC()
	i, ok := l.index[e.key()]
	if !ok {
		l.index[e.key()] = len(l.entries)
		l.entries = append(l.entries, e)
		return
	}
	cur := &l.entries[i]
	if cur.Title == "" {
		cur.Title = e.Title
	}
	if cur.URL == "" {
		cur.URL = e.URL
	}
	if cur.MergedBy == "" {
		cur.MergedBy = e.MergedBy
	}
	if cur.Lane == "" {
		cur.Lane = e.Lane
	}
	if cur.Issue == 0 {
		cur.Issue = e.Issue
	}
	if cur.Author == "" {
		cur.Author = e.Author
	}
	if cur.AuthorKind == "" {
		cur.AuthorKind = e.AuthorKind
	}
	if len(cur.Labels) == 0 {
		cur.Labels = append([]string(nil), e.Labels...)
	}
	if len(cur.LinkedIssues) == 0 {
		cur.LinkedIssues = append([]int(nil), e.LinkedIssues...)
	}
	if len(cur.Folders) == 0 {
		cur.Folders = append([]string(nil), e.Folders...)
	}
	if !cur.ApprovalsKnown && e.ApprovalsKnown {
		cur.ApprovedBy = append([]string(nil), e.ApprovedBy...)
		cur.ApprovalsKnown = true
	}
	if !e.MergedAt.IsZero() && (cur.MergedAt.IsZero() || e.MergedAt.Before(cur.MergedAt)) {
		cur.MergedAt = e.MergedAt
	}
}

func (l *MergedLedger) sortLocked() {
	sort.SliceStable(l.entries, func(i, j int) bool { return l.entries[i].MergedAt.Before(l.entries[j].MergedAt) })
	for i := range l.entries {
		l.index[l.entries[i].key()] = i
	}
}

// pruneLocked drops entries past retention and the oldest beyond the cap;
// the all-time total is untouched. Entries must be sorted.
func (l *MergedLedger) pruneLocked(now time.Time) {
	cutoff := now.Add(-mergedLedgerRetention)
	drop := 0
	for drop < len(l.entries) && l.entries[drop].MergedAt.Before(cutoff) {
		drop++
	}
	if over := len(l.entries) - drop - mergedLedgerMaxEntries; over > 0 {
		drop += over
	}
	if drop == 0 {
		return
	}
	for _, e := range l.entries[:drop] {
		delete(l.index, e.key())
	}
	l.entries = append([]MergedLedgerEntry(nil), l.entries[drop:]...)
	for i := range l.entries {
		l.index[l.entries[i].key()] = i
	}
}

// persistLocked writes the file atomically (temp + rename), as the PR
// throughput counters do, so a crash cannot leave a torn file.
func (l *MergedLedger) persistLocked() {
	if l.path == "" {
		return
	}
	data, err := json.Marshal(mergedLedgerFile{Version: mergedLedgerVersion, AllTime: l.allTime, Entries: l.entries})
	if err != nil {
		return
	}
	if err := writeFileAtomicUnique(l.path, data); err != nil {
		slog.Error("merged ledger write failed", "error", err)
	}
}

// writeFileAtomicUnique writes data to a uniquely named temp file beside
// path and renames it into place. A fixed ".tmp" name let two writers (two
// ledgers on one path, or a restart overlapping a roll) rename each other's
// file away, failing with ENOENT (hivecommons/hive#16629).
func writeFileAtomicUnique(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o644)
}

// Summary computes the API block at now in loc (nil → UTC). "Today" rolls
// at midnight in loc; the 7- and 30-day totals are rolling windows.
func (l *MergedLedger) Summary(now time.Time, loc *time.Location) StageTrackerMergedSummary {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	tz := loc.String()
	if tz == "Local" {
		tz = local.Format("MST")
	}
	out := StageTrackerMergedSummary{
		Recent:                []MergedLedgerEntry{},
		TZ:                    tz,
		DayStart:              dayStart,
		VelocityWindowMinutes: int(mergedLedgerVelocityWindow / time.Minute),
	}
	if l == nil {
		return out
	}
	since7 := now.Add(-7 * 24 * time.Hour)
	since30 := now.Add(-30 * 24 * time.Hour)
	l.mu.Lock()
	defer l.mu.Unlock()
	out.AllTime = l.allTime
	vel := mergedLedgerVelocity(l.entries, now, mergedLedgerVelocityWindow)
	out.VelocityPerHour = &vel
	if hours := mergedLedgerAverageWindow(l.entries, l.allTime, now); hours > 0 {
		avg := mergedLedgerVelocity(l.entries, now, time.Duration(hours)*time.Hour)
		out.AveragePerHour, out.AverageHours = &avg, hours
	}
	// Projections from the same velocity helper — nil when velocity is absent
	// (but here velocity is always a float64, so we always have projections;
	// the nil case is handled by the widget when the field is omitted).
	week, year := mergedLedgerProjections(out.VelocityPerHour)
	out.MergedPerWeek = week
	out.MergedPerYear = year
	// Velocity series: hourly buckets over trailing 24h from the ledger.
	// The ledger is live and its velocity is published above, so a window
	// with no merges is a measured zero: the series is present and empty,
	// not absent. Nil (absence) is reserved for an older hive's payload,
	// which only the widget's passthrough can produce.
	out.VelocitySeries = mergedLedgerVelocitySeries(l.entries, now)
	if out.VelocitySeries == nil {
		out.VelocitySeries = make([]float64, mergedLedgerVelocitySeriesBuckets)
	}
	for i := len(l.entries) - 1; i >= 0; i-- {
		e := l.entries[i]
		if e.MergedAt.After(now.Add(time.Minute)) {
			continue
		}
		if !e.MergedAt.Before(dayStart) {
			out.Today++
		}
		if !e.MergedAt.Before(since7) {
			out.Total7d++
		}
		if !e.MergedAt.Before(since30) {
			out.Total30d++
		}
		if len(out.Recent) < mergedLedgerRecentMax {
			out.Recent = append(out.Recent, e)
		}
	}
	return out
}

// ClosedBy returns the newest merged PR in repo recorded as nested under
// issue, other than exclude (0 when none): the PR whose merge closed the
// issue out from under an open PR that still names it (the tracker's
// "closed by #N" chip, hivecommons/hive#15232).
func (l *MergedLedger) ClosedBy(repo string, issue, exclude int) int {
	if l == nil || issue <= 0 {
		return 0
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.entries) - 1; i >= 0; i-- {
		e := l.entries[i]
		if e.Issue == issue && e.Number != exclude && strings.EqualFold(e.Repo, repo) {
			return e.Number
		}
	}
	return 0
}

// Since lists the entries merged at or after since and not after now
// (plus the minute of clock skew Summary allows), newest first. The stage
// tracker's recently_merged reads it so a merge GitHub reported — by
// anyone — is a terminal fact for the SPA as soon as the ledger has it.
func (l *MergedLedger) Since(since, now time.Time) []MergedLedgerEntry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []MergedLedgerEntry
	for i := len(l.entries) - 1; i >= 0; i-- {
		e := l.entries[i]
		if e.MergedAt.After(now.Add(time.Minute)) {
			continue
		}
		if e.MergedAt.Before(since) {
			break
		}
		out = append(out, e)
	}
	return out
}

// Has reports whether the ledger lists repo#number as merged.
func (l *MergedLedger) Has(repo string, number int) bool {
	if l == nil || number <= 0 {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.index[mergedLedgerKey(repo, number)]
	return ok
}

// Entry returns the listed entry for repo#number, if any.
func (l *MergedLedger) Entry(repo string, number int) (MergedLedgerEntry, bool) {
	if l == nil || number <= 0 {
		return MergedLedgerEntry{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	i, ok := l.index[mergedLedgerKey(repo, number)]
	if !ok || i < 0 || i >= len(l.entries) {
		return MergedLedgerEntry{}, false
	}
	return l.entries[i], true
}

// Len is the number of listed (unpruned) entries.
func (l *MergedLedger) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// mergedEntryFromAudit projects a pr_merged audit entry onto the ledger.
// qualify maps a short repo name onto owner/name. ok is false when the
// entry names no PR.
func mergedEntryFromAudit(e AuditEntry, qualify func(string) string) (MergedLedgerEntry, bool) {
	if e.Action != github.AuditActionPRMerged {
		return MergedLedgerEntry{}, false
	}
	repo, ok := collect.AuditEntryRepo(e)
	if !ok {
		return MergedLedgerEntry{}, false
	}
	if qualify != nil {
		repo = qualify(repo)
	}
	attrs := parseAuditDetailAttrs(e.Detail)
	number := e.Target
	if number == 0 {
		number, _ = strconv.Atoi(attrs["number"])
	}
	if number <= 0 {
		return MergedLedgerEntry{}, false
	}
	at, err := time.Parse(time.RFC3339, e.Timestamp)
	if err != nil {
		return MergedLedgerEntry{}, false
	}
	out := MergedLedgerEntry{Repo: repo, Number: number, MergedAt: at.UTC(), MergedBy: mergedByFromAudit(attrs)}
	return out, true
}

// mergedByFromAudit reads who merged from a pr_merged detail: the hive's
// own paths (sweep, queue, relay, forge, hive) are MergedByHive; an observed
// merge names its actor login; anything else is unknown.
func mergedByFromAudit(attrs map[string]string) string {
	switch strings.ToLower(strings.TrimSpace(attrs["path"])) {
	case github.PRAuditPathSweep, github.PRAuditPathQueue, github.PRAuditPathRelay, github.PRAuditPathForge, MergedByHive:
		return MergedByHive
	}
	actor := strings.TrimSpace(attrs["actor"])
	if actor == "" || strings.EqualFold(actor, "unknown") {
		return ""
	}
	return actor
}
