// Package adjudication holds the adjudicator's recommendation on an item that
// asks a person, and the check that decides whether an approval may stand
// (hivecommons/hive#28793, #28737).
//
// The adjudicator only recommends. The hive reads the facts itself and applies
// Check to them: an approval the facts do not support is stored as "needs the
// owner" with every fact named. The adjudicator's text is never an input to
// that decision.
//
// Nothing here names a forge. ID and Revision are opaque text: they are
// compared, never parsed.
package adjudication

import (
	"fmt"
	"strings"
	"time"
)

// Recommendation is what the adjudicator says should happen to an item.
type Recommendation string

// The recommendations an adjudicator may make.
const (
	Approve    Recommendation = "approve"
	SendBack   Recommendation = "send-back"
	Hold       Recommendation = "hold"
	Close      Recommendation = "close"
	NeedsOwner Recommendation = "needs-owner"
)

// Recommendations lists every recommendation, in the order they are offered.
var Recommendations = []Recommendation{Approve, SendBack, Hold, Close, NeedsOwner}

// The kinds of item a recommendation is about.
const (
	TypeChange = "change"
	TypeIssue  = "issue"
)

// Limits on what is stored: one or two sentences, not a review.
const (
	MaxTextRunes    = 600
	MaxCheckedItems = 12
	MaxCheckedRunes = 200
	// MaxOpaqueLength bounds an item id and a revision.
	MaxOpaqueLength = 200
)

// Record is one stored recommendation. The newest record on an item wins.
type Record struct {
	Repo           string         `json:"repo"`
	ID             string         `json:"id"`
	Type           string         `json:"type"`
	Recommendation Recommendation `json:"recommendation"`
	// Reason is one or two plain sentences.
	Reason string `json:"reason"`
	// Note is the text to send with a send-back.
	Note string `json:"note,omitempty"`
	// Checked lists what the adjudicator says it looked at.
	Checked []string `json:"checked,omitempty"`
	// Revision is what was judged: the commit of a change, or a digest of an
	// issue's text.
	Revision string `json:"revision"`
	// Author is the item's author as the hive read it, a fact for the track
	// record's per-author cap (hivecommons/hive#28821); never taken from the
	// record's caller.
	Author string `json:"author,omitempty"`
	// By is the role that recommended, Login the verified login that holds
	// it, and Instance the worker process, when it named one.
	By       string    `json:"by"`
	Login    string    `json:"login,omitempty"`
	Instance string    `json:"instance,omitempty"`
	At       time.Time `json:"at"`
	// Requested is what the adjudicator asked for when the hive stored
	// something else, and Refusals says why, one entry per fact.
	Requested Recommendation `json:"requested,omitempty"`
	Refusals  []Refusal      `json:"refusals,omitempty"`
	// Stance is the kind's tuned threshold when the record was stored
	// (hivecommons/hive#28821): StanceCautious replaced the guess with "needs
	// the owner" (Tuned marks that), StanceConfident words the
	// recommendation with less hedging. Wording only; it changes no decision.
	Stance Stance `json:"stance,omitempty"`
	// Tuned is set when self-tuning replaced the adjudicator's guess with
	// "needs the owner"; Requested keeps the guess.
	Tuned bool `json:"tuned,omitempty"`
	// Shadow and Says are set when the record is shown, never stored. Shadow
	// is true while the hive only watches how the adjudicator does, and Says
	// is the recommendation in words.
	Shadow bool   `json:"shadow,omitempty"`
	Says   string `json:"says,omitempty"`
}

// Show returns the record as a reader sees it.
func (r Record) Show(shadow bool) Record {
	verb := "recommends"
	if shadow {
		verb = "would recommend"
	}
	inWords := map[Recommendation]string{
		Approve: "approve", SendBack: "send it back with a note", Hold: "hold it", Close: "close it", NeedsOwner: "the owner decides",
	}
	r.Shadow = shadow
	r.Says = "The adjudicator " + verb + ": " + inWords[r.Recommendation] + "."
	if r.Tuned && r.Requested != "" && r.Recommendation == NeedsOwner {
		// A cautious kind's threshold replaced the guess
		// (hivecommons/hive#28821): the reader sees both.
		r.Says = "The adjudicator " + verb + " " + inWords[r.Requested] + ", but people often decide otherwise on items like this: the owner decides."
	} else if r.Stance == StanceConfident {
		// A confident kind's threshold hedges less. Wording only.
		r.Says += " On items like this, people have agreed."
	}
	return r
}

// Normalize trims and bounds the record's text, and drops the note from a
// recommendation that sends none.
func (r *Record) Normalize() {
	r.Repo, r.ID = strings.TrimSpace(r.Repo), strings.TrimSpace(r.ID)
	r.Revision = strings.TrimSpace(r.Revision)
	r.Author = strings.TrimSpace(r.Author)
	r.Type = strings.ToLower(strings.TrimSpace(r.Type))
	r.Recommendation = Recommendation(strings.ToLower(strings.TrimSpace(string(r.Recommendation))))
	r.Stance = Stance(strings.ToLower(strings.TrimSpace(string(r.Stance))))
	r.Reason, r.Note = clip(r.Reason, MaxTextRunes), clip(r.Note, MaxTextRunes)
	if r.Recommendation != SendBack {
		r.Note = ""
	}
	var checked []string
	for _, c := range r.Checked {
		if c = clip(c, MaxCheckedRunes); c != "" && len(checked) < MaxCheckedItems {
			checked = append(checked, c)
		}
	}
	r.Checked = checked
}

// Validate reports the first thing wrong with a normalized record.
func (r Record) Validate() error {
	switch {
	case r.Repo == "" || r.ID == "":
		return fmt.Errorf("a recommendation needs repo and id")
	case len(r.ID) > MaxOpaqueLength || len(r.Revision) > MaxOpaqueLength:
		return fmt.Errorf("id and revision must be at most %d characters", MaxOpaqueLength)
	case r.Type != TypeChange && r.Type != TypeIssue:
		return fmt.Errorf("type must be %s or %s", TypeChange, TypeIssue)
	case !known(r.Recommendation):
		return fmt.Errorf("recommendation must be one of %s", joinRecommendations())
	case r.Reason == "":
		return fmt.Errorf("a recommendation needs its reason: one or two plain sentences")
	case r.Recommendation == SendBack && r.Note == "":
		return fmt.Errorf("a send-back needs note: what to send the author")
	case r.Revision == "":
		return fmt.Errorf("a recommendation needs revision: the commit that was read, or the digest of the issue text that was read")
	}
	return nil
}

// Stands reports whether the record is about an item of this type at this
// revision. A record on any other revision is void, and so is one on an item
// whose revision is not known.
func (r Record) Stands(itemType, revision string) bool {
	return revision != "" && strings.EqualFold(r.Type, itemType) && strings.EqualFold(r.Revision, strings.TrimSpace(revision))
}

// Refuse turns an approval into "needs the owner" when refusals is not empty.
// Any other recommendation is left alone.
func (r *Record) Refuse(refusals []Refusal) {
	if r.Recommendation != Approve || len(refusals) == 0 {
		return
	}
	r.Requested, r.Recommendation = Approve, NeedsOwner
	r.Refusals = refusals
}

// TuneToOwner records that the kind's threshold said "needs the owner"
// (hivecommons/hive#28821): the record keeps the adjudicator's guess in
// Requested and stores the owner's call in its place. It never lifts a
// refusal, never writes over what the adjudicator said — the reason, the
// note, the checked list and the refusals all stand — and never touches a
// record that already says "needs the owner".
func (r *Record) TuneToOwner() {
	if r.Recommendation == NeedsOwner {
		return
	}
	if r.Requested == "" {
		r.Requested = r.Recommendation
	}
	r.Recommendation, r.Tuned = NeedsOwner, true
}

func known(v Recommendation) bool {
	for _, k := range Recommendations {
		if v == k {
			return true
		}
	}
	return false
}

func joinRecommendations() string {
	names := make([]string, len(Recommendations))
	for i, k := range Recommendations {
		names[i] = string(k)
	}
	return strings.Join(names, ", ")
}

// clip puts s on one line and cuts it at limit runes.
func clip(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if runes := []rune(s); len(runes) > limit {
		s = string(runes[:limit-1]) + "…"
	}
	return s
}
