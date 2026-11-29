package writeback

import (
	"strings"
	"sync"
	"time"
)

// A hive step the gate refuses on an item nobody opted in is not written,
// and that is the owner's policy. But on a pull request the refused step is
// often the hive's only way forward: the sweep merge path that would update
// and merge a green, approved dependency-bot PR, or the hand-off that would
// label a red one needs-human after its grace. With the step withheld the
// hive can neither move the PR nor put it on a person's turn, so it sat in
// the inbox as "merges on its own" or nowhere at all.
//
// The writers that hit such a refusal note it here, and the dashboard's
// your-turn decision and the merge classifier read it, so the PR becomes
// the owner's turn with the step a person can take instead. Nothing here
// changes a decision or writes to GitHub: it is a record of refusals the
// gate already made. Only a refusal the repo's opt-in label would lift at
// the repo's current level (Gate.OptInWouldLift) is recorded, because only
// then is there a step to name. Each writer notes the gate's refusal it
// already got; nothing here asks the gate again in a way that records.
// It is in memory only, like the held reasons (held.go): every writer that
// records here asks again on every pass, so a restart loses at most one pass.

// WithheldStep names the hive step a refusal withheld.
type WithheldStep string

const (
	// WithheldStepMerge: an unsolicited merge path (the automerge sweep's
	// serialized lane) may neither update nor merge the PR.
	WithheldStepMerge WithheldStep = "merge"
	// WithheldStepHandoff: the dependency-bot sweep's hand-off to a person
	// (the needs-human comment and label after the hand-off grace) is
	// refused.
	WithheldStepHandoff WithheldStep = "handoff"
)

// WithheldTTL is how long a noted refusal is read as current without being
// noted again. Every writer that notes one asks again on every pass (a few
// minutes apart), so an entry this old belongs to a PR the writer stopped
// reaching: it was closed, or a gate before the refused step now stops it.
const WithheldTTL = time.Hour

// Withheld is one refused step on one pull request.
type Withheld struct {
	Repo   string       `json:"repo"`
	Number int          `json:"number"`
	Step   WithheldStep `json:"step"`
	// Head is the head the refusal was for; "" when the writer does not
	// know it (the merge lane is asked by number). A reader with a newer
	// head ignores an entry for another head.
	Head string `json:"head,omitempty"`
	// Kind, Reason and Detail are the gate's refusal.
	Kind   Kind   `json:"kind"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
	// OptInLabels are the repo's opt-in labels the item lacked; any one of
	// them lifts the refusal.
	OptInLabels []string `json:"opt_in_labels,omitempty"`
	// OptInLifts is set by the writer when one of those labels would make
	// the gate allow the step at the repo's current level
	// (Gate.OptInWouldLift); the ledger records nothing else.
	OptInLifts bool      `json:"opt_in_lifts"`
	At         time.Time `json:"at"`
}

// SuppressedError is ErrSuppressed with the gate's decision behind it, for a
// writer that surfaces a refusal as an error and a caller that must tell
// what was refused. Its text is the one fmt.Errorf("%w: %s", ErrSuppressed,
// Detail) gives, and errors.Is(err, ErrSuppressed) holds.
type SuppressedError struct {
	Kind     Kind
	Decision Decision
	// OptInLabels are the repo's opt-in labels (Gate.OptInLabelsFor), and
	// OptInLifts whether one of them would make the gate allow the write
	// (Gate.OptInWouldLift).
	OptInLabels []string
	OptInLifts  bool
}

func (e *SuppressedError) Error() string {
	return ErrSuppressed.Error() + ": " + e.Decision.Detail
}

func (e *SuppressedError) Unwrap() error { return ErrSuppressed }

// OptInLabelsFor returns the opt-in labels the gate reads for repo
// (Deps.OptInLabels, else DefaultOptInLabel). It decides nothing.
func (g *Gate) OptInLabelsFor(repo string) []string {
	if g == nil {
		return []string{DefaultOptInLabel}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.optInLabelsLocked(repo)...)
}

// OptInWouldLift reports whether refused, the gate's refusal of kind on
// item, is one a person's adding one of repo's opt-in labels would lift at
// the repo's current level. Only the two refusals the label touches count:
// the kind needs the label (ReasonNeedsLabel) or the backfill guard holds the
// item (ReasonBackfill, which an opted-in item skips); then the item is
// decided again with the label added. A pause, a repo mode, a level below
// the kind's minimum, a content-dedupe hold and an allowed write are false.
//
// It is read-only: an opted-in item never reaches the backfill guard, the
// one part of a decision that records anything, so nothing is recorded or
// saved and no refusal is logged.
func (g *Gate) OptInWouldLift(repo string, item Item, kind Kind, refused Decision) bool {
	if g == nil || refused.Allowed || (refused.Reason != ReasonNeedsLabel && refused.Reason != ReasonBackfill) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	labels := g.optInLabelsLocked(repo)
	if len(labels) == 0 {
		return false
	}
	with := item
	with.Labels = append(append([]string(nil), item.Labels...), labels[0])
	if !g.optedInLocked(repo, with) {
		return false
	}
	return g.decideLocked(repo, with, kind).Allowed
}

type withheldKey struct {
	repo   string
	number int
	step   WithheldStep
}

// WithheldLedger holds the refusals writers noted. The zero value is not
// usable; use NewWithheldLedger or SharedWithheld.
type WithheldLedger struct {
	mu      sync.Mutex
	entries map[withheldKey]Withheld
	now     func() time.Time
}

// NewWithheldLedger returns an empty ledger. now may be nil (time.Now).
func NewWithheldLedger(now func() time.Time) *WithheldLedger {
	if now == nil {
		now = time.Now
	}
	return &WithheldLedger{entries: map[withheldKey]Withheld{}, now: now}
}

var sharedWithheld = NewWithheldLedger(nil)

// SharedWithheld is the process-wide ledger: the writers in cmd/hive and
// pkg/mergelane note to it and the dashboard reads it.
func SharedWithheld() *WithheldLedger { return sharedWithheld }

func withheldKeyFor(repo string, number int, step WithheldStep) withheldKey {
	return withheldKey{repo: repoKey(repo), number: number, step: step}
}

// Note records w, stamped now when w.At is zero. A refusal the opt-in label
// would not lift (w.OptInLifts false) is not recorded, and any earlier entry
// for the step is dropped, since there is no step to name for it.
func (l *WithheldLedger) Note(w Withheld) {
	if l == nil || w.Number <= 0 || strings.TrimSpace(w.Repo) == "" || w.Step == "" {
		return
	}
	key := withheldKeyFor(w.Repo, w.Number, w.Step)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !w.OptInLifts {
		delete(l.entries, key)
		return
	}
	if w.At.IsZero() {
		w.At = l.now().UTC()
	}
	w.OptInLabels = append([]string(nil), w.OptInLabels...)
	l.entries[key] = w
}

// Forget drops step on repo#number: the step was allowed, or the writer no
// longer reaches the PR.
func (l *WithheldLedger) Forget(repo string, number int, step WithheldStep) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, withheldKeyFor(repo, number, step))
}

// Retain forgets every entry of step that keep does not report. keep is
// given the repo lower-cased and trimmed; it runs under the ledger's lock.
// A writer that reaches all its targets in one pass calls it at the end of
// the pass, so a PR that left the refused step leaves the ledger with it.
func (l *WithheldLedger) Retain(step WithheldStep, keep func(repo string, number int) bool) {
	if l == nil || keep == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for key := range l.entries {
		if key.step == step && !keep(key.repo, key.number) {
			delete(l.entries, key)
		}
	}
}

// For returns the current refusal for repo#number: the newest entry, of any
// step, that is younger than WithheldTTL, whose head is head (when both are
// known), and whose opt-in labels the PR still lacks (labels is its current
// label set). A PR a person has since labelled is not withheld any more,
// even before the writer's next pass.
func (l *WithheldLedger) For(repo string, number int, head string, labels []string) (Withheld, bool) {
	if l == nil || number <= 0 {
		return Withheld{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var best Withheld
	found := false
	for _, step := range []WithheldStep{WithheldStepMerge, WithheldStepHandoff} {
		if w, ok := l.currentLocked(repo, number, step, head, labels); ok && (!found || w.At.After(best.At)) {
			best, found = w, true
		}
	}
	return best, found
}

// ForStep is For for one step.
func (l *WithheldLedger) ForStep(repo string, number int, step WithheldStep, head string, labels []string) (Withheld, bool) {
	if l == nil || number <= 0 {
		return Withheld{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.currentLocked(repo, number, step, head, labels)
}

func (l *WithheldLedger) currentLocked(repo string, number int, step WithheldStep, head string, labels []string) (Withheld, bool) {
	key := withheldKeyFor(repo, number, step)
	w, ok := l.entries[key]
	if !ok {
		return Withheld{}, false
	}
	if l.now().UTC().Sub(w.At) >= WithheldTTL {
		delete(l.entries, key)
		return Withheld{}, false
	}
	if h, wh := strings.TrimSpace(head), strings.TrimSpace(w.Head); h != "" && wh != "" && !strings.EqualFold(h, wh) {
		return Withheld{}, false
	}
	if withheldOptedIn(w.OptInLabels, labels) {
		return Withheld{}, false
	}
	w.OptInLabels = append([]string(nil), w.OptInLabels...)
	return w, true
}

// OptedIn reports whether labels (a PR's current label set) carry one of
// the opt-in labels the refusal named: a PR a person has just labelled is
// not withheld any more, whatever a stale note or verdict says.
func (w Withheld) OptedIn(labels []string) bool {
	return withheldOptedIn(w.OptInLabels, labels)
}

func withheldOptedIn(want, have []string) bool {
	for _, w := range want {
		for _, h := range have {
			if strings.EqualFold(strings.TrimSpace(w), strings.TrimSpace(h)) {
				return true
			}
		}
	}
	return false
}

// WithheldStepText is the person's step for a PR whose next hive step the
// gate withholds for want of an opt-in label: add the label, or do by hand
// what the hive may not. reason is the gate's refusal: the kind needs the
// label at the repo's level (ReasonNeedsLabel) reads "at this autonomy
// level"; any other (the backfill guard holding an older item) reads
// "without its opt-in label". botPR adds the dependency bot's rebase box.
// labels are the repo's opt-in labels (DefaultOptInLabel when none).
func WithheldStepText(reason string, labels []string, botPR bool) string {
	var names []string
	for _, l := range labels {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	if len(names) == 0 {
		names = []string{DefaultOptInLabel}
	}
	label := "the opt-in label " + names[0]
	if len(names) > 1 {
		label = "one of the opt-in labels " + strings.Join(names, ", ")
	}
	by := "or merge or update it by hand"
	if botPR {
		by = "or merge, update or tick the bot's rebase box by hand"
	}
	why := "without its opt-in label"
	if reason == ReasonNeedsLabel {
		why = "at this autonomy level"
	}
	return "the hive may not write to this PR " + why + ": add " + label + ", " + by
}
