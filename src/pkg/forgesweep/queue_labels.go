package forgesweep

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Queue-label pass (hivecommons/hive#25939).
//
// The automerge sweep is queue-label driven: a change request merges only
// once it carries the configured automerge label, applied by someone other
// than its author who holds write on the repository. On GitHub the DCO bot
// applies the `dco` label and the verdict flow queues the pull request; on a
// forge nothing applies either label, so an approved, green, mergeable
// change request never enters the merge queue — the sweep skips it as
// not-labelled forever.
//
// This pass is the hive-side actor the forge lacks: when the change
// request's recorded review verdict is an approve for exactly its current
// head and CI is green there, the hive applies the `dco` label (derived from
// the change request's own commit trailers, never on trust) and the
// automerge label through its own service identity. That identity is exactly
// what the sweep's admission checks demand: not the change request's author
// (the pass never queues the hive's own change requests, which keep waiting
// for a person), not a shared contributor login, and holding write on the
// repository. The write-back gate decides every write under the same
// self-satisfy-approval kind the GitHub merge-gate pass uses, so an approving
// verdict the swarm recorded is what authorises the labels, exactly as it
// authorises Prow's `lgtm` and `approved` there.

// signedOffByRE matches one Signed-off-by trailer line. It mirrors the
// trailer pattern in pkg/github/merge_signoff.go (signedOffByRE there): keep
// the two in step, a tightened one must be tightened in the other.
var signedOffByRE = regexp.MustCompile(`(?mi)^Signed-off-by:\s*\S`)

// QueueVerdict is the recorded review verdict for one change request head,
// as the queue pass reads it from the artifact the review swarm writes
// (review-verdicts.json). It is the evidence that authorises the queue
// labels: only an aggregate that is complete, unanimous and merge-eligible
// on exactly this head (Approved) may release a merge.
type QueueVerdict struct {
	// Approved is true only for a complete, unanimous, merge-eligible
	// approve on HeadSHA: every configured perspective reported and every
	// one of them is an approving verdict.
	Approved bool
	// Verdict is the aggregate's normalized verdict ("approve",
	// "changes_requested", "requires_human", "reject", "incomplete"), for
	// the audit trail.
	Verdict string
	// HeadSHA is the head the aggregate judged. The pass refuses a verdict
	// recorded for any other head.
	HeadSHA string
}

// QueueOutcome is one change request's queue-admission verdict.
type QueueOutcome struct {
	Repo   string
	Number int
	// Queued is true when the pass applied the missing queue labels.
	Queued bool
	// Labels names the labels the pass applied.
	Labels []string
	// Reason names why the pass declined, when it did.
	Reason string
}

// queueWarned remembers the repo/kind/state keys whose misconfiguration
// warning the queue passes already logged. A Sweeper is rebuilt for every
// pass, so, like selfWriteWarned, the memory lives at package level: a stable
// misconfiguration warns once per state per process instead of on every
// sweep (#25478). The check still runs each pass, and a changed state warns
// again.
var queueWarned sync.Map

// The warn-once kinds of the queue pass. clearQueueWarned forgets exactly
// this list, so a new kind is added here and nowhere else.
const (
	queueWarnCommits    = "commits"
	queueWarnLogin      = "login"
	queueWarnPermission = "permission"
)

var queueWarnKinds = []string{queueWarnCommits, queueWarnLogin, queueWarnPermission}

// The warn-once kinds of the queue-admission pass
// (queue_admission.go). They live in the same map under their own kinds, so
// the two passes warn and clear independently: the queue pass's healthy
// clear must not forget an admission misconfiguration that still stands, and
// the admission pass's must not forget the queue pass's. clearAdmitWarned
// forgets exactly this list.
const (
	queueWarnAdmitCommits    = "admit-commits"
	queueWarnAdmitLogin      = "admit-login"
	queueWarnAdmitSweepLogin = "admit-sweep-login"
)

var admitWarnKinds = []string{queueWarnAdmitCommits, queueWarnAdmitLogin, queueWarnAdmitSweepLogin}

// warnQueueOnce logs a stable-state warning once per distinct state for the
// repo and kind; clearQueueWarned and clearAdmitWarned forget the repo's
// kinds once the state is healthy, so a later regression warns again.
func (s *Sweeper) warnQueueOnce(repo, kind, state, msg string, args ...any) {
	key := repo + "\x00" + kind
	if prev, _ := queueWarned.Swap(key, state); prev != state {
		s.log().Warn(msg, args...)
	}
}

// clearQueueWarned forgets every warn-once kind for the repo, so a state that
// regresses after recovering warns again.
func clearQueueWarned(repo string) {
	for _, k := range queueWarnKinds {
		queueWarned.Delete(repo + "\x00" + k)
	}
}

// clearAdmitWarned forgets every queue-admission warn-once kind for the repo,
// so a state that regresses after recovering warns again.
func clearAdmitWarned(repo string) {
	for _, k := range admitWarnKinds {
		queueWarned.Delete(repo + "\x00" + k)
	}
}

// QueueApproved applies the queue labels to every open change request whose
// recorded verdict approves its current head. It runs before AutoMerge in
// the same pass, so a change request it queues is merged by the automerge
// sweep's own gates (label provenance, CI, mergeability, head pinning) on
// this or a later pass. A sweeper without a Verdict resolver (GitLab, whose
// wiring installs none) admits nothing.
func (s *Sweeper) QueueApproved(ctx context.Context) []QueueOutcome {
	if s.API == nil || s.AutoMergeEnabled == nil || strings.TrimSpace(s.AutoMergeLabel) == "" || s.Verdict == nil {
		return nil
	}
	var out []QueueOutcome
	for _, repo := range s.Repos {
		if ctx.Err() != nil {
			break
		}
		if !s.AutoMergeEnabled(repo) {
			continue
		}
		api, err := s.API(repo)
		if err != nil {
			s.log().Warn("forgejo queue: client unavailable", "repo", repo, "error", err)
			continue
		}
		commits, ok := api.(forge.PullCommitReader)
		if !ok {
			s.warnQueueOnce(repo, queueWarnCommits, "unsupported", "forgejo queue: the adapter cannot read change request commits, so no DCO verdict can be derived; queueing is off for this repo", "repo", repo)
			continue
		}
		// The hive's own forge user applies the labels, so its identity must
		// pass the admission checks the automerge sweep applies to the
		// labeler: not a shared contributor login, and holding write on the
		// repository. Not being the change request's author is checked per
		// change request below.
		self, err := api.Self(ctx)
		if err != nil {
			s.log().Warn("forgejo queue: token user unknown (if the token is limited to specific repositories, set forgejo.login to the token's own user)", "repo", repo, "error", err)
			continue
		}
		if s.isContributorLogin(self) {
			s.warnQueueOnce(repo, queueWarnLogin, self, "forgejo queue: the hive's own login is a shared contributor identity, so its automerge label is never a release", "repo", repo, "login", self)
			continue
		}
		perm, err := api.Permission(ctx, repo, self)
		if err != nil {
			s.log().Warn("forgejo queue: the hive's own permission could not be read", "repo", repo, "login", self, "error", err)
			continue
		}
		if !releaseAccess[perm] {
			s.warnQueueOnce(repo, queueWarnPermission, self+"\x00"+perm, "forgejo queue: the hive's own user lacks write on the repo, so its automerge label is never a release; check forgejo.login", "repo", repo, "login", self, "permission", perm)
			continue
		}
		clearQueueWarned(repo)
		crs, err := api.ListOpenChangeRequests(ctx, repo)
		if err != nil {
			s.log().Warn("forgejo queue: listing pull requests failed", "repo", repo, "error", err)
			continue
		}
		for _, cr := range crs {
			if ctx.Err() != nil {
				break
			}
			// The list payload's labels are the cheap pre-filter the
			// automerge sweep uses too: a draft or a change request already
			// carrying the queue label needs no fresh read.
			if cr.Draft || hasLabel(cr.Labels, s.AutoMergeLabel) {
				continue
			}
			o := s.tryQueue(ctx, api, commits, repo, self, cr.Number)
			if o.Queued {
				s.log().Info("forgejo queue: queued pull request", "repo", repo, "pr", o.Number, "labels", strings.Join(o.Labels, ","))
			} else {
				// Most open change requests are still under review, so a
				// skip is the pass's routine answer, not an operator signal;
				// the automerge sweep's per-merge gates log what then
				// happens to a queued change request.
				s.log().Debug("forgejo queue: skipped pull request", "repo", repo, "pr", o.Number, "reason", o.Reason)
			}
			out = append(out, o)
		}
	}
	return out
}

// tryQueue applies the queue labels to one change request when every gate
// passes, mirroring the automerge sweep's own checks so a change request the
// pass queues is one the sweep can merge: open, not a draft, no blocking
// label, mergeable, an approving recorded verdict and green CI at the exact
// head, every commit signed off, the write-back gate allowing the write, and
// the hive's service identity not the author.
func (s *Sweeper) tryQueue(ctx context.Context, api forge.SweepAPI, commits forge.PullCommitReader, repo, self string, number int) QueueOutcome {
	o := QueueOutcome{Repo: repo, Number: number}
	skip := func(reason string) QueueOutcome { o.Reason = reason; return o }
	pr, err := api.PullFacts(ctx, repo, number)
	if err != nil {
		return skip("read-failed")
	}
	switch {
	case pr.Merged:
		return skip("already-merged")
	case !strings.EqualFold(pr.State, "open"):
		return skip("not-open")
	case pr.Draft:
		return skip("draft")
	case hasLabel(pr.Labels, s.AutoMergeLabel):
		return skip("already-queued")
	case strings.TrimSpace(pr.HeadSHA) == "":
		return skip("no-head")
	}
	if b := s.blockedBy(pr.Labels); b != "" {
		return skip("blocked-by-label:" + b)
	}
	// The automerge sweep refuses a label the change request's own author
	// added, and the hive's service identity is the author of its own change
	// requests: those keep waiting for a person, whatever verdict the swarm
	// recorded for them.
	if strings.EqualFold(pr.Author, self) {
		return skip("self-authored")
	}
	// The recorded verdict is the approval evidence, and it must judge
	// exactly this head: a verdict for an earlier head is stale, and no
	// verdict at all means the review is still open.
	v, ok := s.Verdict(repo, number, pr.HeadSHA)
	if !ok {
		return skip("no-verdict")
	}
	// A verdict that names no head judged no identifiable head, so it is
	// refused as the GitHub self-satisfy pass refuses it, not trusted as
	// fresh.
	head := strings.TrimSpace(v.HeadSHA)
	if head == "" {
		return skip("verdict-no-head")
	}
	if !strings.EqualFold(head, strings.TrimSpace(pr.HeadSHA)) {
		return skip("stale-verdict-head")
	}
	if !v.Approved {
		return skip("verdict:" + nonEmpty(v.Verdict, "not-approved"))
	}
	if !pr.Mergeable {
		return skip("not-mergeable")
	}
	// CI must be green at the head the verdict judged, the same rule the
	// automerge sweep applies before it merges.
	state, total, err := api.CombinedStatus(ctx, repo, pr.HeadSHA)
	if err != nil {
		return skip("status-read-failed")
	}
	if total == 0 {
		return skip("no-ci")
	}
	if state != "success" {
		return skip("ci-" + nonEmpty(state, "unknown"))
	}
	// DCO: the hive's own `no-dco` verdict is final for this pass, and the
	// `dco` label the merge-eligible list reads is derived from the change
	// request's commit trailers, never applied on trust — no forge-side bot
	// applies it, so the hive derives it exactly as the GitHub DCO stage
	// pass does.
	if hasLabel(pr.Labels, stagelabels.NoDCOLabel) {
		return skip("no-dco")
	}
	cs, err := commits.PullCommits(ctx, repo, number)
	if err != nil {
		return skip("commits-read-failed")
	}
	if !commitsSignedOff(cs) {
		return skip("dco-unsigned")
	}
	want := []string{stagelabels.DCOLabel, s.AutoMergeLabel}
	if hasLabel(pr.Labels, stagelabels.DCOLabel) {
		want = []string{s.AutoMergeLabel}
	}
	// The pass never reaches here for the hive's own change request (the
	// self-authored skip above), so the write-back gate always sees a
	// foreign item and decides under its own policy.
	item := writeback.Item{Number: number, IsPR: true, Author: pr.Author, Labels: pr.Labels, CreatedAt: pr.CreatedAt}
	preview := fmt.Sprintf("queue merge of #%d after an approving verdict (apply %s)", number, strings.Join(want, ", "))
	if d := s.allowed(repo, item, writeback.KindSelfSatisfyApproval, preview); !d.Allowed {
		return skip("writeback:" + nonEmpty(d.Reason, "refused"))
	}
	// headMoved records that the head changed between the verdict read and
	// the label write: an author push in that window would otherwise be
	// labelled (and, once its CI reports green, merged) without the verdict
	// ever having judged it, because the label would postdate the push.
	headMoved := false
	_, err = effects.Execute(ctx, s.Mutation, effects.Claim{
		Repo:   s.claimRepo(repo),
		Kind:   effects.KindLabelMutation,
		Target: strconv.Itoa(number),
		Inputs: map[string]string{"labels": strings.Join(want, ",")},
		// The journal treats an identical claim as applied for its whole
		// retention, which is wrong for a label a person can remove again
		// (#12512): after a hold gesture the next pass must re-queue. The
		// observation re-reads the labels, so an Applied entry whose labels
		// are gone replays the write instead of reporting a phantom success.
		ObserveApplied: func(ctx context.Context) (effects.ExternalState, error) {
			fresh, err := api.PullFacts(ctx, repo, number)
			if err != nil {
				return effects.ExternalState{}, err
			}
			for _, l := range want {
				if !hasLabel(fresh.Labels, l) {
					return effects.ExternalState{}, nil
				}
			}
			return effects.ExternalState{Applied: true, Provenance: pr.HeadSHA}, nil
		},
	}, func(ctx context.Context) (effects.Result, error) {
		cur, err := api.PullFacts(ctx, repo, number)
		if err != nil {
			return effects.Result{}, err
		}
		if !strings.EqualFold(strings.TrimSpace(cur.HeadSHA), strings.TrimSpace(pr.HeadSHA)) {
			headMoved = true
			// Definite refusal: nothing was written, so journal NotApplied
			// and let the next pass retry at once instead of fencing it.
			return effects.Result{}, effects.NotApplied(errQueueHeadMoved)
		}
		return effects.Result{Provenance: pr.HeadSHA}, api.AddLabels(ctx, repo, number, want) // writeback:gated
	})
	if headMoved {
		return skip("head-moved")
	}
	if err != nil {
		return skip("label-failed")
	}
	o.Queued = true
	o.Labels = want
	return o
}

// errQueueHeadMoved aborts a queue label write whose change request head
// moved after the verdict was read.
var errQueueHeadMoved = errors.New("forgesweep: change request head moved before the queue labels were written")

// commitsSignedOff reports whether every non-merge commit carries a
// Signed-off-by trailer. An empty list is refused: a change request always
// has at least one commit, so an empty read is a gap, not a pass.
func commitsSignedOff(commits []forge.PullCommit) bool {
	if len(commits) == 0 {
		return false
	}
	for _, c := range commits {
		if c.Parents > 1 {
			continue
		}
		if !signedOffByRE.MatchString(c.Message) {
			return false
		}
	}
	return true
}
