package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// forkTakeoverInReachFor builds the ownership hook that tells a needs-human
// labelled fork PR the hive can now supersede. org qualifies a bare
// repository name the snapshot carries. A nil store, a head with no record,
// an adopted head, a workflow-path fence, a sentinel alert or an unauthorized
// step leaves the PR a person's. The ownership pass has already handled
// holds before calling this hook.
func forkTakeoverInReachFor(store *stagelabels.Store, org, sentinelLabel string, server *Server) func(github.PullRequest) bool {
	if store == nil {
		return nil
	}
	if sentinelLabel == "" {
		sentinelLabel = config.DefaultSentinelLabel
	}
	return func(pr github.PullRequest) bool {
		head := strings.TrimSpace(pr.HeadSHA)
		if !pr.FromFork || !pr.MaintainerCanModify || head == "" {
			return false
		}
		rec, ok := forkTakeoverRecord(store, pr.Repo, org, pr.Number)
		if !ok || !rec.ForkRehomeRefused(head) {
			return false
		}
		row := StageTrackerItem{
			Kind: "pr", FromFork: pr.FromFork, MaintainerCanModify: pr.MaintainerCanModify,
			Adopted:       rec.Adopted(head) || rec.AdoptedInPlace(),
			WorkflowPath:  stageTrackerWorkflowPathHeld(rec.Reason, rec, true),
			SentinelAlert: stageTrackerHasLabel(pr.Labels, sentinelLabel),
			Labels:        pr.Labels,
		}
		row.UnauthorizedStep, _ = stageTrackerUnauthorized(rec.Reason)
		// The reach check runs twice on purpose: this first pass is a cheap
		// early-out that skips the sentinel verifier's GitHub read below
		// for a row that can never be in reach, and the second re-checks
		// after that read, because a live sentinel alert it finds on the
		// head flips the row out of reach.
		if !forkRehomeSupersedeInReach(row, false) {
			return false
		}
		if server != nil {
			if verifier, err := server.reviewEvidenceVerifier(); err == nil {
				repo := pr.Repo
				if !strings.Contains(repo, "/") && org != "" {
					repo = org + "/" + repo
				}
				row.SentinelAlert, _, _, _ = server.stageTrackerSentinel(&verifier, repo, pr.Number, head, pr.Labels)
			}
		}
		return forkRehomeSupersedeInReach(row, false)
	}
}

// forkTakeoverRecord reads the stage record under either spelling the
// snapshot may carry for the repository.
func forkTakeoverRecord(store *stagelabels.Store, repo, org string, number int) (stagelabels.Record, bool) {
	if rec, ok := store.Get(stagelabels.Key(repo, number)); ok {
		return rec, true
	}
	repo = strings.TrimSpace(repo)
	org = strings.TrimSpace(org)
	if org == "" || repo == "" || strings.Contains(repo, "/") {
		return stagelabels.Record{}, false
	}
	return store.Get(stagelabels.Key(org+"/"+repo, number))
}

// forkRehomeTakeoverWaitReason is the wait for a fork PR the hive's supersede
// now carries. It names the actor (the hive) so the row never reads as a
// decision still owed by a person.
const forkRehomeTakeoverWaitReason = "The hive declined to re-home this fork once; its fork now allows maintainer edits, so the hive supersedes it with its own PR carrying the author's commits. Nothing here needs a person."
