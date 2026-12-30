package automerge

// The park labels a person's hand leaves on a pull request
// (hivecommons/hive#27407, owner decision 2026-12-28): `needs-human` and
// the `do-not-merge` family always stop an adoption when a person applied
// them, the way `hold` does. The hive itself parks pull requests with
// `needs-human` (a relay hand-off, an 085 park) and prow's `wip` plugin
// mirrors the draft bit on `do-not-merge/work-in-progress`, so the bare
// label is not the person's: only one whose newest label event on the pull
// request is a person's `labeled` parks it. The bot re-run
// (automerge_unattended_ci_rerun.go) already leaves a pull request carrying
// any of these labels alone on the label itself, whoever applied it.

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// personParkWIPMirror is prow's `wip` plugin's mirror of the draft bit: a
// bot's, never a person's park, and a draft has its own takeover path
// (automerge_draft_takeover.go).
const personParkWIPMirror = "do-not-merge/work-in-progress"

// personParkCandidates lists the labels on a pull request that park it for
// a person when a person applied them: `needs-human` and the
// `do-not-merge` family other than the draft mirror. `hold`, `do-not-merge`
// and `do-not-merge/hold` block adoption whoever applied them
// (adoptionBlocked); they stay candidates so a person's application of one
// is still reported with the label it names.
func personParkCandidates(labels []string) []string {
	var out []string
	for _, l := range labels {
		key := strings.ToLower(strings.TrimSpace(l))
		if key == personParkWIPMirror {
			continue
		}
		if key == stageengine.NeedsHumanLabel || hgithub.IsDoNotMergeLabel(key) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// personParkEvent is the newest `labeled` or `unlabeled` event of one park
// candidate on the pull request.
type personParkEvent struct {
	kind  string
	actor *gh.User
	at    time.Time
}

// personParkLabel reports the first of obs's park candidates a person
// applied: the newest `labeled` or `unlabeled` event of the label on the
// pull request is a person's `labeled` (a login that is neither a bot nor
// this hive's App). A label the hive or another bot applied, or that was
// taken off last, does not park the pull request. readable is false when
// the events could not be read: adoption cannot be undone, so the caller
// defers — like the permission-read deferral — instead of adopting past a
// label it could not judge.
func (c *Engine) personParkLabel(ctx context.Context, obs stageObservation) (label string, readable bool) {
	candidates := personParkCandidates(obs.Labels)
	if c == nil || len(candidates) == 0 || obs.Owner == "" || obs.Repo == "" || obs.Number <= 0 {
		return "", true
	}
	want := make(map[string]bool, len(candidates))
	for _, l := range candidates {
		want[strings.ToLower(l)] = true
	}
	newest := map[string]personParkEvent{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := c.gh.Issues.ListIssueEvents(ctx, obs.Owner, obs.Repo, obs.Number, opts)
		if err != nil {
			c.warn("stage labels: reading who applied the park labels failed; adoption deferred", "repo", obs.Display, "pr", obs.Number, "labels", candidates, "error", err)
			return "", false
		}
		for _, event := range page {
			if event == nil {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(event.GetLabel().GetName()))
			kind := event.GetEvent()
			if !want[key] || (kind != "labeled" && kind != "unlabeled") {
				continue
			}
			at := event.GetCreatedAt().Time
			if prev, seen := newest[key]; !seen || !at.Before(prev.at) {
				newest[key] = personParkEvent{kind: kind, actor: event.GetActor(), at: at}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, l := range candidates {
		event, seen := newest[strings.ToLower(l)]
		if seen && event.kind == "labeled" && c.isPersonLogin(event.actor) {
			return l, true
		}
	}
	return "", true
}
