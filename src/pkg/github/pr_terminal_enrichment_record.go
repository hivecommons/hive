package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PRTerminalEnrichmentStatePath is where the historical PR enrichment worker
// keeps what it read for each recently merged or closed PR: the merger and
// the reviews. The settle scan re-queues every PR merged or closed in the last
// 72 hours on each boot; with this record the replay still runs every sink,
// but answers those reads from disk instead of spending about two GitHub
// calls per PR. /data is the hive's persistent volume.
const PRTerminalEnrichmentStatePath = "/data/pr-terminal-enrichment.json"

// terminalEnrichmentRecordVersion is the record's format. A file with any
// other version is ignored, which means every replayed PR is read again.
const terminalEnrichmentRecordVersion = 1

// terminalEnrichmentRecordMaxBytes bounds the file read at boot. A few hundred
// PRs with their reviews is well under a megabyte; a larger file is treated as
// unreadable (every PR is read again) and is replaced on the next write.
const terminalEnrichmentRecordMaxBytes = 4 << 20

// terminalEnrichmentEntry is what one PR's enrichment read, for one listing of
// it. It answers a later read only when the terminal event (state and its
// time), the PR's updated_at and the rest of the listed observation (Sum) are
// all unchanged: a PR reopened and closed again has a new closed_at, a review
// submitted after the merge moves updated_at, and a corrected listing changes
// Sum, so each of those is read again. Only successful reads are kept: an
// unknown merger is left empty, and reviews whose listing failed are absent.
type terminalEnrichmentEntry struct {
	State      string    `json:"state"`
	ObservedAt time.Time `json:"observed_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// Sum fingerprints every field sameObservation compares.
	Sum string `json:"sum"`
	// MergedBy is the merger prTerminalMergedBy resolved; empty when it was
	// not resolved (or the PR was closed without merging).
	MergedBy string `json:"merged_by,omitempty"`
	// Reviews is the observed-review list the review read returned; nil when
	// it was not read successfully, empty when the PR had none.
	Reviews *[]terminalEnrichmentReview `json:"reviews,omitempty"`
}

// terminalEnrichmentReview is a PRReviewObservation without the PR fields,
// which the entry's key already carries.
type terminalEnrichmentReview struct {
	ID          int64     `json:"id"`
	Reviewer    string    `json:"reviewer,omitempty"`
	Attribution string    `json:"attribution,omitempty"`
	State       string    `json:"state,omitempty"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type terminalEnrichmentRecordFile struct {
	Version int                                `json:"version"`
	PRs     map[string]terminalEnrichmentEntry `json:"prs"`
}

// terminalEnrichmentRecord is the persisted read results, keyed like the
// pending queue (lower(owner/repo)#number). With no path it is off: every read
// goes to the in-memory caches or GitHub, as before the record existed. The
// enrichment worker uses it and saves it after each batch, so its file I/O
// never holds up the claim scan that fills the queue. A client that has a
// path but no started worker (the synchronous path) may read it on the
// scan's own stack and never saves it; production sets the path right
// before starting the worker.
type terminalEnrichmentRecord struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	dirty   bool
	failing bool
	prs     map[string]terminalEnrichmentEntry
}

// SetPRTerminalEnrichmentStatePath sets where the historical PR enrichment
// worker persists what it read (normally PRTerminalEnrichmentStatePath).
// Empty, the default, keeps nothing, as tests and standalone clients expect.
func (c *Client) SetPRTerminalEnrichmentStatePath(path string) {
	if c == nil {
		return
	}
	r := &c.prTerminalEnrichment.record
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.path == path {
		// Reconfiguring a client re-applies every hook; keep what this
		// process has recorded and not yet written.
		return
	}
	r.path = path
	r.loaded = false
	r.dirty = false
	r.prs = nil
}

// observationSum fingerprints the fields sameObservation compares, so an
// entry answers only for the listing it was read under.
func (t terminalEnrichmentTask) observationSum() string {
	o := t.observation
	ts := func(v time.Time) string { return v.UTC().Format(time.RFC3339Nano) }
	issues := make([]string, len(o.Issues))
	for i, n := range o.Issues {
		issues[i] = strconv.Itoa(n)
	}
	h := sha256.New()
	for _, part := range []string{
		o.Repo, strconv.Itoa(o.Number), o.State, ts(o.ObservedAt), ts(t.updatedAt),
		t.identity.AIAuthor, t.identity.AppLogin, t.mergedBy, o.Actor, o.Attribution,
		ts(o.CreatedAt), o.URL, strings.Join(issues, ","),
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (t terminalEnrichmentTask) recordEntry() terminalEnrichmentEntry {
	return terminalEnrichmentEntry{
		State: t.observation.State, ObservedAt: t.observation.ObservedAt, UpdatedAt: t.updatedAt,
		Sum: t.observationSum(),
	}
}

func (e terminalEnrichmentEntry) sameListing(o terminalEnrichmentEntry) bool {
	return e.Sum == o.Sum && e.State == o.State && e.ObservedAt.Equal(o.ObservedAt) && e.UpdatedAt.Equal(o.UpdatedAt)
}

func (e terminalEnrichmentEntry) equal(o terminalEnrichmentEntry) bool {
	if !e.sameListing(o) || e.MergedBy != o.MergedBy || (e.Reviews == nil) != (o.Reviews == nil) {
		return false
	}
	if e.Reviews == nil {
		return true
	}
	a, b := *e.Reviews, *o.Reviews
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Reviewer != b[i].Reviewer || a[i].Attribution != b[i].Attribution ||
			a[i].State != b[i].State || !a[i].SubmittedAt.Equal(b[i].SubmittedAt) {
			return false
		}
	}
	return true
}

// terminalEnrichmentRecordFor returns the persisted reads for this exact
// listing of the task's PR, if any.
func (c *Client) terminalEnrichmentRecordFor(task terminalEnrichmentTask) (terminalEnrichmentEntry, bool) {
	r := &c.prTerminalEnrichment.record
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.path == "" {
		return terminalEnrichmentEntry{}, false
	}
	c.loadTerminalEnrichmentRecordLocked()
	e, ok := r.prs[task.key()]
	if !ok || !e.sameListing(task.recordEntry()) {
		return terminalEnrichmentEntry{}, false
	}
	return e, true
}

// seedTerminalPRReviews puts recorded reviews into the per-client review
// cache when it has nothing for this listing, so emitTerminalPRReviews serves
// them (and runs the sink for each) instead of listing them from GitHub. It
// returns 1 when the record answered the read.
func (c *Client) seedTerminalPRReviews(task terminalEnrichmentTask, reviews []terminalEnrichmentReview) int {
	key, now := task.key(), time.Now()
	if _, ok := c.prTerminalReviews.get(key, task.updatedAt, now); ok {
		return 0
	}
	out := make([]PRReviewObservation, 0, len(reviews))
	for _, r := range reviews {
		out = append(out, PRReviewObservation{
			Repo: task.observation.Repo, Number: task.observation.Number, ReviewID: r.ID,
			Reviewer: r.Reviewer, Attribution: r.Attribution, State: r.State, SubmittedAt: r.SubmittedAt,
		})
	}
	c.prTerminalReviews.put(key, task.updatedAt, out, now)
	return 1
}

// recordTerminalEnrichment keeps what this enrichment read successfully: the
// merger when it was resolved, and the reviews when their read succeeded
// (they are then in the review cache under this listing). Nothing is written
// when the entry is unchanged.
func (c *Client) recordTerminalEnrichment(task terminalEnrichmentTask, actor string, reviewsOK bool) {
	r := &c.prTerminalEnrichment.record
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.path == "" {
		return
	}
	c.loadTerminalEnrichmentRecordLocked()
	e := task.recordEntry()
	if task.observation.State == PRStateMerged && actor != "" {
		e.MergedBy = actor
	}
	if reviewsOK && c.prReviewObserved() != nil {
		if cached, ok := c.prTerminalReviews.get(task.key(), task.updatedAt, time.Now()); ok {
			reviews := make([]terminalEnrichmentReview, 0, len(cached))
			for _, o := range cached {
				reviews = append(reviews, terminalEnrichmentReview{
					ID: o.ReviewID, Reviewer: o.Reviewer, Attribution: o.Attribution, State: o.State, SubmittedAt: o.SubmittedAt,
				})
			}
			e.Reviews = &reviews
		}
	}
	if e.MergedBy == "" && e.Reviews == nil {
		return
	}
	if prev, ok := r.prs[task.key()]; ok && prev.equal(e) {
		return
	}
	r.prs[task.key()] = e
	r.dirty = true
}

// loadTerminalEnrichmentRecordLocked reads the record once. A missing file,
// an unreadable or oversized one, or an unknown version starts empty, so every
// replayed PR is read again. Entries past the settle window are dropped.
func (c *Client) loadTerminalEnrichmentRecordLocked() {
	r := &c.prTerminalEnrichment.record
	if r.loaded {
		return
	}
	r.loaded = true
	r.prs = make(map[string]terminalEnrichmentEntry)
	data, err := readTerminalEnrichmentRecordFile(r.path, terminalEnrichmentRecordMaxBytes)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && c.logger != nil {
			c.logger.Warn("historical PR enrichment: record unreadable, reading every PR again", "path", r.path, "error", err)
		}
		return
	}
	var file terminalEnrichmentRecordFile
	if err := json.Unmarshal(data, &file); err != nil || file.Version != terminalEnrichmentRecordVersion {
		if c.logger != nil {
			reason := "unknown version " + strconv.Itoa(file.Version)
			if err != nil {
				reason = err.Error()
			}
			c.logger.Warn("historical PR enrichment: record unreadable, reading every PR again", "path", r.path, "error", reason)
		}
		return
	}
	cutoff := time.Now().Add(-mergedClaimScanWindow)
	for key, e := range file.PRs {
		if !e.ObservedAt.Before(cutoff) {
			r.prs[key] = e
		}
	}
	if c.logger != nil {
		c.logger.Info("historical PR enrichment: loaded record", "path", r.path, "prs", len(r.prs))
	}
}

func readTerminalEnrichmentRecordFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxBytes)
	}
	return data, nil
}

// saveTerminalEnrichmentRecord writes the record when an entry changed since
// the last write. Entries whose terminal event is older than the settle window
// are dropped first: the scan never replays them again. The file is written
// to a fresh temporary file beside it and renamed over it, so two writers
// (an old and a rebuilt client) never interleave. A failed write is logged
// once until a write succeeds; the next boot then reads again whatever the
// file is missing.
func (c *Client) saveTerminalEnrichmentRecord() {
	r := &c.prTerminalEnrichment.record
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.path == "" || !r.dirty {
		return
	}
	cutoff := time.Now().Add(-mergedClaimScanWindow)
	for key, e := range r.prs {
		if e.ObservedAt.Before(cutoff) {
			delete(r.prs, key)
		}
	}
	err := writeTerminalEnrichmentRecordFile(r.path, terminalEnrichmentRecordFile{Version: terminalEnrichmentRecordVersion, PRs: r.prs})
	if err != nil {
		if !r.failing && c.logger != nil {
			c.logger.Warn("historical PR enrichment: persisting record", "path", r.path, "error", err)
		}
		r.failing = true
		return
	}
	r.failing = false
	r.dirty = false
}

func writeTerminalEnrichmentRecordFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		// Same mode as the neighbouring /data state files.
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}
