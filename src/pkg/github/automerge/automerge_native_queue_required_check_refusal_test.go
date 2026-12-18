package automerge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// requiredCheckRefusalMessage is GitHub's enqueuePullRequest wording for a
// required check that failed on the head, as a fork PR was refused with it
// 13 times, once an hour, at stage 100.
const requiredCheckRefusalMessage = `Pull request has failing required statuses and Pull request Required status check "Smoke" is failing.`

// requiredCheckRefusalReason is the lane reason that refusal is named by.
const requiredCheckRefusalReason = "merge-refused:required-check-failing:Smoke"

// approvedDetail is a head the reviewer approved, so nothing but the lane's
// reason decides its stage.
var approvedDetail = stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}}

// GitHub refuses the enqueue because a required check failed on the head,
// although the lane's CI gate passed it. The refusal is named: NotApplied
// at the boundary, no error, a reason that names the check, a stage that is
// a person's (085, never 100, so the Overview card does not read "merges on
// its own"), and no second enqueue for the head while the mark stands. On
// the old code the refusal backed off under the generic enqueue reason,
// which keeps stage 100, and was sent again every hour.
func TestNativeQueueRequiredCheckRefusalParksForAPerson(t *testing.T) {
	for name, refusal := range map[string]func(*testing.T) error{
		"graphql error value": func(t *testing.T) error { return graphQLErrorValue(t, "UNPROCESSABLE", requiredCheckRefusalMessage) },
		"flat string":         func(*testing.T) error { return errors.New("graphql: UNPROCESSABLE: " + requiredCheckRefusalMessage) },
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)
			c, f, pr, claim, b := enqueueRefusalEngine(refusal(t), &now)
			for pass := 0; pass < 3; pass++ {
				reason, err := c.tryNativeQueue(context.Background(), pr, claim)
				if err != nil || reason != requiredCheckRefusalReason {
					t.Fatalf("pass %d: reason=%q err=%v, want %q and no error", pass, reason, err, requiredCheckRefusalReason)
				}
				now = now.Add(time.Minute)
			}
			if f.enqueues != 1 {
				t.Fatalf("enqueues=%d, want the one enqueue GitHub refused and none while the check still fails", f.enqueues)
			}
			if len(b.errs) != 1 || !errors.Is(b.errs[0], effects.ErrNotApplied) {
				t.Fatalf("the refused enqueue must reach the boundary as NotApplied, got %v", b.errs)
			}
			for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
				got := classifyStage(stageObservation{Lane: lane, HeadSHA: "sha7", Reason: requiredCheckRefusalReason, Detail: approvedDetail})
				if got.Stage != stagelabels.NeedsDecision || !got.Human {
					t.Fatalf("%s lane: stage %+v, want 085 on a person's turn, never the merge lane", lane, got)
				}
			}
			if !mergeRefusalAsksPerson(requiredCheckRefusalReason) || !isPermanentMergeRefusal(requiredCheckRefusalReason) || !mergeTrainBlockingReason(requiredCheckRefusalReason) {
				t.Fatal("the refusal must ask a person, log as a hold and block a merge train's front")
			}
			cause := decisionCause(requiredCheckRefusalReason)
			for _, want := range []string{"the required check `Smoke`", "re-run it, or push a fix"} {
				if !strings.Contains(cause, want) {
					t.Fatalf("085 cause %q does not say %q", cause, want)
				}
			}
			// The same window as the review mark.
			now = now.Add(mergeRefusalRecheck)
			if reason, _ := c.tryNativeQueue(context.Background(), pr, claim); reason != requiredCheckRefusalReason || f.enqueues != 2 {
				t.Fatalf("after the recheck window: reason=%q enqueues=%d, want one more attempt", reason, f.enqueues)
			}
		})
	}
}

// The head GitHub refused is sent again, on the next pass, once something
// that could clear the refusal changed: the lane's own CI read of the head
// showed the refused check red or running (it failed there too, or a re-run
// started) and it reads green again, GitHub's mergeable_state moved, or the
// head moved. A read of another head, or one where only some other check
// is not green, keeps the mark. On the old code there was no such mark: the
// head was simply retried on the generic backoff.
func TestNativeQueueRequiredCheckRefusalRearms(t *testing.T) {
	for name, change := range map[string]func(*Engine, *nativeQueueFake, *gh.PullRequest, effects.Claim){
		"lane CI read shows the check running": func(c *Engine, _ *nativeQueueFake, _ *gh.PullRequest, _ effects.Claim) {
			c.forgetRequiredCheckRefusal("acme", "widget", 7, "sha7", map[string]bool{"Smoke": true})
		},
		"mergeable_state": func(_ *Engine, _ *nativeQueueFake, pr *gh.PullRequest, _ effects.Claim) {
			pr.MergeableState = gh.Ptr("clean")
		},
		"new head": func(_ *Engine, f *nativeQueueFake, _ *gh.PullRequest, claim effects.Claim) {
			f.state.HeadRefOid = "sha8"
			claim.Inputs["expect_sha"] = "sha8"
		},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)
			c, f, pr, claim, _ := enqueueRefusalEngine(graphQLErrorValue(t, "UNPROCESSABLE", requiredCheckRefusalMessage), &now)
			pr.MergeableState = gh.Ptr("blocked")
			for pass := 0; pass < 2; pass++ {
				if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || reason != requiredCheckRefusalReason {
					t.Fatalf("pass %d: reason=%q err=%v", pass, reason, err)
				}
			}
			if f.enqueues != 1 {
				t.Fatalf("enqueues=%d, want one attempt before the change", f.enqueues)
			}
			// A CI read of another head says nothing about this one, and
			// neither does another check that is not green on this head.
			c.forgetRequiredCheckRefusal("acme", "widget", 7, "sha6", map[string]bool{"Smoke": true})
			c.forgetRequiredCheckRefusal("acme", "widget", 7, "sha7", map[string]bool{"lint": true})
			if reason, _ := c.tryNativeQueue(context.Background(), pr, claim); reason != requiredCheckRefusalReason || f.enqueues != 1 {
				t.Fatalf("a red read of another head or check: reason=%q enqueues=%d, want the mark kept", reason, f.enqueues)
			}
			// The check was re-run and passed.
			change(c, f, pr, claim)
			f.enqueueErr = nil
			reason, err := c.tryNativeQueue(context.Background(), pr, claim)
			if err != nil || !strings.Contains(reason, "queued") || f.enqueues != 2 {
				t.Fatalf("after the change: reason=%q err=%v enqueues=%d, want the PR queued at once", reason, err, f.enqueues)
			}
		})
	}
}

// The lane's CI gate is what notices a re-run: a read of the refused head
// that shows the refused check running drops the mark, so the enqueue goes
// out as soon as the gate passes the head again. On the old code nothing
// was remembered, and the gate did not touch the enqueue memory.
func TestCommitCIReadNotGreenRearmsRequiredCheckRefusal(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Branch not protected"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{
				{"name": "Smoke", "status": "in_progress"},
			}})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/rules/branches/"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	attempt := mergeAttempt{owner: "acme", repo: "widget", number: 7, head: "sha"}
	other := mergeAttempt{owner: "acme", repo: "widget", number: 8, head: "sha"}
	err := errors.New("graphql: UNPROCESSABLE: " + requiredCheckRefusalMessage)
	c.noteNativeQueueRequiredCheckRefusal(attempt, []string{"Smoke"}, err)
	c.noteNativeQueueRequiredCheckRefusal(other, []string{"Smoke"}, err)
	if got := c.knownNativeQueueEnqueueRefusal(attempt); got != requiredCheckRefusalReason {
		t.Fatalf("before the read: %q, want the refusal remembered", got)
	}
	green, _, cerr := c.commitGreenForPR(context.Background(), "acme", "widget", "main", "sha", 7, time.Time{}, newExpectedCheckCache())
	if cerr != nil || green {
		t.Fatalf("commitGreenForPR = (%v, %v), want a head that is not green", green, cerr)
	}
	if got := c.knownNativeQueueEnqueueRefusal(attempt); got != "" {
		t.Fatalf("after a read that is not green: %q, want the refusal re-armed", got)
	}
	if got := c.knownNativeQueueEnqueueRefusal(other); got != requiredCheckRefusalReason {
		t.Fatalf("another PR's mark: %q, want it kept", got)
	}
}

// Naming this refusal changes nothing else. A refusal in words the hive
// does not know still backs off under GitHub's text at stage 100, and a
// refusal under an outstanding review, or in the review's own words, is
// still the review refusal (merge-refused:review-required), whatever else
// GitHub's text says.
func TestNativeQueueRequiredCheckWordsLeaveOtherRefusalsAlone(t *testing.T) {
	now := time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)
	c, f, pr, claim, _ := enqueueRefusalEngine(graphQLErrorValue(t, "UNPROCESSABLE", unnamedRefusal), &now)
	reason, err := c.tryNativeQueue(context.Background(), pr, claim)
	if err != nil || !strings.HasPrefix(reason, nativeQueueReasonEnqueue+": last try failed (") || f.enqueues != 1 {
		t.Fatalf("unnamed refusal: reason=%q err=%v enqueues=%d, want the backoff", reason, err, f.enqueues)
	}
	if got := classifyStage(stageObservation{Lane: stageLaneSelf, HeadSHA: "sha7", Reason: reason, Detail: approvedDetail}); got.Stage != stagelabels.MergeQueue || got.Human {
		t.Fatalf("unnamed refusal: stage %+v, want 100 as before", got)
	}

	for name, tc := range map[string]struct {
		msg, decision string
	}{
		"outstanding review, check words too": {requiredCheckRefusalMessage, "REVIEW_REQUIRED"},
		"review words":                        {"Pull request " + reviewRequiredMessage, ""},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)
			c, f, pr, claim, _ := enqueueRefusalEngine(graphQLErrorValue(t, "UNPROCESSABLE", tc.msg), &now)
			f.state.ReviewDecision = tc.decision
			if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || reason != autoMergeReasonMergeRefusedReview {
				t.Fatalf("reason=%q err=%v, want %q", reason, err, autoMergeReasonMergeRefusedReview)
			}
		})
	}
}

// The matcher reads GitHub's words in every form the refusal reaches the
// lane in, names the checks it lists, and matches nothing else.
func TestNativeQueueEnqueueRefusedRequiredCheck(t *testing.T) {
	gql := graphQLErrorValue(t, "UNPROCESSABLE", requiredCheckRefusalMessage)
	for _, tc := range []struct {
		err    error
		ok     bool
		checks []string
	}{
		{gql, true, []string{"Smoke"}},
		{effects.NotApplied(gql), true, []string{"Smoke"}},
		{fmt.Errorf("effect outcome uncertain, reconciliation required: %w", gql), true, []string{"Smoke"}},
		{errors.New(`graphql: UNPROCESSABLE: Required status checks "build (linux, 22)" and "Smoke" are failing.`), true, []string{"build (linux, 22)", "Smoke"}},
		{errors.New("graphql: UNPROCESSABLE: Pull request has failing required statuses."), true, nil},
		// The summary beside a check that has not reported is a missing
		// check, not a failed one: not this refusal.
		{errors.New(`graphql: UNPROCESSABLE: Pull request has failing required statuses and Pull request Required status check "build" is expected.`), false, nil},
		{errors.New("graphql: UNPROCESSABLE: Pull request has failing required statuses and 1 of 2 required status checks are expected."), false, nil},
		// A failed check named beside a missing one is still named.
		{errors.New(`graphql: UNPROCESSABLE: Required status check "build" is expected. Required status check "Smoke" is failing.`), true, []string{"Smoke"}},
		{graphQLErrorValue(t, "UNPROCESSABLE", "Pull request Required status check \"build\" is expected."), false, nil},
		{graphQLErrorValue(t, "UNPROCESSABLE", "Pull request "+reviewRequiredMessage), false, nil},
		{errUnresolvedConversations, false, nil},
		{errors.New("expectedHeadOid mismatch"), false, nil},
		{nil, false, nil},
	} {
		checks, ok := nativeQueueEnqueueRefusedRequiredCheck(tc.err)
		if ok != tc.ok || !slices.Equal(checks, tc.checks) {
			t.Errorf("nativeQueueEnqueueRefusedRequiredCheck(%v) = %q, %v; want %q, %v", tc.err, checks, ok, tc.checks, tc.ok)
		}
	}
	if !nativeQueueEnqueueNotApplied(errors.New("graphql: UNPROCESSABLE: " + requiredCheckRefusalMessage)) {
		t.Fatal("the refusal in GitHub's words proves nothing was queued")
	}
}

// The trusted-bot lane reads a head twice in one pass when a configured
// required check never reports: the first read fails on that missing check,
// the recheck gates on every reported check and passes. Neither read says
// anything about the check GitHub refused the enqueue for (it reads green
// to the hive), so the mark stands and the refused enqueue is not sent
// again on every pass. Once a read shows the refused check itself red, the
// mark re-arms. A refusal that named no check is left to
// the recheck window. Re-arming on any read that was not green sent the
// refused enqueue again after every first read.
func TestTrustedBotDoubleReadKeepsRequiredCheckRefusal(t *testing.T) {
	smoke := map[string]string{"name": "Smoke", "status": "completed", "conclusion": "success"}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/rules/branches/main":
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha/check-runs":
			runs := []map[string]string{smoke, {"name": "verify", "status": "completed", "conclusion": "success"}}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	c.trustedBotAuthors = func() map[string]bool { return map[string]bool{"dependabot[bot]": true} }
	c.SetRequiredChecks(map[string]bool{"build-gate": true, "Smoke": true})
	pr := &gh.PullRequest{User: &gh.User{Login: gh.Ptr("dependabot[bot]")}}
	refusal := errors.New("graphql: UNPROCESSABLE: " + requiredCheckRefusalMessage)
	named := mergeAttempt{owner: "acme", repo: "widget", number: 7, head: "sha"}
	c.noteNativeQueueRequiredCheckRefusal(named, []string{"Smoke"}, refusal)

	pass := func() {
		t.Helper()
		ci, _, err := c.commitCIForPRSkipping(context.Background(), "acme", "widget", "main", "sha", 7, time.Time{}, newExpectedCheckCache(), nil)
		if err != nil || ci.Green || ci.Reason != "required-check-missing:build-gate" {
			t.Fatalf("first read = (%v, %q, %v), want it to fail on the missing check", ci.Green, ci.Reason, err)
		}
		green, reason, err := c.recheckRequiredCheckNeverReported(context.Background(), "acme/widget", "acme", "widget", "main", pr, 7, "sha", time.Time{}, ci, ci.Reason)
		if err != nil || !green {
			t.Fatalf("recheck = (%v, %q, %v), want green", green, reason, err)
		}
	}
	for i := 0; i < 2; i++ {
		pass()
		if got := c.knownNativeQueueEnqueueRefusal(named); got != requiredCheckRefusalReason {
			t.Fatalf("pass %d: %q, want the refusal of the head still remembered", i, got)
		}
	}

	// Once the lane's own read sees the refused check failed too, the mark
	// re-arms.
	smoke = map[string]string{"name": "Smoke", "status": "completed", "conclusion": "failure"}
	if _, _, err := c.commitCIForPRSkipping(context.Background(), "acme", "widget", "main", "sha", 7, time.Time{}, newExpectedCheckCache(), nil); err != nil {
		t.Fatal(err)
	}
	if got := c.knownNativeQueueEnqueueRefusal(named); got != "" {
		t.Fatalf("after a read with the refused check red: %q, want the refusal re-armed", got)
	}

	// A refusal that named no check is not re-armed by a read.
	c.noteNativeQueueRequiredCheckRefusal(named, nil, errors.New("graphql: UNPROCESSABLE: Pull request has failing required statuses."))
	if _, _, err := c.commitCIForPRSkipping(context.Background(), "acme", "widget", "main", "sha", 7, time.Time{}, newExpectedCheckCache(), nil); err != nil {
		t.Fatal(err)
	}
	if got := c.knownNativeQueueEnqueueRefusal(named); got != "merge-refused:required-check-failing" {
		t.Fatalf("unnamed refusal after a read: %q, want it kept until the recheck window", got)
	}
}
