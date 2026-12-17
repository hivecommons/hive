package fleetreport

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
)

// DefaultOutboxPath is where a hive keeps reports it could not deliver.
const DefaultOutboxPath = "/data/selfreport-outbox.json"

const (
	// OutboxMaxEntries bounds the queue; the oldest entry is dropped first.
	OutboxMaxEntries = 50
	// OutboxMaxAge drops an entry nobody delivered or exported for this long.
	OutboxMaxAge = 30 * 24 * time.Hour
	// outboxMaxErrorLen bounds the stored delivery error.
	outboxMaxErrorLen = 300
	outboxFilePerm    = 0o600
	outboxDirPerm     = 0o755
)

// OutboxEntry is one report the hive built but could not write upstream (no
// write access to the report repo, no hub relay, or both failing). The body is
// the same scrubbed body the publisher would have sent, so an operator can
// export it and file it by hand. It never holds credentials.
type OutboxEntry struct {
	Fingerprint   string    `json:"fingerprint"`
	Class         string    `json:"class,omitempty"`
	Title         string    `json:"title"`
	Body          string    `json:"body"`
	Labels        []string  `json:"labels,omitempty"`
	QueuedAt      time.Time `json:"queued_at"`
	LastAttemptAt time.Time `json:"last_attempt_at"`
	Attempts      int       `json:"attempts"`
	LastError     string    `json:"last_error,omitempty"`
}

// Outbox is the fail-open local queue of undelivered self-reports. A failed
// write never loses the report: it stays here, visible on the dashboard and
// exportable with `hivectl selfreport export`, until a later write succeeds.
type Outbox struct {
	mu   sync.Mutex
	path string
}

// NewOutbox returns an outbox persisted at path ("" = DefaultOutboxPath).
func NewOutbox(path string) *Outbox {
	if path == "" {
		path = DefaultOutboxPath
	}
	return &Outbox{path: path}
}

// Add queues report, or refreshes its entry (one per fingerprint) with the
// latest delivery error.
func (o *Outbox) Add(report Report, cause error, now time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	entries, err := o.load()
	if err != nil {
		return err
	}
	msg := ""
	if cause != nil {
		msg = logscrub.ScrubString(cause.Error(), logscrub.WithMarkers())
		if len(msg) > outboxMaxErrorLen {
			msg = msg[:outboxMaxErrorLen]
		}
	}
	found := false
	for i := range entries {
		if entries[i].Fingerprint != report.Fingerprint {
			continue
		}
		entries[i].Title, entries[i].Body, entries[i].Labels = report.Title, report.Body, report.Labels
		entries[i].Attempts++
		entries[i].LastAttemptAt, entries[i].LastError = now.UTC(), msg
		found = true
		break
	}
	if !found {
		entries = append(entries, OutboxEntry{
			Fingerprint: report.Fingerprint, Class: report.Class, Title: report.Title, Body: report.Body,
			Labels: report.Labels, QueuedAt: now.UTC(), LastAttemptAt: now.UTC(), Attempts: 1, LastError: msg,
		})
	}
	return o.save(prune(entries, now))
}

// Remove drops the entry for fingerprint after a successful delivery.
func (o *Outbox) Remove(fingerprint string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	entries, err := o.load()
	if err != nil || len(entries) == 0 {
		return err
	}
	kept := entries[:0]
	for _, e := range entries {
		if e.Fingerprint != fingerprint {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(entries) {
		return nil
	}
	return o.save(kept)
}

// List returns the queued reports, oldest first.
func (o *Outbox) List() ([]OutboxEntry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.load()
}

func (o *Outbox) load() ([]OutboxEntry, error) {
	data, err := os.ReadFile(o.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []OutboxEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func (o *Outbox) save(entries []OutboxEntry) error {
	if len(entries) == 0 {
		if err := os.Remove(o.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(o.path), outboxDirPerm); err != nil {
		return err
	}
	tmp := o.path + ".tmp"
	if err := os.WriteFile(tmp, data, outboxFilePerm); err != nil {
		return err
	}
	return os.Rename(tmp, o.path)
}

// prune drops entries older than OutboxMaxAge, then the oldest beyond the cap.
func prune(entries []OutboxEntry, now time.Time) []OutboxEntry {
	kept := entries[:0]
	for _, e := range entries {
		if now.Sub(e.QueuedAt) <= OutboxMaxAge {
			kept = append(kept, e)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].QueuedAt.Before(kept[j].QueuedAt) })
	if len(kept) > OutboxMaxEntries {
		kept = kept[len(kept)-OutboxMaxEntries:]
	}
	return kept
}
