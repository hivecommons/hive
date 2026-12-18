package consolediag

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/logread"
)

const (
	segmentPrefix   = "seg-"
	segmentSuffix   = ".jsonl"
	metaFileName    = "meta.json"
	segmentMaxBytes = 1 << 20
)

// Options configures a Store. Zero values take the defaults.
type Options struct {
	MaxAge                time.Duration
	MaxBytes              int
	QuotaRecordsPerMinute int
	QuotaBytesPerMinute   int
	MaxScanRecords        int
	// Secrets returns a scrubber for this hive's own secret values; it is
	// applied on ingest and on read. Nil redacts no own values (credential
	// shapes are still redacted).
	Secrets func() *logread.SecretScrubber
	Now     func() time.Time
}

func (o Options) withDefaults() Options {
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.QuotaRecordsPerMinute <= 0 {
		o.QuotaRecordsPerMinute = DefaultQuotaRecordsPerMinute
	}
	if o.QuotaBytesPerMinute <= 0 {
		o.QuotaBytesPerMinute = DefaultQuotaBytesPerMinute
	}
	if o.MaxScanRecords <= 0 {
		o.MaxScanRecords = DefaultMaxScanRecords
	}
	return o
}

// Store is the bounded diagnostic store. Retained records are held in memory
// (bounded by MaxBytes) and appended to JSONL segments in dir, so a hub
// restart reloads them.
type Store struct {
	mu   sync.Mutex
	dir  string
	opts Options

	records []Record
	bytes   int
	nextID  uint64
	// evictedThrough is the highest record id dropped by retention; records
	// with an id at or below it are gone.
	evictedThrough uint64

	lastSeq map[string]seqMark
	quota   map[string]*quotaWindow
	clients map[string]ClientState

	seg        *os.File
	segBytes   int
	persistErr string
}

type seqMark struct {
	seq  uint64
	seen time.Time
}

type quotaWindow struct {
	start   time.Time
	records int
	bytes   int
}

type metaFile struct {
	NextID         uint64        `json:"next_id"`
	EvictedThrough uint64        `json:"evicted_through"`
	Clients        []ClientState `json:"clients,omitempty"`
}

// Open loads (or creates) the store in dir. A store whose directory cannot be
// written still serves reads and ingests in memory, and reports the failure.
func Open(dir string, opts Options) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("consolediag: no directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("consolediag: %w", err)
	}
	s := &Store{
		dir:     dir,
		opts:    opts.withDefaults(),
		nextID:  1,
		lastSeq: map[string]seqMark{},
		quota:   map[string]*quotaWindow{},
		clients: map[string]ClientState{},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.evictLocked()
	s.mu.Unlock()
	return s, nil
}

func (s *Store) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) load() error {
	if raw, err := os.ReadFile(filepath.Join(s.dir, metaFileName)); err == nil {
		var m metaFile
		if json.Unmarshal(raw, &m) == nil {
			if m.NextID > s.nextID {
				s.nextID = m.NextID
			}
			s.evictedThrough = m.EvictedThrough
			for _, c := range m.Clients {
				s.clients[clientKey(c.Contributor, c.Instance)] = c
			}
		}
	}
	segs, err := s.segments()
	if err != nil {
		return err
	}
	for _, path := range segs {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			var rec Record
			if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.ID == 0 || rec.ID <= s.evictedThrough {
				continue
			}
			if n := len(s.records); n > 0 && rec.ID <= s.records[n-1].ID {
				continue
			}
			s.records = append(s.records, rec)
			s.bytes += rec.size()
			if rec.ID >= s.nextID {
				s.nextID = rec.ID + 1
			}
			if rec.Kind == KindLine && rec.Seq > 0 {
				s.lastSeq[seqKey(rec.Contributor, rec.Instance, rec.RelayStart)] = seqMark{seq: rec.Seq, seen: rec.ReceivedAt}
			}
		}
		_ = f.Close()
	}
	if len(s.records) > 0 && s.records[0].ID > 1 && s.evictedThrough < s.records[0].ID-1 {
		// Segments older than the first retained record were removed.
		s.evictedThrough = s.records[0].ID - 1
	}
	return nil
}

func (s *Store) segments() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("consolediag: %w", err)
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasPrefix(name, segmentPrefix) && strings.HasSuffix(name, segmentSuffix) {
			out = append(out, filepath.Join(s.dir, name))
		}
	}
	// Names carry the zero-padded first id, so lexical order is id order.
	sort.Strings(out)
	return out, nil
}

// SetSharing records the sharing state the transport learned for one
// contributor instance: enabled, disabled, or unsupported (an older client
// that cannot send console diagnostics).
func (s *Store) SetSharing(contributor, instance, sharing string) error {
	switch sharing {
	case SharingEnabled, SharingDisabled, SharingUnsupported:
	default:
		return fmt.Errorf("consolediag: unknown sharing state %q", sharing)
	}
	contributor = normalizeLogin(contributor)
	if contributor == "" {
		return errors.New("consolediag: no contributor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := clientKey(contributor, instance)
	if cur, ok := s.clients[key]; ok && cur.Sharing == sharing {
		return nil
	}
	s.clients[key] = ClientState{Contributor: contributor, Instance: instance, Sharing: sharing, Since: s.now()}
	s.writeMetaLocked()
	return nil
}

// Ingest stores one batch from an authenticated connection. Identity comes
// from the connection, never from the entries. Text is sanitized and
// scrubbed before it is kept; duplicates (a sequence number at or below the
// last one kept for the same relay start) are dropped; skipped sequence
// numbers and quota drops become gap records.
func (s *Store) Ingest(id Identity, entries []Entry) (IngestResult, error) {
	var res IngestResult
	id.Contributor = normalizeLogin(id.Contributor)
	if id.Contributor == "" {
		return res, errors.New("consolediag: ingest without an authenticated contributor")
	}
	if len(entries) > MaxBatchEntries {
		res.Rejected += len(entries) - MaxBatchEntries
		entries = entries[:MaxBatchEntries]
	}
	secrets := s.secrets()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var kept []Record
	for _, e := range entries {
		if !validEntry(e) {
			res.Rejected++
			continue
		}
		base := Record{
			Contributor: id.Contributor, Instance: id.Instance, Session: id.Session,
			RelayStart: clip(e.RelayStart, 128), Task: clip(e.Task, 256), Generation: e.Generation,
			Origin: e.Origin, Stream: e.Stream, Seq: e.Seq, ReceivedAt: now,
		}
		if !e.Time.IsZero() {
			base.EventTime = e.Time.UTC()
		}
		if e.Seq > 0 {
			key := seqKey(id.Contributor, id.Instance, e.RelayStart)
			last := s.lastSeq[key]
			if e.Seq <= last.seq {
				res.Duplicates++
				continue
			}
			if last.seq > 0 && e.Seq > last.seq+1 {
				g := base
				g.Kind, g.GapReason, g.GapCount, g.Seq = KindGap, GapSequence, clampGapCount(e.Seq-last.seq-1), 0
				// Sequence-gap records are stored too, so they are charged
				// to the quota like client gap markers; otherwise skipping
				// sequence numbers would flood the store past the quota.
				if s.takeQuotaLocked(id.Contributor, g.size(), now) {
					kept = append(kept, g)
				} else {
					res.QuotaDrops++
				}
			}
			s.lastSeq[key] = seqMark{seq: e.Seq, seen: now}
		}
		if e.Gap != "" {
			g := base
			// Client gap markers become stored records too, so they are
			// charged to the same per-contributor quota as lines; otherwise a
			// client could flood the store with gap entries.
			g.Kind, g.GapReason, g.GapCount = KindGap, e.Gap, clampClientCount(e.Count)
			if !s.takeQuotaLocked(id.Contributor, g.size(), now) {
				res.QuotaDrops++
				continue
			}
			kept = append(kept, g)
			continue
		}
		rec := base
		rec.Kind = KindLine
		rec.Level = normalizeLevel(e.Level)
		text, n := sanitize(e.Text, secrets)
		res.Redactions += n
		if len(text) > MaxTextBytes {
			rec.Cut, rec.FullBytes = true, len(text)
			text = cutUTF8(text, MaxTextBytes)
		}
		rec.Text = text
		if !s.takeQuotaLocked(id.Contributor, rec.size(), now) {
			res.QuotaDrops++
			continue
		}
		kept = append(kept, rec)
		res.Accepted++
	}
	if res.QuotaDrops > 0 {
		kept = append(kept, Record{Kind: KindGap, Contributor: id.Contributor, Instance: id.Instance, Session: id.Session, ReceivedAt: now, GapReason: GapQuota, GapCount: res.QuotaDrops})
	}
	if res.Rejected > 0 {
		kept = append(kept, Record{Kind: KindGap, Contributor: id.Contributor, Instance: id.Instance, Session: id.Session, ReceivedAt: now, GapReason: GapRejected, GapCount: res.Rejected})
	}
	for i := range kept {
		kept[i].ID = s.nextID
		s.nextID++
		s.records = append(s.records, kept[i])
		s.bytes += kept[i].size()
	}
	s.persistLocked(kept)
	s.evictLocked()
	return res, nil
}

func (s *Store) secrets() *logread.SecretScrubber {
	if s.opts.Secrets == nil {
		return nil
	}
	return s.opts.Secrets()
}

func validEntry(e Entry) bool {
	switch e.Origin {
	case OriginLauncher, OriginRelay:
	default:
		return false
	}
	switch e.Stream {
	case "", StreamStdout, StreamStderr:
	default:
		return false
	}
	switch e.Gap {
	case "":
		return utf8.ValidString(e.Text)
	case GapDropped, GapTruncated, GapUncaptured:
		return e.Count >= 0
	default:
		return false
	}
}

func (s *Store) takeQuotaLocked(contributor string, size int, now time.Time) bool {
	q := s.quota[contributor]
	if q == nil || now.Sub(q.start) >= time.Minute || now.Before(q.start) {
		q = &quotaWindow{start: now}
		s.quota[contributor] = q
	}
	if q.records+1 > s.opts.QuotaRecordsPerMinute || q.bytes+size > s.opts.QuotaBytesPerMinute {
		return false
	}
	q.records++
	q.bytes += size
	return true
}

// evictLocked drops records past the age or byte bound, oldest first, and
// removes segment files that hold only dropped records.
func (s *Store) evictLocked() {
	cutoff := s.now().Add(-s.opts.MaxAge)
	drop := 0
	for drop < len(s.records) {
		r := s.records[drop]
		if s.bytes <= s.opts.MaxBytes && !r.ReceivedAt.Before(cutoff) {
			break
		}
		s.bytes -= r.size()
		s.evictedThrough = r.ID
		drop++
	}
	for k, w := range s.quota {
		if s.now().Sub(w.start) >= time.Minute {
			delete(s.quota, k)
		}
	}
	for k, m := range s.lastSeq {
		if m.seen.Before(cutoff) {
			delete(s.lastSeq, k)
		}
	}
	if drop == 0 {
		return
	}
	s.records = append([]Record(nil), s.records[drop:]...)
	s.removeDeadSegmentsLocked()
	s.writeMetaLocked()
}

func (s *Store) removeDeadSegmentsLocked() {
	segs, err := s.segments()
	if err != nil {
		return
	}
	// A segment is dead when the next segment starts at or below the first
	// retained id: every record in it is older.
	for i := 0; i+1 < len(segs); i++ {
		next, ok := segmentFirstID(segs[i+1])
		if !ok || next > s.evictedThrough+1 {
			break
		}
		if s.seg != nil && s.seg.Name() == segs[i] {
			break
		}
		_ = os.Remove(segs[i])
	}
}

func segmentFirstID(path string) (uint64, bool) {
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), segmentPrefix), segmentSuffix)
	var id uint64
	if _, err := fmt.Sscanf(name, "%016x", &id); err != nil {
		return 0, false
	}
	return id, true
}

func (s *Store) persistLocked(recs []Record) {
	if len(recs) == 0 {
		return
	}
	var buf []byte
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			continue
		}
		buf = append(append(buf, line...), '\n')
	}
	if s.seg == nil || s.segBytes >= segmentMaxBytes {
		if s.seg != nil {
			_ = s.seg.Close()
		}
		path := filepath.Join(s.dir, fmt.Sprintf("%s%016x%s", segmentPrefix, recs[0].ID, segmentSuffix))
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			s.seg, s.persistErr = nil, "console diagnostics are kept in memory only: "+err.Error()
			return
		}
		s.seg, s.segBytes = f, 0
	}
	n, err := s.seg.Write(buf)
	s.segBytes += n
	if err != nil {
		s.persistErr = "console diagnostics are kept in memory only: " + err.Error()
		return
	}
	s.persistErr = ""
	s.writeMetaLocked()
}

func (s *Store) writeMetaLocked() {
	m := metaFile{NextID: s.nextID, EvictedThrough: s.evictedThrough}
	for _, c := range s.clients {
		m.Clients = append(m.Clients, c)
	}
	sort.Slice(m.Clients, func(i, j int) bool {
		return clientKey(m.Clients[i].Contributor, m.Clients[i].Instance) < clientKey(m.Clients[j].Contributor, m.Clients[j].Instance)
	})
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	tmp := filepath.Join(s.dir, metaFileName+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		s.persistErr = "console diagnostics state is kept in memory only: " + err.Error()
		return
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, metaFileName)); err != nil {
		s.persistErr = "console diagnostics state is kept in memory only: " + err.Error()
	}
}

// Close flushes and closes the open segment.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seg == nil {
		return nil
	}
	err := s.seg.Close()
	s.seg = nil
	return err
}

func seqKey(contributor, instance, relayStart string) string {
	return contributor + "\x00" + instance + "\x00" + relayStart
}

func clientKey(contributor, instance string) string {
	return contributor + "\x00" + instance
}

func normalizeLogin(login string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(login), "@"))
}

func normalizeLevel(level string) string {
	switch l := strings.ToLower(strings.TrimSpace(level)); l {
	case "debug", "info", "warn", "error":
		return l
	case "warning":
		return "warn"
	default:
		return ""
	}
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return cutUTF8(s, n)
	}
	return s
}

// cutUTF8 shortens s to at most n bytes without splitting a rune.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clampGapCount converts a client-supplied sequence jump to a gap count.
// Sequence numbers come from the contributor, so the jump can exceed int;
// clamp rather than wrap to a negative or bogus count.
func clampGapCount(missing uint64) int {
	if missing > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(missing)
}

// clampClientCount bounds a client-supplied gap count to [0, MaxInt32].
func clampClientCount(n int) int {
	switch {
	case n < 0:
		return 0
	case n > math.MaxInt32:
		return math.MaxInt32
	default:
		return n
	}
}
