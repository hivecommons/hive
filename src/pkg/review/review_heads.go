package review

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Review heads (hivecommons/hive#13542): a base reviewer's
// agents.<name>.review_heads each review every perspective, so two or more
// models judge the same perspective independently. This file holds the
// planner side: choosing the head reviewers, working out which
// (perspective, head) pairs a PR head still needs, and planning record-only
// kicks for them: one per pair with split perspectives, one per head carrying
// all of that head's missing pairs under combined perspectives
// (hivecommons/hive#15058).

// dispatchReviewers splits the review-capable agents into the heads this
// cycle dispatches to and the plain reviewers that follow the ordinary path.
// Agents derived from review_heads are heads with split and combined
// perspectives alike; the bases that declare them, and those bases' plain
// replicas, are left for the decision step and every other reviewer stays on
// the ordinary path, so a lane without heads is never silently dropped
// (config.validateReviewHeads rejects such a mix, since head dispatch leaves
// it nothing to review). Combined perspectives only change how many kicks a
// head gets per PR head (dispatchHeads), not who reviews.
func dispatchReviewers(reviewers []AgentCapability) (heads, others []AgentCapability) {
	declaring := map[string]bool{}
	for _, r := range reviewers {
		if r.HasReviewHeads {
			declaring[r.Name] = true
		}
		if r.ReviewHead != "" {
			heads = append(heads, r)
		}
	}
	for _, r := range reviewers {
		switch {
		case r.ReviewHead != "":
			continue
		case len(heads) > 0 && (r.HasReviewHeads || declaring[baseOf(r)]):
			// A head-declaring base and its plain replicas review only
			// through their heads.
			continue
		}
		others = append(others, r)
	}
	return heads, others
}

// headGroups groups head reviewers by head key, returning the keys in order.
func headGroups(reviewers []AgentCapability) ([]string, map[string][]AgentCapability) {
	groups := map[string][]AgentCapability{}
	for _, r := range reviewers {
		if r.ReviewHead == "" {
			continue
		}
		groups[r.ReviewHead] = append(groups[r.ReviewHead], r)
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, groups
}

// headPerspective is one (perspective, head) review.
type headPerspective struct {
	Perspective Perspective
	Head        string
}

// pendingMissingHeadPerspectives lists the (perspective, head) pairs this PR
// head still needs: not pending for that head and not already reported by it.
// A pending entry or reported perspective that carries no head (asked before
// review_heads were configured) covers the perspective for every head, so
// turning heads on never re-reviews a perspective already asked.
func pendingMissingHeadPerspectives(state DispatchState, pr PullRequest, perspectives []Perspective, heads []string, delivered map[Perspective]Verdict, deliveredHeads map[Perspective][]string) []headPerspective {
	covered := map[headPerspective]bool{}
	coveredAll := map[Perspective]bool{}
	// A head that ran out of retries while another head answered is settled
	// for the decision step and is not re-sent.
	for _, m := range state.MissingHeads {
		if samePRHead(m.Repo, m.Number, m.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			covered[headPerspective{m.Perspective, m.Head}] = true
		}
	}
	for _, p := range state.Pending {
		if !samePRHead(p.Repo, p.Number, p.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) ||
			strings.TrimSpace(p.BodyDigest) != strings.TrimSpace(pr.BodyDigest) {
			continue
		}
		if p.Head == "" {
			coveredAll[p.Perspective] = true
			continue
		}
		covered[headPerspective{p.Perspective, p.Head}] = true
	}
	for p := range delivered {
		hs := deliveredHeads[p]
		if len(hs) == 0 {
			coveredAll[p] = true
			continue
		}
		for _, h := range hs {
			covered[headPerspective{p, h}] = true
		}
	}
	if len(perspectives) == 0 {
		perspectives = DefaultPerspectives
	}
	var missing []headPerspective
	for _, p := range perspectives {
		if coveredAll[p] {
			continue
		}
		for _, h := range heads {
			if !covered[headPerspective{p, h}] {
				missing = append(missing, headPerspective{p, h})
			}
		}
	}
	return missing
}

// dispatchHeads plans one record-only kick per missing (perspective, head)
// for this PR, each to a replica of that head with no review kick in flight
// (freeReviewer; a busy head's perspectives wait for a later cycle), and returns the
// parallel slots left. Each kick costs one slot. max_perspectives_per_pr still
// bounds how many perspectives a PR head receives; an admitted perspective is
// asked of every head so it is judged by all of them.
//
// Under combined perspectives (hivecommons/hive#15058) each head instead gets
// ONE kick carrying every perspective it still owes, so a PR costs one kick
// per head rather than heads × perspectives, and each model reads the diff
// once. The head records a JSON array with one verdict per perspective, and
// the pending entries stay one per (perspective, head), so settling, expiry,
// head_max_retries and the decision step work per pair exactly as with split
// perspectives: a head that answers only some perspectives is re-asked for
// the rest. As with any combined review, max_perspectives_per_pr does not
// apply, and the kick costs one slot.
//
// Heads run with their own backend and model, so no review_models pool or
// perspective_models override applies: the head IS the model.
func (p *DispatchPlan) dispatchHeads(pr PullRequest, reviewers []AgentCapability, opts DispatchOptions, delivered map[Perspective]Verdict, deliveredHeads map[Perspective][]string, asked map[Perspective]bool, revisiting bool, delta *DeltaContext, availableSlots int, now time.Time) int {
	keys, groups := headGroups(reviewers)
	if len(keys) == 0 {
		return availableSlots
	}
	missing := pendingMissingHeadPerspectives(p.State, pr, opts.Perspectives.List(), keys, delivered, deliveredHeads)
	if opts.CombinedPerspectives {
		return p.dispatchCombinedHeads(pr, keys, groups, missing, opts, revisiting, delta, availableSlots, now)
	}
	if perPR := opts.effectiveMaxPerspectivesPerPR(); perPR > 0 {
		admitted := map[Perspective]bool{}
		for _, e := range p.State.Pending {
			if samePRHead(e.Repo, e.Number, e.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
				admitted[e.Perspective] = true
			}
		}
		for persp := range delivered {
			admitted[persp] = true
		}
		// A perspective asked on this head whose rows expired, with no
		// report, holds its place in the budget: it is owed until it
		// reports, so it is admitted again even when the delivered
		// perspectives (a queue-mode report nobody asked for, say) already
		// fill the count, as on the split path. In the hive's dispatch
		// order, and in one cycle no more than the cap as it stands now.
		reasked := 0
		for _, persp := range opts.Perspectives.List() {
			if asked[persp] && !admitted[persp] && reasked < perPR {
				admitted[persp] = true
				reasked++
			}
		}
		var kept []headPerspective
		for _, m := range missing {
			if !admitted[m.Perspective] {
				if len(admitted) >= perPR {
					continue
				}
				admitted[m.Perspective] = true
			}
			kept = append(kept, m)
		}
		missing = kept
	}
	for _, m := range missing {
		if availableSlots <= 0 {
			break
		}
		reviewer, free := freeReviewer(groups[m.Head], p.inFlight(opts, now))
		if !free {
			// Every replica of this head is mid-review; a later cycle asks
			// the first one to free up. Other heads may still have room.
			continue
		}
		msg := BuildPerspectivePromptWith(m.Perspective, pr, PromptOptions{
			HeadRecordOnly:         m.Head,
			Revise:                 revisiting,
			Perspectives:           opts.Perspectives,
			ProposeFixesOnly:       !fixPushAllowed(pr, opts),
			ProposeFixesBotAuthor:  proposeFixesBotAuthor(pr, opts),
			WritingGuideSection:    opts.WritingGuideSection,
			ReviewBotLogins:        opts.ReviewBotLogins,
			ReviewBotMinPriority:   opts.ReviewBotMinPriority,
			BlockAt:                opts.BlockAt,
			VerifyOwnBlockingNotes: opts.VerifyOwnBlockingNotes,
			ReviewBackend:          reviewer.Backend,
			ReviewModel:            reviewer.Model,
			Delta:                  deltaFor(delta, m.Perspective),
		})
		p.ReviewKicks = append(p.ReviewKicks, DispatchKick{RequestedChanges: pr.RequestedChanges, Agent: reviewer.Name, Message: msg, PRRef: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), Kind: "review", Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: m.Perspective, Head: m.Head, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewBackend: reviewer.Backend, ReviewModel: reviewer.Model, DeltaPreviousHead: deltaPreviousHead(deltaFor(delta, m.Perspective)), Priority: pr.Priority})
		p.State.Pending = append(p.State.Pending, PendingReview{RequestedChanges: pr.RequestedChanges, Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: m.Perspective, Agent: reviewer.Name, Head: m.Head, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewModel: strings.TrimSpace(reviewer.Model), DeltaPreviousHead: deltaPreviousHead(deltaFor(delta, m.Perspective)), Dispatched: now})
		availableSlots--
	}
	return availableSlots
}

// dispatchCombinedHeads is dispatchHeads under combined perspectives: one
// record-only kick per head with a free replica, carrying every missing
// perspective of that head, and one pending entry per (perspective, head).
func (p *DispatchPlan) dispatchCombinedHeads(pr PullRequest, keys []string, groups map[string][]AgentCapability, missing []headPerspective, opts DispatchOptions, revisiting bool, delta *DeltaContext, availableSlots int, now time.Time) int {
	byHead := map[string][]Perspective{}
	for _, m := range missing {
		byHead[m.Head] = append(byHead[m.Head], m.Perspective)
	}
	for _, head := range keys {
		perspectives := byHead[head]
		if len(perspectives) == 0 {
			continue
		}
		if availableSlots <= 0 {
			break
		}
		reviewer, free := freeReviewer(groups[head], p.inFlight(opts, now))
		if !free {
			continue
		}
		kickDelta := deltaFor(delta, perspectives...)
		msg := BuildCombinedPrompt(pr, perspectives, PromptOptions{
			HeadRecordOnly:         head,
			Revise:                 revisiting,
			Perspectives:           opts.Perspectives,
			ProposeFixesOnly:       !fixPushAllowed(pr, opts),
			ProposeFixesBotAuthor:  proposeFixesBotAuthor(pr, opts),
			WritingGuideSection:    opts.WritingGuideSection,
			ReviewBotLogins:        opts.ReviewBotLogins,
			ReviewBotMinPriority:   opts.ReviewBotMinPriority,
			BlockAt:                opts.BlockAt,
			VerifyOwnBlockingNotes: opts.VerifyOwnBlockingNotes,
			ReviewBackend:          reviewer.Backend,
			ReviewModel:            reviewer.Model,
			Delta:                  kickDelta,
		})
		p.ReviewKicks = append(p.ReviewKicks, DispatchKick{RequestedChanges: pr.RequestedChanges, Agent: reviewer.Name, Message: msg, PRRef: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), Kind: "review", Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: perspectives[0], Perspectives: perspectives, Head: head, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewBackend: reviewer.Backend, ReviewModel: reviewer.Model, DeltaPreviousHead: deltaPreviousHead(kickDelta), Priority: pr.Priority})
		for _, persp := range perspectives {
			p.State.Pending = append(p.State.Pending, PendingReview{RequestedChanges: pr.RequestedChanges.ForPerspective(perspectives[0], persp), Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: persp, Agent: reviewer.Name, Head: head, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewModel: strings.TrimSpace(reviewer.Model), DeltaPreviousHead: deltaPreviousHead(kickDelta), Dispatched: now})
		}
		availableSlots--
	}
	return availableSlots
}

// removePendingForPerspectivesAndHeads is removePendingForPerspectives for a
// head-aware aggregate: a head's pending entry is dropped only once that head
// has reported the perspective, so the other heads' entries keep their TTL.
// Entries without a head, or an aggregate without head data, behave exactly
// as removePendingForPerspectives.
func removePendingForPerspectivesAndHeads(pending []PendingReview, pr PullRequest, reported map[Perspective]Verdict, heads map[Perspective][]string) []PendingReview {
	if len(heads) == 0 {
		return removePendingForPerspectives(pending, pr, reported)
	}
	out := pending[:0]
	for _, p := range pending {
		_, done := reported[p.Perspective]
		if _, hasHeads := heads[p.Perspective]; hasHeads {
			done = true
		}
		if done && samePRHead(p.Repo, p.Number, p.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			// The decision dispatch stays pending until its decided report
			// settles the PR head: the heads' reports for a perspective do not
			// answer it.
			if p.Decision {
				out = append(out, p)
				continue
			}
			if p.Head == "" || containsHead(heads[p.Perspective], p.Head) {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

func containsHead(items []string, want string) bool {
	for _, s := range items {
		if s == want {
			return true
		}
	}
	return false
}
