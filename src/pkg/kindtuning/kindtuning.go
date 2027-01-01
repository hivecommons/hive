// Package kindtuning moves the adjudicator's posture per kind of item from
// how often people agree with it (hivecommons/hive#28821, the second layer
// of adjudicator self-tuning).
//
// The track record says, per kind of item, how often people agreed with the
// adjudicator. Where they often decided otherwise, the adjudicator should
// say "needs the owner" instead of guessing; where they almost always agree,
// it may hedge less. A posture is wording only: it never changes what the
// adjudicator may write, its guardrail text, the fact check
// (pkg/adjudication/check.go), what always needs the owner, or shadow mode.
// The worst a taught posture can do is a wrong recommendation, and the fact
// check and the person still stand behind it.
//
// The counted sample is bounded against steering the way the issue asks:
// only a decision by the owner or a trusted person counts, items by
// untrusted authors never count, one author contributes at most three cases
// per kind and window, and a kind is built from facts the hive read — type,
// why it asked, repository, author trust, size and area of the files —
// never from an item's words. A kind with too few cases falls back to its
// type and ask.
//
// The package is pure: no forge calls, no clock reads, no hive imports. The
// dashboard feeds it the track record's decided cases and renders the live
// postures into the adjudicator's kick (pkg/dashboard/self_tuning.go).
package kindtuning

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The bounds of a move, from the issue. Each is a hard limit: a test in
// kindtuning_test.go fails if one moves without the issue moving.
const (
	// Window is how far back counted decisions go.
	Window = 30 * 24 * time.Hour
	// MinSample is the smallest sample that may move anything. Below it
	// nothing moves for the kind — and its fallback.
	MinSample = 20
	// CautionBelow: when the low end of the 95% range of the agreement
	// rate is under this, the kind says "needs the owner".
	CautionBelow = 0.70
	// ConfidentAt: when the low end is at least this and nothing was taken
	// back, the kind may recommend with less hedging (about 35 of 35).
	ConfidentAt = 0.90
	// StepCooldown is how often a kind may take one step, at most.
	StepCooldown = 7 * 24 * time.Hour
	// MaxPerAuthor is how many cases one author may contribute per kind
	// and window.
	MaxPerAuthor = 3
	// wilsonZ is the z-value of a 95% range.
	wilsonZ = 1.96
)

// The postures of a kind. The step towards caution and the step towards less
// hedging are both automatic and change wording only.
const (
	// PostureCautious: say "needs the owner" for this kind instead of
	// guessing.
	PostureCautious = "cautious"
	// PostureStandard is the posture every kind starts at.
	PostureStandard = "standard"
	// PostureConfident: recommend with less hedging.
	PostureConfident = "confident"
)

// postureOrder places the postures on one line, one step apart.
var postureOrder = []string{PostureCautious, PostureStandard, PostureConfident}

// The level a posture was tuned at.
const (
	// LevelKind: the kind itself had enough cases.
	LevelKind = "kind"
	// LevelFallback: the kind was too small, so its type and ask were
	// tuned.
	LevelFallback = "type-ask"
)

// ErrUnknownChange names an id the store holds no change for.
var ErrUnknownChange = errors.New("no such self-tuning change")

// ErrAlreadyReverted names a change one call already put back.
var ErrAlreadyReverted = errors.New("the self-tuning change was already put back")

// Kind is the kind of an item, from facts the hive read: type, why the board
// said it asks a person, repository, author trust, size and area of the
// files. Never an item's words.
type Kind struct {
	Type string `json:"type"`
	Ask  string `json:"ask,omitempty"`
	Repo string `json:"repo,omitempty"`
	// AuthorTrust is "trusted" or "untrusted" as the hive read it, "" when
	// it was not read. An untrusted author's item never counts, and a kind
	// the hive does not trust is never confident: untrusted authors always
	// need the owner.
	AuthorTrust string `json:"author_trust,omitempty"`
	Size        string `json:"size,omitempty"`
	Area        string `json:"area,omitempty"`
}

// key is the kind's own match key.
func (k Kind) key() string {
	return strings.ToLower(strings.TrimSpace(k.Type)) + "\x00" +
		strings.ToLower(strings.TrimSpace(k.Ask)) + "\x00" +
		strings.ToLower(strings.TrimSpace(k.Repo)) + "\x00" +
		strings.ToLower(strings.TrimSpace(k.AuthorTrust)) + "\x00" +
		strings.ToLower(strings.TrimSpace(k.Size)) + "\x00" +
		strings.ToLower(strings.TrimSpace(k.Area))
}

// fallbackKey is the key the kind falls back to when it has too few cases:
// its type and ask.
func (k Kind) fallbackKey() string {
	return strings.ToLower(strings.TrimSpace(k.Type)) + "\x00" + strings.ToLower(strings.TrimSpace(k.Ask))
}

// describe renders the kind for the owner and the adjudicator's kick: the
// facts the hive read, in plain words.
func (k Kind) describe() string {
	var parts []string
	if k.Type != "" {
		parts = append(parts, "a "+k.Type)
	}
	if k.Ask != "" {
		parts = append(parts, "asking: "+k.Ask)
	}
	if k.Repo != "" {
		parts = append(parts, "in "+k.Repo)
	}
	switch k.AuthorTrust {
	case "trusted":
		parts = append(parts, "by a trusted author")
	case "untrusted":
		parts = append(parts, "by an untrusted author")
	}
	if k.Size != "" {
		parts = append(parts, "size "+k.Size)
	}
	if k.Area != "" {
		parts = append(parts, k.Area+" files")
	}
	if len(parts) == 0 {
		return "an item of an unread kind"
	}
	return strings.Join(parts, ", ")
}

// Case is one decided case from the track record, as the hive recorded it.
type Case struct {
	Kind Kind `json:"kind"`
	// Author is the item author's login, "" when the record predates it.
	// The per-author cap reads it; cases with no author share one bucket,
	// so a kind built mostly on old records tunes slowly — fail closed.
	Author string `json:"author,omitempty"`
	// Decider is who decided; DeciderTrusted reports whether the owner or
	// a person the hive trusts decided. Only a trusted person's decision
	// teaches.
	Decider        string `json:"decider,omitempty"`
	DeciderTrusted bool   `json:"decider_trusted,omitempty"`
	// Recommendation is what the adjudicator said, Decision what the
	// person's decision amounted to: the closed vocabulary the track record
	// keeps, never free text.
	Recommendation string `json:"recommendation"`
	Decision       string `json:"decision,omitempty"`
	// At is when the person decided.
	At time.Time `json:"at"`
	// Reversed marks a decision a later one took back. A reversed case
	// never counts in the sample, and any reversal in the window keeps the
	// kind from hedging less.
	Reversed bool `json:"reversed,omitempty"`
}

// Evidence is the case behind a move: what was counted, what agreed, and the
// low end of the 95% range of the agreement rate.
type Evidence struct {
	Counted   int     `json:"counted"`
	Agreed    int     `json:"agreed"`
	Agreement float64 `json:"agreement"`
	LowEnd    float64 `json:"low_end"`
	Reversals int     `json:"reversals"`
	// CappedByAuthor is how many cases the per-author cap set aside.
	CappedByAuthor int `json:"capped_by_author,omitempty"`
	// Fallback is true when the rate was counted at the kind's type and
	// ask, the kind alone being too small.
	Fallback bool      `json:"fallback,omitempty"`
	FirstAt  time.Time `json:"first_at"`
	LastAt   time.Time `json:"last_at"`
}

// Change is one posture move, stored so the owner can see it and put it
// back with one call.
type Change struct {
	ID string `json:"id"`
	// Key and Level name what moved; Kind describes it in plain words.
	Key      string    `json:"key"`
	Level    string    `json:"level"`
	Kind     string    `json:"kind"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Evidence Evidence  `json:"evidence"`
	At       time.Time `json:"at"`
	// RevertedAt / RevertedBy record the one call that put it back.
	RevertedAt time.Time `json:"reverted_at,omitzero"`
	RevertedBy string    `json:"reverted_by,omitempty"`
}

// postureEntry is one kind's live posture and when it last took a step.
type postureEntry struct {
	Posture    string    `json:"posture"`
	LastStepAt time.Time `json:"last_step_at,omitzero"`
	Kind       string    `json:"kind,omitempty"`
	Level      string    `json:"level,omitempty"`
}

// storeFile is the persisted shape.
type storeFile struct {
	Version  int                     `json:"version"`
	Postures map[string]postureEntry `json:"postures,omitempty"`
	Changes  []*Change               `json:"changes,omitempty"`
}

// Store holds the live postures and every change, persisted to one JSON
// file. A path of "" keeps everything in memory. It is safe for concurrent
// use.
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
			st.readErr = fmt.Errorf("kind-tuning store unreadable, not overwriting it: %w", err)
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
			st.readErr = fmt.Errorf("kind-tuning store damaged (%v) and could not be set aside: %w", err, renameErr)
			st.notice = st.readErr.Error()
			return
		}
		st.notice = fmt.Sprintf("kind-tuning store damaged (%v); set aside as %s and started empty", err, backup)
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

// group is one key's counted sample.
type group struct {
	key       string
	level     string
	kind      Kind
	cases     []Case
	reversals int
	capped    int
	first     time.Time
	last      time.Time
}

// eligible reports whether a case counts: decided by the owner or a trusted
// person, inside the window, on a comparable recommendation the person
// answered, and not on an untrusted author's item.
func eligible(c Case, now time.Time) bool {
	return c.DeciderTrusted &&
		c.Kind.AuthorTrust != "untrusted" &&
		c.Recommendation != "" && c.Recommendation != "needs-owner" &&
		c.Decision != "" &&
		!c.At.After(now) && now.Sub(c.At) < Window
}

// capPerAuthor keeps at most MaxPerAuthor cases per author, the newest
// ones: one author filing many items of one kind cannot teach a posture, and
// what a person most recently decided is the freshest evidence. Cases with
// no author login share one bucket, so records from before the author was
// written fail closed.
func capPerAuthor(cases []Case) (kept []Case, capped int) {
	slices.SortStableFunc(cases, func(a, b Case) int { return a.At.Compare(b.At) })
	counts := map[string]int{}
	kept = make([]Case, 0, len(cases))
	for i := len(cases) - 1; i >= 0; i-- {
		c := cases[i]
		if counts[c.Author] >= MaxPerAuthor {
			capped++
			continue
		}
		counts[c.Author]++
		kept = append(kept, c)
	}
	slices.Reverse(kept)
	return kept, capped
}

// groups counts the sample per kind, then per type and ask for the kinds
// too small on their own. Deterministic: groups sort by key. A reversal in
// the window — whoever decided it, and whether or not the case itself still
// counts — keeps its kind from hedging less: a reversal is a warning, and
// warnings are counted fail-safe, the way a stop in pkg/standingrules is.
func groups(cases []Case, now time.Time) []*group {
	inWindow := func(at time.Time) bool { return !at.After(now) && now.Sub(at) < Window }
	reversalsByKind := map[string]int{}
	reversalsByFallback := map[string]int{}
	for _, c := range cases {
		if c.Reversed && inWindow(c.At) {
			reversalsByKind[c.Kind.key()]++
			reversalsByFallback[c.Kind.fallbackKey()]++
		}
	}
	byKind := map[string]*group{}
	var order []string
	for _, c := range cases {
		if !eligible(c, now) {
			continue
		}
		key := c.Kind.key()
		g := byKind[key]
		if g == nil {
			g = &group{key: key, level: LevelKind, kind: c.Kind}
			byKind[key] = g
			order = append(order, key)
		}
		g.cases = append(g.cases, c)
	}
	var full, small []*group
	for _, key := range order {
		g := byKind[key]
		g.cases, g.capped = capPerAuthor(g.cases)
		g.reversals = reversalsByKind[key]
		g.first, g.last = spanOf(g.cases)
		if len(g.cases) >= MinSample {
			full = append(full, g)
		} else {
			small = append(small, g)
		}
	}
	// The kinds too small on their own fall back to their type and ask:
	// their cases pool with the other small kinds that ask the same
	// question.
	byFallback := map[string]*group{}
	var fallbackOrder []string
	for _, g := range small {
		key := g.kind.fallbackKey()
		pooled := byFallback[key]
		if pooled == nil {
			pooled = &group{key: key, level: LevelFallback, kind: g.kind}
			byFallback[key] = pooled
			fallbackOrder = append(fallbackOrder, key)
		}
		pooled.cases = append(pooled.cases, g.cases...)
		pooled.capped += g.capped
	}
	var out []*group
	out = append(out, full...)
	for _, key := range fallbackOrder {
		pooled := byFallback[key]
		cappedCases, capped := capPerAuthor(pooled.cases)
		pooled.cases = cappedCases
		pooled.capped += capped
		pooled.reversals = reversalsByFallback[key]
		pooled.first, pooled.last = spanOf(pooled.cases)
		if len(pooled.cases) >= MinSample {
			out = append(out, pooled)
		}
	}
	slices.SortFunc(out, func(a, b *group) int { return strings.Compare(a.key, b.key) })
	return out
}

// spanOf is a sample's first and last decision.
func spanOf(cases []Case) (first, last time.Time) {
	for _, c := range cases {
		if first.IsZero() || c.At.Before(first) {
			first = c.At
		}
		if c.At.After(last) {
			last = c.At
		}
	}
	return first, last
}

// wilsonLow is the low end of the 95% range of a rate: agreed of counted.
// The Wilson score interval, whose bound "about 35 of 35" sits at 0.90.
func wilsonLow(agreed, counted int) float64 {
	if counted <= 0 {
		return 0
	}
	p := float64(agreed) / float64(counted)
	n := float64(counted)
	centre := p + wilsonZ*wilsonZ/(2*n)
	margin := wilsonZ * math.Sqrt(p*(1-p)/n+wilsonZ*wilsonZ/(4*n*n))
	return (centre - margin) / (1 + wilsonZ*wilsonZ/n)
}

// evidenceOf counts a group's sample into the evidence a move rests on.
func evidenceOf(g *group, fallback bool) Evidence {
	agreed := 0
	for _, c := range g.cases {
		if c.Decision == c.Recommendation {
			agreed++
		}
	}
	e := Evidence{Counted: len(g.cases), Agreed: agreed, Reversals: g.reversals,
		CappedByAuthor: g.capped, Fallback: fallback, FirstAt: g.first, LastAt: g.last}
	if e.Counted > 0 {
		e.Agreement = float64(agreed) / float64(e.Counted)
	}
	e.LowEnd = wilsonLow(agreed, e.Counted)
	return e
}

// stepOf is the direction the evidence points a posture in: towards
// caution, towards less hedging, or nowhere.
func stepOf(e Evidence) int {
	switch {
	case e.LowEnd < CautionBelow:
		return -1
	case e.LowEnd >= ConfidentAt && e.Reversals == 0:
		return 1
	}
	return 0
}

// changeID derives the stable id of one move.
func changeID(key, from, to string, at time.Time) string {
	sum := sha256.Sum256([]byte(key + "\x00" + from + "\x00" + to + "\x00" + at.UTC().Format(time.RFC3339Nano)))
	return "kt-" + hex.EncodeToString(sum[:])[:12]
}

// supportedLocked computes the moves the bounds support now, key by key:
// the cooldown and the store's live postures are read, nothing is written.
// The caller holds the lock.
func (st *Store) supportedLocked(cases []Case, now time.Time) []Change {
	var out []Change
	for _, g := range groups(cases, now) {
		e := evidenceOf(g, g.level == LevelFallback)
		step := stepOf(e)
		if step == 0 {
			continue
		}
		entry, has := st.file.Postures[g.key]
		current := PostureStandard
		if has {
			current = entry.Posture
		}
		idx := slices.Index(postureOrder, current)
		if idx < 0 {
			idx = slices.Index(postureOrder, PostureStandard)
		}
		next := idx + step
		if next < 0 || next >= len(postureOrder) {
			// Already at the end the evidence points away from.
			continue
		}
		if has && !entry.LastStepAt.IsZero() && now.Sub(entry.LastStepAt) < StepCooldown {
			// One step per kind, at most once in seven days.
			continue
		}
		out = append(out, Change{
			ID: changeID(g.key, current, postureOrder[next], now), Key: g.key, Level: g.level,
			Kind: g.kind.describe(), From: current, To: postureOrder[next], Evidence: e, At: now,
		})
	}
	return out
}

// Scan reports the moves the bounds support right now, without writing
// anything. It is what observe mode logs and the owner's page lists.
func (st *Store) Scan(now time.Time, cases []Case) []Change {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	return st.supportedLocked(cases, now)
}

// Tune applies the moves the bounds support, one step per kind, at most one
// step per kind in StepCooldown, and stores each as a change the owner can
// put back with one call. It returns the moves it made.
func (st *Store) Tune(now time.Time, cases []Case) ([]Change, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	moves := st.supportedLocked(cases, now)
	for _, m := range moves {
		if st.file.Postures == nil {
			st.file.Postures = map[string]postureEntry{}
		}
		st.file.Postures[m.Key] = postureEntry{Posture: m.To, LastStepAt: now, Kind: m.Kind, Level: m.Level}
		st.file.Changes = append(st.file.Changes, &m)
	}
	if len(moves) == 0 {
		return nil, nil
	}
	return moves, st.persist()
}

// Posture reports the kind's live posture: its own when it was tuned, its
// type and ask when those were, standard otherwise. A kind the hive does
// not trust is never confident — an untrusted author always needs the
// owner, whatever the pooled rate says.
func (st *Store) Posture(k Kind) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	for _, key := range []string{k.key(), k.fallbackKey()} {
		if entry, ok := st.file.Postures[key]; ok {
			if entry.Posture == PostureConfident && k.AuthorTrust != "trusted" {
				return PostureStandard
			}
			return entry.Posture
		}
	}
	return PostureStandard
}

// Advice is the kind's posture as one line for the adjudicator's kick, ""
// at standard. Wording only: it never overrides the recommendation
// contract, and the fact check still runs on every item.
func (st *Store) Advice(k Kind) string {
	return PostureAdvice(st.Posture(k), k.describe())
}

// PostureAdvice is the fixed sentence a posture becomes, for a kind named in
// plain words. The sentences are the whole effect of a posture: wording
// only, never a permission.
func PostureAdvice(posture, kind string) string {
	switch posture {
	case PostureCautious:
		return "For " + kind + ": people have often decided otherwise than the adjudicator here. Recommend needs-owner for this kind unless the facts leave no doubt."
	case PostureConfident:
		return "For " + kind + ": the owner almost always agrees with the adjudicator here. You may state your recommendation without hedging."
	}
	return ""
}

// PostureEntry is one live posture as the owner's page lists it.
type PostureEntry struct {
	Key      string    `json:"key"`
	Level    string    `json:"level"`
	Kind     string    `json:"kind"`
	Posture  string    `json:"posture"`
	LastStep time.Time `json:"last_step,omitzero"`
}

// Snapshot lists every live posture, key order, for the owner's page and
// the kick's advice lines.
func (st *Store) Snapshot() []PostureEntry {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	out := make([]PostureEntry, 0, len(st.file.Postures))
	for key, entry := range st.file.Postures {
		out = append(out, PostureEntry{Key: key, Level: entry.Level, Kind: entry.Kind, Posture: entry.Posture, LastStep: entry.LastStepAt})
	}
	slices.SortFunc(out, func(a, b PostureEntry) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// History lists every change, newest first.
func (st *Store) History() []Change {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	out := make([]Change, 0, len(st.file.Changes))
	for _, c := range st.file.Changes {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b Change) int { return b.At.Compare(a.At) })
	return out
}

// Revert puts one change back with one call: the kind's posture returns to
// what it was, and the change is marked reverted.
func (st *Store) Revert(id, actor string, now time.Time) (Change, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	for _, c := range st.file.Changes {
		if c.ID != id {
			continue
		}
		if !c.RevertedAt.IsZero() {
			return *c, ErrAlreadyReverted
		}
		c.RevertedAt, c.RevertedBy = now, strings.TrimSpace(actor)
		if st.file.Postures == nil {
			st.file.Postures = map[string]postureEntry{}
		}
		entry := st.file.Postures[c.Key]
		entry.Posture, entry.LastStepAt = c.From, now
		st.file.Postures[c.Key] = entry
		return *c, st.persist()
	}
	return Change{}, ErrUnknownChange
}
