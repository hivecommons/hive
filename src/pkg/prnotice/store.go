package prnotice

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// The notice store is the durable half of the feature: one versioned JSON
// file under /data holding every operator's preferences and watches, the
// stage and health items waiting out their settle window, the at-most-once
// delivery ledger, the per-channel burst windows and the email digest
// items. It is written with atomicfile.WriteFile (temp file + rename +
// fsync) on every change, the way the merged ledger and the PR throughput
// counters persist, so a roll cannot leave a torn file. A missing or
// corrupt file loads as an empty store; a corrupt one is logged and
// replaced, so the next write starts from a clean file.

const (
	// DefaultPath is where a hive keeps the store.
	DefaultPath = "/data/pr-notices.json"
	// StoreVersion is the on-disk schema version. A file with a newer
	// version is left alone rather than silently rewritten in an older
	// shape: the hive logs it and loads empty for this process.
	StoreVersion = 1
	// storeFileMode is 0600: preferences and watches are per operator.
	storeFileMode = 0o600
	// pruneRetention bounds how long a terminal PR's ledger, pending and
	// burst records are kept. The spec asks for 30 days.
	pruneRetention = 30 * 24 * time.Hour
	// maxPending caps the pending list on a busy hive; the oldest due
	// items beyond the cap are dropped (and audited by the engine).
	maxPending = 2000
	// maxLedger caps the ledger; the oldest terminal entries beyond it are
	// dropped. Generous: an occurrence per channel per operator-facing
	// event, pruned after 30 days.
	maxLedger = 20000
)

// ChannelRef names one delivery destination. Kind matches a channel the
// hive already has (ntfy, slack, discord, a push sink or the email
// digest); Name distinguishes two of the same kind when the host supports
// that. Its Key is what the ledger and the burst windows are keyed by.
type ChannelRef struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// Channel kinds the engine understands. Any other kind is passed to the
// Sender unchanged; ChannelEmailDigest is special-cased into digest items.
const (
	ChannelNtfy        = "ntfy"
	ChannelSlack       = "slack"
	ChannelDiscord     = "discord"
	ChannelPush        = "push"
	ChannelEmailDigest = "email_digest"
)

// Key is the stable string form of a destination.
func (c ChannelRef) Key() string {
	if c.Name == "" {
		return c.Kind
	}
	return c.Kind + ":" + c.Name
}

// String implements fmt.Stringer.
func (c ChannelRef) String() string { return c.Key() }

// Valid reports whether the ref names anything.
func (c ChannelRef) Valid() bool { return strings.TrimSpace(c.Kind) != "" }

// EventPref is one operator's setting for one event: whether they want
// it, where they want it, and the filters that let an unwatched PR reach
// them. An empty filter field is no constraint; with every field empty an
// operator hears only about PRs they watch.
type EventPref struct {
	Enabled     bool         `json:"enabled,omitempty"`
	Channels    []ChannelRef `json:"channels,omitempty"`
	Repos       []string     `json:"repos,omitempty"`
	Stages      []string     `json:"stages,omitempty"`
	Authors     []string     `json:"authors,omitempty"`
	AuthorKinds []string     `json:"author_kinds,omitempty"`
	// Digest asks the email channel to carry this event in the digest
	// instead of a standalone message.
	Digest bool `json:"digest,omitempty"`
}

// UserPrefs is everything the store keeps for one operator.
type UserPrefs struct {
	User   string                `json:"user"`
	Events map[string]*EventPref `json:"events,omitempty"`
	// Watches is the operator's per-PR watch list, canonical PR keys
	// (lower-cased repo + "#" + number). A watched PR notifies on every
	// enabled event regardless of the operator's filters.
	Watches []string `json:"watches,omitempty"`
}

// Copy returns a deep copy, so callers never mutate the stored value.
func (u UserPrefs) Copy() UserPrefs {
	out := UserPrefs{User: u.User, Watches: append([]string(nil), u.Watches...)}
	if u.Events != nil {
		out.Events = make(map[string]*EventPref, len(u.Events))
		for name, p := range u.Events {
			if p == nil {
				continue
			}
			cp := *p
			cp.Channels = append([]ChannelRef(nil), p.Channels...)
			cp.Repos = append([]string(nil), p.Repos...)
			cp.Stages = append([]string(nil), p.Stages...)
			cp.Authors = append([]string(nil), p.Authors...)
			cp.AuthorKinds = append([]string(nil), p.AuthorKinds...)
			out.Events[name] = &cp
		}
	}
	return out
}

// WatchesPR reports whether the operator watches repo#number.
func (u UserPrefs) WatchesPR(prKey string) bool {
	for _, w := range u.Watches {
		if strings.EqualFold(w, prKey) {
			return true
		}
	}
	return false
}

// Event names. These are the keys of UserPrefs.Events and the values the
// dashboard and MCP settings use (#25216, #25217).
const (
	EventMerged        = "merged"
	EventClosed        = "closed"
	EventSentBack      = "sent_back"
	EventStalled       = "stalled"
	EventNeedsDecision = "needs_decision"
	EventReadyToMerge  = "ready_for_human_merge"
)

// AllEvents lists the events in display order.
var AllEvents = []string{
	EventMerged, EventClosed, EventSentBack, EventStalled,
	EventNeedsDecision, EventReadyToMerge,
}

// PendingKind separates the two settle identities: a stage visit (a PR
// entered a stage) and a health episode (a PR became stalled). They are
// re-checked differently at flush time.
type PendingKind string

const (
	// PendingStage is a PR's arrival in a stage.
	PendingStage PendingKind = "stage"
	// PendingHealth is a PR becoming stalled.
	PendingHealth PendingKind = "health"
)

// PendingItem is a notice waiting out its settle window. One item is one
// occurrence: re-observing the same transition does not add a second.
type PendingItem struct {
	Occurrence string      `json:"occurrence"`
	Kind       PendingKind `json:"kind"`
	Event      string      `json:"event"`

	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`

	Author     string `json:"author,omitempty"`
	AuthorKind string `json:"author_kind,omitempty"`

	Transition string `json:"transition"`
	FromStage  string `json:"from_stage,omitempty"`
	ToStage    string `json:"to_stage,omitempty"`
	// EnteredAt is when the PR entered ToStage (or became stalled); it is
	// half of the occurrence identity and what flush re-checks.
	EnteredAt time.Time `json:"entered_at"`
	// DueAt is EnteredAt plus the settle window.
	DueAt time.Time `json:"due_at"`

	MergedBy  string `json:"merged_by,omitempty"`
	MergePath string `json:"merge_path,omitempty"`
	ClosedBy  string `json:"closed_by,omitempty"`
	// Channels carries the hook's channel restriction across the settle
	// window so flush delivers on the same channels Handle would have.
	Channels []string `json:"channels,omitempty"`
}

// PRKey is the "repo#number" form used for watches and terminal records.
func (p PendingItem) PRKey() string { return PRKey(p.Repo, p.Number) }

// PRKey renders the canonical PR key.
func PRKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// Notice is the resolved, renderable form of one transition.
type Notice struct {
	Occurrence string
	Event      string

	Repo   string
	Number int
	Title  string
	URL    string

	Author     string
	AuthorKind string

	Transition string
	FromStage  string
	ToStage    string
	EnteredAt  time.Time
	Stalled    bool

	MergedBy  string
	MergePath string
	ClosedBy  string

	// Channels is the hook's channel restriction (see Attrs.Channels);
	// empty means no restriction.
	Channels []string
}

// PRKey is the notice's "repo#number" key.
func (n Notice) PRKey() string { return PRKey(n.Repo, n.Number) }

// LedgerState is the at-most-once state of one occurrence on one channel.
type LedgerState string

const (
	// StateQueued: the notice is inside a burst summary waiting for the
	// period to end. Never sent, so a reload keeps waiting.
	StateQueued LedgerState = "queued"
	// StateInFlight: written durably before the Sender is called. Finding
	// one at load means the outcome is unknown.
	StateInFlight LedgerState = "in_flight"
	// StateSent: the channel accepted the notice.
	StateSent LedgerState = "sent"
	// StateFailed: the channel rejected the notice outright; it is
	// retried with the stored payload.
	StateFailed LedgerState = "failed"
	// StateUnknown: an in_flight entry found at load. It is audited as
	// delivery_unknown and never resent.
	StateUnknown LedgerState = "unknown"
)

// LedgerEntry is one at-most-once record. The key is
// occurrence + "|" + channel key.
type LedgerEntry struct {
	State      LedgerState `json:"state"`
	Occurrence string      `json:"occurrence"`
	Channel    string      `json:"channel"`
	Event      string      `json:"event,omitempty"`
	Repo       string      `json:"repo,omitempty"`
	Number     int         `json:"number,omitempty"`
	Transition string      `json:"transition,omitempty"`
	// Users are the operators the notice names.
	Users []string `json:"users,omitempty"`
	// Title and Body are the rendered payload, kept so a definite failure
	// can be retried without re-resolving the audience.
	Title    string    `json:"title,omitempty"`
	Body     string    `json:"body,omitempty"`
	Priority int       `json:"priority,omitempty"`
	Attempts int       `json:"attempts,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	At       time.Time `json:"at"`
}

// BurstItem is one queued notice inside a channel's burst summary.
type BurstItem struct {
	Occurrence string    `json:"occurrence"`
	Event      string    `json:"event,omitempty"`
	Repo       string    `json:"repo,omitempty"`
	Number     int       `json:"number,omitempty"`
	Line       string    `json:"line"`
	Users      []string  `json:"users,omitempty"`
	At         time.Time `json:"at"`
}

// BurstWindow is a channel's coalescing window.
type BurstWindow struct {
	Channel   string    `json:"channel"`
	StartedAt time.Time `json:"started_at"`
	// Individuals counts the notices already sent one by one in this
	// window; once it passes the threshold the window switches to a
	// single summary at the end of the period.
	Individuals int         `json:"individuals,omitempty"`
	Summary     bool        `json:"summary,omitempty"`
	Items       []BurstItem `json:"items,omitempty"`
}

// DigestItem is one PR notice held for an operator's email digest.
type DigestItem struct {
	Occurrence string    `json:"occurrence"`
	Repo       string    `json:"repo,omitempty"`
	Number     int       `json:"number,omitempty"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	At         time.Time `json:"at"`
}

// TerminalRecord remembers that a PR merged or closed, so its records can
// be pruned 30 days later. One per PR.
type TerminalRecord struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	Transition string    `json:"transition"`
	At         time.Time `json:"at"`
}

// NoticeStore is the on-disk document.
type NoticeStore struct {
	Version int `json:"version"`
	// Users holds preferences and watches by operator login.
	Users map[string]*UserPrefs `json:"users,omitempty"`
	// Pending holds the settle items, oldest first by due time.
	Pending []PendingItem `json:"pending,omitempty"`
	// Ledger is keyed by occurrence|channel.
	Ledger map[string]*LedgerEntry `json:"ledger,omitempty"`
	// Bursts is keyed by channel.
	Bursts map[string]*BurstWindow `json:"bursts,omitempty"`
	// Digest holds email digest items by operator.
	Digest map[string][]DigestItem `json:"digest,omitempty"`
	// Terminal is keyed by PR key.
	Terminal map[string]TerminalRecord `json:"terminal,omitempty"`
}

func newStoreDocument() NoticeStore {
	return NoticeStore{
		Version:  StoreVersion,
		Users:    map[string]*UserPrefs{},
		Ledger:   map[string]*LedgerEntry{},
		Bursts:   map[string]*BurstWindow{},
		Digest:   map[string][]DigestItem{},
		Terminal: map[string]TerminalRecord{},
	}
}

// Store is the durable document plus its lock and path. The zero value is
// unusable; call OpenStore.
type Store struct {
	mu     sync.Mutex
	path   string
	logger *slog.Logger
	doc    NoticeStore
	// readOnly is set when the file on disk carries a newer version than
	// this build understands. The process runs on an empty in-memory
	// document and never writes the file, so the newer build's users,
	// watches and ledger survive a rollback.
	readOnly bool
}

// ErrStoreReadOnly is returned by every mutator when the store file on
// disk has a newer version than this build understands. The change is
// applied in memory for this process only.
var ErrStoreReadOnly = errors.New("prnotice: store file has a newer version; not persisting")

// OpenStore loads the store at path. A missing file, an unreadable file
// and a corrupt file all load as an empty store; a corrupt file is logged
// and replaced at once, so the hive never runs twice against the same bad
// file. An empty path keeps the store in memory only (tests).
func OpenStore(path string, logger *slog.Logger) *Store {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Store{path: path, logger: logger, doc: newStoreDocument()}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Error("pr notice store unreadable; starting empty", "path", path, "error", err)
		}
		return s
	}
	var doc NoticeStore
	if err := json.Unmarshal(data, &doc); err != nil {
		logger.Error("pr notice store corrupt; replacing with an empty store", "path", path, "error", err)
		if werr := s.saveLocked(); werr != nil {
			logger.Error("pr notice store rewrite failed", "path", path, "error", werr)
		}
		return s
	}
	if doc.Version > StoreVersion {
		logger.Error("pr notice store has a newer version; starting empty and leaving the file untouched",
			"path", path, "version", doc.Version, "supported", StoreVersion)
		s.readOnly = true
		return s
	}
	s.doc = doc
	s.normalizeLocked()
	return s
}

// normalizeLocked fills the maps a hand-edited or older file may omit and
// drops rows that cannot be addressed.
func (s *Store) normalizeLocked() {
	if s.doc.Version == 0 {
		s.doc.Version = StoreVersion
	}
	if s.doc.Users == nil {
		s.doc.Users = map[string]*UserPrefs{}
	}
	if s.doc.Ledger == nil {
		s.doc.Ledger = map[string]*LedgerEntry{}
	}
	if s.doc.Bursts == nil {
		s.doc.Bursts = map[string]*BurstWindow{}
	}
	if s.doc.Digest == nil {
		s.doc.Digest = map[string][]DigestItem{}
	}
	if s.doc.Terminal == nil {
		s.doc.Terminal = map[string]TerminalRecord{}
	}
	pending := s.doc.Pending[:0]
	for _, p := range s.doc.Pending {
		if p.Occurrence == "" || p.Repo == "" || p.Number <= 0 {
			continue
		}
		pending = append(pending, p)
	}
	s.doc.Pending = pending
}

// Path is the file the store persists to ("" for an in-memory store).
func (s *Store) Path() string { return s.path }

// ReadOnly reports whether the store refuses to persist because the file
// on disk has a newer version than this build.
func (s *Store) ReadOnly() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readOnly
}

// saveLocked writes the document atomically. Callers hold s.mu. A store
// opened over a newer-version file never writes: the mutation stays in
// memory and ErrStoreReadOnly says so.
func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if s.readOnly {
		return ErrStoreReadOnly
	}
	data, err := json.Marshal(s.doc)
	if err != nil {
		s.logger.Error("pr notice store encode failed", "path", s.path, "error", err)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		s.logger.Error("pr notice store directory failed", "path", s.path, "error", err)
		return err
	}
	if err := atomicfile.WriteFile(s.path, data, storeFileMode); err != nil {
		s.logger.Error("pr notice store write failed", "path", s.path, "error", err)
		return err
	}
	return nil
}

// Users returns a copy of every operator's preferences, sorted by login.
func (s *Store) Users() []UserPrefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]UserPrefs, 0, len(s.doc.Users))
	for _, u := range s.doc.Users {
		if u == nil || strings.TrimSpace(u.User) == "" {
			continue
		}
		out = append(out, u.Copy())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User < out[j].User })
	return out
}

// Prefs returns one operator's preferences.
func (s *Store) Prefs(user string) (UserPrefs, bool) {
	user = strings.TrimSpace(user)
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.doc.Users[user]
	if !ok || u == nil {
		return UserPrefs{}, false
	}
	return u.Copy(), true
}

// SetPrefs stores one operator's preferences.
func (s *Store) SetPrefs(p UserPrefs) error {
	p.User = strings.TrimSpace(p.User)
	if p.User == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.doc.Users[p.User]; existing != nil && len(p.Watches) == 0 {
		// Setting event prefs must not silently unwatch every PR.
		p.Watches = append([]string(nil), existing.Watches...)
	}
	cp := p.Copy()
	s.doc.Users[p.User] = &cp
	return s.saveLocked()
}

// Watch adds a PR to an operator's watch list (idempotent).
func (s *Store) Watch(user, pr string) error {
	user = strings.TrimSpace(user)
	if user == "" || pr == "" {
		return nil
	}
	pr = strings.ToLower(pr)
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.ensureUserLocked(user)
	if u.WatchesPR(pr) {
		return nil
	}
	u.Watches = append(u.Watches, pr)
	sort.Strings(u.Watches)
	return s.saveLocked()
}

// Unwatch removes a PR from an operator's watch list.
func (s *Store) Unwatch(user, pr string) error {
	user = strings.TrimSpace(user)
	pr = strings.ToLower(pr)
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.doc.Users[user]
	if u == nil {
		return nil
	}
	out := u.Watches[:0]
	for _, w := range u.Watches {
		if !strings.EqualFold(w, pr) {
			out = append(out, w)
		}
	}
	if len(out) == len(u.Watches) {
		return nil
	}
	u.Watches = out
	return s.saveLocked()
}

// IsWatching reports whether the operator watches the PR.
func (s *Store) IsWatching(user, pr string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.doc.Users[strings.TrimSpace(user)]
	return u != nil && u.WatchesPR(strings.ToLower(pr))
}

// Watches returns the operator's watch list.
func (s *Store) Watches(user string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.doc.Users[strings.TrimSpace(user)]
	if u == nil {
		return nil
	}
	return append([]string(nil), u.Watches...)
}

func (s *Store) ensureUserLocked(user string) *UserPrefs {
	u := s.doc.Users[user]
	if u == nil {
		u = &UserPrefs{User: user}
		s.doc.Users[user] = u
	}
	return u
}

// Pendings returns every settle item, soonest due first.
func (s *Store) Pendings() []PendingItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]PendingItem(nil), s.doc.Pending...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].DueAt.Before(out[j].DueAt) })
	return out
}

// PutPending stores a settle item, replacing the one with the same
// occurrence. A repeated observation of one occurrence is a no-op.
func (s *Store) PutPending(p PendingItem) error {
	if p.Occurrence == "" || p.Repo == "" || p.Number <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.doc.Pending {
		if s.doc.Pending[i].Occurrence == p.Occurrence {
			return nil
		}
	}
	s.doc.Pending = append(s.doc.Pending, p)
	if over := len(s.doc.Pending) - maxPending; over > 0 {
		sort.SliceStable(s.doc.Pending, func(i, j int) bool {
			return s.doc.Pending[i].DueAt.Before(s.doc.Pending[j].DueAt)
		})
		s.doc.Pending = append([]PendingItem(nil), s.doc.Pending[over:]...)
	}
	return s.saveLocked()
}

// DeletePending drops one settle item.
func (s *Store) DeletePending(occurrence string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.doc.Pending[:0]
	found := false
	for _, p := range s.doc.Pending {
		if p.Occurrence == occurrence {
			found = true
			continue
		}
		out = append(out, p)
	}
	if !found {
		return nil
	}
	s.doc.Pending = out
	return s.saveLocked()
}

// Ledger returns one entry.
func (s *Store) Ledger(key string) (LedgerEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.doc.Ledger[key]
	if !ok || e == nil {
		return LedgerEntry{}, false
	}
	cp := *e
	cp.Users = append([]string(nil), e.Users...)
	return cp, true
}

// PutLedger stores one entry (key = LedgerKey(occurrence, channel)).
func (s *Store) PutLedger(key string, e LedgerEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := e
	cp.Users = append([]string(nil), e.Users...)
	s.doc.Ledger[key] = &cp
	s.trimLedgerLocked()
	return s.saveLocked()
}

// DeleteLedger drops one entry.
func (s *Store) DeleteLedger(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.doc.Ledger[key]; !ok {
		return nil
	}
	delete(s.doc.Ledger, key)
	return s.saveLocked()
}

// LedgerEntries returns every entry with the given state, oldest first.
func (s *Store) LedgerEntries(state LedgerState) []LedgerEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []LedgerEntry
	for _, e := range s.doc.Ledger {
		if e == nil || e.State != state {
			continue
		}
		cp := *e
		cp.Users = append([]string(nil), e.Users...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// PromotedInFlight turns every in_flight entry found in a loaded file into
// StateUnknown and returns it, so the engine can audit delivery_unknown
// once. It reports the promoted entries.
func (s *Store) PromotedInFlight() []LedgerEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []LedgerEntry
	for key, e := range s.doc.Ledger {
		if e == nil || e.State != StateInFlight {
			continue
		}
		e.State = StateUnknown
		e.Detail = "in flight when the hive stopped"
		cp := *e
		cp.Users = append([]string(nil), e.Users...)
		out = append(out, cp)
		s.doc.Ledger[key] = e
	}
	if len(out) == 0 {
		return nil
	}
	if err := s.saveLocked(); err != nil {
		s.logger.Error("pr notice store in-flight promotion failed to persist", "error", err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func (s *Store) trimLedgerLocked() {
	if len(s.doc.Ledger) <= maxLedger {
		return
	}
	type kv struct {
		key string
		at  time.Time
	}
	all := make([]kv, 0, len(s.doc.Ledger))
	for k, e := range s.doc.Ledger {
		at := time.Time{}
		if e != nil {
			at = e.At
		}
		all = append(all, kv{key: k, at: at})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	for _, e := range all[:len(all)-maxLedger] {
		delete(s.doc.Ledger, e.key)
	}
}

// Burst returns one channel's coalescing window.
func (s *Store) Burst(channel string) (BurstWindow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.doc.Bursts[channel]
	if !ok || w == nil {
		return BurstWindow{}, false
	}
	cp := *w
	cp.Items = append([]BurstItem(nil), w.Items...)
	return cp, true
}

// Bursts returns every window, sorted by channel.
func (s *Store) Bursts() []BurstWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]BurstWindow, 0, len(s.doc.Bursts))
	for _, w := range s.doc.Bursts {
		if w == nil {
			continue
		}
		cp := *w
		cp.Items = append([]BurstItem(nil), w.Items...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Channel < out[j].Channel })
	return out
}

// PutBurst stores one channel's window.
func (s *Store) PutBurst(w BurstWindow) error {
	if w.Channel == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := w
	cp.Items = append([]BurstItem(nil), w.Items...)
	s.doc.Bursts[w.Channel] = &cp
	return s.saveLocked()
}

// DeleteBurst drops one channel's window.
func (s *Store) DeleteBurst(channel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.doc.Bursts[channel]; !ok {
		return nil
	}
	delete(s.doc.Bursts, channel)
	return s.saveLocked()
}

// AddDigest appends an item to an operator's email digest.
func (s *Store) AddDigest(user string, item DigestItem) error {
	user = strings.TrimSpace(user)
	if user == "" || item.Occurrence == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, have := range s.doc.Digest[user] {
		if have.Occurrence == item.Occurrence {
			return nil
		}
	}
	s.doc.Digest[user] = append(s.doc.Digest[user], item)
	return s.saveLocked()
}

// DigestOperators returns, sorted, the operators whose email digest is on:
// at least one enabled event preference asks for the digest. The email
// sender asks only these operators for items, so an operator who turned the
// digest off is not mailed what is still queued for them (#25214).
func (s *Store) DigestOperators() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var users []string
	for user, prefs := range s.doc.Users {
		if prefs == nil {
			continue
		}
		for _, pref := range prefs.Events {
			if pref != nil && pref.Enabled && pref.Digest {
				users = append(users, user)
				break
			}
		}
	}
	sort.Strings(users)
	return users
}

// DigestItems returns an operator's digest items, oldest first.
func (s *Store) DigestItems(user string) []DigestItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]DigestItem(nil), s.doc.Digest[strings.TrimSpace(user)]...)
}

// ClearDigest drops an operator's digest items; the email sender calls it
// only after a digest went out (#25214).
func (s *Store) ClearDigest(user string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	user = strings.TrimSpace(user)
	if _, ok := s.doc.Digest[user]; !ok {
		return nil
	}
	delete(s.doc.Digest, user)
	return s.saveLocked()
}

// MarkTerminal remembers a merge or close so prune can age the PR's rows.
func (s *Store) MarkTerminal(t TerminalRecord) error {
	if t.Repo == "" || t.Number <= 0 {
		return nil
	}
	key := PRKey(t.Repo, t.Number)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.doc.Terminal[key]; ok && cur.At.After(t.At) {
		return nil
	}
	s.doc.Terminal[key] = t
	return s.saveLocked()
}

// Terminal reports whether a PR is recorded terminal.
func (s *Store) Terminal(prKey string) (TerminalRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.doc.Terminal[prKey]
	return t, ok
}

// Prune drops the rows of PRs that merged or closed more than 30 days
// before now: ledger entries, settle items, burst items, digest items and
// the terminal record itself. Failed ledger entries older than the same
// window are dropped even when the PR is still open (the retry window is
// bounded). It reports how many rows were dropped.
func (s *Store) Prune(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := now.Add(-pruneRetention)
	dropped := 0

	stale := map[string]bool{}
	for key, t := range s.doc.Terminal {
		if t.At.Before(cutoff) {
			stale[key] = true
			delete(s.doc.Terminal, key)
			dropped++
		}
	}
	for key, e := range s.doc.Ledger {
		if e == nil {
			dropped++
			delete(s.doc.Ledger, key)
			continue
		}
		if stale[PRKey(e.Repo, e.Number)] || (e.At.Before(cutoff) && (e.State == StateFailed || e.State == StateUnknown)) {
			delete(s.doc.Ledger, key)
			dropped++
		}
	}
	pending := s.doc.Pending[:0]
	for _, p := range s.doc.Pending {
		if stale[p.PRKey()] {
			dropped++
			continue
		}
		pending = append(pending, p)
	}
	s.doc.Pending = pending

	for ch, w := range s.doc.Bursts {
		if w == nil {
			delete(s.doc.Bursts, ch)
			dropped++
			continue
		}
		items := w.Items[:0]
		for _, it := range w.Items {
			if stale[PRKey(it.Repo, it.Number)] {
				dropped++
				continue
			}
			items = append(items, it)
		}
		w.Items = items
	}
	for user, items := range s.doc.Digest {
		kept := items[:0]
		for _, it := range items {
			if stale[PRKey(it.Repo, it.Number)] {
				dropped++
				continue
			}
			kept = append(kept, it)
		}
		if len(kept) == 0 {
			delete(s.doc.Digest, user)
			continue
		}
		s.doc.Digest[user] = kept
	}

	if dropped == 0 {
		return 0
	}
	if err := s.saveLocked(); err != nil {
		s.logger.Error("pr notice store prune failed to persist", "error", err)
	}
	return dropped
}
