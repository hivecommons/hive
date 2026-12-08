package github

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/sentinel"
)

// Sentinel release feedback (hivecommons/hive#22233, #22246, #22247).
//
// When a maintainer releases a sentinel hold as reviewed-benign (removes
// the alert label after review, or approves the head from the dashboard),
// the sweep records one entry per refinable flagged path: the sensitive
// path, the normalized change shape of its diff, the head SHA and the
// releasing maintainer. The dashboard Security tab groups these records
// into proposed rule refinements ("do not alert on <shape> under <path>")
// a maintainer confirms or dismisses; a confirmed refinement is written to
// the sentinel config and can be reverted from the same tab. Recording
// itself changes no alert decision: this store only observes.

// SentinelReleaseRecord is one maintainer release of a sentinel hold as the
// feedback loop recorded it: repo#number at head, one flagged path, its
// normalized change shape and the maintainer who released the hold.
type SentinelReleaseRecord struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	Head       string    `json:"head"`
	Path       string    `json:"path"`
	Shape      string    `json:"shape"`
	ReleasedBy string    `json:"released_by"`
	At         time.Time `json:"at"`
}

// SentinelReleaseDismissal remembers a (path, shape) proposal a maintainer
// dismissed on the Security tab, so the same releases are not proposed
// again.
type SentinelReleaseDismissal struct {
	Path  string    `json:"path"`
	Shape string    `json:"shape"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at"`
}

// maxSentinelReleaseRecords bounds the recorded corpus; the proposals the
// Security tab shows are grouped, so the cap bounds raw records, not
// proposals.
const maxSentinelReleaseRecords = 500

// sentinelReleaseStore is the in-process record of maintainer releases and
// dismissed proposals, with optional JSON persistence (SetSentinelReleasesPath)
// in the same shape as the sentinel heads map: an unreadable or malformed
// file is logged and treated as empty, every change is written atomically.
type sentinelReleaseStore struct {
	mu        sync.Mutex
	records   []SentinelReleaseRecord
	dismissed []SentinelReleaseDismissal
	seeded    bool
	path      string
	logger    *slog.Logger
}

// seedSentinelReleases are the two releases cited in #22233 that seed the
// corpus (#22246): both were line-by-line maintainer reviews of
// sensitive_path holds whose change shape was benign.
func seedSentinelReleases() []SentinelReleaseRecord {
	return []SentinelReleaseRecord{
		{
			Repo:       "hivecommons/hive",
			Number:     22173,
			Head:       "c01691d6fc7cd6ade2c7aeed18bb4bb15868e029",
			Path:       "discord/package.json",
			Shape:      sentinel.ShapePackageJSONScriptsOnly,
			ReleasedBy: "clubanderson",
			At:         time.Date(2026, 12, 7, 22, 35, 20, 0, time.UTC),
		},
		{
			Repo:       "hivecommons/pluk",
			Number:     542,
			Head:       "7d0c621c2bd1f8d4c1c272f68e4006ca4c37a01e",
			Path:       ".github/workflows/mutation.yml",
			Shape:      sentinel.ShapeWorkflowNonPermission,
			ReleasedBy: "clubanderson",
			At:         time.Date(2026, 12, 7, 22, 35, 29, 0, time.UTC),
		},
	}
}

// ensureSeedsLocked adds the seed releases once, through the same
// de-duplicating record path as a live observation, so the corpus always
// opens with the two evidence releases of #22233 whether or not a state
// file exists.
func (s *sentinelReleaseStore) ensureSeedsLocked() {
	if s.seeded {
		return
	}
	s.seeded = true
	for _, seed := range seedSentinelReleases() {
		s.recordLocked(seed)
	}
}

// recordLocked appends rec unless repo#number at head already recorded a
// entry for the same path, capping the corpus.
func (s *sentinelReleaseStore) recordLocked(rec SentinelReleaseRecord) {
	for _, have := range s.records {
		if strings.EqualFold(have.Repo, rec.Repo) && have.Number == rec.Number &&
			strings.EqualFold(have.Head, rec.Head) && have.Path == rec.Path {
			return
		}
	}
	s.records = append(s.records, rec)
	if len(s.records) > maxSentinelReleaseRecords {
		s.records = append([]SentinelReleaseRecord(nil), s.records[len(s.records)-maxSentinelReleaseRecords:]...)
	}
}

// record remembers one maintainer release and persists it.
func (s *sentinelReleaseStore) record(rec SentinelReleaseRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSeedsLocked()
	s.recordLocked(rec)
	s.saveLocked()
}

// dismiss remembers a dismissed (path, shape) proposal and persists it.
func (s *sentinelReleaseStore) dismiss(path, shape, by string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSeedsLocked()
	for _, d := range s.dismissed {
		if d.Path == path && d.Shape == shape {
			return
		}
	}
	s.dismissed = append(s.dismissed, SentinelReleaseDismissal{Path: path, Shape: shape, By: by, At: at})
	s.saveLocked()
}

// snapshot returns a copy of the recorded releases, oldest first.
func (s *sentinelReleaseStore) snapshot() []SentinelReleaseRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSeedsLocked()
	return append([]SentinelReleaseRecord(nil), s.records...)
}

// dismissals returns a copy of the dismissed (path, shape) proposals.
func (s *sentinelReleaseStore) dismissals() []SentinelReleaseDismissal {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSeedsLocked()
	return append([]SentinelReleaseDismissal(nil), s.dismissed...)
}

// sentinelReleaseState is the persisted JSON document.
type sentinelReleaseState struct {
	Records   []SentinelReleaseRecord    `json:"records"`
	Dismissed []SentinelReleaseDismissal `json:"dismissed"`
}

// setPath installs the persistence path and loads whatever it holds, then
// re-adds the seeds: a state file written before a path was recorded, or
// by an older build, still opens with the seed corpus. An unreadable or
// malformed file is logged and treated as empty.
func (s *sentinelReleaseStore) setPath(path string, logger *slog.Logger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = strings.TrimSpace(path)
	s.logger = logger
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warn("sentinel releases: state file unreadable; starting from the seeds", "path", s.path, "error", err)
		}
		return
	}
	var loaded sentinelReleaseState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		if logger != nil {
			logger.Warn("sentinel releases: state file malformed; starting from the seeds", "path", s.path, "error", err)
		}
		return
	}
	s.records = loaded.Records
	s.dismissed = loaded.Dismissed
	s.ensureSeedsLocked()
	s.saveLocked()
}

// saveLocked writes the store to path atomically; no path is a no-op.
func (s *sentinelReleaseStore) saveLocked() {
	if s.path == "" {
		return
	}
	raw, err := json.Marshal(sentinelReleaseState{Records: s.records, Dismissed: s.dismissed})
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	err = os.WriteFile(tmp, raw, 0o644)
	if err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err != nil && s.logger != nil {
		s.logger.Warn("sentinel releases: state file write failed", "path", s.path, "error", err)
	}
}

// SetSentinelReleasesPath persists the release-feedback records and
// dismissed proposals at path (loaded now, written on every change) so a
// restart or client rebuild keeps the corpus the Security tab proposes
// from. Empty disables persistence; the seeds are always present either
// way.
func (c *Client) SetSentinelReleasesPath(path string) {
	if c == nil {
		return
	}
	c.sentinelReleases.setPath(path, c.logger)
}

// SentinelReleaseRecords returns the maintainer releases recorded so far,
// seeds first, oldest first. It is the Security tab's read of the corpus.
func (c *Client) SentinelReleaseRecords() []SentinelReleaseRecord {
	if c == nil {
		return nil
	}
	return c.sentinelReleases.snapshot()
}

// RecordSentinelRelease adds one maintainer release to the corpus
// (de-duplicated, persisted when a path is set). The sweep's own
// observations reach the store through noteSentinelRelease; this is the
// same write for composition roots and tests feeding it directly.
func (c *Client) RecordSentinelRelease(rec SentinelReleaseRecord) {
	if c == nil {
		return
	}
	c.sentinelReleases.record(rec)
}

// SentinelRefinementDismissals returns the (path, shape) proposals a
// maintainer dismissed.
func (c *Client) SentinelRefinementDismissals() []SentinelReleaseDismissal {
	if c == nil {
		return nil
	}
	return c.sentinelReleases.dismissals()
}

// DismissSentinelRefinement remembers that a maintainer dismissed the
// (path, shape) proposal, so it is not offered again for the releases
// already recorded.
func (c *Client) DismissSentinelRefinement(path, shape, by string) {
	if c == nil {
		return
	}
	c.sentinelReleases.dismiss(strings.TrimSpace(path), strings.TrimSpace(shape), by, time.Now())
}

// noteSentinelRelease records the (path, shape) pair of every refinable
// flagged path of a hold released at head (#22246). Only sensitive_path
// findings are considered, and only paths whose normalized shape is
// refinable: behavior-class detections (credential paths, privilege
// escalation, secret exposure, remote code execution) have no shape and
// are never recorded. It is strictly observe-only: a failure is logged and
// never changes the sweep's outcome.
func (c *Client) noteSentinelRelease(displayRepo string, pr *gh.PullRequest, findings []sentinel.Finding, files []sentinel.File, head, releasedBy string, at time.Time) []SentinelReleaseRecord {
	if c == nil || pr == nil {
		return nil
	}
	byFile := make(map[string]sentinel.File, len(files))
	for _, f := range files {
		byFile[f.Path] = f
	}
	var out []SentinelReleaseRecord
	for _, f := range findings {
		if f.Rule != sentinel.RuleSensitivePath {
			continue
		}
		for _, p := range f.Paths {
			file, ok := byFile[p]
			if !ok {
				continue
			}
			shape := sentinel.ReleaseShape(file)
			if shape == "" {
				// Not refinable (behavior-class path, unclassifiable
				// diff): never recorded, never proposed.
				continue
			}
			rec := SentinelReleaseRecord{
				Repo:       displayRepo,
				Number:     pr.GetNumber(),
				Head:       head,
				Path:       p,
				Shape:      shape,
				ReleasedBy: strings.TrimSpace(releasedBy),
				At:         at,
			}
			c.sentinelReleases.record(rec)
			out = append(out, rec)
		}
	}
	return out
}

// resolveSentinelReleaser names the maintainer behind a release the sweep
// already accepted through the alert comment for the exact head
// (sentinelClearedByMaintainer): the label was removed after review, by a
// person directly or through a dashboard approval bound to this head. Best
// effort: an empty login is recorded as-is rather than costing the sweep
// its quiet path.
func (c *Client) resolveSentinelReleaser(ctx context.Context, owner, repo string, number int, head, label string) string {
	cleared, actor, err := c.sentinelClearedAfterLatestPush(ctx, owner, repo, number, head, label)
	if err != nil {
		c.logger.Warn("sentinel: naming the releaser of a cleared head failed; recording without a login", "repo", owner+"/"+repo, "number", number, "error", err)
		return ""
	}
	if cleared {
		return actor
	}
	releasedBy, err := c.sentinelReleasedByDashboardApproval(ctx, owner, repo, number, head)
	if err != nil {
		c.logger.Warn("sentinel: naming the dashboard releaser of a cleared head failed; recording without a login", "repo", owner+"/"+repo, "number", number, "error", err)
		return ""
	}
	return releasedBy
}
