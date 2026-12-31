package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// A pull request from a fork nobody here can push to is still carried on
// (hivecommons/hive#28269). Two ways, tried in this order:
//
//   - The hive opens its own pull request on the author's commits (the adoption
//     engine's supersede path). The engine refuses the hive that where the
//     pull request itself edits a fenced file, and where the fork allows no
//     maintainer edits the hive does not do it.
//   - Another connected worker takes it under its own login: it pushes the fix
//     where the branch lets it, or opens a pull request that supersedes this one
//     and keeps the author's commits. That is the board's Reroute, which until
//     now only a person could press.
//
// Both give the head a fresh CI run, which is all some of them need. Only for an
// author the lanes trust: nobody is handed a stranger's branch.

// forkStepFor is how the hive goes on with a fork no worker may push to, and the
// login that carries it on takeoverReroute.
func (s *Server) forkStepFor(it StageTrackerItem, now time.Time) (how simpleTakeover, to string) {
	if !it.FromFork || it.Head == "" || s.stageTrackerMaintainerPolicy() != config.AdoptionMaintainerPolicyAdopt || !s.stageAdoptionEnabled() ||
		it.SentinelAlert || slices.Contains(it.Modifiers, modUnauthorized) {
		return takeoverNone, ""
	}
	repo := s.canonicalLaneRepo(it.Repo)
	rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	workflow := it.WorkflowPath || stageTrackerWorkflowPathHeld(it.Reason, rec, ok)
	// The engine re-reads its own guards, the author's standing included.
	copies := !workflow && forkRehomeSupersedeInReach(it, false) && s.adoptWriteAllowed(repo, it)
	if copies && !rec.ForkRehomeRefused(it.Head) && rec.WorkerTakeovers(it.Head, s.personDecidedAt(repo, it.Number)) == 0 {
		return takeoverFork, ""
	}
	if it.authorTrusted || it.laneTakesAuthor || s.authorOwnedReworkItem(it) || s.hiveAuthoredReworkItem(it) {
		if to = s.forkCarrier(it, workflow, now); to != "" {
			return takeoverReroute, to
		}
	}
	if copies {
		return takeoverFork, "" // refused or failed once; its cause may be gone
	}
	return takeoverNone, ""
}

// forkPushOwed reports a fork whose next step is a push its author is not there
// to make.
func (s *Server) forkPushOwed(it StageTrackerItem) bool {
	return it.Kind == "pr" && it.FromFork && !stageTrackerAuthorOnline(it) &&
		(stageTrackerReworkDefects(it).any() || s.freshRunOwed(it) || strings.HasPrefix(it.Reason, stagelabels.LaneReasonAdoptionStalledPrefix))
}

// forkCarrier picks the connected worker that carries a fork on: not its author,
// able to open a pull request under its own login, able to push workflow files
// where the pull request changes one, and with the fewest turns on this head.
func (s *Server) forkCarrier(it StageTrackerItem, workflow bool, now time.Time) string {
	var cands []RerouteCandidate
	if s.rerouteCandidates != nil {
		cands = s.rerouteCandidates(it.Author)
	} else {
		cands = s.contributeHub.RerouteCandidates(now, it.Author)
		cands = slices.DeleteFunc(cands, func(c RerouteCandidate) bool { return !s.contributeHub.loginCarriesFork(c.Login, workflow) })
	}
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
	turns := func(login string) (n int) {
		for _, a := range rec.FixAttempts {
			if a.Head == it.Head && a.SameWorker(login) {
				n++
			}
		}
		return n
	}
	best := ""
	for _, c := range cands { // least loaded first
		if best == "" || turns(c.Login) < turns(best) {
			best = c.Login
		}
	}
	return best
}

// loginCarriesFork reports whether a connected relay of login can open a pull
// request with its own GitHub login, one that changes workflow files included
// when workflow is set.
func (h *ContributeWSHub) loginCarriesFork(login string, workflow bool) bool {
	h.mu.RLock()
	conns := make([]*ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	return slices.ContainsFunc(conns, func(c *ContributorConnection) bool {
		c.mu.Lock()
		own := c.profile != nil && strings.EqualFold(c.profile.GitHubUsername, login)
		c.mu.Unlock()
		return own && relaySupportsFixPR(c) && !relayLacksOwnGitHubCredential(c) && (!workflow || !relayCannotPushWorkflows(c))
	})
}

// adoptWriteAllowed asks the write-back gate whether the hive may write to a
// contributor's pull request about carrying it on.
func (s *Server) adoptWriteAllowed(repo string, it StageTrackerItem) bool {
	if s.deps.GHClient == nil {
		return false
	}
	item := writeback.Item{Number: it.Number, IsPR: true, Author: it.Author, HiveAuthored: it.hiveAuthored, Labels: it.Labels}
	return s.deps.GHClient.WritebackGate().Decide(repo, item, writeback.KindContributorAdopt).Allowed
}

// requestForkTakeover asks the adoption engine for the hive's own copy: the mark
// on the stage record and the request label Adopt now puts on. The gate was
// asked in forkStepFor (adoptWriteAllowed).
// by says which takeover it is (stagelabels.AdoptForcedByTakeover).
func (s *Server) requestForkTakeover(ctx context.Context, repo string, it StageTrackerItem, by string, store *stagelabels.Store, now time.Time) error {
	gh := s.deps.GHClient
	if err := gh.EnsureIssueLabel(ctx, repo, delegatedecision.LabelAdoptSupersede, adoptRequestLabelColor, adoptRequestLabelDesc); err != nil {
		return err
	}
	if err := gh.AddLabels(ctx, repo, it.Number, []string{delegatedecision.LabelAdoptSupersede}); err != nil { // writeback:gated by adoptWriteAllowed, before a takeover is chosen
		return err
	}
	store.NoteAdoptionForced(stagelabels.Key(repo, it.Number), by, now)
	if s.deps.SweepNudge != nil {
		s.deps.SweepNudge(repo, it.Number)
	}
	return nil
}

// pullChangesWorkflows reads whether the pull request itself changes a fenced
// file, which the row knows only once the engine tripped over it.
func (s *Server) pullChangesWorkflows(ctx context.Context, repo string, number int) (bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	api := s.deps.GHClient.GoGitHub()
	if !ok || api == nil {
		return false, fmt.Errorf("no GitHub client for %s", repo)
	}
	files, err := delegatedPRFiles(ctx, api, owner, name, number)
	if err != nil {
		return false, err
	}
	return delegatedWorkflowPath(files), nil
}

// handForkOn gives the pull request to login, which pushes the fix or opens a
// pull request that supersedes this one. The hand-out itself writes nothing on
// GitHub; the note to the author is posted where the gate allows it.
func (s *Server) handForkOn(ctx context.Context, repo string, it StageTrackerItem, login string, now time.Time) error {
	key := stagelabels.Key(repo, it.Number)
	if rec, _ := s.stageStoreOrShared().Get(key); rec.RerouteTo != "" {
		s.contributeHub.CancelReroute(rec.RerouteTo, repo, it.Number) // the last one's turn is over
	}
	if _, _, err := s.rerouteRepoItem(ctx, repo, it.Number, s.delegateHiveID(), s.takeoverTitle(it, carryOnTitle(it)), login); err != nil {
		return err
	}
	s.openFixAttempt(repo, it.Number, it.Head, login, "", now)
	return nil
}

// carryOnTitle is the work a worker carries on from somebody else's branch.
func carryOnTitle(it StageTrackerItem) string {
	title := "Bring it up to date with its base and get it green"
	if needsMessageRewrite(it) {
		title += ". Open a pull request of your own on the author's commits, without the message lines that credit an AI tool, and do not push to the author's branch"
	}
	return title
}

// freshRunOwed reports a red head that needs only a CI run the hive may not
// start. A new commit starts one.
func (s *Server) freshRunOwed(it StageTrackerItem) bool {
	return s.rerunRefusedOnHead(it) || stageTrackerRedOnHead(it) && s.ciRerunRefused(it, s.canonicalLaneRepo(it.Repo))
}
