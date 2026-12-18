package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Contributor waiting list (hivecommons/hive#25003, Forager H17).
//
// A wait record is written when a task enters a state that needs the
// contributor and is answered, never deleted, when they respond:
//
//   - question: the contributor's task completed with a needs-decision verdict,
//     so the hub parked the issue with a question (completion path in
//     contribute_ws.go). Answered by an issue_comment from the contributor on
//     that issue, or by a state change (issue closed, needs-decision label
//     removed).
//   - review: a verified pull_request review_requested delivery names the
//     contributor. Answered by a pull_request_review from them, a removed
//     review request, a comment from them, or the PR closing.
//
// Both signals come from the signed GitHub webhooks the hub already receives
// (observeContributorWaitEvent). Records carry the link and a fixed phrase per
// kind only: no issue or PR text, which may be private-repo content.
//
// Storage follows the hub's other ledgers: one JSON state file written
// atomically and loaded on boot. Retention is bounded by age
// (HIVE_CONTRIBUTOR_WAITING_RETENTION_DAYS, default 90, counted from the
// answer, or from the start for an unanswered wait) and by a per-contributor
// cap.

const (
	contributorWaitingSchema = "hive.contributor.waiting/v1"

	contribWaitKindQuestion = "question"
	contribWaitKindReview   = "review"

	contribWaitSummaryQuestion = "A question is waiting for your answer"
	contribWaitSummaryReview   = "A review is waiting for you"

	contributorWaitingRetentionEnv     = "HIVE_CONTRIBUTOR_WAITING_RETENTION_DAYS"
	contributorWaitingRetentionDefault = 90 * 24 * time.Hour

	// contributorWaitingMaxPerContributor bounds the file: past it the oldest
	// answered records go first, then the oldest open ones.
	contributorWaitingMaxPerContributor = 500
)

var contributorWaitingFile = "/data/contributors/waiting.json"

// contributorWaitingRetention is how long a record is kept past its answer.
func contributorWaitingRetention() time.Duration {
	if v := strings.TrimSpace(os.Getenv(contributorWaitingRetentionEnv)); v != "" {
		if days, err := strconv.Atoi(v); err == nil && days > 0 {
			return time.Duration(days) * hoursPerDay * time.Hour
		}
	}
	return contributorWaitingRetentionDefault
}

// contributorWaitRecord is the stored and returned shape of one wait.
type contributorWaitRecord struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Contributor string     `json:"contributor"`
	Hive        string     `json:"hive"`
	Repo        string     `json:"repo"`
	Number      int        `json:"number"`
	URL         string     `json:"url"`
	Summary     string     `json:"summary"`
	StartedAt   time.Time  `json:"started_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
}

// contributorWaitStore holds the records behind one mutex.
type contributorWaitStore struct {
	mu      sync.Mutex
	path    string
	persist bool
	logger  *slog.Logger
	records []contributorWaitRecord
}

func newContributorWaitStore(path string, persist bool, logger *slog.Logger) *contributorWaitStore {
	if logger == nil {
		logger = slog.Default()
	}
	st := &contributorWaitStore{path: path, persist: persist, logger: logger}
	st.load(time.Now())
	return st
}

func (st *contributorWaitStore) load(now time.Time) {
	if !st.persist {
		return
	}
	data, err := os.ReadFile(st.path)
	if err != nil {
		return
	}
	var recs []contributorWaitRecord
	if json.Unmarshal(data, &recs) != nil {
		st.logger.Warn("[contributor-waiting] state file unreadable, starting empty", "path", st.path)
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.records = recs
	st.pruneLocked(now)
}

// saveLocked writes the file through a temp file and rename, like the other
// task ledgers. A failed write is logged and the in-memory list stays right.
func (st *contributorWaitStore) saveLocked() {
	if !st.persist {
		return
	}
	data, err := json.Marshal(st.records)
	if err != nil {
		st.logger.Warn("[contributor-waiting] marshal failed", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		st.logger.Warn("[contributor-waiting] directory creation failed", "error", err)
		return
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		st.logger.Warn("[contributor-waiting] write failed", "error", err)
		return
	}
	if err := os.Rename(tmp, st.path); err != nil {
		st.logger.Warn("[contributor-waiting] rename failed", "error", err)
	}
}

func waitRecordAge(r contributorWaitRecord, now time.Time) time.Duration {
	ref := r.StartedAt
	if r.AnsweredAt != nil {
		ref = *r.AnsweredAt
	}
	return now.Sub(ref)
}

// pruneLocked drops records past retention and enforces the per-contributor cap.
func (st *contributorWaitStore) pruneLocked(now time.Time) {
	retention := contributorWaitingRetention()
	kept := st.records[:0]
	for _, r := range st.records {
		if r.ID == "" || waitRecordAge(r, now) >= retention {
			continue
		}
		kept = append(kept, r)
	}
	st.records = kept

	count := map[string]int{}
	for _, r := range st.records {
		count[strings.ToLower(r.Contributor)]++
	}
	for who, n := range count {
		for n > contributorWaitingMaxPerContributor {
			victim := -1
			for i, r := range st.records {
				if strings.ToLower(r.Contributor) != who {
					continue
				}
				if victim < 0 || waitVictimBefore(r, st.records[victim]) {
					victim = i
				}
			}
			st.records = append(st.records[:victim], st.records[victim+1:]...)
			n--
		}
	}
}

// waitVictimBefore orders eviction: answered before open, then oldest first.
func waitVictimBefore(a, b contributorWaitRecord) bool {
	if (a.AnsweredAt != nil) != (b.AnsweredAt != nil) {
		return a.AnsweredAt != nil
	}
	return a.StartedAt.Before(b.StartedAt)
}

func sameWaitItem(r contributorWaitRecord, contributor, kind, repo string, number int) bool {
	return strings.EqualFold(r.Contributor, contributor) && r.Kind == kind &&
		strings.EqualFold(r.Repo, repo) && r.Number == number
}

// open records a wait and returns it. A wait still open for the same
// contributor, kind and item is returned unchanged, so a repeated event keeps
// the id and start time the client already tracks.
func (st *contributorWaitStore) open(rec contributorWaitRecord, now time.Time) (contributorWaitRecord, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, r := range st.records {
		if r.AnsweredAt == nil && sameWaitItem(r, rec.Contributor, rec.Kind, rec.Repo, rec.Number) {
			return r, false
		}
	}
	rec.ID = uuid.NewString()
	if rec.StartedAt.IsZero() {
		rec.StartedAt = now
	}
	rec.StartedAt = rec.StartedAt.UTC()
	rec.AnsweredAt = nil
	st.records = append(st.records, rec)
	st.pruneLocked(now)
	st.saveLocked()
	return rec, true
}

// answer sets answered_at on every open record the match selects and returns
// how many it closed. The records stay.
func (st *contributorWaitStore) answer(match func(contributorWaitRecord) bool, at time.Time) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	at = at.UTC()
	n := 0
	for i := range st.records {
		if st.records[i].AnsweredAt != nil || !match(st.records[i]) {
			continue
		}
		answered := at
		st.records[i].AnsweredAt = &answered
		n++
	}
	if n > 0 {
		st.saveLocked()
	}
	return n
}

// list returns one contributor's records, oldest start first (newest wait
// last). Open ones always; answered ones only with includeAnswered, and then
// only those answered at or after since when hasSince.
func (st *contributorWaitStore) list(contributor string, includeAnswered, hasSince bool, since time.Time) []contributorWaitRecord {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []contributorWaitRecord{}
	for _, r := range st.records {
		if !strings.EqualFold(r.Contributor, contributor) {
			continue
		}
		if r.AnsweredAt != nil {
			if !includeAnswered || (hasSince && r.AnsweredAt.Before(since)) {
				continue
			}
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// contributorWaits returns the server's store, creating it on first use.
func (s *Server) contributorWaits() *contributorWaitStore {
	s.contributorWaitsMu.Lock()
	defer s.contributorWaitsMu.Unlock()
	if s.contributorWaitsStore == nil {
		s.contributorWaitsStore = newContributorWaitStore(contributorWaitingFile, taskLedgerPersistenceEnabled, s.logger)
	}
	return s.contributorWaitsStore
}

func waitSummary(kind string) string {
	if kind == contribWaitKindReview {
		return contribWaitSummaryReview
	}
	return contribWaitSummaryQuestion
}

// openContributorWait books a wait for a registered contributor.
func (s *Server) openContributorWait(kind, contributor, repo string, number int, url string, at time.Time) {
	contributor, repo = strings.TrimSpace(contributor), strings.TrimSpace(repo)
	if s == nil || contributor == "" || repo == "" || number <= 0 {
		return
	}
	s.contributorWaits().open(contributorWaitRecord{
		Kind:        kind,
		Contributor: contributor,
		Hive:        s.publicHiveName(),
		Repo:        repo,
		Number:      number,
		URL:         strings.TrimSpace(url),
		Summary:     waitSummary(kind),
		StartedAt:   at,
	}, time.Now())
}

// handleContributorWaiting serves GET /api/v1/contributor/me/waiting. It is
// authenticated by the contributor registration token (as /api/contribute/token
// is) and returns only the caller's own records: the contributor is read from
// the token, never from the request.
func (s *Server) handleContributorWaiting(w http.ResponseWriter, r *http.Request) {
	p, reason := authenticateContributorToken(registrationTokenFromAuthorization(r), s.contributorTokenPolicy())
	if p == nil {
		jsonError(w, reason, http.StatusUnauthorized)
		return
	}
	if p.TrustTier == contributorTierRevoked {
		jsonError(w, "Access has been revoked", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	includeAnswered := false
	if v := strings.TrimSpace(q.Get("include_answered")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			jsonError(w, "include_answered must be 1 or true", http.StatusBadRequest)
			return
		}
		includeAnswered = b
	}
	var since time.Time
	hasSince := false
	if v := strings.TrimSpace(q.Get("since")); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			jsonError(w, "since must be an RFC 3339 timestamp", http.StatusBadRequest)
			return
		}
		since, hasSince = t, true
	}
	items := s.contributorWaits().list(p.GitHubUsername, includeAnswered, hasSince, since)
	jsonResponse(w, map[string]any{
		"schema":      contributorWaitingSchema,
		"hive":        s.publicHiveName(),
		"contributor": p.GitHubUsername,
		"items":       items,
	})
}
