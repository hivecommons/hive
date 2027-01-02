package adjudication

import (
	"math"
	"slices"
	"strings"
	"time"
)

// Self-tuning of the adjudicator's thresholds (hivecommons/hive#28821, the
// second layer of #28793). The track record says, per kind of item, how often
// people agree with the adjudicator; where they often decide otherwise the
// adjudicator says "needs the owner" instead of guessing, and where they agree
// it may hedge less. A threshold moves one step per kind, at most once in 7
// days, and only from decisions the hive can trust — the owner's or a trusted
// person's, never an item's, a comment's or a label's.
//
// Tuning never changes the fact check (Check), what always needs the owner
// (the refusals Check names), what the adjudicator may write (Record's
// validation), its guardrail text, or shadow mode: a cautious kind only ever
// replaces a guess with "needs the owner" (Record.TuneToOwner), and a
// confident kind changes wording only.

// The modes of hub.adjudicator_self_tuning, the one switch that freezes all
// of it.
const (
	// TuningOff computes nothing and applies nothing.
	TuningOff = "off"
	// TuningObserve, the default, logs the steps the record supports and
	// changes nothing.
	TuningObserve = "observe"
	// TuningOn applies the steps the record supports.
	TuningOn = "on"
)

// TuningModes lists every mode, in order.
var TuningModes = []string{TuningOff, TuningObserve, TuningOn}

// Stance is one kind's tuned threshold.
type Stance string

// The stances a kind's threshold may take. Every step moves one stance at a
// time, towards what the record supports.
const (
	// StanceNeutral guesses as the adjudicator always has.
	StanceNeutral Stance = ""
	// StanceCautious says "needs the owner" instead of guessing.
	StanceCautious Stance = "cautious"
	// StanceConfident recommends with less hedging. Wording only.
	StanceConfident Stance = "confident"
)

// The tuning rules, each named in hivecommons/hive#28821.
const (
	// tuneWindow is how far back a counted decision may lie.
	tuneWindow = 30 * 24 * time.Hour
	// tuneMinSample is the smallest sample that moves anything.
	tuneMinSample = 20
	// tuneCautionBelow: the low end of the 95% range of the agreement rate
	// under this says "needs the owner" for the kind.
	tuneCautionBelow = 0.70
	// tuneConfidentAt: that low end at or over this, with nothing taken
	// back, recommends with less hedging. 35 of 35 agreed lands at 0.90.
	tuneConfidentAt = 0.90
	// tuneStepEvery bounds a kind to one step in this long.
	tuneStepEvery = 7 * 24 * time.Hour
	// tunePerAuthor caps one author's cases in one pool and window.
	tunePerAuthor = 3
	// tuneStepHistory bounds the steps kept per kind.
	tuneStepHistory = 20
)

// wilsonZ is the 95% normal quantile the range below rests on.
const wilsonZ = 1.959963984540054

// TuneEvidence is the counted cases behind one step: what was counted, in
// the last 30 days, from decisions by the owner or a trusted person.
type TuneEvidence struct {
	// Cases is the decided cases counted, after every cap.
	Cases int `json:"cases"`
	// Accepted and Overridden split them by whether the person decided the
	// same.
	Accepted   int `json:"accepted"`
	Overridden int `json:"overridden"`
	// Reversed is how many of them were taken back within a week.
	Reversed int `json:"reversed"`
	// LowEnd is the low end of the 95% range of the agreement rate.
	LowEnd float64 `json:"low_end"`
	// FellBack is true when the full kind had too few cases and the step
	// rests on the kind's type and ask alone.
	FellBack bool `json:"fell_back,omitempty"`
}

// TuneStep is one stored change of a kind's threshold: what moved, from which
// stance to which, the evidence that moved it, and when.
type TuneStep struct {
	Kind     Kind         `json:"kind"`
	From     Stance       `json:"from"`
	To       Stance       `json:"to"`
	Evidence TuneEvidence `json:"evidence"`
	At       time.Time    `json:"at"`
	// RevertedAt is when RevertTuning put this step back; zero while it
	// stands.
	RevertedAt time.Time `json:"reverted_at,omitzero"`
}

// TunedKind is one kind's threshold and the steps that set it.
type TunedKind struct {
	// Kind is the kind the stance is keyed on, in full: type, ask,
	// repository, author trust, size and area. A step whose evidence fell
	// back says so in its evidence, not by shrinking the kind.
	Kind   Kind   `json:"kind"`
	Stance Stance `json:"stance"`
	// Steps are the changes that set the stance, newest last, at most
	// tuneStepHistory of them.
	Steps []TuneStep `json:"steps,omitempty"`
}

// TunedKindReport is one tuned kind as the track record's answer carries it.
type TunedKindReport struct {
	Kind   Kind   `json:"kind"`
	Stance Stance `json:"stance"`
	// Step is the change that set the stance, with its evidence.
	Step *TuneStep `json:"step,omitempty"`
}

// tuneKey is the kind's full key: every value one the hive read itself.
func (k Kind) tuneKey() string {
	return "kind\x1f" + strings.Join([]string{strings.ToLower(k.Type), strings.ToLower(k.Ask), strings.ToLower(k.Repo),
		strings.ToLower(k.Author), strings.ToLower(k.Size), strings.ToLower(k.Area)}, "\x1f")
}

// tuneFallbackKey is the kind's type and ask alone, the pool a kind with too
// few cases of its own falls back to.
func (k Kind) tuneFallbackKey() string {
	return "ask\x1f" + strings.Join([]string{strings.ToLower(k.Type), strings.ToLower(k.Ask)}, "\x1f")
}

// tunePool is one pool of counted cases: a full kind's, or one type-and-ask
// fallback's.
type tunePool struct {
	kind     Kind
	fellBack bool
	// accepted, overridden and reversed are counted so far; perAuthor caps
	// one author's cases in this pool.
	accepted, overridden, reversed int
	perAuthor                      map[string]int
}

func (p *tunePool) add(author string, accepted, reversed bool) {
	if accepted {
		p.accepted++
	} else {
		p.overridden++
	}
	if reversed {
		p.reversed++
	}
	p.perAuthor[author]++
}

// tunable reports whether the case's decision counts: one by a person the
// caller trusts, on a recommendation there was to agree with, about an item
// whose author was not read as untrusted.
func tunable(c Case, trusted func(repo, login string) bool) bool {
	return c.Outcome != nil && c.Outcome.By != "" && trusted != nil && trusted(c.Repo, c.Outcome.By) &&
		c.Recommendation != NeedsOwner && c.Outcome.Means != "" && c.Kind.Author != "untrusted"
}

// wilsonLow is the low end of the 95% range of an agreement rate: with 20 of
// 20 agreed it is 0.84, with 35 of 35 it is 0.90, so "about 35 of 35" is what
// less hedging asks.
func wilsonLow(agreed, n int) float64 {
	if n <= 0 {
		return 0
	}
	p := float64(agreed) / float64(n)
	denom := 1 + wilsonZ*wilsonZ/float64(n)
	centre := p + wilsonZ*wilsonZ/(2*float64(n))
	margin := wilsonZ * math.Sqrt(p*(1-p)/float64(n)+wilsonZ*wilsonZ/(4*float64(n)*float64(n)))
	return (centre - margin) / denom
}

// Tune walks the decided cases of the last 30 days and moves each kind's
// threshold one step towards what the record supports. mode TuningOn applies
// the steps; TuningObserve returns them without changing anything, for the
// caller to log; TuningOff returns nothing at all. trusted says whose
// decision counts — the owner or a trusted person — and takes the repository
// with the login; nil counts nobody, so nothing moves.
//
// Only a person's decision teaches: an item, a comment or a label never does,
// and neither does an item by an author read as untrusted. At most
// tunePerAuthor cases per author count in one pool, a kind steps at most once
// in tuneStepEvery, and below tuneMinSample decided cases nothing moves — a
// kind with too few cases of its own falls back to its type and ask.
func (t *Track) Tune(now time.Time, mode string, trusted func(repo, login string) bool) []TuneStep {
	if t == nil || mode != TuningOn && mode != TuningObserve {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	pools := map[string]*tunePool{}
	pool := func(key string, k Kind, fellBack bool) *tunePool {
		if pools[key] == nil {
			pools[key] = &tunePool{kind: k, fellBack: fellBack, perAuthor: map[string]int{}}
		}
		return pools[key]
	}
	// Newest case first, so an author's cap keeps their newest work.
	for i := len(t.state.Cases) - 1; i >= 0; i-- {
		c := t.state.Cases[i]
		if !tunable(c, trusted) {
			continue
		}
		at := c.Outcome.At
		if at.IsZero() {
			at = c.At
		}
		if at.IsZero() || now.Sub(at) > tuneWindow {
			continue
		}
		for _, into := range []struct {
			key      string
			fellBack bool
		}{{c.Kind.tuneKey(), false}, {c.Kind.tuneFallbackKey(), true}} {
			p := pool(into.key, c.Kind, into.fellBack)
			if p.perAuthor[c.Author] >= tunePerAuthor {
				continue
			}
			p.add(c.Author, c.Outcome.Means == c.Recommendation, !c.ReversedAt.IsZero())
		}
	}
	keys := make([]string, 0, len(pools))
	for key := range pools {
		if strings.HasPrefix(key, "kind\x1f") {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var steps []TuneStep
	for _, key := range keys {
		p := pools[key]
		// A kind with too few cases of its own falls back to its type and
		// ask: the evidence is that pool's, the threshold still the kind's
		// own, so one call puts any one kind's step back.
		if p.accepted+p.overridden < tuneMinSample {
			fallback := pools[p.kind.tuneFallbackKey()]
			if fallback == nil || fallback.accepted+fallback.overridden < tuneMinSample {
				continue
			}
			p = fallback
		}
		n := p.accepted + p.overridden
		ev := TuneEvidence{Cases: n, Accepted: p.accepted, Overridden: p.overridden, Reversed: p.reversed,
			LowEnd: wilsonLow(p.accepted, n), FellBack: p.fellBack}
		target := StanceNeutral
		switch {
		case ev.LowEnd < tuneCautionBelow:
			target = StanceCautious
		case ev.LowEnd >= tuneConfidentAt && p.reversed == 0:
			target = StanceConfident
		}
		held := t.state.Tuning[key]
		next, moved := stanceStep(held.Stance, target)
		if !moved {
			continue
		}
		if len(held.Steps) > 0 {
			last := held.Steps[len(held.Steps)-1]
			anchor := last.At
			if last.RevertedAt.After(anchor) {
				anchor = last.RevertedAt
			}
			if now.Sub(anchor) < tuneStepEvery {
				continue
			}
		}
		steps = append(steps, TuneStep{Kind: pools[key].kind, From: held.Stance, To: next, Evidence: ev, At: now})
		if mode != TuningOn {
			continue
		}
		held.Kind, held.Stance = pools[key].kind, next
		held.Steps = append(held.Steps, steps[len(steps)-1])
		if over := len(held.Steps) - tuneStepHistory; over > 0 {
			held.Steps = slices.Delete(held.Steps, 0, over)
		}
		if t.state.Tuning == nil {
			t.state.Tuning = map[string]TunedKind{}
		}
		t.state.Tuning[key] = held
	}
	if mode == TuningOn && len(steps) > 0 {
		if err := t.saveLocked(); err != nil {
			return nil
		}
	}
	return steps
}

// stanceStep is one step from cur towards target: a kind never jumps two
// stances at once, and a target it already sits at moves nothing.
func stanceStep(cur, target Stance) (Stance, bool) {
	// ladder is every stance in order, from cautious to confident.
	ladder := []Stance{StanceCautious, StanceNeutral, StanceConfident}
	rank := func(s Stance) int {
		if i := slices.Index(ladder, s); i >= 0 {
			return i
		}
		return 1 // an unknown stance reads as neutral
	}
	from, to := rank(cur), rank(target)
	switch {
	case from == to:
		return cur, false
	case from < to:
		return ladder[from+1], true
	default:
		return ladder[from-1], true
	}
}

// Stance is the kind's tuned threshold: StanceNeutral when it guesses as it
// always has, StanceCautious when it says "needs the owner", StanceConfident
// when it recommends with less hedging.
func (t *Track) Stance(k Kind) Stance {
	if t == nil {
		return StanceNeutral
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state.Tuning[k.tuneKey()].Stance
}

// RevertTuning puts a step back: the kind's newest one, or every kind's when
// the kind is zero. It returns the steps it reverted; a kind steps again no
// sooner than tuneStepEvery after the revert.
func (t *Track) RevertTuning(k Kind, now time.Time) ([]TuneStep, error) {
	if t == nil {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	want := ""
	if k != (Kind{}) {
		want = k.tuneKey()
	}
	var reverted []TuneStep
	for key, held := range t.state.Tuning {
		if want != "" && key != want {
			continue
		}
		if len(held.Steps) == 0 || !held.Steps[len(held.Steps)-1].RevertedAt.IsZero() {
			continue
		}
		last := len(held.Steps) - 1
		held.Steps[last].RevertedAt = now
		held.Stance = held.Steps[last].From
		t.state.Tuning[key] = held
		reverted = append(reverted, held.Steps[last])
	}
	if len(reverted) == 0 {
		return nil, nil
	}
	slices.SortFunc(reverted, func(a, b TuneStep) int { return strings.Compare(a.Kind.tuneKey(), b.Kind.tuneKey()) })
	return reverted, t.saveLocked()
}

// TuningReport lists every tuned kind, its stance and the change that set it.
func (t *Track) TuningReport() []TunedKindReport {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]TunedKindReport, 0, len(t.state.Tuning))
	for _, held := range t.state.Tuning {
		r := TunedKindReport{Kind: held.Kind, Stance: held.Stance}
		if len(held.Steps) > 0 {
			r.Step = &held.Steps[len(held.Steps)-1]
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b TunedKindReport) int { return strings.Compare(a.Kind.tuneKey(), b.Kind.tuneKey()) })
	return out
}
