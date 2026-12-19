package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Stage labels the write-back gate kept off a PR (hivecommons/hive#15122
// containment). The stage engine still records the stage, but the bands and
// the your-turn decision read labels, so a contributor PR the hive parked at
// 085 showed as "blocked" with no reason and was in nobody's inbox
// (projectbluefin, 2026-10-30 → 11-05: 24 PRs, among them
// projectbluefin/fsdk-containers#491 and projectbluefin/utah-packages#812).
// The snapshot carries the recorded stage beside the real labels, and every
// reader that decodes a PR (frontendPullRequest) sees it in place of the
// stage labels GitHub has.

// attachSuppressedStages stamps each snapshot PR whose last stage write the
// gate refused with the stage its record holds.
func attachSuppressedStages(repos []FrontendRepo, store *stagelabels.Store) {
	if store == nil {
		return
	}
	for ri := range repos {
		repoName := overviewRepoName(repos[ri])
		stamp := func(items []any) {
			for i, raw := range items {
				if next, ok := stampedPR(raw, store, repoName); ok {
					items[i] = next
				}
			}
		}
		stamp(repos[ri].OpenPrs)
		stamp(repos[ri].HeldPrs)
	}
}

// restampSuppressedStages re-reads the held-back stage of every open and
// held PR of repo after a webhook patch rewrote its entries. The lists are
// replaced, never mutated, when a stamp changes: a snapshot handed out
// earlier shares them. Without it a PR the gate held back after the last
// full publish stayed unstamped until the next one, and a patch re-inserted
// from a webhook read carried no stamp at all (hivecommons/hive#22488).
func restampSuppressedStages(repo *FrontendRepo, store *stagelabels.Store) {
	if repo == nil || store == nil {
		return
	}
	repoName := overviewRepoName(*repo)
	restamp := func(items []any) []any {
		var out []any
		for i, raw := range items {
			next, ok := stampedPR(raw, store, repoName)
			if !ok || !stampChanged(raw, next) {
				continue
			}
			if out == nil {
				out = append(make([]any, 0, len(items)), items...)
			}
			out[i] = next
		}
		if out == nil {
			return items
		}
		return out
	}
	repo.OpenPrs = restamp(repo.OpenPrs)
	repo.HeldPrs = restamp(repo.HeldPrs)
}

// stampedPR is a snapshot PR entry (a FrontendPR, by value or pointer)
// carrying the stage its record holds while the gate keeps labels off it.
// A pointer entry comes back as a new pointer; the old one is left as is.
// The record is keyed by suppressedStageRepo, as the Overview card keys its
// stage facts, so the stamp and the card read the same record.
func stampedPR(raw any, store *stagelabels.Store, repoName string) (any, bool) {
	switch v := raw.(type) {
	case FrontendPR:
		v.SuppressedStage, v.SuppressedStageReason = suppressedStageFor(store, suppressedStageRepo(v.Repo, repoName), v.Number)
		return v, true
	case *FrontendPR:
		if v == nil {
			return nil, false
		}
		cp := *v
		cp.SuppressedStage, cp.SuppressedStageReason = suppressedStageFor(store, suppressedStageRepo(cp.Repo, repoName), cp.Number)
		return &cp, true
	}
	return nil, false
}

// suppressedStageRepo is the owner/name a PR's stage record is keyed by:
// the entry's own repo when it is a full owner/name, else the snapshot
// repo's. It must match the Overview card's key for the same row.
func suppressedStageRepo(rowRepo, repoName string) string {
	if strings.Contains(rowRepo, "/") {
		return rowRepo
	}
	return repoName
}

// stampChanged reports whether next carries another stamp than raw.
func stampChanged(raw, next any) bool {
	stampOf := func(x any) (string, string) {
		switch v := x.(type) {
		case FrontendPR:
			return v.SuppressedStage, v.SuppressedStageReason
		case *FrontendPR:
			if v != nil {
				return v.SuppressedStage, v.SuppressedStageReason
			}
		}
		return "", ""
	}
	a, ar := stampOf(raw)
	b, br := stampOf(next)
	return a != b || ar != br
}

// suppressedStageFor is the PR stage label the record holds while the gate
// keeps labels off the item, with the gate's reason; "" otherwise.
func suppressedStageFor(store *stagelabels.Store, repo string, number int) (string, string) {
	rec, ok := store.Get(stagelabels.Key(repo, number))
	if !ok || !rec.LabelsSuppressed || !rec.Stage.Applies(stagelabels.PRItem) {
		return "", ""
	}
	return rec.Stage.Label(), rec.LabelsSuppressedReason
}

// withSuppressedStage is pr as the hive tracks it: its stage/* labels
// replaced by stage, the one it could not write. Labels are copied; the
// snapshot keeps what GitHub shows.
func withSuppressedStage(pr github.PullRequest, stage string) github.PullRequest {
	if stage == "" {
		return pr
	}
	labels := make([]string, 0, len(pr.Labels)+1)
	for _, l := range pr.Labels {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "stage/") {
			labels = append(labels, l)
		}
	}
	pr.Labels = append(labels, stage)
	return pr
}

// withSuppressedStageNote tells the person a your-turn PR was put in front
// of that GitHub does not show the stage: they will not find the label.
func withSuppressedStageNote(o Ownership, stage string) Ownership {
	if stage == "" || !o.YourTurn {
		return o
	}
	o.Reason += " (the hive holds it at " + stage + "; the write-back gate kept the label off GitHub)"
	return o
}

// suppressedByOptInOnly reports a stage label the write-back gate kept off
// GitHub only because the item lacks the repository's opt-in label. On a
// hive that requires that label on people's items this is the steady
// state, not a policy fault, so the PR is placed by its recorded stage.
func suppressedByOptInOnly(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), writeback.ReasonNeedsLabel)
}
