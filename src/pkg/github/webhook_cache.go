package github

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	itemblocker "github.com/hivecommons/hive/pkg/blocker"
)

// DefaultWebhookHealthWindow is the "healthy" window used until the governor
// loop publishes 2 × governor.eval_interval_s via SetWebhookHealthWindow.
const DefaultWebhookHealthWindow = 10 * time.Minute

const webhookStatsWindow = time.Hour

// WebhookHealth is the `webhooks` block served by /api/status and
// /api/gh-rate-limits (hivecommons/hive#11177).
type WebhookHealth struct {
	Healthy         bool       `json:"healthy"`
	LastEventAt     *time.Time `json:"last_event_at"`
	Events1h        int        `json:"events_1h"`
	Invalidations1h int        `json:"invalidations_1h"`
	// TargetedRefreshes1h counts the single-item GitHub reads the dashboard
	// made because a webhook named that PR or issue (stage tracker refresh);
	// TrackerInvalidations1h counts the /api/stage-tracker cache drops those
	// deliveries and refreshes caused.
	TargetedRefreshes1h    int `json:"targeted_refreshes_1h"`
	TrackerInvalidations1h int `json:"tracker_invalidations_1h"`
	// CI deliveries (check_run, check_suite, status, workflow_run,
	// workflow_job) for managed repositories (hivecommons/hive#16521):
	// when the last one arrived, how many in the window, how many check
	// observations they applied to a head's set without a GitHub call, and
	// how many coalesced check-run re-reads they caused. A nil
	// LastCIEventAt with webhooks otherwise healthy means the App or the
	// relay does not deliver check events.
	LastCIEventAt     *time.Time `json:"last_ci_event_at"`
	CIEvents1h        int        `json:"ci_events_1h"`
	CIEventsApplied1h int        `json:"ci_events_applied_1h"`
	CIRefetches1h     int        `json:"ci_refetches_1h"`
	// Rejected1h counts deliveries the receiver turned away in the last hour
	// (no secret configured, signature mismatch, undecodable payload) and
	// LastRejectedAt is the newest one; mode_reason_code says which kind.
	Rejected1h     int        `json:"rejected_1h"`
	LastRejectedAt *time.Time `json:"last_rejected_at"`
	// WebhookModeStatus is the reconcile cadence the health drives:
	// `mode` webhook|polling and `since` (hivecommons/hive#13381).
	WebhookModeStatus
	// Verification is how this spoke authenticates deliveries:
	// "github-signed", "relay (hub-signed)" or "none" (WebhookVerification,
	// hivecommons/hive#17911).
	Verification string `json:"verification,omitempty"`
}

// WebhookEventResult reports what one delivered GitHub webhook did.
type WebhookEventResult struct {
	Event       string `json:"event"`
	Repo        string `json:"repo"`
	KnownRepo   bool   `json:"known_repo"`
	Invalidated []int  `json:"invalidated"`
	// DirtyIssues lists issues opened or relabeled by an `issues` event.
	// They wake evaluation and feed the next un-park sweep (#11313).
	DirtyIssues []int `json:"dirty_issues,omitempty"`
	// ReopenedIssue is the issue an `issues` reopened event named, if any.
	ReopenedIssue int `json:"reopened_issue,omitempty"`
	// BlockerKind is the structured blocker an issue_comment delivery
	// recorded on the issue, if any (hivecommons/hive#15099).
	BlockerKind string `json:"blocker_kind,omitempty"`
	// TouchedIssues lists the non-PR issues an `issues` or `issue_comment`
	// event named, whatever the action: the stage tracker re-reads them.
	TouchedIssues []int `json:"touched_issues,omitempty"`
	// ConfiguredRepo is the repo as this hive configured it (the name the
	// status snapshot uses), which may differ in case from Repo.
	ConfiguredRepo string `json:"configured_repo,omitempty"`
	// WokeReviewWatcher is set when the delivery woke the review-request
	// watcher (hivecommons/hive#13378).
	WokeReviewWatcher bool `json:"woke_review_watcher,omitempty"`
	// HeadSHA is the commit a check_suite, check_run or status event
	// reported on; a reader with its own PR set (forgestate) resolves it to
	// a PR the detail cache may not hold (hivecommons/hive#13377).
	HeadSHA string `json:"head_sha,omitempty"`
	// ClaimedIssues lists the issues a `pull_request` delivery's PR claims
	// (closing keyword, branch name or reference) in its own repository,
	// as recorded into the claim ledger on the event (hivecommons/hive#14814).
	ClaimedIssues []int `json:"claimed_issues,omitempty"`
	// Item is the payload's own view of the issue or pull request the
	// delivery named (every `issues`, `issue_comment` and `pull_request*`
	// payload embeds the full object with its state), nil for deliveries
	// that name none. Readers trust it in the conservative direction only:
	// a closed or merged state drops the row at once, whatever the action,
	// so a stage tracker whose confirming GET is refused or lost cannot keep
	// showing a closed item as open (hivecommons/hive#14159, #14064).
	Item *WebhookItemHint `json:"item,omitempty"`
	// CIFailure is set when a check_run, check_suite or status delivery
	// reported a failed check (failure / timed_out / error) on a head SHA,
	// with the open PRs that head resolved to.
	CIFailure *WebhookCIFailure `json:"ci_failure,omitempty"`
	// CIEvidence reports what a check_run / check_suite / status /
	// workflow_run / workflow_job delivery did to the head's check set
	// (hivecommons/hive#16521).
	CIEvidence *WebhookCIEvidence `json:"ci_evidence,omitempty"`
	// Closed is set when a person closed an item on the forge — a
	// `pull_request` delivery that closed without merging, or an `issues`
	// delivery that closed an issue — and names that person and the close
	// instant, so the adjudicator's track record counts it as their
	// decision (hivecommons/hive#28820). A close by the hive's own
	// identities or another bot is not a person deciding and is left unset.
	Closed *WebhookClosed `json:"closed,omitempty"`
	// Revert is set when a merged pull request's title or body names the
	// same-repository pull requests it reverts (`Reverts #N`, GitHub's
	// Revert button), so the track record can mark the undone cases as
	// taken back (hivecommons/hive#28820). SHAs a revert body names are
	// not resolved here: no bundle walk runs on the delivery.
	Revert *WebhookRevert `json:"revert,omitempty"`
}

// WebhookClosed is one item a person closed on the forge, read from the
// delivery that reported the close. Repo is owner/name and By the person's
// login; the track record compares them opaquely.
type WebhookClosed struct {
	Repo string `json:"repo"`
	// Number is the item's number on the forge.
	Number int       `json:"number"`
	IsPR   bool      `json:"is_pr"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
}

// WebhookRevert is one merged pull request whose text names the
// same-repository pull requests it undid. Targets holds their numbers; At is
// the reverting merge's own instant.
type WebhookRevert struct {
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Targets []int     `json:"targets"`
	At      time.Time `json:"at"`
}

// WebhookItemHint is the state a webhook payload reports for the item it
// names, as of the event.
type WebhookItemHint struct {
	Number    int       `json:"number"`
	IsPR      bool      `json:"is_pr"`
	State     string    `json:"state"`
	Merged    bool      `json:"merged,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// Closed reports whether the payload says the item is no longer open.
func (h *WebhookItemHint) Closed() bool {
	return h != nil && (h.Merged || strings.EqualFold(h.State, "closed"))
}

// webhookTracker records webhook liveness per repository and the set of PRs a
// webhook marked dirty. Clean PRs in a repo whose webhooks are healthy are
// served from the PR detail cache past its TTL; dirty PRs are re-enriched on
// the next cycle.
type webhookTracker struct {
	mu            sync.Mutex
	now           func() time.Time
	window        time.Duration
	lastEvent     map[string]time.Time
	aliases       map[string][]string
	dirty         map[string]map[int]time.Time
	dirtyIssues   map[string]map[int]time.Time
	events        []time.Time
	invalidations []time.Time
	refreshes     []time.Time
	trackerDrops  []time.Time
	ciEvents      []time.Time
	ciApplied     []time.Time
	ciRefetches   []time.Time
	lastCIEvent   time.Time
	wasHealthy    bool
	// lastActivity is the newest GitHub `updated_at` a poll listed and
	// lastFailure the newest delivery that failed verification; both feed
	// the cadence mode machine (webhook_mode.go).
	lastActivity time.Time
	lastFailure  time.Time
	// lastFailureReason is the WebhookReason* code of lastFailure and
	// rejected the per-minute count of rejected deliveries (rejected_1h).
	lastFailureReason string
	rejected          webhookMinuteCounter
	mode              webhookModeMachine
}

// webhookMinuteCounter counts events over the last hour in sixty one-minute
// buckets: fixed size, so recording a delivery never allocates however many
// arrive.
type webhookMinuteCounter struct {
	minute [60]int64
	count  [60]uint32
}

func (c *webhookMinuteCounter) add(now time.Time) {
	m := now.Unix() / 60
	i := int(m % 60)
	if c.minute[i] != m {
		c.minute[i] = m
		c.count[i] = 0
	}
	c.count[i]++
}

// total is the count over the hour ending at now (the current minute and the
// 59 before it).
func (c *webhookMinuteCounter) total(now time.Time) int {
	m := now.Unix() / 60
	n := 0
	for i := range c.minute {
		if c.count[i] > 0 && c.minute[i] > m-60 && c.minute[i] <= m {
			n += int(c.count[i])
		}
	}
	return n
}

func newWebhookTracker() *webhookTracker {
	return &webhookTracker{
		now:         time.Now,
		window:      DefaultWebhookHealthWindow,
		lastEvent:   map[string]time.Time{},
		aliases:     map[string][]string{},
		dirty:       map[string]map[int]time.Time{},
		dirtyIssues: map[string]map[int]time.Time{},
	}
}

// webhookTrackerPtr is atomic because tests swap the tracker while goroutines
// from earlier tests (a refresher flush) may still be reading it.
var webhookTrackerPtr = func() *atomic.Pointer[webhookTracker] {
	p := &atomic.Pointer[webhookTracker]{}
	p.Store(newWebhookTracker())
	return p
}()

func sharedWebhookTracker() *webhookTracker { return webhookTrackerPtr.Load() }

// SetWebhookHealthWindow sets how recent the last webhook event must be for
// webhooks to count as healthy. The governor publishes 2 × eval_interval_s.
func SetWebhookHealthWindow(d time.Duration) {
	if d <= 0 {
		d = DefaultWebhookHealthWindow
	}
	t := sharedWebhookTracker()
	t.mu.Lock()
	t.window = d
	t.mu.Unlock()
}

// WebhookHealthSnapshot returns the current webhook health block.
func WebhookHealthSnapshot() WebhookHealth {
	return sharedWebhookTracker().snapshot()
}

// ObserveWebhookHealth reports whether webhooks are healthy and whether this
// observation is the first one since they changed state in either direction
// (stale → healthy, healthy → stale), so callers can log exactly once per
// transition.
func ObserveWebhookHealth() (healthy, becameHealthy, becameStale bool) {
	return sharedWebhookTracker().observe()
}

// RecordWebhookEventForTest records a delivery for repo as if a verified
// webhook had arrived, so tests outside this package can drive webhook health
// without a GitHub client.
func RecordWebhookEventForTest(repo string) {
	key := canonicalPRDetailRepo(repo)
	sharedWebhookTracker().recordEvent([]string{key})
}

func (t *webhookTracker) recordEvent(aliases []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	for _, a := range aliases {
		t.lastEvent[a] = now
		t.aliases[a] = aliases
	}
	t.events = append(pruneWebhookTimes(t.events, now), now)
}

func (t *webhookTracker) recordInvalidations(n int) {
	if n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.invalidations = pruneWebhookTimes(t.invalidations, now)
	for i := 0; i < n; i++ {
		t.invalidations = append(t.invalidations, now)
	}
}

// RecordWebhookTargetedRefreshes counts n single-item GitHub reads made on
// behalf of webhook deliveries (/api/status webhooks.targeted_refreshes_1h).
func RecordWebhookTargetedRefreshes(n int) {
	t := sharedWebhookTracker()
	t.recordStamped(&t.refreshes, n)
}

// RecordWebhookTrackerInvalidations counts n stage-tracker cache drops caused
// by webhook deliveries (/api/status webhooks.tracker_invalidations_1h).
func RecordWebhookTrackerInvalidations(n int) {
	t := sharedWebhookTracker()
	t.recordStamped(&t.trackerDrops, n)
}

func (t *webhookTracker) recordCIEvent() {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.lastCIEvent = now
	t.ciEvents = append(pruneWebhookTimes(t.ciEvents, now), now)
}

func (t *webhookTracker) recordCIApplied(n int) { t.recordStamped(&t.ciApplied, n) }

func (t *webhookTracker) recordCIRefetches(n int) { t.recordStamped(&t.ciRefetches, n) }

func (t *webhookTracker) recordStamped(dst *[]time.Time, n int) {
	if n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	*dst = pruneWebhookTimes(*dst, now)
	for i := 0; i < n; i++ {
		*dst = append(*dst, now)
	}
}

func (t *webhookTracker) markDirty(aliases []string, number int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	for _, a := range aliases {
		byNumber := t.dirty[a]
		if byNumber == nil {
			byNumber = map[int]time.Time{}
			t.dirty[a] = byNumber
		}
		byNumber[number] = now
	}
}

// markIssueDirty records that an issue's labels changed, so the un-park
// sweep can run ahead of its polling interval. Pull requests never land
// here; they have their own dirty set. The mark is stored under the first
// alias only (the configured repo name) because it is counted, not looked up
// by alias.
func (t *webhookTracker) markIssueDirty(aliases []string, number int) {
	if len(aliases) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	byNumber := t.dirtyIssues[aliases[0]]
	if byNumber == nil {
		byNumber = map[int]time.Time{}
		t.dirtyIssues[aliases[0]] = byNumber
	}
	byNumber[number] = t.now()
}

// takeDirtyIssues returns how many issues webhooks marked dirty since the last
// call and clears them.
func (t *webhookTracker) takeDirtyIssues() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, byNumber := range t.dirtyIssues {
		n += len(byNumber)
	}
	t.dirtyIssues = map[string]map[int]time.Time{}
	return n
}

// TakeDirtyIssueCount reports how many issues an `issues` webhook marked dirty
// since the last call, and clears the mark. The un-park sweep scheduler uses
// a non-zero answer to run early instead of waiting out its interval; polling
// stays the fallback when webhooks are not delivered.
func TakeDirtyIssueCount() int {
	return sharedWebhookTracker().takeDirtyIssues()
}

// clearDirtyBefore clears a dirty mark set before since. A mark set after the
// re-enrichment started belongs to an event the fetch may not reflect, so it
// survives for the next cycle.
func (t *webhookTracker) clearDirtyBefore(repo string, number int, since time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, a := range t.aliasesLocked(repo) {
		if at, ok := t.dirty[a][number]; ok && at.Before(since) {
			delete(t.dirty[a], number)
		}
	}
}

func (t *webhookTracker) clearDirtyRepoBefore(repo string, since time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, a := range t.aliasesLocked(repo) {
		for n, at := range t.dirty[a] {
			if at.Before(since) {
				delete(t.dirty[a], n)
			}
		}
	}
}

// cleanAndHealthy reports whether a cached PR may outlive its TTL: the repo's
// webhooks are healthy and no webhook has marked the PR dirty since.
func (t *webhookTracker) cleanAndHealthy(repo string, number int) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := canonicalPRDetailRepo(repo)
	if !t.repoHealthyLocked(key, t.now()) {
		return false
	}
	_, dirty := t.dirty[key][number]
	return !dirty
}

// repoCleanAndHealthy reports whether the whole repo can skip its per-cycle
// re-enrichment: healthy webhooks and no dirty PR.
func (t *webhookTracker) repoCleanAndHealthy(repo string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := canonicalPRDetailRepo(repo)
	return t.repoHealthyLocked(key, t.now()) && len(t.dirty[key]) == 0
}

func (t *webhookTracker) repoHealthyLocked(key string, now time.Time) bool {
	last, ok := t.lastEvent[key]
	return ok && now.Sub(last) < t.window
}

func (t *webhookTracker) aliasesLocked(repo string) []string {
	key := canonicalPRDetailRepo(repo)
	if group, ok := t.aliases[key]; ok {
		return group
	}
	return []string{key}
}

func (t *webhookTracker) healthyLocked(now time.Time) (bool, time.Time) {
	var latest time.Time
	for _, at := range t.lastEvent {
		if at.After(latest) {
			latest = at
		}
	}
	return !latest.IsZero() && now.Sub(latest) < t.window, latest
}

func (t *webhookTracker) snapshot() WebhookHealth {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.events = pruneWebhookTimes(t.events, now)
	t.invalidations = pruneWebhookTimes(t.invalidations, now)
	t.refreshes = pruneWebhookTimes(t.refreshes, now)
	t.trackerDrops = pruneWebhookTimes(t.trackerDrops, now)
	t.ciEvents = pruneWebhookTimes(t.ciEvents, now)
	t.ciApplied = pruneWebhookTimes(t.ciApplied, now)
	t.ciRefetches = pruneWebhookTimes(t.ciRefetches, now)
	healthy, latest := t.healthyLocked(now)
	out := WebhookHealth{Healthy: healthy, Events1h: len(t.events), Invalidations1h: len(t.invalidations),
		TargetedRefreshes1h: len(t.refreshes), TrackerInvalidations1h: len(t.trackerDrops),
		CIEvents1h: len(t.ciEvents), CIEventsApplied1h: len(t.ciApplied), CIRefetches1h: len(t.ciRefetches),
		Rejected1h: t.rejected.total(now), WebhookModeStatus: t.mode.status(t.window, now), Verification: WebhookVerification()}
	t.annotateModeLocked(&out.WebhookModeStatus, now)
	if !t.lastFailure.IsZero() {
		at := t.lastFailure.UTC()
		out.LastRejectedAt = &at
	}
	if !latest.IsZero() {
		at := latest.UTC()
		out.LastEventAt = &at
	}
	if !t.lastCIEvent.IsZero() {
		at := t.lastCIEvent.UTC()
		out.LastCIEventAt = &at
	}
	return out
}

func (t *webhookTracker) observe() (healthy, becameHealthy, becameStale bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	healthy, _ = t.healthyLocked(t.now())
	becameHealthy = !t.wasHealthy && healthy
	becameStale = t.wasHealthy && !healthy
	t.wasHealthy = healthy
	return healthy, becameHealthy, becameStale
}

func pruneWebhookTimes(in []time.Time, now time.Time) []time.Time {
	cut := 0
	for cut < len(in) && now.Sub(in[cut]) >= webhookStatsWindow {
		cut++
	}
	if cut == 0 {
		return in
	}
	return append(in[:0], in[cut:]...)
}

func resetWebhookTrackerForTest(now func() time.Time) func() {
	old := sharedWebhookTracker()
	t := newWebhookTracker()
	if now != nil {
		t.now = now
	}
	webhookTrackerPtr.Store(t)
	return func() { webhookTrackerPtr.Store(old) }
}

// ResetWebhookTrackerForTest swaps in a fresh process-wide webhook tracker and
// returns a restore func. Tests outside this package that read webhook health
// (e.g. via the governor eval interval) call it so webhook events recorded by
// earlier tests in the binary cannot make webhooks look healthy.
func ResetWebhookTrackerForTest() func() {
	return resetWebhookTrackerForTest(nil)
}

// ResetWebhookTrackerForTestWithClock is ResetWebhookTrackerForTest with an
// injected clock, so a test can age a recorded delivery past the health
// window without sleeping.
func ResetWebhookTrackerForTestWithClock(now func() time.Time) func() {
	return resetWebhookTrackerForTest(now)
}

type webhookPRRef struct {
	Number int `json:"number"`
}

// webhookCheckRunPayload is the `check_run` object of a check_run delivery.
type webhookCheckRunPayload struct {
	ID           int64          `json:"id"`
	NodeID       string         `json:"node_id"`
	HeadSHA      string         `json:"head_sha"`
	Name         string         `json:"name"`
	Status       string         `json:"status"`
	Conclusion   string         `json:"conclusion"`
	DetailsURL   string         `json:"details_url"`
	HTMLURL      string         `json:"html_url"`
	StartedAt    *time.Time     `json:"started_at"`
	CompletedAt  *time.Time     `json:"completed_at"`
	PullRequests []webhookPRRef `json:"pull_requests"`
	App          *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"app"`
}

// webhookWorkflowJobPayload is the `workflow_job` object: one GitHub Actions
// job, which is its check run as the Actions App reports it.
type webhookWorkflowJobPayload struct {
	ID          int64      `json:"id"`
	NodeID      string     `json:"node_id"`
	HeadSHA     string     `json:"head_sha"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	HTMLURL     string     `json:"html_url"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type webhookEventPayload struct {
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Number int    `json:"number"`
	Action string `json:"action"`
	// Sender is the account that triggered the delivery: the person who
	// closed an item, or the bot that pushed the event.
	Sender *struct {
		Login string `json:"login"`
	} `json:"sender"`
	PullRequest *struct {
		Number    int        `json:"number"`
		Title     string     `json:"title"`
		Body      string     `json:"body"`
		State     string     `json:"state"`
		Merged    bool       `json:"merged"`
		MergedAt  *time.Time `json:"merged_at"`
		ClosedAt  *time.Time `json:"closed_at"`
		CreatedAt *time.Time `json:"created_at"`
		UpdatedAt *time.Time `json:"updated_at"`
		HTMLURL   string     `json:"html_url"`
		Draft     bool       `json:"draft"`
		Labels    []struct {
			Name string `json:"name"`
		} `json:"labels"`
		User *struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
	} `json:"pull_request"`
	Issue *struct {
		Number      int              `json:"number"`
		State       string           `json:"state"`
		ClosedAt    *time.Time       `json:"closed_at"`
		UpdatedAt   *time.Time       `json:"updated_at"`
		PullRequest *json.RawMessage `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		Body      string     `json:"body"`
		CreatedAt *time.Time `json:"created_at"`
		User      *struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"comment"`
	CheckSuite *struct {
		HeadSHA      string         `json:"head_sha"`
		Conclusion   string         `json:"conclusion"`
		URL          string         `json:"url"`
		PullRequests []webhookPRRef `json:"pull_requests"`
		App          struct {
			Name string `json:"name"`
		} `json:"app"`
	} `json:"check_suite"`
	CheckRun    *webhookCheckRunPayload `json:"check_run"`
	WorkflowRun *struct {
		HeadSHA      string         `json:"head_sha"`
		PullRequests []webhookPRRef `json:"pull_requests"`
	} `json:"workflow_run"`
	// WorkflowJob is one GitHub Actions job: its check run, as the Actions
	// App reports it, without the check_run envelope.
	WorkflowJob *webhookWorkflowJobPayload `json:"workflow_job"`
	ID          int64                      `json:"id"`
	NodeID      string                     `json:"node_id"`
	SHA         string                     `json:"sha"`
	State       string                     `json:"state"`
	Context     string                     `json:"context"`
	TargetURL   string                     `json:"target_url"`
	Description string                     `json:"description"`
	CreatedAt   *time.Time                 `json:"created_at"`
	UpdatedAt   *time.Time                 `json:"updated_at"`
	Branches    []struct {
		Name string `json:"name"`
	} `json:"branches"`
	Ref string `json:"ref"`
}

// HandleWebhookEvent applies one signature-verified GitHub webhook delivery to
// the PR caches. Every event for a configured repository refreshes that repo's
// webhook liveness; PR-shaped events also invalidate the matching PR detail
// cache entry and GraphQL batch check-run/review entries and mark the PR dirty
// so the next cycle re-enriches it. Events for repositories this hive does not
// manage are ignored.
func (c *Client) HandleWebhookEvent(event string, payload []byte) (WebhookEventResult, error) {
	res := WebhookEventResult{Event: event}
	if c == nil {
		return res, nil
	}
	var p webhookEventPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return res, fmt.Errorf("decoding %s webhook payload: %w", event, err)
	}
	res.Repo = p.Repository.FullName
	configured, ok := c.webhookConfiguredRepo(p.Repository.FullName)
	if !ok {
		return res, nil
	}
	res.KnownRepo = true
	res.ConfiguredRepo = configured
	aliases := webhookRepoAliases(configured, p.Repository.FullName)
	sharedWebhookTracker().recordEvent(aliases)
	if event == "branch_protection_rule" {
		sharedBranchRulesClassicCache.invalidateNotProtectedRepo(p.Repository.FullName)
	}

	res.Item = webhookItemHint(event, p)
	if n, ok := webhookTouchedIssue(event, p); ok {
		res.TouchedIssues = []int{n}
		if res.Item.Closed() {
			// Closed issues no longer contribute to blocked_items. Comments
			// delivered after closure must not recreate their blocker.
			l := itemblocker.Shared()
			l.Clear(configured, n)
			// Comment webhooks use the configured name; sweep reports use
			// owner/repo. Clear both when configuration uses a short name.
			owner, repo := c.splitRepo(configured)
			if full := owner + "/" + repo; full != configured {
				l.Clear(full, n)
			}
		} else if body, at, ok := webhookIssueCommentBody(event, p); ok {
			// A needs-human report that names a capability the App lacks
			// becomes a structured blocker the moment it lands, so the
			// tracker and "Let hive decide" read it before the next
			// enumeration (hivecommons/hive#15099).
			if e, changed := itemblocker.Shared().Observe(configured, n, body, at); changed && e.Blocks() {
				res.BlockerKind = string(e.Blocker.Kind)
			}
		}
	}
	if reviewRequestWakeEvent(event, p) {
		c.reviewWake.wake()
		res.WokeReviewWatcher = true
	}

	if n, ok := webhookIssueDirtyTarget(event, p); ok {
		sharedWebhookTracker().markIssueDirty(aliases, n)
		res.DirtyIssues = []int{n}
	}
	if n, ok := webhookIssueReopenedTarget(event, p); ok {
		res.ReopenedIssue = n
		if hook := issueReopenedHook(); hook != nil {
			hook(configured, n, sharedWebhookTracker().now())
		}
	}
	if d, ok := c.webhookPRClaimDelivery(event, configured, p, sharedWebhookTracker().now()); ok {
		// The PR's claims take effect now, not on the next reconcile pass
		// (hivecommons/hive#14814); the live open-PR index for the repo is
		// stale the same instant, so the next guard call lists again.
		res.ClaimedIssues = d.ClaimedIssues()
		c.InvalidateOpenPRLinks(configured)
		if hook := prClaimsHook(); hook != nil {
			hook(d)
		}
		c.coverIssuesForWebhookPR(configured, d)
	}
	if merged, ok := webhookMergedPR(event, p); ok {
		// A merged revert names the PR it undid; the payload already carries
		// the title and body, so this costs no GitHub call (#13241).
		c.RecordReviewEvidenceRevert(merged)
		res.Revert = webhookRevertTargets(merged)
	}
	res.Closed = c.webhookClosedByPerson(event, p)
	res.HeadSHA = webhookHeadSHA(event, p)
	if res.HeadSHA != "" {
		sharedCIReportingCache.invalidate(p.Repository.FullName, res.HeadSHA)
	}
	numbers := webhookInvalidationTargets(event, p, aliases)
	if IsWebhookCIEvent(event) && res.HeadSHA != "" {
		numbers = sharedCIEvidence().resolvePRs(p.Repository.FullName, res.HeadSHA, numbers)
	}
	// Capture the failed-check identity and the PRs it resolved to BEFORE
	// invalidation drops their cache entries: the receiver reacts to a red
	// check on the event rather than on the next sweep.
	res.CIFailure = c.webhookCIFailureResult(event, p, aliases, numbers)
	CIFailureSignals().forgetResolvedWebhook(event, p)
	for _, n := range numbers {
		c.invalidateWebhookPR(aliases, n)
	}
	sharedWebhookTracker().recordInvalidations(len(numbers))
	res.Invalidated = numbers
	res.CIEvidence = c.applyWebhookCIEvidence(event, p, configured, numbers)
	return res, nil
}

func (c *Client) webhookConfiguredRepo(fullName string) (string, bool) {
	fullName = strings.TrimSpace(fullName)
	if fullName == "" {
		return "", false
	}
	for _, r := range c.getRepos() {
		owner, name := c.splitRepo(r)
		if strings.EqualFold(owner+"/"+name, fullName) {
			return r, true
		}
	}
	return "", false
}

func webhookRepoAliases(configured, fullName string) []string {
	a, b := canonicalPRDetailRepo(configured), canonicalPRDetailRepo(fullName)
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

// webhookIssueDirtyTarget returns an opened or relabeled non-PR issue.
// Opened issues must wake evaluation too: a tracker refresh alone does not
// run the CEL rules against the newly patched actionable snapshot.
func webhookIssueDirtyTarget(event string, p webhookEventPayload) (int, bool) {
	if event != "issues" || p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
		return 0, false
	}
	switch p.Action {
	case "opened", "labeled", "unlabeled":
		return p.Issue.Number, true
	}
	return 0, false
}

// webhookIssuePullRequestMerged reads the merge instant the `issue` object
// of an `issues` / `issue_comment` delivery carries for a pull request
// (`issue.pull_request.merged_at`). A bot's comment on a PR that just
// merged used to produce a closed-but-not-merged snapshot — the tracker
// then listed the merged PR in recently_closed and the SPA said "closed",
// forfeiting the merge celebration (hivecommons/hive#16658).
func webhookIssuePullRequestMerged(raw *json.RawMessage) bool {
	if raw == nil || len(*raw) == 0 {
		return false
	}
	var pr struct {
		MergedAt *time.Time `json:"merged_at"`
	}
	if err := json.Unmarshal(*raw, &pr); err != nil {
		return false
	}
	return pr.MergedAt != nil && !pr.MergedAt.IsZero()
}

// webhookItemHint is the payload's state for the issue or pull request an
// `issues`, `issue_comment` or `pull_request*` delivery embeds; nil when the
// event carries neither object.
func webhookItemHint(event string, p webhookEventPayload) *WebhookItemHint {
	switch event {
	case "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread":
		if p.PullRequest == nil || p.PullRequest.Number <= 0 {
			return nil
		}
		h := &WebhookItemHint{Number: p.PullRequest.Number, IsPR: true, State: p.PullRequest.State,
			Merged: p.PullRequest.Merged || (p.PullRequest.MergedAt != nil && !p.PullRequest.MergedAt.IsZero())}
		if p.PullRequest.UpdatedAt != nil {
			h.UpdatedAt = *p.PullRequest.UpdatedAt
		}
		return h
	case "issues", "issue_comment":
		if p.Issue == nil || p.Issue.Number <= 0 {
			return nil
		}
		h := &WebhookItemHint{Number: p.Issue.Number, IsPR: p.Issue.PullRequest != nil, State: p.Issue.State,
			Merged: webhookIssuePullRequestMerged(p.Issue.PullRequest)}
		if p.Issue.UpdatedAt != nil {
			h.UpdatedAt = *p.Issue.UpdatedAt
		}
		return h
	}
	return nil
}

// webhookTouchedIssue returns the number of the non-PR issue an `issues` or
// `issue_comment` event concerns, whatever the action.
func webhookTouchedIssue(event string, p webhookEventPayload) (int, bool) {
	if event != "issues" && event != "issue_comment" {
		return 0, false
	}
	if p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
		return 0, false
	}
	return p.Issue.Number, true
}

// webhookIssueCommentBody returns the body and time of a created or edited
// issue_comment delivery on a non-PR issue.
func webhookIssueCommentBody(event string, p webhookEventPayload) (string, time.Time, bool) {
	if event != "issue_comment" || p.Comment == nil || (p.Action != "created" && p.Action != "edited") {
		return "", time.Time{}, false
	}
	at := sharedWebhookTracker().now()
	if p.Comment.CreatedAt != nil && !p.Comment.CreatedAt.IsZero() {
		at = *p.Comment.CreatedAt
	}
	return p.Comment.Body, at, true
}

// webhookIssueReopenedTarget returns the issue number of an `issues` event
// whose action reopened a non-PR issue.
func webhookIssueReopenedTarget(event string, p webhookEventPayload) (int, bool) {
	if event != "issues" || p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
		return 0, false
	}
	return p.Issue.Number, p.Action == "reopened"
}

// IssueReopenedHook is told, with the configured repo name, the issue number
// and the delivery time, that an `issues` webhook reopened an issue. The
// duplicate-PR claim ledger registers one so a reopen voids the merged claim
// on the issue without waiting for the next enumeration pass.
type IssueReopenedHook func(repo string, number int, at time.Time)

var (
	issueReopenedHookMu sync.RWMutex
	issueReopenedHookFn IssueReopenedHook
)

// SetIssueReopenedHook installs (or, with nil, removes) the process-wide
// IssueReopenedHook.
func SetIssueReopenedHook(fn IssueReopenedHook) {
	issueReopenedHookMu.Lock()
	issueReopenedHookFn = fn
	issueReopenedHookMu.Unlock()
}

func issueReopenedHook() IssueReopenedHook {
	issueReopenedHookMu.RLock()
	defer issueReopenedHookMu.RUnlock()
	return issueReopenedHookFn
}

// webhookHeadSHA returns the head commit a check_suite, check_run or status
// event concerns; "" for every other event.
func webhookHeadSHA(event string, p webhookEventPayload) string {
	switch event {
	case "check_suite":
		if p.CheckSuite != nil {
			return strings.TrimSpace(p.CheckSuite.HeadSHA)
		}
	case "check_run":
		if p.CheckRun != nil {
			return strings.TrimSpace(p.CheckRun.HeadSHA)
		}
	case "status":
		return strings.TrimSpace(p.SHA)
	case "workflow_run":
		if p.WorkflowRun != nil {
			return strings.TrimSpace(p.WorkflowRun.HeadSHA)
		}
	case "workflow_job":
		if p.WorkflowJob != nil {
			return strings.TrimSpace(p.WorkflowJob.HeadSHA)
		}
	}
	return ""
}

func webhookInvalidationTargets(event string, p webhookEventPayload, aliases []string) []int {
	set := map[int]bool{}
	add := func(n int) {
		if n > 0 {
			set[n] = true
		}
	}
	addRefs := func(refs []webhookPRRef) {
		for _, r := range refs {
			add(r.Number)
		}
	}
	addMatching := func(match func(headSHA, headRef, baseRef string) bool) {
		for _, n := range sharedPRDetailCache.numbersMatching(aliases, match) {
			add(n)
		}
	}
	bySHA := func(sha string) {
		if sha = strings.TrimSpace(sha); sha != "" {
			addMatching(func(headSHA, _, _ string) bool { return headSHA == sha })
		}
	}

	switch event {
	case "pull_request", "pull_request_review", "pull_request_review_comment":
		if p.PullRequest != nil && p.PullRequest.Number > 0 {
			add(p.PullRequest.Number)
		} else {
			add(p.Number)
		}
	case "issue_comment":
		if p.Issue != nil && p.Issue.PullRequest != nil {
			add(p.Issue.Number)
		}
	case "check_suite":
		if p.CheckSuite != nil {
			addRefs(p.CheckSuite.PullRequests)
			// Fork PRs arrive with an empty pull_requests list; the head SHA
			// still identifies them.
			bySHA(p.CheckSuite.HeadSHA)
		}
	case "check_run":
		if p.CheckRun != nil {
			addRefs(p.CheckRun.PullRequests)
			bySHA(p.CheckRun.HeadSHA)
		}
	case "status":
		bySHA(p.SHA)
	case "workflow_run":
		if p.WorkflowRun != nil {
			addRefs(p.WorkflowRun.PullRequests)
			bySHA(p.WorkflowRun.HeadSHA)
		}
	case "workflow_job":
		if p.WorkflowJob != nil {
			bySHA(p.WorkflowJob.HeadSHA)
		}
	case "push":
		if ref, ok := strings.CutPrefix(p.Ref, "refs/heads/"); ok && ref != "" {
			addMatching(func(_, headRef, baseRef string) bool { return headRef == ref || baseRef == ref })
		}
	}

	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func (c *Client) invalidateWebhookPR(aliases []string, number int) {
	for _, repo := range aliases {
		sharedPRDetailCache.invalidate(repo, number)
		c.invalidateGraphQLPRBatchPR(repo, number)
	}
	sharedWebhookTracker().markDirty(aliases, number)
}

// webhookCIFailureResult pairs a failed-check delivery with the PRs it
// resolved to, read from the detail cache before the delivery invalidates
// them. A PR the cache does not hold is reported by number only.
func (c *Client) webhookCIFailureResult(event string, p webhookEventPayload, aliases []string, numbers []int) *WebhookCIFailure {
	f := webhookCIFailure(event, p)
	if f == nil || f.HeadSHA == "" {
		return nil
	}
	for _, n := range numbers {
		ref := CIFailurePR{Number: n}
		for _, repo := range aliases {
			pr, headSHA, ok := sharedPRDetailCache.peek(repo, n)
			if !ok {
				continue
			}
			if pr.GetState() != "" && pr.GetState() != "open" {
				ref.Number = 0
				break
			}
			if headSHA != "" && !strings.EqualFold(headSHA, f.HeadSHA) {
				// The cache knows a newer head: this failure is stale.
				ref.Number = 0
				break
			}
			ref.Author = pr.GetUser().GetLogin()
			ref.Title = pr.GetTitle()
			ref.URL = pr.GetHTMLURL()
			ref.BaseRef = pr.GetBase().GetRef()
			ref.HeadRef = pr.GetHead().GetRef()
			ref.HiveAuthored = c.IsHiveAuthorLogin(ref.Author)
			ref.Draft = pr.GetDraft()
			// A train is recognised by its head branch in the repository
			// itself, the same test IsTrainBranchPR makes: a fork that
			// borrows the name is an ordinary pull request
			// (hivecommons/hive#28351).
			ref.Train = ref.HiveAuthored && !pullRequestIsFromFork(pr) && IsTrainPRBranch(pr.GetHead().GetRef())
			break
		}
		// The engine's record can name a train the branch test above missed,
		// but only the record the engine itself wrote counts — SetOpenTrain,
		// or a head branch in the reserved namespace — because the broad
		// record is seeded from pull request bodies too, and a lane authors
		// its own pull requests: pasting the train marker into the body must
		// not quiet a lane's own CI-failure kick any more than a person's
		// (hivecommons/hive#28351). That record vouches for the pull request
		// on its own, without the cached detail: a delivery for a head
		// invalidates the head's pull request from the cache, so every
		// delivery after the first — one arrives per check — would otherwise
		// read no author and lose the train, kicking on the engine's own
		// pull request, the very thing the record exists to prevent.
		ref.Train = ref.Train || (len(aliases) > 0 && c.IsEngineTrainPullRequest(aliases[0], n))
		if ref.Number > 0 {
			f.PRs = append(f.PRs, ref)
		}
	}
	return f
}
