package review

import (
	"fmt"
	"strings"
)

// Review coverage: which perspectives a PR head must hear from, by name,
// before its approvals can stand.
//
// A perspective is owed once the planner asks for it, and it stays owed
// until it reports. Coverage used to be a count: a head was covered once
// min(max_perspectives_per_pr, configured) perspectives had reported,
// whichever they were. That holds while the cap decides which perspectives
// are asked, but a combined kick asks every outstanding perspective whatever
// the cap says (one comment covers them all). With five perspectives and a
// cap of 3, four reports met the count while the fifth perspective, asked
// like the others, had not reported (its kick died, or its report was set
// aside as no verdict).
//
// The rule is now:
//
//   - When the cap does not limit what is asked (no cap, a cap at or above
//     the configured set, or combined perspectives), every configured
//     perspective is owed by name.
//   - Under split dispatch with a smaller cap, the cap still decides which
//     perspectives are asked, and at least that many must report. Each
//     perspective the planner has asked for on the head (its open dispatch
//     rows and its delivered kicks, AskedFromState, plus what the head's
//     stored verdict recorded it was owed, withRecordedOwed) is owed by name
//     as well, so a different perspective's report cannot stand in for it.

// reviewCoverage is what one PR head is owed.
type reviewCoverage struct {
	set      PerspectiveSet
	maxPerPR int
	combined bool
	// asked are the perspectives the planner asked for on this head.
	asked []Perspective
}

// coverageFor is the coverage owed by one PR head: repo, number and head SHA.
func (o AggregateOptions) coverageFor(repo string, number int, headSHA string) reviewCoverage {
	c := reviewCoverage{set: o.perspectivesForRepo(repo), maxPerPR: o.MaxPerspectivesPerPR, combined: o.CombinedPerspectives}
	for _, a := range o.Asked {
		if sameAskedHead(a.Repo, a.Number, a.HeadSHA, repo, number, headSHA) {
			c.asked = append(c.asked, a.Perspective)
		}
	}
	return c
}

// coverageOf is coverageFor the aggregate's own PR head.
func (o AggregateOptions) coverageOf(agg Aggregate) reviewCoverage {
	return o.coverageFor(agg.Repo, agg.Number, agg.HeadSHA)
}

// coverage is the coverage a PR head is owed under these dispatch options,
// without a per-head asked set. planDelta adds what the prior head was owed
// by name from its recorded Owed (priorCovered), since that head's dispatch
// rows are gone once the PR has moved on.
func (o DispatchOptions) coverage() reviewCoverage {
	return reviewCoverage{set: o.Perspectives, maxPerPR: o.effectiveMaxPerspectivesPerPR(), combined: o.CombinedPerspectives}
}

// capLimitsDispatch reports whether max_perspectives_per_pr decides which
// perspectives are asked: split dispatch with a cap below the configured
// set. A combined kick asks every outstanding perspective, so the cap limits
// nothing there.
func (c reviewCoverage) capLimitsDispatch() bool {
	return !c.combined && c.maxPerPR > 0 && c.maxPerPR < c.set.Len()
}

// required is how many configured perspectives must have reported.
func (c reviewCoverage) required() int {
	if c.capLimitsDispatch() {
		return c.maxPerPR
	}
	return c.set.Len()
}

// owed lists, in configured order, the perspectives the head must hear from
// by name.
func (c reviewCoverage) owed() []Perspective {
	if !c.capLimitsDispatch() {
		return c.set.List()
	}
	asked := map[Perspective]bool{}
	for _, p := range c.asked {
		asked[p] = true
	}
	var out []Perspective
	for _, p := range c.set.List() {
		if asked[p] {
			out = append(out, p)
		}
	}
	return out
}

// reported counts the configured perspectives in got.
func (c reviewCoverage) reported(got map[Perspective]Verdict) int {
	n := 0
	for _, p := range c.set.List() {
		if _, ok := got[p]; ok {
			n++
		}
	}
	return n
}

// met reports whether got covers the head: every owed perspective has
// reported, whatever it said, and so have at least required() configured
// perspectives.
func (c reviewCoverage) met(got map[Perspective]Verdict) bool {
	for _, p := range c.owed() {
		if _, ok := got[p]; !ok {
			return false
		}
	}
	return c.reported(got) >= c.required()
}

// reason is the incomplete-coverage reason for got: the owed perspectives
// that have not reported, and, under a cap, how many more of the rest are
// needed.
func (c reviewCoverage) reason(got map[Perspective]Verdict) string {
	owed := map[Perspective]bool{}
	for _, p := range c.owed() {
		owed[p] = true
	}
	var owedMissing, others []Perspective
	for _, p := range c.set.List() {
		if _, ok := got[p]; ok {
			continue
		}
		if owed[p] {
			owedMissing = append(owedMissing, p)
		} else {
			others = append(others, p)
		}
	}
	var parts []string
	if len(owedMissing) > 0 {
		parts = append(parts, "missing "+joinPerspectives(owedMissing))
	}
	if need := c.required() - c.reported(got) - len(owedMissing); need > 0 && len(others) > 0 {
		if need < len(others) {
			parts = append(parts, fmt.Sprintf("%d more of %s", need, joinPerspectives(others)))
		} else {
			parts = append(parts, "missing "+joinPerspectives(others))
		}
	}
	if len(parts) == 0 {
		return "review coverage incomplete"
	}
	return "review coverage incomplete: " + strings.Join(parts, " and ")
}

// AskedPerspective is one perspective the planner asked for on a PR head.
type AskedPerspective struct {
	Repo        string
	Number      int
	HeadSHA     string
	Perspective Perspective
}

// AskedFromState turns the dispatch state into AggregateOptions.Asked: the
// perspectives the planner asked for on each PR head, from its open dispatch
// rows and its delivered kicks (askedForHead). Decision-step rows are left
// out: the decision step reconciles perspectives the heads already judged.
func AskedFromState(state DispatchState) []AskedPerspective {
	var out []AskedPerspective
	seen := map[string]bool{}
	add := func(repo string, number int, headSHA string, p Perspective) {
		repo, headSHA = strings.TrimSpace(repo), strings.TrimSpace(headSHA)
		key := reviewKey(strings.ToLower(repo), number, strings.ToLower(headSHA), "") + " " + string(p)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, AskedPerspective{Repo: repo, Number: number, HeadSHA: headSHA, Perspective: p})
	}
	for _, e := range state.Pending {
		if askedRow(e.Decision, !e.Dispatched.IsZero()) {
			add(e.Repo, e.Number, e.HeadSHA, e.Perspective)
		}
	}
	for _, r := range state.Recent {
		if askedRow(r.Decision, !r.Confirmed.IsZero()) {
			add(r.Repo, r.Number, r.HeadSHA, r.Perspective)
		}
	}
	return out
}

// askedRow reports whether a dispatch row records that a perspective was
// asked: not a decision-step row, and stamped with a time. A row with no
// time is never expired (expirePending), so owing its perspective by name
// could hold a head with nothing left to retry it.
func askedRow(decision, stamped bool) bool {
	return !decision && stamped
}

// askedForHead is the set of perspectives the planner asked for on this PR
// head and has a record of: an open dispatch row, or a delivered kick
// (state.Recent) whose row is gone because it expired.
func askedForHead(state DispatchState, pr PullRequest) map[Perspective]bool {
	out := map[Perspective]bool{}
	for _, e := range state.Pending {
		if sameAskedHead(e.Repo, e.Number, e.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && askedRow(e.Decision, !e.Dispatched.IsZero()) {
			out[e.Perspective] = true
		}
	}
	for _, r := range state.Recent {
		if sameAskedHead(r.Repo, r.Number, r.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && askedRow(r.Decision, !r.Confirmed.IsZero()) {
			out[r.Perspective] = true
		}
	}
	return out
}

// askedForPR is askedForHead plus what the head's own aggregate recorded it
// was owed (Aggregate.Owed), limited to the configured perspectives: the
// planner's record of an ask outlives the dispatch rows it came from.
func askedForPR(state DispatchState, pr PullRequest, recorded []Perspective, set PerspectiveSet) map[Perspective]bool {
	out := askedForHead(state, pr)
	for _, p := range recorded {
		if set.Known(p) {
			out[p] = true
		}
	}
	return out
}

// sameAskedHead is samePRHead with the repository compared without regard
// to case: a record of what was asked must not be missed, and coverage
// quietly fall back to the cap's count, over how a name was spelled.
func sameAskedHead(repo string, number int, sha, wantRepo string, wantNumber int, wantSHA string) bool {
	return number == wantNumber && strings.EqualFold(strings.TrimSpace(repo), strings.TrimSpace(wantRepo)) && SameHeadSHA(sha, wantSHA)
}

// withRecordedOwed adds to opts.Asked what the stored verdicts at path
// recorded each head was owed (Aggregate.Owed), for the PRs in prs (every
// PR when prs is nil). A collect then judges a head against every
// perspective ever asked there, not only the ones whose dispatch rows have
// not yet aged out. A missing or unreadable artifact adds nothing.
func withRecordedOwed(opts AggregateOptions, path string, prs []PullRequest) AggregateOptions {
	existing, err := LoadArtifact(path)
	if err != nil {
		return opts
	}
	var wanted map[string]bool
	if prs != nil {
		wanted = map[string]bool{}
		for _, pr := range prs {
			wanted[strings.ToLower(fmt.Sprintf("%s#%d", strings.TrimSpace(pr.Repo), pr.Number))] = true
		}
	}
	asked := append([]AskedPerspective(nil), opts.Asked...)
	for _, item := range existing.Items {
		if len(item.Owed) == 0 || (wanted != nil && !wanted[strings.ToLower(fmt.Sprintf("%s#%d", strings.TrimSpace(item.Repo), item.Number))]) {
			continue
		}
		for _, p := range item.Owed {
			asked = append(asked, AskedPerspective{Repo: item.Repo, Number: item.Number, HeadSHA: item.HeadSHA, Perspective: p})
		}
	}
	opts.Asked = asked
	return opts
}

// owedFirst reorders missing so the perspectives already asked on this head
// come first, and returns how many of them there are. Under split dispatch
// with a cap, such a perspective holds part of the head's budget already:
// re-asking it is not a new perspective, so it is asked again even when the
// budget is spent on others (a queue-mode report for a perspective nobody
// was asked for can fill the count).
func owedFirst(missing []Perspective, asked map[Perspective]bool) ([]Perspective, int) {
	if len(asked) == 0 {
		return missing, 0
	}
	out := make([]Perspective, 0, len(missing))
	for _, p := range missing {
		if asked[p] {
			out = append(out, p)
		}
	}
	n := len(out)
	for _, p := range missing {
		if !asked[p] {
			out = append(out, p)
		}
	}
	return out, n
}

// unionPerspectives is a then b without repeats, in that order.
func unionPerspectives(a, b []Perspective) []Perspective {
	if len(b) == 0 {
		return a
	}
	seen := map[Perspective]bool{}
	var out []Perspective
	for _, list := range [][]Perspective{a, b} {
		for _, p := range list {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// priorOwed is what an earlier PR head was owed by name: its recorded Owed,
// or, for an aggregate recorded before Owed existed, the perspectives the
// planner's delivered kicks for that head name (state.Recent keeps them for
// RecentDispatchTTL after the head moved). Only perspectives still
// configured count: a removed perspective is asked for on no head.
func priorOwed(prior Aggregate, pr PullRequest, state DispatchState, set PerspectiveSet) []Perspective {
	owed := prior.Owed
	if len(owed) == 0 {
		asked := askedForHead(state, PullRequest{Repo: pr.Repo, Number: pr.Number, HeadSHA: prior.HeadSHA})
		for _, p := range set.List() {
			if asked[p] {
				owed = append(owed, p)
			}
		}
	}
	var out []Perspective
	for _, p := range owed {
		if set.Known(p) {
			out = append(out, p)
		}
	}
	return out
}

// priorCovered reports whether an earlier head's verdict holds a report from
// every perspective that head was owed by name (priorOwed) and meets the
// coverage the hive's current settings ask of a head (reviewCoverage). Only
// such a verdict may be carried onto a new head without a session.
func priorCovered(prior Aggregate, pr PullRequest, state DispatchState, opts DispatchOptions) bool {
	if !opts.coverage().met(prior.Perspectives) {
		return false
	}
	for _, p := range priorOwed(prior, pr, state, opts.Perspectives) {
		if _, ok := prior.Perspectives[p]; !ok {
			return false
		}
	}
	return true
}

// UnansweredMissingHeads lists the "<perspective>/<head>" pairs an aggregate
// recorded as settled-missing (review.head_max_retries ran out) for which
// it holds no report from that head: the heads that judged nothing.
func UnansweredMissingHeads(agg Aggregate) []string {
	answered := map[string]bool{}
	for _, r := range agg.HeadReports {
		answered[missingHeadPair(r.Perspective, r.Head)] = true
	}
	var out []string
	for _, pair := range agg.MissingHeads {
		if !answered[strings.TrimSpace(pair)] {
			out = append(out, pair)
		}
	}
	return out
}

// PriorAnchorsDelta reports whether an earlier head's verdict can anchor a
// delta re-review at all: a verdict the delta rules accept (approve,
// changes_requested or requires_human) that no review head left
// unanswered, and in which no perspective's summary says only that a rate
// limit or a missing token kept it from reading the PR
// (priorLeftPerspectiveUnread). A head
// that never answered, or a perspective that never read the PR, judged
// nothing at that head, so the next head is reviewed in full and nothing
// is re-stamped. Such a perspective is still in Perspectives (its
// requires_human was recorded), so the per-perspective coverage checks do
// not catch it. The caller skips the compare for a prior that cannot anchor
// one.
func PriorAnchorsDelta(prior Aggregate) bool {
	switch prior.Verdict {
	case VerdictApprove, VerdictChangesRequested, VerdictRequiresHuman:
	default:
		return false
	}
	return len(UnansweredMissingHeads(prior)) == 0 && !priorLeftPerspectiveUnread(prior)
}

// covers reports whether the perspective reported at the delta's previous
// head, so a delta re-review asks it only about what changed since a head
// it read. A perspective absent there is reviewed in full.
func (d *DeltaContext) covers(p Perspective) bool {
	if d == nil {
		return false
	}
	_, ok := d.PreviousPerspectives[p]
	return ok
}

// deltaFor is the delta context for a kick covering ps: d when every one of
// them reported at the previous head, nil (a full review) otherwise. One
// kick carries one prompt, so a combined kick is a delta only when all of
// its perspectives can be.
func deltaFor(d *DeltaContext, ps ...Perspective) *DeltaContext {
	if d == nil {
		return nil
	}
	for _, p := range ps {
		if !d.covers(p) {
			return nil
		}
	}
	return d
}
