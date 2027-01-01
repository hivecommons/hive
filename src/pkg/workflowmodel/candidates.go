package workflowmodel

import (
	"fmt"
	"strings"
)

// This file holds the release-candidate half of the schema
// (hivecommons/hive#28730 "Release candidates as a kind of work, next to
// issues and pull requests"). A candidate is a third kind of item: one
// record per image digest or tag, with the change requests it contains.
// It has its own states, gates and row; test results belong to the digest,
// so a new digest starts again.

// Candidates declares release candidates for a workflow. A workflow whose
// model carries no Candidates section (hive-default, every unedited copy of
// it) declares none of this: no candidate is recorded and nothing changes.
//
// A candidate is a digest or a tag, the commits in it, and the statuses on
// it — none of which names a forge. Which change requests are in a
// candidate follows from the commits between two builds, not from generated
// release notes; test results may be commit statuses on the commit the
// candidate was built from, but they count for a digest only if they name
// it, so results for one digest never count for another.
type Candidates struct {
	// Tags names the tag patterns that count as candidates, matched the
	// way label patterns are (a trailing `*` matches any suffix). An image
	// digest a registry reports is a name like any other: a pattern such
	// as `sha256:*` counts digests, and the registry stays a source of its
	// own, separate from the forge that holds the code.
	Tags []string `json:"tags,omitempty"`
	// Releases names the release patterns that count as candidates.
	Releases []string `json:"releases,omitempty"`
	// Rules map a candidate's facts to its states, in order, first match
	// wins. Every rule is a candidate rule; the Rule.Kind field is not
	// read. The fact vocabulary is the shared one (Facts), whose
	// candidate.* entries a candidate record carries.
	Rules []Rule `json:"rules,omitempty"`
	// Promoted is the state a candidate reaches when a person promotes it
	// (moves the release or stable tag to its digest). The hive promotes
	// nothing by itself: at every ACMM level a promotion waits for a
	// person, so the compiler refuses a rule that reaches Promoted
	// without the candidate.promoted fact — the observed evidence that a
	// person did it — and a transition into Promoted that no human
	// releases. Empty when the workflow watches candidates without
	// declaring a promotion.
	Promoted string `json:"promoted,omitempty"`
}

// Release-candidate compiler refusals (hivecommons/hive#28730).
const (
	CodeCandidateNotDeclared   = "candidate-not-declared"
	CodeCandidateNoSources     = "candidate-no-sources"
	CodeCandidateNoRules       = "candidate-no-rules"
	CodeCandidateState         = "candidate-not-candidate-state"
	CodeCandidateNumberedState = "candidate-numbered-state"
	CodeCandidatePromotion     = "candidate-promotion-not-human"
)

// Counts says whether a candidate with this identity (an image digest or a
// tag name) counts under the declaration. A repository that builds on every
// commit would fill the board; only the names the bundle declares count.
func (c *Candidates) Counts(identity string) bool {
	if c == nil {
		return false
	}
	for _, pattern := range append(append([]string(nil), c.Tags...), c.Releases...) {
		if matchCandidateName(pattern, identity) {
			return true
		}
	}
	return false
}

// matchCandidateName matches identity against pattern, where a trailing `*`
// matches any suffix. Comparison is case-insensitive, as names are.
func matchCandidateName(pattern, identity string) bool {
	if suffix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(strings.ToLower(identity), strings.ToLower(suffix))
	}
	return strings.EqualFold(pattern, identity)
}

// candidates compiles spec.candidates. A state for candidates without the
// declaration is dead, so the compiler refuses it.
func (c *compiler) candidates() {
	m := c.m
	if m.Spec.Candidates == nil {
		for i := range m.Spec.States {
			s := &m.Spec.States[i]
			if candidateState(s) {
				c.errorf(CodeCandidateNotDeclared, s.ID, "state %q is for candidates but the model declares no spec.candidates", s.ID)
			}
		}
		return
	}
	cd := *m.Spec.Candidates
	cd.Tags = append([]string(nil), cd.Tags...)
	cd.Releases = append([]string(nil), cd.Releases...)
	cd.Rules = append([]Rule(nil), cd.Rules...)
	if len(cd.Tags) == 0 && len(cd.Releases) == 0 {
		c.errorf(CodeCandidateNoSources, "", "spec.candidates names no tag or release, so no candidate would ever count")
	}
	if len(cd.Rules) == 0 {
		c.errorf(CodeCandidateNoRules, "", "spec.candidates declares no rules, so no candidate would ever be covered")
	}
	for i := range cd.Rules {
		r := &cd.Rules[i]
		subject := r.ID
		if subject == "" {
			subject = fmt.Sprintf("candidates.rules[%d]", i)
		}
		if r.Kind != "" && r.Kind != KindCandidate {
			c.errorf(CodeCandidateState, subject, "candidate rule %s says kind %q; a rule under spec.candidates is a candidate rule", subject, r.Kind)
			continue
		}
		st, ok := c.p.States[r.State]
		if !ok {
			c.errorf(CodeUnknownState, subject, "candidate rule %s puts candidates in unknown state %q", subject, r.State)
			continue
		}
		if !candidateState(st) {
			c.errorf(CodeCandidateState, subject, "candidate rule %s puts candidates in %q, which is not a state for candidates", subject, r.State)
		}
		for _, pred := range r.When {
			c.predicate(subject, pred)
		}
		if r.State == cd.Promoted && !requiresPromotedEvidence(r.When) {
			c.errorf(CodeCandidatePromotion, subject, "candidate rule %s reaches the promoted state %q without the candidate.promoted fact; the hive promotes nothing by itself, at any ACMM level", subject, r.State)
		}
	}
	for i := range m.Spec.States {
		s := &m.Spec.States[i]
		if candidateState(s) && s.Lifecycle.Number != 0 {
			c.errorf(CodeCandidateNumberedState, s.ID, "state %q is for candidates and carries stage number %d; a candidate is not a forge item, so no stage label can be written to it", s.ID, s.Lifecycle.Number)
		}
	}
	if cd.Promoted == "" {
		c.p.Candidates = &cd
		return
	}
	st, ok := c.p.States[cd.Promoted]
	if !ok {
		c.errorf(CodeUnknownState, cd.Promoted, "spec.candidates.promoted %q is not a state", cd.Promoted)
	} else if !candidateState(st) {
		c.errorf(CodeCandidateState, cd.Promoted, "spec.candidates.promoted %q is not a state for candidates", cd.Promoted)
	}
	roles := map[string]RoleDef{}
	for _, r := range m.Spec.Roles {
		roles[r.ID] = r
	}
	for _, t := range m.Spec.Transitions {
		if t.To != cd.Promoted {
			continue
		}
		human := false
		if g, ok := gateByID(m, t.GateRef); ok {
			human = roles[g.ReleasedBy].Human
		}
		if !human {
			c.errorf(CodeCandidatePromotion, t.From+"->"+t.To, "transition %s->%s reaches the promoted state %q without a gate a human releases; the hive promotes nothing by itself, at any ACMM level", t.From, t.To, cd.Promoted)
		}
	}
	c.p.Candidates = &cd
}

func gateByID(m *Model, id string) (Gate, bool) {
	if id == "" {
		return Gate{}, false
	}
	for _, g := range m.Spec.Gates {
		if g.ID == id {
			return g, true
		}
	}
	return Gate{}, false
}

func candidateState(s *State) bool {
	for _, k := range s.Lifecycle.Kinds {
		if k == KindCandidate {
			return true
		}
	}
	return false
}

func requiresPromotedEvidence(when []Predicate) bool {
	for _, p := range when {
		if p.Fact == "candidate.promoted" && p.Op == OpTrue {
			return true
		}
	}
	return false
}
