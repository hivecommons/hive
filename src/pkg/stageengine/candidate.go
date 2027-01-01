package stageengine

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// CandidateFacts is a release candidate's observed evidence
// (hivecommons/hive#28730). One record exists per image digest or tag, so
// these facts are that digest's own by construction: test results belong to
// the digest, and a new digest starts again — results for one digest never
// count for another.
//
// A candidate is a digest or a tag, the commits in it, and the statuses on
// it. Which change requests are in a candidate follows from the commits
// between two builds; test results may be commit statuses on the commit it
// was built from, but they count for this digest only if they name it.
type CandidateFacts struct {
	// PRs are the change requests in this candidate, by number in the
	// candidate's repository. A build with no change request in it is
	// empty, not missing.
	PRs []int
	// Tests is this digest's own test results: green | red | running |
	// unknown. Anything else reads as unknown: evidence that is missing
	// or cannot be read never counts as passed.
	Tests string
	// Replaced says a newer candidate replaced this one. The engine sets
	// it when it records the newer digest; nothing else does.
	Replaced bool
	// Promoted is the evidence a person promoted this digest — the
	// release or stable tag points at it. Nothing the hive does sets it:
	// the ACMM cap is that a promotion waits for a person at every level,
	// so the engine promotes nothing by itself.
	Promoted bool
}

// CandidateRecord is what the hive remembers about one candidate: the
// digest or tag it is, the change requests in it, and its state under the
// repository's workflow. A record that ended (a newer candidate replaced
// it) or reached the promoted state no longer moves.
type CandidateRecord struct {
	Ref   Ref
	PRs   []int
	Tests string
	// State is the model state the workflow's candidate rules derived;
	// "" when no rule covered the record's facts.
	State  string
	Reason string
	// Promoted records that the promoted state was reached.
	Promoted bool
	// Ended says an older candidate was replaced by a newer one; EndedBy
	// names the digest that replaced it.
	Ended   bool
	EndedBy string
	// SeenAt is when the record was first observed; StateSince when its
	// state last moved.
	SeenAt, StateSince time.Time
}

// CandidateTransition is one move an observation produced: the observed
// candidate's, or an older candidate's end.
type CandidateTransition struct {
	Ref Ref
	// From and To are model states; From is "" for a new record, To is ""
	// when no rule covered the facts.
	From, To string
	Reason   string
	// Ended says the record ended: a newer candidate replaced it.
	Ended bool
	// NotCovered says no candidate rule matched; the record keeps its
	// state (a new record stays stateless) and Reason says why.
	NotCovered bool
}

// CandidateOptions configures NewCandidateEngine.
type CandidateOptions struct {
	// WorkflowFor resolves the compiled model bound to a repository. Nil,
	// or a nil profile, means the repository's workflow declares no
	// candidates and nothing is recorded.
	WorkflowFor func(owner, repo string) *workflowmodel.Profile
	// Now is the clock observations are stamped with; time.Now by default.
	Now    func() time.Time
	Logger *slog.Logger
}

// CandidateEngine keeps one record per image digest or tag a repository's
// workflow counts (hivecommons/hive#28730) and derives each record's state
// under that workflow's candidate rules. It does no forge or registry I/O:
// observations arrive as Facts, the way every deriver's evidence does.
//
// The records live for the engine's lifetime. Nothing feeds the engine live
// yet — the registry observer is a later step, like the live post-merge
// sweep of #28725 — so no persistence is wired; the record type is the
// contract that step will keep.
type CandidateEngine struct {
	opts    CandidateOptions
	mu      sync.Mutex
	records map[string]*CandidateRecord
}

// NewCandidateEngine returns an engine that derives candidates under the
// models WorkflowFor resolves.
func NewCandidateEngine(o CandidateOptions) *CandidateEngine {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &CandidateEngine{opts: o, records: map[string]*CandidateRecord{}}
}

// Observe records one observation of a candidate — a digest or tag built,
// its own test results, the change requests in it — and derives its state
// under the repository's workflow. A digest the workflow does not count is
// not a candidate: nothing is recorded. Observing a new candidate ends
// every earlier candidate of the repository that is still open, promoted
// ones aside: a newer digest replaces it, whatever state it was in.
//
// The returned transitions are the replaced candidates' ends, oldest
// first, then the observed candidate's own move.
func (e *CandidateEngine) Observe(f Facts) ([]CandidateTransition, error) {
	if f.Ref.Kind != stagelabels.CandidateItem {
		return nil, fmt.Errorf("candidate engine: facts are for kind %s", f.Ref.Kind)
	}
	if f.Ref.Digest == "" {
		return nil, fmt.Errorf("candidate engine: candidate %s has no digest or tag", f.Ref)
	}
	if f.Candidate == nil {
		f.Candidate = &CandidateFacts{}
	}
	var p *workflowmodel.Profile
	if e.opts.WorkflowFor != nil {
		p = e.opts.WorkflowFor(f.Ref.Owner, f.Ref.Repo)
	}
	if p == nil || p.Candidates == nil || p.Stopped() != "" {
		// The repository's workflow declares no candidates (or cannot be
		// used): nothing counts, nothing is recorded.
		return nil, nil
	}
	if !p.Candidates.Counts(f.Ref.Digest) {
		return nil, nil
	}
	now := f.ObservedAt
	if now.IsZero() {
		now = e.opts.Now()
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	var out []CandidateTransition
	key := f.Ref.Key()
	rec, seen := e.records[key]
	if !seen {
		// A newer digest replaces the candidates before it: the older
		// records end, whatever state they were in, promoted ones aside.
		for _, old := range e.recordsIn(f.Ref.Owner, f.Ref.Repo) {
			if old.Ended || old.Promoted {
				continue
			}
			out = append(out, e.end(old, f.Ref.Digest, now))
		}
		rec = &CandidateRecord{Ref: f.Ref, SeenAt: now, StateSince: now}
		e.records[key] = rec
	} else if rec.Ended || rec.Promoted {
		// An ended or promoted record no longer moves; late evidence for
		// it changes nothing.
		return out, nil
	}
	rec.PRs = append([]int(nil), f.Candidate.PRs...)
	rec.Tests = candidateTests(f)
	from := rec.State
	dec := DeriveCandidate(p, f)
	switch {
	case dec.Abstain:
		out = append(out, CandidateTransition{Ref: rec.Ref, From: from, To: rec.State, Reason: dec.Reason, NotCovered: true})
	case dec.ModelState == rec.State:
		rec.Reason = dec.Reason
		out = append(out, CandidateTransition{Ref: rec.Ref, From: from, To: rec.State, Reason: dec.Reason})
	default:
		rec.State, rec.Reason, rec.StateSince = dec.ModelState, dec.Reason, now
		if p.Candidates.Promoted != "" && dec.ModelState == p.Candidates.Promoted {
			rec.Promoted = true
		}
		out = append(out, CandidateTransition{Ref: rec.Ref, From: from, To: rec.State, Reason: dec.Reason})
	}
	return out, nil
}

// end closes rec: the digest that replaced it is named in the record and
// the transition, and the record's state is re-derived one last time under
// the replaced fact so a workflow that declares a replaced state shows it.
func (e *CandidateEngine) end(rec *CandidateRecord, replacedBy string, now time.Time) CandidateTransition {
	rec.Ended, rec.EndedBy = true, replacedBy
	from := rec.State
	f := Facts{
		Ref:        rec.Ref,
		ObservedAt: now,
		Candidate:  &CandidateFacts{PRs: rec.PRs, Tests: rec.Tests, Replaced: true, Promoted: rec.Promoted},
	}
	var p *workflowmodel.Profile
	if e.opts.WorkflowFor != nil {
		p = e.opts.WorkflowFor(rec.Ref.Owner, rec.Ref.Repo)
	}
	tr := CandidateTransition{Ref: rec.Ref, From: from, To: rec.State, Reason: "replaced by " + replacedBy, Ended: true}
	if p == nil {
		return tr
	}
	dec := DeriveCandidate(p, f)
	if dec.Abstain {
		tr.NotCovered = true
		return tr
	}
	rec.State, rec.Reason, rec.StateSince = dec.ModelState, dec.Reason, now
	tr.To = rec.State
	return tr
}

// recordsIn returns the repository's records, oldest first.
func (e *CandidateEngine) recordsIn(owner, repo string) []*CandidateRecord {
	var out []*CandidateRecord
	for _, rec := range e.records {
		if strings.EqualFold(rec.Ref.Owner, owner) && strings.EqualFold(rec.Ref.Repo, repo) {
			out = append(out, rec)
		}
	}
	sortBySeen(out)
	return out
}

// Records returns every record the engine holds, oldest first.
func (e *CandidateEngine) Records() []CandidateRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	recs := make([]*CandidateRecord, 0, len(e.records))
	for _, rec := range e.records {
		recs = append(recs, rec)
	}
	sortBySeen(recs)
	out := make([]CandidateRecord, 0, len(recs))
	for _, rec := range recs {
		out = append(out, *rec)
	}
	return out
}

// CandidatesForPR returns the records that contain the change request,
// oldest first. A change request that merged after the last build is in no
// candidate, and nothing the engine does invents one for it.
func (e *CandidateEngine) CandidatesForPR(owner, repo string, number int) []CandidateRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []CandidateRecord
	for _, rec := range e.recordsIn(owner, repo) {
		for _, n := range rec.PRs {
			if n == number {
				out = append(out, *rec)
				break
			}
		}
	}
	return out
}

func sortBySeen(recs []*CandidateRecord) {
	slices.SortStableFunc(recs, func(a, b *CandidateRecord) int {
		return a.SeenAt.Compare(b.SeenAt)
	})
}

// candidateTests is the candidate.tests fact: this digest's own results,
// unknown until an observer reported them and never anything else's.
func candidateTests(f Facts) string {
	if f.Candidate == nil {
		return "unknown"
	}
	switch f.Candidate.Tests {
	case "green", "red", "running":
		return f.Candidate.Tests
	}
	return "unknown"
}

// DeriveCandidate derives a candidate's state under p's candidate rules
// (spec.candidates, hivecommons/hive#28730). The rules are evaluated over
// the shared fact vocabulary exactly as a workflow's issue and pull-request
// rules are, first match wins; a candidate no rule matches is not covered
// and the decision abstains. A workflow that declares no candidates covers
// no candidate either. The stage is None: a candidate is not a forge item,
// so no stage label can be written to it.
func DeriveCandidate(p *workflowmodel.Profile, f Facts) Decision {
	if f.Ref.Kind != stagelabels.CandidateItem {
		return abstain(reasonKindMismatch)
	}
	if p == nil || p.Candidates == nil {
		return abstain(fmt.Sprintf("%s: workflow declares no release candidates", ReasonNotCovered))
	}
	if why := p.Stopped(); why != "" {
		return abstain(fmt.Sprintf("workflow %s@%s is stopped: %s", p.Name, p.Version, why))
	}
	for i := range p.Candidates.Rules {
		r := &p.Candidates.Rules[i]
		if slices.ContainsFunc(r.When, func(pred workflowmodel.Predicate) bool {
			return !holdsIn(p, f, pred)
		}) {
			continue
		}
		id := r.ID
		if id == "" {
			id = fmt.Sprintf("candidates.rules[%d]", i)
		}
		reason := r.Reason
		if reason == "" {
			reason = fmt.Sprintf("workflow %s@%s: candidate rule %s", p.Name, p.Version, id)
		}
		dec := Decision{Reason: reason, ModelState: r.State, ModelProfile: p, Stage: stagelabels.None, Terminal: p.Terminal[r.State]}
		return dec
	}
	return abstain(fmt.Sprintf("%s: %s@%s has no rule for this candidate", ReasonNotCovered, p.Name, p.Version))
}
