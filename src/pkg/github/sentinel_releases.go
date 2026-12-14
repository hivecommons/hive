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
	"github.com/hivecommons/hive/pkg/config"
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
//
// Opt-in auto-refinement (#22248, sentinel.auto_refine, default off) is
// the one exception: once maintainers have released holds of the same
// (path, shape) at N distinct heads (re-releases of one head count once),
// the pair is refined automatically, up to a hard cap of pairs. Every
// automatic refinement is journaled here with the releases that backed it
// and can be reverted from the Security tab; a reverted pair needs N new
// releases at distinct heads before it is refined again. Releases of holds
// that carried a behavior-class finding never count, and neither do
// releases recorded before the behavior class was assessed.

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
	// BehaviorClass is set when the released hold also carried a
	// behavior-class finding (any rule other than sensitive_path). Such a
	// release is still proposed for a maintainer's decision but never
	// counts toward automatic refinement (#22248).
	BehaviorClass bool `json:"behavior_class,omitempty"`
	// BehaviorAssessed is set when the recorder knew whether the hold
	// carried a behavior-class finding, i.e. BehaviorClass is meaningful.
	// Records written before #22248 lack both fields, so a
	// missing behavior_class there means "unknown", not "none": such a
	// record never counts toward automatic refinement.
	BehaviorAssessed bool `json:"behavior_assessed,omitempty"`
}

// SentinelAutoRefinement is one journal entry of opt-in auto-refinement
// (#22248): the (path, shape) pair refined, when, and the releases at
// distinct heads that backed it. RevertedAt is set when a maintainer
// reverted it from the Security tab; a reverted entry stays in the journal
// and no longer applies.
type SentinelAutoRefinement struct {
	Path       string                  `json:"path"`
	Shape      string                  `json:"shape"`
	AppliedAt  time.Time               `json:"applied_at"`
	Releases   []SentinelReleaseRecord `json:"releases"`
	RevertedAt *time.Time              `json:"reverted_at,omitempty"`
	RevertedBy string                  `json:"reverted_by,omitempty"`
}

// Active reports whether the automatic refinement still applies.
func (a SentinelAutoRefinement) Active() bool { return a.RevertedAt == nil }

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
	auto      []SentinelAutoRefinement
	seeded    bool
	path      string
	logger    *slog.Logger
}

// seedSentinelReleases are the two releases cited in #22233 that seed the
// corpus (#22246): both were line-by-line maintainer reviews of
// sensitive_path holds whose change shape was benign. #22233 records that
// neither hold carried a behavior-class finding, so the seeds are assessed.
func seedSentinelReleases() []SentinelReleaseRecord {
	return []SentinelReleaseRecord{
		{
			Repo:             "hivecommons/hive",
			Number:           22173,
			Head:             "c01691d6fc7cd6ade2c7aeed18bb4bb15868e029",
			Path:             "discord/package.json",
			Shape:            sentinel.ShapePackageJSONScriptsOnly,
			ReleasedBy:       "clubanderson",
			BehaviorAssessed: true,
			At:               time.Date(2026, 12, 7, 22, 35, 20, 0, time.UTC),
		},
		{
			Repo:             "hivecommons/pluk",
			Number:           542,
			Head:             "7d0c621c2bd1f8d4c1c272f68e4006ca4c37a01e",
			Path:             ".github/workflows/mutation.yml",
			Shape:            sentinel.ShapeWorkflowNonPermission,
			ReleasedBy:       "clubanderson",
			BehaviorAssessed: true,
			At:               time.Date(2026, 12, 7, 22, 35, 29, 0, time.UTC),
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
		// A seed loaded from a state file written before #22248 lacks
		// behavior_assessed; the seed's own assessment is known, so carry
		// it onto the loaded copy that de-duplication keeps.
		for i := range s.records {
			if s.records[i].sameRelease(seed) {
				s.records[i].BehaviorAssessed = true
				s.records[i].BehaviorClass = false
			}
		}
		s.recordLocked(seed)
	}
}

// sameRelease reports whether r and o record the same path of the same
// repo#number release at the same head.
func (r SentinelReleaseRecord) sameRelease(o SentinelReleaseRecord) bool {
	return strings.EqualFold(r.Repo, o.Repo) && r.Number == o.Number &&
		strings.EqualFold(r.Head, o.Head) && r.Path == o.Path
}

// recordLocked appends rec unless repo#number at head already recorded a
// entry for the same path, capping the corpus.
func (s *sentinelReleaseStore) recordLocked(rec SentinelReleaseRecord) {
	for _, have := range s.records {
		if have.sameRelease(rec) {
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

// sentinelReleaseKey is the (path, shape) grouping key.
func sentinelReleaseKey(path, shape string) string {
	return strings.TrimSpace(path) + "\x00" + strings.TrimSpace(shape)
}

// autoRefineLocked applies opt-in auto-refinement (#22248) to the recorded
// corpus and returns the pairs refined by this call. Nothing happens unless
// policy.Enabled. A pair is eligible when its shape is refinable, it is not
// dismissed, confirmed (manual) or already auto-refined, and releases at
// MinReleases distinct heads support it; releases of holds that carried a
// behavior-class finding never count, nor do releases recorded before that
// was assessed (no behavior_assessed), and after a revert only releases
// recorded later count. No more than MaxShapes pairs are ever active.
func (s *sentinelReleaseStore) autoRefineLocked(policy config.SentinelAutoRefine, confirmed []sentinel.Refinement, now time.Time) []SentinelAutoRefinement {
	if !policy.Enabled {
		return nil
	}
	need := policy.MinReleasesOrDefault()
	limit := policy.MaxShapesOrDefault()
	refinable := map[string]bool{}
	for _, shape := range sentinel.RefinableShapes {
		refinable[shape] = true
	}
	skip := map[string]bool{}
	for _, d := range s.dismissed {
		skip[sentinelReleaseKey(d.Path, d.Shape)] = true
	}
	for _, r := range confirmed {
		skip[sentinelReleaseKey(r.Path, r.Shape)] = true
	}
	active := 0
	revertedAt := map[string]time.Time{}
	for _, a := range s.auto {
		key := sentinelReleaseKey(a.Path, a.Shape)
		if a.Active() {
			active++
			skip[key] = true
			continue
		}
		if a.RevertedAt.After(revertedAt[key]) {
			revertedAt[key] = *a.RevertedAt
		}
	}
	if active >= limit {
		return nil
	}
	var order []string
	support := map[string][]SentinelReleaseRecord{}
	heads := map[string]map[string]bool{}
	for _, rec := range s.records {
		key := sentinelReleaseKey(rec.Path, rec.Shape)
		head := strings.ToLower(strings.TrimSpace(rec.Head))
		if skip[key] || !rec.BehaviorAssessed || rec.BehaviorClass || head == "" || !refinable[strings.TrimSpace(rec.Shape)] {
			continue
		}
		if at, ok := revertedAt[key]; ok && !rec.At.After(at) {
			continue
		}
		if heads[key] == nil {
			heads[key] = map[string]bool{}
			order = append(order, key)
		}
		if heads[key][head] {
			// N consistent releases means N distinct heads, not N
			// re-releases of one shape at one head.
			continue
		}
		heads[key][head] = true
		support[key] = append(support[key], rec)
	}
	var applied []SentinelAutoRefinement
	for _, key := range order {
		if active >= limit {
			if s.logger != nil {
				s.logger.Warn("sentinel auto-refine: cap reached; pair left for a maintainer's confirmation", "max_shapes", limit, "pair", strings.ReplaceAll(key, "\x00", " / "))
			}
			continue
		}
		recs := support[key]
		if len(recs) < need {
			continue
		}
		entry := SentinelAutoRefinement{
			Path:      strings.TrimSpace(recs[0].Path),
			Shape:     strings.TrimSpace(recs[0].Shape),
			AppliedAt: now,
			Releases:  append([]SentinelReleaseRecord(nil), recs...),
		}
		s.auto = append(s.auto, entry)
		applied = append(applied, entry)
		active++
	}
	if len(applied) > 0 {
		s.saveLocked()
	}
	return applied
}

// autoRefine is autoRefineLocked under the store lock.
func (s *sentinelReleaseStore) autoRefine(policy config.SentinelAutoRefine, confirmed []sentinel.Refinement, now time.Time) []SentinelAutoRefinement {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSeedsLocked()
	return s.autoRefineLocked(policy, confirmed, now)
}

// activeAutoRefinements returns the automatic refinements that still apply,
// as evaluator refinements.
func (s *sentinelReleaseStore) activeAutoRefinements() []sentinel.Refinement {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sentinel.Refinement
	for _, a := range s.auto {
		if a.Active() {
			out = append(out, sentinel.Refinement{Path: a.Path, Shape: a.Shape})
		}
	}
	return out
}

// autoJournal returns a copy of the auto-refinement journal, oldest first.
func (s *sentinelReleaseStore) autoJournal() []SentinelAutoRefinement {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SentinelAutoRefinement, 0, len(s.auto))
	for _, a := range s.auto {
		a.Releases = append([]SentinelReleaseRecord(nil), a.Releases...)
		out = append(out, a)
	}
	return out
}

// revertAuto marks the active automatic refinement of (path, shape)
// reverted and persists it; it reports whether one was active.
func (s *sentinelReleaseStore) revertAuto(path, shape, by string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := sentinelReleaseKey(path, shape)
	reverted := false
	for i := range s.auto {
		if s.auto[i].Active() && sentinelReleaseKey(s.auto[i].Path, s.auto[i].Shape) == key {
			when := at
			s.auto[i].RevertedAt = &when
			s.auto[i].RevertedBy = by
			reverted = true
		}
	}
	if reverted {
		s.saveLocked()
	}
	return reverted
}

// sentinelReleaseState is the persisted JSON document.
type sentinelReleaseState struct {
	Records   []SentinelReleaseRecord    `json:"records"`
	Dismissed []SentinelReleaseDismissal `json:"dismissed"`
	// AutoRefinements is the opt-in auto-refinement journal (#22248).
	AutoRefinements []SentinelAutoRefinement `json:"auto_refinements,omitempty"`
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
	s.auto = loaded.AutoRefinements
	s.ensureSeedsLocked()
	s.saveLocked()
}

// saveLocked writes the store to path atomically; no path is a no-op.
func (s *sentinelReleaseStore) saveLocked() {
	if s.path == "" {
		return
	}
	raw, err := json.Marshal(sentinelReleaseState{Records: s.records, Dismissed: s.dismissed, AutoRefinements: s.auto})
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

// SentinelAutoRefinements returns the opt-in auto-refinement journal
// (#22248), active and reverted entries alike, each with the releases at
// distinct heads that backed it. It is the Security tab's read.
func (c *Client) SentinelAutoRefinements() []SentinelAutoRefinement {
	if c == nil {
		return nil
	}
	return c.sentinelReleases.autoJournal()
}

// RevertSentinelAutoRefinement reverts the active automatic refinement of
// (path, shape) on a maintainer's request from the Security tab, keeping
// the journal entry with who reverted it and when. It reports whether an
// automatic refinement was active for the pair. The alert returns on the
// next sweep, and the pair needs N new releases at distinct heads before
// it can be auto-refined again.
func (c *Client) RevertSentinelAutoRefinement(path, shape, by string) bool {
	if c == nil {
		return false
	}
	return c.sentinelReleases.revertAuto(strings.TrimSpace(path), strings.TrimSpace(shape), strings.TrimSpace(by), time.Now())
}

// ApplySentinelAutoRefine runs opt-in auto-refinement over the recorded
// releases (#22248) and returns the pairs refined by this call. It does
// nothing unless policy.Enabled; confirmed names the maintainer-confirmed
// refinements, which are never duplicated. The sweep calls it after every
// recorded release; composition roots and tests may call it directly.
func (c *Client) ApplySentinelAutoRefine(policy config.SentinelAutoRefine, confirmed []sentinel.Refinement) []SentinelAutoRefinement {
	if c == nil {
		return nil
	}
	return c.sentinelReleases.autoRefine(policy, confirmed, time.Now())
}

// sentinelEvaluator is the evaluator config one sweep evaluation uses: the
// operator's block plus, only while sentinel.auto_refine is enabled, the
// automatic refinements still active. Turning auto-refinement off stops
// every automatic refinement from applying on the next evaluation.
func (c *Client) sentinelEvaluator(opts SentinelSweepOptions) sentinel.Config {
	cfg := opts.Evaluator
	if c == nil || !opts.AutoRefine.Enabled {
		return cfg
	}
	auto := c.sentinelReleases.activeAutoRefinements()
	if len(auto) == 0 {
		return cfg
	}
	cfg.Refinements = append(append([]sentinel.Refinement(nil), cfg.Refinements...), auto...)
	return cfg
}

// sentinelAutoRefineAfterRelease runs opt-in auto-refinement after a
// release recorded at least one (path, shape) pair. Observe-only like the
// recording: it never changes the outcome of the release itself, and the
// refinement it may apply takes effect from the next evaluation.
func (c *Client) sentinelAutoRefineAfterRelease(records []SentinelReleaseRecord, opts SentinelSweepOptions) []SentinelAutoRefinement {
	if c == nil || len(records) == 0 || !opts.AutoRefine.Enabled {
		return nil
	}
	return c.sentinelReleases.autoRefine(opts.AutoRefine, opts.Evaluator.Refinements, time.Now())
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
	behaviorClass := false
	for _, f := range findings {
		if f.Rule != sentinel.RuleSensitivePath {
			behaviorClass = true
		}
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
				Repo:             displayRepo,
				Number:           pr.GetNumber(),
				Head:             head,
				Path:             p,
				Shape:            shape,
				ReleasedBy:       strings.TrimSpace(releasedBy),
				At:               at,
				BehaviorClass:    behaviorClass,
				BehaviorAssessed: true,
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
