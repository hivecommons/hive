package github

import (
	"context"
	"slices"
	"sort"
	"time"

	gh "github.com/google/go-github/v72/github"
)

const (
	attributedPRDifficultyPerPass  = 5
	attributedPRDifficultyMaxTries = 5
)

// attributedPRLabels preserves the distinction between omitted labels and an
// explicit empty list, so a thin payload cannot erase previously read labels.
func attributedPRLabels(labels []*gh.Label) []string {
	names := extractPRLabels(labels)
	if names == nil && labels != nil {
		return []string{}
	}
	return names
}

func (r *attributedPRRecord) difficultyPending() bool {
	// Outside-queue PRs do not contribute to model difficulty scores.
	return !r.OutsideQueue && !r.MergedAt.IsZero() && (!r.SizeKnown || r.Labels == nil) && r.DifficultyTries < attributedPRDifficultyMaxTries
}

// backfillAttributedPRDifficulty fetches at most attributedPRDifficultyPerPass
// PRs per enumeration pass, at low pacing and only with a normal API budget.
// Transient API failures don't count toward attributedPRDifficultyMaxTries.
func (c *Client) backfillAttributedPRDifficulty(ctx context.Context, h *attributedPRHistory, repos []string) {
	if len(repos) == 0 || !c.attributedPRBackfillAllowed(ctx) {
		return
	}
	ctx = WithPacingClass(ctx, PacingLow)
	for i, pr := range h.difficultyCandidates(repos) {
		if i == attributedPRDifficultyPerPass || !c.attributedPRBackfillAllowed(ctx) {
			return
		}
		owner, repo := c.splitRepo(pr.repo)
		full, _, err := c.client.PullRequests.Get(ctx, owner, repo, pr.number)
		if err != nil {
			switch classifyAttributedPRBackfillErr(ctx, err) {
			case attributedPRBackfillErrStop:
				return
			case attributedPRBackfillErrTransient:
				continue
			}
		}
		h.recordDifficulty(pr.key, full)
	}
}

type attributedPRDifficultyCandidate struct {
	key, repo     string
	number, tries int
	mergedAt      time.Time
}

// difficultyCandidates is independent of the history/rework cursor: older
// stores can already have completed that walk without ever seeing sizes.
func (h *attributedPRHistory) difficultyCandidates(repos []string) []attributedPRDifficultyCandidate {
	h.mu.Lock()
	var pending []attributedPRDifficultyCandidate
	for key, rec := range h.file.Records {
		if rec.difficultyPending() && slices.Contains(repos, rec.Repo) {
			pending = append(pending, attributedPRDifficultyCandidate{key, rec.Repo, rec.Number, rec.DifficultyTries, rec.MergedAt})
		}
	}
	h.mu.Unlock()
	// Prefer recent merges, but let untried records go before retries.
	sort.Slice(pending, func(i, j int) bool {
		a, b := pending[i], pending[j]
		if a.tries != b.tries {
			return a.tries < b.tries
		}
		if !a.mergedAt.Equal(b.mergedAt) {
			return a.mergedAt.After(b.mergedAt)
		}
		return a.key < b.key
	})
	return pending
}

// recordDifficulty fills only missing data and counts incomplete reads
// toward attributedPRDifficultyMaxTries.
func (h *attributedPRHistory) recordDifficulty(key string, full *gh.PullRequest) {
	var size PullRequest
	stampPRDiffSize(&size, full)
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.file.Records[key]
	if rec == nil || !rec.difficultyPending() {
		return
	}
	if full != nil && rec.Labels == nil {
		rec.Labels = attributedPRLabels(full.Labels)
	}
	if !rec.SizeKnown && size.DiffSizeKnown {
		rec.Additions, rec.Deletions, rec.ChangedFiles, rec.SizeKnown = size.DiffAdditions, size.DiffDeletions, size.DiffChangedFiles, true
	}
	if !rec.SizeKnown || rec.Labels == nil {
		rec.DifficultyTries++
	}
	h.dirty = true
}
