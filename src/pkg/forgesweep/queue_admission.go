package forgesweep

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Queue admission for approved change requests (hivecommons/hive#25939).
//
// The automerge sweep is queue-label driven: it releases a merge only on a
// change request that carries the automerge label, added by someone other
// than the author with write access, and the hive's own DCO reading comes
// from its `dco` label. On GitHub the DCO bot applies the one and the verdict
// flow admits the PR to the queue; on a forge nothing applied either label,
// so an approved, green, mergeable change request never entered the merge
// queue. The hive's own REST identity cannot apply them itself: it is the
// author of the PRs its relays open, and a label the author added is never a
// release.
//
// This pass is the missing hive-side actor. When a change request's recorded
// review verdict approves its head, CI at that head is green and every
// non-merge commit carries a Signed-off-by trailer, it applies the automerge
// and DCO labels through a second forge identity — the queue identity, a
// non-author write user the operator configures — so the sweep's own
// admission checks (label-adder != author, write access, no push after the
// label) stay exactly as they are and keep judging the release. The DCO label
// is derived from the change request's own commit trailers, never applied on
// trust, exactly as the sibling queue pass (queue_labels.go) derives it. The
// verdict is head-pinned, so a push after admission leaves the new head
// unapproved and the sweep's pushed-after-label refusal holds.

// AdmitAPI is the write surface the queue-admission pass needs from the
// queue identity's client: the forge-neutral label write, and the login the
// token authenticates as (so the pass can refuse to admit a change request
// that identity authored, exactly as the sweep's admission would).
type AdmitAPI interface {
	forge.IssueWriter
	// Self returns the login the token authenticates as.
	Self(ctx context.Context) (string, error)
}

// AdmitOutcome is one change request's verdict from this pass: admitted
// through the queue identity, or the reason it was left alone.
type AdmitOutcome struct {
	Repo     string
	Number   int
	Admitted bool
	Reason   string
}

// admitQuietReasons are the skip reasons that are a change request's steady
// state rather than a fault: the pass walks every open change request every
// sweep, so an unapproved, ungreen or already-queued PR would log the same
// line every two minutes forever. The identity refusals
// (admit-identity-is-author, the contributor-identity skips) are deliberately
// not quiet: they name a misconfiguration worth an operator's eyes, not a
// change request's ordinary state, so they surface every tick until fixed.
var admitQuietReasons = map[string]bool{
	"draft":              true,
	"not-open":           true,
	"no-head":            true,
	"already-queued":     true,
	"no-ci":              true,
	"no-approve-verdict": true,
	"no-dco":             true,
	"dco-unsigned":       true,
}

// admitQuietPrefixes are the quiet skip reasons' prefixes: the CI states
// ("ci-pending", "ci-failure", …) and the blocking labels.
var admitQuietPrefixes = []string{"ci-", "blocked-by-label:"}

// admitQuiet reports whether a skip reason is steady state, not a fault.
func admitQuiet(reason string) bool {
	if admitQuietReasons[reason] {
		return true
	}
	for _, p := range admitQuietPrefixes {
		if strings.HasPrefix(reason, p) {
			return true
		}
	}
	return false
}

// AdmitApproved applies the automerge and DCO labels to every open change
// request whose recorded review verdict approves its head, whose CI at that
// head is green and whose non-merge commits all carry a Signed-off-by
// trailer, through the queue identity (s.AdmitClient). It is a no-op when the
// sweeper has no queue identity, no approved-verdict source or no automerge
// label configured, so GitLab and unconfigured Forgejo hives are unchanged.
// Labels already present are left alone: a person's or a previous pass's
// automerge label is judged by the sweep's own admission, not re-applied.
func (s *Sweeper) AdmitApproved(ctx context.Context) []AdmitOutcome {
	if s.API == nil || s.AdmitClient == nil || s.ApprovedVerdict == nil || s.AutoMergeEnabled == nil || strings.TrimSpace(s.AutoMergeLabel) == "" {
		return nil
	}
	var out []AdmitOutcome
	for _, repo := range s.Repos {
		if ctx.Err() != nil {
			break
		}
		if !s.AutoMergeEnabled(repo) {
			continue
		}
		api, err := s.API(repo)
		if err != nil {
			s.log().Warn("forgejo queue admission: client unavailable", "repo", repo, "error", err)
			continue
		}
		// The DCO verdict is derived from the change request's own commits,
		// so an adapter that cannot read them admits nothing: applying the
		// hive's dco attestation without the trailers would be on trust.
		commits, ok := api.(forge.PullCommitReader)
		if !ok {
			s.warnQueueOnce(repo, queueWarnAdmitCommits, "unsupported", "forgejo queue admission: the adapter cannot read change request commits, so no DCO verdict can be derived; queue admission is off for this repo", "repo", repo)
			continue
		}
		admit, err := s.AdmitClient(repo)
		if err != nil {
			s.log().Warn("forgejo queue admission: queue identity unavailable", "repo", repo, "error", err)
			continue
		}
		crs, err := api.ListOpenChangeRequests(ctx, repo)
		if err != nil {
			s.log().Warn("forgejo queue admission: listing pull requests failed", "repo", repo, "error", err)
			continue
		}
		// Both identities' logins are read once per repo. The queue
		// identity's is the author check the sweep's admission will make; the
		// sweep identity's says which change requests are the hive's own for
		// the write-back gate. A queue login that cannot be read is a fault:
		// the pass cannot tell its own change requests apart, so it skips the
		// repo. The sweep identity's login failing only leaves the gate to
		// judge every item as foreign (fail closed), so it warns and carries
		// on with an empty login.
		admitSelf, err := admit.Self(ctx)
		if err != nil {
			s.warnQueueOnce(repo, queueWarnAdmitLogin, err.Error(), "forgejo queue admission: queue identity's login unknown (keep read:user in the queue integration's scope)", "repo", repo, "error", err)
			continue
		}
		sweepSelf, selfErr := api.Self(ctx)
		if selfErr != nil {
			s.warnQueueOnce(repo, queueWarnAdmitSweepLogin, selfErr.Error(), "forgejo queue admission: the sweep identity's login is unknown; the write-back gate judges every change request as a foreign one this pass", "repo", repo, "error", selfErr)
			sweepSelf = ""
		} else {
			// Every repo-level admission check is healthy: forget the
			// warn-once states, so a state that regresses after recovering
			// warns again.
			clearAdmitWarned(repo)
		}
		for _, cr := range crs {
			if ctx.Err() != nil {
				break
			}
			o := s.admitOne(ctx, api, commits, admit, admitSelf, sweepSelf, repo, cr)
			if o.Admitted {
				s.log().Info("forgejo queue admission: applied merge queue labels", "repo", repo, "pr", o.Number, "labels", strings.Join(s.admitLabels(), ", "), "head", cr.HeadSHA)
			} else if !admitQuiet(o.Reason) {
				s.log().Info("forgejo queue admission: skipped pull request", "repo", repo, "pr", o.Number, "reason", o.Reason)
			}
			out = append(out, o)
		}
	}
	return out
}

// admitLabels are the labels one admission applies, in the order they are
// named in logs and claims.
func (s *Sweeper) admitLabels() []string {
	labels := []string{s.AutoMergeLabel}
	if dco := strings.TrimSpace(s.DCOLabel); dco != "" {
		labels = append(labels, dco)
	}
	return labels
}

func (s *Sweeper) admitOne(ctx context.Context, api forge.SweepAPI, commits forge.PullCommitReader, admit AdmitAPI, admitSelf, sweepSelf, repo string, cr forge.ChangeRequest) AdmitOutcome {
	o := AdmitOutcome{Repo: repo, Number: cr.Number}
	skip := func(reason string) AdmitOutcome { o.Reason = reason; return o }
	switch {
	case cr.Draft:
		return skip("draft")
	case strings.TrimSpace(cr.State) != "" && !strings.EqualFold(cr.State, "open"):
		return skip("not-open")
	case strings.TrimSpace(cr.HeadSHA) == "":
		return skip("no-head")
	case hasLabel(cr.Labels, s.AutoMergeLabel):
		// Already queued: the sweep's own admission judges who added the
		// label and whether a push followed it. Re-applying it here would
		// re-date that judgment.
		return skip("already-queued")
	}
	if b := s.blockedBy(cr.Labels); b != "" {
		return skip("blocked-by-label:" + b)
	}
	if strings.EqualFold(cr.Author, admitSelf) {
		return skip("admit-identity-is-author")
	}
	if s.isContributorLogin(cr.Author) {
		return skip("author-is-contributor-identity")
	}
	if s.isContributorLogin(admitSelf) {
		return skip("admit-identity-is-contributor-identity")
	}
	// The verdict gate before any forge write: the recorded review aggregate
	// must approve THIS head, so a push after a verdict leaves the new head
	// unadmitted until it is reviewed again.
	if !s.ApprovedVerdict(s.claimRepo(repo), cr.Number, cr.HeadSHA) {
		return skip("no-approve-verdict")
	}
	state, total, err := api.CombinedStatus(ctx, repo, cr.HeadSHA)
	if err != nil {
		return skip("status-read-failed")
	}
	if total == 0 {
		return skip("no-ci")
	}
	if state != "success" {
		return skip("ci-" + nonEmpty(state, "unknown"))
	}
	// DCO: the hive's `dco` label is an attestation whose contract is that
	// it is written only from the commit check, never copied (stagelabels
	// on GitHub, the sibling queue pass here), so the pass derives it from
	// the change request's own commit trailers instead of trusting the
	// approve verdict. The hive's own `no-dco` verdict is final, and an
	// unsigned non-merge commit keeps the change request out of the queue
	// until a person handles it.
	if dco := strings.TrimSpace(s.DCOLabel); dco != "" {
		if hasLabel(cr.Labels, stagelabels.NoDCOLabel) {
			return skip("no-dco")
		}
		cs, err := commits.PullCommits(ctx, repo, cr.Number)
		if err != nil {
			return skip("commits-read-failed")
		}
		if !commitsSignedOff(cs) {
			return skip("dco-unsigned")
		}
	}
	labels := s.admitLabels()
	if dco := strings.TrimSpace(s.DCOLabel); dco != "" && hasLabel(cr.Labels, dco) {
		// The DCO attestation is already on the change request: apply only
		// the missing automerge label, as the sibling queue pass does.
		labels = []string{s.AutoMergeLabel}
	}
	// An unsolicited label write on an item the hive did not open: the
	// write-back gate decides, under the same kind the sibling queue pass
	// uses for the same labels (KindSelfSatisfyApproval), so both passes
	// share one level floor.
	item := writeback.Item{
		Number:       cr.Number,
		IsPR:         true,
		Author:       cr.Author,
		Labels:       cr.Labels,
		CreatedAt:    cr.CreatedAt,
		HiveAuthored: sweepSelf != "" && strings.EqualFold(cr.Author, sweepSelf),
	}
	preview := "admit the approved change request to the merge queue (" + strings.Join(labels, ", ") + ")"
	if d := s.allowed(repo, item, writeback.KindSelfSatisfyApproval, preview); !d.Allowed {
		return skip("writeback:" + nonEmpty(d.Reason, "refused"))
	}
	headMoved := false
	headReadFailed := false
	_, err = effects.Execute(ctx, s.Mutation, effects.Claim{
		Repo:   s.claimRepo(repo),
		Kind:   effects.KindLabelMutation,
		Target: strconv.Itoa(cr.Number),
		Inputs: map[string]string{"labels": strings.Join(labels, ","), "head": cr.HeadSHA},
		// The journal treats an identical claim as applied for its whole
		// retention, which is wrong for a label a person can remove again
		// (#12512): after a person removes the automerge or dco label the
		// next pass must re-admit. The observation re-reads the labels, so
		// an Applied entry whose labels are gone replays the write instead
		// of reporting a phantom success.
		ObserveApplied: func(ctx context.Context) (effects.ExternalState, error) {
			fresh, err := api.PullFacts(ctx, repo, cr.Number)
			if err != nil {
				return effects.ExternalState{}, err
			}
			for _, l := range labels {
				if !hasLabel(fresh.Labels, l) {
					return effects.ExternalState{}, nil
				}
			}
			return effects.ExternalState{Applied: true, Provenance: cr.HeadSHA}, nil
		},
	}, func(ctx context.Context) (effects.Result, error) {
		// The label write addresses the pull request number, and unlike the
		// merge path it carries no expected-SHA pin the forge would enforce,
		// so the head is re-read here, inside the write. A push that landed
		// between the listing and this moment would otherwise put the label
		// on a head the verdict never approved, and the sweep's
		// pushed-after-label refusal cannot catch it (it only marks a push
		// after the label). The re-read narrows the race to the moments
		// between it and the forge write — the same residual window the
		// sibling queue pass leaves — and the head-pinned verdict bounds
		// what escapes it: the new head stays unadmitted until it is
		// reviewed again.
		fresh, err := api.PullFacts(ctx, repo, cr.Number)
		if err != nil {
			headReadFailed = true
			// Definite refusal: nothing was written, so journal NotApplied
			// and let the next pass retry at once instead of fencing it.
			return effects.Result{}, effects.NotApplied(errAdmitHeadUnreadable)
		}
		if !strings.EqualFold(strings.TrimSpace(fresh.HeadSHA), cr.HeadSHA) {
			headMoved = true
			return effects.Result{}, effects.NotApplied(errAdmitHeadMoved)
		}
		return effects.Result{Provenance: s.claimRepo(repo) + "#" + strconv.Itoa(cr.Number)}, admit.AddLabels(ctx, repo, cr.Number, labels) // writeback:gated
	})
	switch {
	case headReadFailed:
		return skip("head-read-failed")
	case headMoved:
		return skip("head-moved")
	case err != nil:
		return skip("label-write-failed")
	}
	o.Admitted = true
	return o
}

// errAdmitHeadMoved aborts an admission label write whose change request
// head moved after the verdict was read.
var errAdmitHeadMoved = errors.New("forgesweep: change request head moved before the admission labels were written")

// errAdmitHeadUnreadable aborts an admission label write whose change
// request head could not be re-read, so nothing is written on a stale read.
var errAdmitHeadUnreadable = errors.New("forgesweep: change request head could not be re-read before the admission labels were written")
