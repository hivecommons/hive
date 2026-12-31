// Package standingrules proposes standing rules from a person's own repeated
// decisions (hivecommons/hive#28824, the second layer of adjudicator
// self-tuning).
//
// When the owner keeps deciding one exact kind of item the same way, the hive
// may propose a standing rule: "you approved 14 of 14 re-run workflow callers
// with this same change — approve these from now on?" The hive never adopts a
// rule by itself: a proposal waits for the owner, an accepted rule is listed
// and removable with one call, and an accepted rule stops at the first
// decision that differs.
//
// The match is exact — same repository, same file set, same shape of change,
// trusted author — and never a match on an item's words. A rule can never
// cover what always needs the owner: sentinel and protected paths, red-team
// items, ADOPTERS, untrusted authors, or anything the ACMM level caps; the
// caller states those facts and both Record and Match refuse them.
//
// A rule's answer is a recommendation only. It writes nothing, and the fact
// check still runs on every item a rule touches: a caller that consults Match
// keeps its own verification in front of the answer (the adjudication fact
// check, hivecommons/hive#28801, is the one planned to consume this).
//
// The package is pure: no forge calls, no clock reads, no hive imports. The
// dashboard feeds it decisions it already recorded and offers the owner the
// list (pkg/dashboard/standing_rules.go).
package standingrules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The bounds of a proposal, from the issue. Each is a hard limit: a test in
// standingrules_test.go fails if one moves without the issue moving.
const (
	// MinDecisions is how many decisions one kind needs, all decided the
	// same way, before a rule may be proposed for it.
	MinDecisions = 10
	// MinSpan is how long those decisions must span, first to last, so one
	// busy afternoon cannot teach a rule.
	MinSpan = 14 * 24 * time.Hour
	// ProposalCooldown is how often at most one new proposal is created.
	ProposalCooldown = 7 * 24 * time.Hour
	// DeclineSuppression is how long a kind stays out after a person
	// declined its proposal, removed its rule, or a rule stopped.
	DeclineSuppression = 60 * 24 * time.Hour
)

// The states of a rule. A declined or removed rule keeps its record, so the
// suppression window and the operator's own history survive a restart.
const (
	StateProposed = "proposed"
	StateAccepted = "accepted"
	StateDeclined = "declined"
	StateRemoved  = "removed"
	StateStopped  = "stopped"
)

// maxDecisions bounds the decision log (the oldest go first); maxRefs is how
// many deciding items a rule's evidence names.
const (
	maxDecisions = 2000
	maxRefs      = 20
)

// ErrUnknownRule names an id the store holds no rule for.
var ErrUnknownRule = errors.New("no such standing rule")

// ErrWrongState names an owner call a rule's state does not allow.
var ErrWrongState = errors.New("the standing rule is not in a state that allows this")

// Facts identify what a decision was about, built from facts the hive read:
// the repository, the exact set of files changed, the shape of the change as
// the hive classified it, and whether the author is trusted. Never an item's
// words.
type Facts struct {
	// Repo is "owner/name", lower-cased.
	Repo string `json:"repo"`
	// Files is the exact sorted set of paths the item changes. Empty for an
	// issue, whose kind has no files: that is still an exact set.
	Files []string `json:"files,omitempty"`
	// Shape is the change's classification as the hive read it (for a pull
	// request, whether it changes what CI runs or a sensitive path; for an
	// issue, "issue"). Opaque exact-match text.
	Shape string `json:"shape,omitempty"`
	// AuthorTrusted reports whether the hive trusts the item's author. A
	// rule never covers an untrusted author, so a decision on one never
	// counts as evidence either.
	AuthorTrusted bool `json:"author_trusted,omitempty"`
}

// Exclusions are the reasons an item always needs the owner, whatever a rule
// says. The caller states them from what it already knows; both Record and
// Match refuse an item that carries any.
type Exclusions struct {
	// Sentinel: the suspicious-activity sentinel flagged the item.
	Sentinel bool `json:"sentinel,omitempty"`
	// ProtectedPath: the change touches a sensitive or protected path.
	ProtectedPath bool `json:"protected_path,omitempty"`
	// RedTeam: the item is the red-team lane's work.
	RedTeam bool `json:"red_team,omitempty"`
	// Adopters: the change says who is listed as an adopter.
	Adopters bool `json:"adopters,omitempty"`
	// LevelCapped: the ACMM level in force caps this decision to a person.
	LevelCapped bool `json:"level_capped,omitempty"`
}

// Any reports whether any exclusion stands.
func (e Exclusions) Any() bool {
	return e.Sentinel || e.ProtectedPath || e.RedTeam || e.Adopters || e.LevelCapped
}

// Decision is one decision a person made on an item, as the hive recorded it.
type Decision struct {
	Facts  Facts `json:"facts"`
	Number int   `json:"number"`
	// Action is the decision verb the person chose (approve, allow-ci,
	// close-issue, …): the closed set the dashboard records, never free
	// text.
	Action string `json:"action"`
	// Actor is who decided; ActorTrusted reports whether the hive trusts
	// them (the decision endpoint's own authorization is the bar). Only a
	// trusted person's decision teaches.
	Actor        string    `json:"actor"`
	ActorTrusted bool      `json:"actor_trusted"`
	At           time.Time `json:"at"`
	// TakenBack marks a decision the person reversed (the same ref decided
	// again, differently, or the action undone). A taken-back decision
	// never counts as evidence, and it stops an accepted rule of its kind.
	TakenBack bool `json:"taken_back,omitempty"`
	// Excluded names why this item always needs the owner; a decision on
	// such an item is kept as history but never counts as evidence.
	Excluded Exclusions `json:"excluded,omitempty"`
}

// Ref names the deciding item, "owner/name#number".
func (d Decision) Ref() string {
	return d.Facts.Repo + "#" + strconv.Itoa(d.Number)
}

// Rule is one standing rule: the exact kind of item it covers, the decision
// it carries, and where it stands with the owner.
type Rule struct {
	// ID is stable for the kind and the action, so a re-proposal after a
	// suppression window reuses the record instead of duplicating it.
	ID string `json:"id"`
	// Facts is the exact match key (see Facts).
	Facts Facts `json:"facts"`
	// Action is the decision the rule carries.
	Action string `json:"action"`
	// State is one of the State* constants.
	State string `json:"state"`
	// Evidence is what the proposal was built from.
	Evidence Evidence `json:"evidence"`
	// ProposedAt is when the hive proposed the rule.
	ProposedAt time.Time `json:"proposed_at"`
	// DecidedAt / DecidedBy record the owner's accept, decline or removal.
	DecidedAt time.Time `json:"decided_at,omitempty"`
	DecidedBy string    `json:"decided_by,omitempty"`
	// StoppedRef / StoppedAt name the first decision that differed from an
	// accepted rule, which stopped it.
	StoppedRef string    `json:"stopped_ref,omitempty"`
	StoppedAt  time.Time `json:"stopped_at,omitempty"`
}

// Evidence is the case behind a proposal: how many decisions, over what
// window, on which items.
type Evidence struct {
	Count   int       `json:"count"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	// Refs names up to maxRefs of the deciding items, newest first.
	Refs []string `json:"refs,omitempty"`
}

// Matches reports whether facts is the rule's exact kind.
func (r Rule) Matches(f Facts) bool {
	return r.Facts.kindKey() == f.kindKey()
}

// kindKey is the exact-match key: repository, file set, shape, author trust.
// Never an item's words.
func (f Facts) kindKey() string {
	files := f.normalizedFiles()
	return strings.ToLower(strings.TrimSpace(f.Repo)) + "\x00" +
		strings.Join(files, "\x00") + "\x00" +
		strings.ToLower(strings.TrimSpace(f.Shape)) + "\x00" +
		strconv.FormatBool(f.AuthorTrusted)
}

func (f Facts) normalizedFiles() []string {
	out := make([]string, 0, len(f.Files))
	for _, p := range f.Files {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ruleID derives the stable id of a kind's rule for one action.
func ruleID(f Facts, action string) string {
	sum := sha256.Sum256([]byte(f.kindKey() + "\x00" + strings.TrimSpace(action)))
	return "sr-" + hex.EncodeToString(sum[:])[:12]
}

// storeFile is the persisted shape.
type storeFile struct {
	Version   int        `json:"version"`
	Decisions []Decision `json:"decisions,omitempty"`
	Rules     []*Rule    `json:"rules,omitempty"`
	// LastProposalAt is when the last proposal was created (the weekly cap).
	LastProposalAt time.Time `json:"last_proposal_at,omitempty"`
	// Declined maps a kind key to when its rule was declined, removed or
	// stopped, for the suppression window.
	Declined map[string]time.Time `json:"declined,omitempty"`
}

// Store holds the decision log and the rules, persisted to one JSON file.
// A path of "" keeps everything in memory. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex
	path   string
	loaded bool
	file   storeFile
	// readErr is a read failure other than "no file yet": the file may hold
	// history this process could not see, so persist refuses to overwrite it.
	readErr error
	// notice says what load did about a damaged file, for the caller to log.
	notice string
}

// New returns the store at path.
func New(path string) *Store {
	return &Store{path: path}
}

func (st *Store) load() {
	if st.loaded {
		return
	}
	st.loaded = true
	if st.path == "" {
		return
	}
	data, err := os.ReadFile(st.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			st.readErr = fmt.Errorf("standing-rules store unreadable, not overwriting it: %w", err)
			st.notice = st.readErr.Error()
		}
		return
	}
	var f storeFile
	if err := json.Unmarshal(data, &f); err != nil {
		// A damaged file is never silently reset: move it aside so the next
		// persist cannot destroy the history it may still hold.
		backup := st.path + ".corrupt"
		for i := 1; ; i++ {
			if _, statErr := os.Stat(backup); errors.Is(statErr, os.ErrNotExist) {
				break
			}
			backup = st.path + ".corrupt." + strconv.Itoa(i)
		}
		if renameErr := os.Rename(st.path, backup); renameErr != nil {
			st.readErr = fmt.Errorf("standing-rules store damaged (%v) and could not be set aside: %w", err, renameErr)
			st.notice = st.readErr.Error()
			return
		}
		st.notice = fmt.Sprintf("standing-rules store damaged (%v); set aside as %s and started empty", err, backup)
		return
	}
	st.file = f
}

// Notice reports what loading the store did about a damaged or unreadable
// file ("" when the file was fine or absent), so the caller can surface it.
func (st *Store) Notice() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	return st.notice
}

func (st *Store) persist() error {
	if st.path == "" {
		return nil
	}
	if st.readErr != nil {
		return st.readErr
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st.file, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

// Record folds one person's decision into the log. A decision on an item that
// always needs the owner, or by a person the hive does not trust, is kept as
// history but never counts as evidence. A decision that differs from an
// accepted rule of its exact kind stops that rule; a taken-back decision
// stops the rule of the kind it reversed.
func (st *Store) Record(d Decision) error {
	d.Facts.Files = d.Facts.normalizedFiles()
	d.Facts.Repo = strings.ToLower(strings.TrimSpace(d.Facts.Repo))
	d.Action = strings.TrimSpace(d.Action)
	if d.Facts.Repo == "" || d.Number <= 0 || d.Action == "" || d.At.IsZero() {
		return fmt.Errorf("a decision needs a repository, a number, an action and a time")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	now := d.At
	if d.TakenBack {
		st.takeBackLocked(d, now)
		return st.persist()
	}
	st.file.Decisions = append(st.file.Decisions, d)
	if len(st.file.Decisions) > maxDecisions {
		st.file.Decisions = st.file.Decisions[len(st.file.Decisions)-maxDecisions:]
	}
	// Any recorded decision that differs stops the rule, whoever took it and
	// whether or not the item was excluded. This is deliberately wider than
	// the evidence rule (only a trusted actor teaches): a stop is fail-safe,
	// and the owner is asked again after the suppression window.
	for _, r := range st.file.Rules {
		if r.State != StateAccepted || !r.Matches(d.Facts) || r.Action == d.Action {
			continue
		}
		r.State, r.StoppedRef, r.StoppedAt = StateStopped, d.Ref(), now
		st.suppressKindLocked(r.Facts.kindKey(), now)
	}
	return st.persist()
}

// suppressKindLocked starts (or restarts) a kind's suppression window. The
// caller holds the lock.
func (st *Store) suppressKindLocked(key string, now time.Time) {
	if st.file.Declined == nil {
		st.file.Declined = map[string]time.Time{}
	}
	st.file.Declined[key] = now
}

// takeBackLocked marks every earlier decision on the same ref taken back and
// stops the accepted rules of the kinds those decisions carried.
func (st *Store) takeBackLocked(d Decision, now time.Time) {
	for i := range st.file.Decisions {
		if st.file.Decisions[i].Ref() == d.Ref() {
			st.file.Decisions[i].TakenBack = true
			for _, r := range st.file.Rules {
				if r.State == StateAccepted && r.Matches(st.file.Decisions[i].Facts) {
					r.State, r.StoppedRef, r.StoppedAt = StateStopped, d.Ref(), now
					st.suppressKindLocked(r.Facts.kindKey(), now)
				}
			}
		}
	}
}

// group is one kind's eligible decisions and, when they all decided the
// same way, the action they share.
type group struct {
	facts   Facts
	action  string
	uniform bool
	refs    []string
	first   time.Time
	last    time.Time
}

// candidatesLocked scans the log for kinds whose decisions meet the bounds:
// at least MinDecisions, all the same action, spanning at least MinSpan,
// none taken back, every one by a trusted person on a trusted author's item
// that carries no exclusion. "All the same" is per kind, not per action: a
// kind the person decided two ways has not been decided one way, so nothing
// is proposed for it — the dissent must not hide behind a ten-of-ten count
// on one of the actions. The caller holds the lock.
func (st *Store) candidatesLocked(now time.Time) []group {
	// The latest decision on a ref is the person's answer for it.
	latest := map[string]int{}
	for i, d := range st.file.Decisions {
		latest[d.Ref()] = i
	}
	byKind := map[string]*group{}
	for i, d := range st.file.Decisions {
		if latest[d.Ref()] != i || d.TakenBack || !d.ActorTrusted || !d.Facts.AuthorTrusted || d.Excluded.Any() {
			continue
		}
		key := d.Facts.kindKey()
		g := byKind[key]
		if g == nil {
			g = &group{facts: d.Facts, action: d.Action, uniform: true, first: d.At, last: d.At}
			byKind[key] = g
		}
		if d.Action != g.action {
			g.uniform = false
		}
		g.refs = append(g.refs, d.Ref())
		if d.At.Before(g.first) {
			g.first = d.At
		}
		if d.At.After(g.last) {
			g.last = d.At
		}
	}
	var out []group
	for _, g := range byKind {
		if g.uniform && len(g.refs) >= MinDecisions && g.last.Sub(g.first) >= MinSpan {
			out = append(out, *g)
		}
	}
	// Deterministic: strongest case first, then the longest-standing one.
	slices.SortFunc(out, func(a, b group) int {
		if len(a.refs) != len(b.refs) {
			return len(b.refs) - len(a.refs)
		}
		return a.first.Compare(b.first)
	})
	return out
}

// suppressesLocked reports whether the kind was declined, removed or stopped
// within DeclineSuppression of now. A kind with a live proposal or an
// accepted rule needs no new proposal either.
func (st *Store) suppressesLocked(f Facts, now time.Time) bool {
	key := f.kindKey()
	for _, r := range st.file.Rules {
		if r.Facts.kindKey() != key {
			continue
		}
		if r.State == StateProposed || r.State == StateAccepted {
			return true
		}
	}
	if at, ok := st.file.Declined[key]; ok && now.Sub(at) < DeclineSuppression {
		return true
	}
	return false
}

// Candidates reports what the bounds currently support, strongest case
// first, without writing anything. It is what observe mode shows and logs:
// the hive proposes nothing until it is turned on.
func (st *Store) Candidates(now time.Time) []Rule {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	var out []Rule
	for _, g := range st.candidatesLocked(now) {
		if st.suppressesLocked(g.facts, now) {
			continue
		}
		out = append(out, st.ruleOf(g))
	}
	return out
}

// Propose creates the one proposal the weekly cap allows, and returns it.
// It returns nil (with no error) when the bounds support nothing new, when a
// proposal was made inside the cooldown, or when every candidate kind is
// suppressed. Call Candidates to see the cases without proposing.
func (st *Store) Propose(now time.Time) (*Rule, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	if !st.file.LastProposalAt.IsZero() && now.Sub(st.file.LastProposalAt) < ProposalCooldown {
		return nil, nil
	}
	for _, g := range st.candidatesLocked(now) {
		if st.suppressesLocked(g.facts, now) {
			continue
		}
		r := st.ruleOf(g)
		r.State, r.ProposedAt = StateProposed, now
		// The kind's earlier record, if any, is declined, removed or
		// stopped: the fresh evidence reopens it under the same id.
		replaced := false
		for i, old := range st.file.Rules {
			if old.ID == r.ID {
				st.file.Rules[i] = &r
				replaced = true
				break
			}
		}
		if !replaced {
			st.file.Rules = append(st.file.Rules, &r)
		}
		st.file.LastProposalAt = now
		delete(st.file.Declined, r.Facts.kindKey())
		return &r, st.persist()
	}
	return nil, nil
}

// ruleOf builds the rule a group's evidence makes.
func (st *Store) ruleOf(g group) Rule {
	r := Rule{ID: ruleID(g.facts, g.action), Facts: g.facts, Action: g.action, Evidence: Evidence{Count: len(g.refs), FirstAt: g.first, LastAt: g.last}}
	refs := slices.Clone(g.refs)
	slices.Reverse(refs)
	if len(refs) > maxRefs {
		refs = refs[:maxRefs]
	}
	r.Evidence.Refs = refs
	return r
}

// Accept records the owner's acceptance of a proposed rule. Only the owner
// can do this; the hive never adopts a rule by itself.
func (st *Store) Accept(id, actor string, now time.Time) (Rule, error) {
	return st.decide(id, actor, now, StateProposed, StateAccepted, false)
}

// Decline records the owner's refusal of a proposed rule; the kind then stays
// out for DeclineSuppression.
func (st *Store) Decline(id, actor string, now time.Time) (Rule, error) {
	return st.decide(id, actor, now, StateProposed, StateDeclined, true)
}

// Remove takes an accepted rule off; it is the one-click undo, and the kind
// stays out for DeclineSuppression so it is not proposed straight back.
func (st *Store) Remove(id, actor string, now time.Time) (Rule, error) {
	return st.decide(id, actor, now, StateAccepted, StateRemoved, true)
}

// decide moves one rule from want to set on the owner's call. suppress also
// starts the kind's DeclineSuppression window, so a declined, removed or
// stopped kind is not proposed straight back. The caller holds no lock.
func (st *Store) decide(id, actor string, now time.Time, want, set string, suppress bool) (Rule, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	for _, r := range st.file.Rules {
		if r.ID != id {
			continue
		}
		if r.State != want {
			return *r, ErrWrongState
		}
		r.State, r.DecidedAt, r.DecidedBy = set, now, strings.TrimSpace(actor)
		if suppress {
			st.suppressKindLocked(r.Facts.kindKey(), now)
		}
		return *r, st.persist()
	}
	return Rule{}, ErrUnknownRule
}

// Match reports the accepted rule that covers facts, if any. It refuses an
// item that always needs the owner (any exclusion, an untrusted author): a
// rule can never cover those, whatever its kind says. The answer is a
// recommendation only; the fact check still runs on every item a rule
// touches.
func (st *Store) Match(f Facts, ex Exclusions) (Rule, bool) {
	if ex.Any() || !f.AuthorTrusted {
		return Rule{}, false
	}
	f.Files = f.normalizedFiles()
	f.Repo = strings.ToLower(strings.TrimSpace(f.Repo))
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	for _, r := range st.file.Rules {
		if r.State == StateAccepted && r.Matches(f) {
			return *r, true
		}
	}
	return Rule{}, false
}

// List returns every rule, newest proposal first, with the decision log's
// size for the page that shows it.
func (st *Store) List() ([]Rule, int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	out := make([]Rule, 0, len(st.file.Rules))
	for _, r := range st.file.Rules {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b Rule) int { return b.ProposedAt.Compare(a.ProposedAt) })
	return out, len(st.file.Decisions)
}
