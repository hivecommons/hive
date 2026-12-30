package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const selfSatisfyTestHead = "0123456789abcdef0123456789abcdef01234567"

func selfSatisfyTestFacts() selfSatisfyFacts {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	return selfSatisfyFacts{
		State:            "open",
		BaseRef:          "v6",
		DefaultBranch:    "v6",
		Labels:           []string{"author/hive", stagelabels.ReviewPending.Label(), "size/M"},
		CreatedAt:        now.Add(-time.Hour),
		HeadPushedAt:     now.Add(-time.Hour),
		Now:              now,
		Soak:             15 * time.Minute,
		HeadSHA:          selfSatisfyTestHead,
		Mergeable:        gh.Ptr(true),
		MergeableState:   "blocked",
		RequireMergeable: true,
	}
}

func selfSatisfyTestVerdict(verdict review.Verdict, head string, approved bool) SelfSatisfyVerdict {
	return SelfSatisfyVerdict{
		Found:      true,
		Approved:   approved,
		Verdict:    string(verdict),
		HeadSHA:    head,
		RecordedAt: time.Date(2026, 12, 18, 11, 30, 0, 0, time.UTC),
	}
}

// TestSelfSatisfyApprovingAggregateLabelsAtReviewPending is the gap this
// change closes: an aggregate that is complete and unanimous approves the
// head, so the Prow labels follow even though the stage engine has the PR at
// review-pending and no person has touched a label.
func TestSelfSatisfyApprovingAggregateLabelsAtReviewPending(t *testing.T) {
	f := selfSatisfyTestFacts()
	f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
	f.VerdictResolved = true
	if reason := selfSatisfySkipReason(f); reason != "" {
		t.Fatalf("approving aggregate at review-pending was skipped: %q", reason)
	}
}

// TestSelfSatisfyApprovingAggregateDoesNotOverrideRefusingStage answers the
// reviewer's question on hivecommons/hive#25175: an approving aggregate
// replaces only the review evidence. A stage that records a non-review
// refusal (060 gated, 070-074 sent back, 085 parked, 090 a person's merge)
// keeps blocking the write, while none / 050 / 080 / 095 / 100 admit it.
func TestSelfSatisfyApprovingAggregateDoesNotOverrideRefusingStage(t *testing.T) {
	approving := selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
	// Every refusing stage keeps the labels off, and each is refused by the
	// gate that owns it. 060 reviewed-but-gated, 070-074 sent back, 074
	// adopted and 090 a person's merge are refused by the stage rule;
	// stage/085-needs-decision is also one of the excluded hold labels
	// (selfSatisfyExcludedLabel), so it is refused one step earlier by the
	// label gate. Both are refusals of the same property: the approving
	// aggregate answers only the review question and never turns a refusing
	// stage into eligibility.
	blocked := map[stagelabels.Stage]string{
		stagelabels.Reviewed:              "stage:" + stagelabels.Reviewed.Label(),
		stagelabels.Fixing:                "stage:" + stagelabels.Fixing.Label(),
		stagelabels.NeedsAuthor:           "stage:" + stagelabels.NeedsAuthor.Label(),
		stagelabels.ReturnedToContributor: "stage:" + stagelabels.ReturnedToContributor.Label(),
		stagelabels.AdoptedByHive:         "stage:" + stagelabels.AdoptedByHive.Label(),
		stagelabels.NeedsDecision:         "label:" + strings.ToLower(stagelabels.NeedsDecision.Label()),
		stagelabels.ReadyForHumanMerge:    "stage:" + stagelabels.ReadyForHumanMerge.Label(),
	}
	for stage, want := range blocked {
		f := selfSatisfyTestFacts()
		f.Labels = []string{"author/hive", stage.Label(), "size/M"}
		f.Verdict, f.VerdictResolved = approving, true
		if got := selfSatisfySkipReason(f); got != want {
			t.Errorf("%s with approving aggregate: skip = %q, want %q", stage.Label(), got, want)
		}
	}
	admitted := [][]string{
		{"author/hive", "size/M"},
		{"author/hive", stagelabels.ReviewPending.Label(), "size/M"},
		{"author/hive", stagelabels.AwaitingMergeAdmission.Label(), "size/M"},
		{"author/hive", stagelabels.PreMergeSoak.Label(), "size/M"},
		{"author/hive", stagelabels.MergeQueue.Label(), "size/M"},
	}
	for _, labels := range admitted {
		f := selfSatisfyTestFacts()
		f.Labels = labels
		f.Verdict, f.VerdictResolved = approving, true
		if reason := selfSatisfySkipReason(f); reason != "" {
			t.Errorf("labels %v with approving aggregate: skipped %q, want eligible", labels, reason)
		}
	}
}

func TestSelfSatisfyVerdictRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*selfSatisfyFacts)
		want   string
	}{
		{
			name: "partial perspective set",
			mutate: func(f *selfSatisfyFacts) {
				f.Verdict = selfSatisfyTestVerdict(review.VerdictIncomplete, selfSatisfyTestHead, false)
			},
			want: "verdict:incomplete",
		},
		{
			name: "requires_human",
			mutate: func(f *selfSatisfyFacts) {
				f.Verdict = selfSatisfyTestVerdict(review.VerdictRequiresHuman, selfSatisfyTestHead, false)
			},
			want: "verdict:requires_human",
		},
		{
			name: "changes_requested",
			mutate: func(f *selfSatisfyFacts) {
				f.Verdict = selfSatisfyTestVerdict(review.VerdictChangesRequested, selfSatisfyTestHead, false)
			},
			want: "verdict:changes_requested",
		},
		{
			name: "reject",
			mutate: func(f *selfSatisfyFacts) {
				f.Verdict = selfSatisfyTestVerdict(review.VerdictReject, selfSatisfyTestHead, false)
			},
			want: "verdict:reject",
		},
		{
			name: "verdict on a stale head",
			mutate: func(f *selfSatisfyFacts) {
				f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, "fedcbafedcbafedcbafedcbafedcbafedcbafedc", true)
			},
			want: "verdict:stale-head",
		},
		{
			name: "approve without unanimity",
			mutate: func(f *selfSatisfyFacts) {
				f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, false)
			},
			want: "verdict:not-unanimous",
		},
		{
			name: "contributor PR no lane takes keeps its human review",
			mutate: func(f *selfSatisfyFacts) {
				f.Labels = []string{stagelabels.ReviewPending.Label(), "size/M"}
				f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
			},
			want: "untrusted-author",
		},
		{
			name: "needs-human label still blocks",
			mutate: func(f *selfSatisfyFacts) {
				f.Labels = append(f.Labels, "needs-human")
				f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
			},
			want: "label:needs-human",
		},
		{
			name: "size/xl still stays a person's call",
			mutate: func(f *selfSatisfyFacts) {
				f.Labels = append(f.Labels, "size/XL")
				f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
			},
			want: "label:size/xl",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := selfSatisfyTestFacts()
			f.VerdictResolved = true
			tc.mutate(&f)
			if got := selfSatisfySkipReason(f); got != tc.want {
				t.Fatalf("skip reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSelfSatisfyStageRuleSurvivesWithoutVerdict pins the historical
// behaviour for a PR the artifact holds no verdict for: the stage label
// decides, and review-pending is only admitted with its opt-in.
func TestSelfSatisfyStageRuleSurvivesWithoutVerdict(t *testing.T) {
	f := selfSatisfyTestFacts()
	if reason := selfSatisfySkipReason(f); !strings.HasPrefix(reason, "stage:") {
		t.Fatalf("no-verdict review-pending PR = %q, want a stage skip", reason)
	}
	f.AllowReviewPending = true
	if reason := selfSatisfySkipReason(f); reason != "" {
		t.Fatalf("stage/050 opt-in with no verdict = %q, want eligible", reason)
	}
}

// TestSelfSatisfyPreFilterSeesTheAggregate keeps the same decision on the
// list payload: an approving aggregate at review-pending must not be skipped
// before the fresh read.
func TestSelfSatisfyPreFilterSeesTheAggregate(t *testing.T) {
	f := selfSatisfyTestFacts()
	f.Verdict = selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
	f.VerdictResolved = true
	if reason := selfSatisfySkipReason(f); reason != "" {
		t.Fatalf("pre-filter skipped a PR with an approving aggregate: %q", reason)
	}
}

// TestNewSelfSatisfyVerdictRequiresUnanimity proves the strict predicate the
// pass relies on: an aggregate that resolved a requires_human to approve is
// not approval evidence, and neither is an incomplete or question-bearing
// one.
func TestNewSelfSatisfyVerdictRequiresUnanimity(t *testing.T) {
	base := review.Aggregate{
		Repo:          "hivecommons/hive",
		Number:        1,
		HeadSHA:       selfSatisfyTestHead,
		Verdict:       review.VerdictApprove,
		MergeEligible: true,
		Perspectives: map[review.Perspective]review.Verdict{
			review.PerspectiveCorrectness: review.VerdictApprove,
			review.PerspectiveSecurity:    review.VerdictApprove,
		},
	}
	if v := NewSelfSatisfyVerdict(base); !v.Approved {
		t.Fatalf("unanimous merge-eligible approve was not approved: %+v", v)
	}

	withheld := base
	withheld.Perspectives = map[review.Perspective]review.Verdict{
		review.PerspectiveCorrectness: review.VerdictApprove,
		review.PerspectiveSecurity:    review.VerdictRequiresHuman,
	}
	if v := NewSelfSatisfyVerdict(withheld); v.Approved {
		t.Fatalf("an aggregate with a withholding perspective authorised the labels: %+v", v)
	}

	question := base
	question.DecisionRequested = true
	if v := NewSelfSatisfyVerdict(question); v.Approved {
		t.Fatalf("a decision question authorised the labels: %+v", v)
	}

	notEligible := base
	notEligible.MergeEligible = false
	if v := NewSelfSatisfyVerdict(notEligible); v.Approved {
		t.Fatalf("a non-merge-eligible aggregate authorised the labels: %+v", v)
	}

	// RequiresHuman is its own refusal even when every other field would
	// approve: an aggregate can carry approve, MergeEligible and a unanimous
	// perspective map while still requiring a person.
	requiresHuman := base
	requiresHuman.RequiresHuman = true
	if v := NewSelfSatisfyVerdict(requiresHuman); v.Approved {
		t.Fatalf("an aggregate with RequiresHuman authorised the labels: %+v", v)
	}

	empty := base
	empty.Perspectives = nil
	if v := NewSelfSatisfyVerdict(empty); v.Approved {
		t.Fatalf("an aggregate with no perspectives authorised the labels: %+v", v)
	}
}

// TestSelfSatisfySupersededApproveDoesNotLabel is the label-layer half of the
// shadowing case: when the selected aggregate for the head is the newer
// changes_requested or reject, the pass refuses even though an older approve
// for the same head still exists in the artifact.
func TestSelfSatisfySupersededApproveDoesNotLabel(t *testing.T) {
	for _, newer := range []review.Verdict{review.VerdictChangesRequested, review.VerdictReject, review.VerdictIncomplete} {
		f := selfSatisfyTestFacts()
		f.Verdict = NewSelfSatisfyVerdict(review.Aggregate{
			Repo:       "hivecommons/hive",
			Number:     1,
			HeadSHA:    selfSatisfyTestHead,
			Verdict:    newer,
			RecordedAt: time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC),
			Perspectives: map[review.Perspective]review.Verdict{
				review.PerspectiveCorrectness: review.VerdictApprove,
				review.PerspectiveSecurity:    newer,
			},
		})
		f.VerdictResolved = true
		if reason := selfSatisfySkipReason(f); reason != "verdict:"+string(newer) {
			t.Fatalf("%s on the head = %q, want a verdict refusal (the labels must stay off)", newer, reason)
		}
	}
}

// TestNewSelfSatisfyVerdictNamesPerspectives keeps the audit trail able to
// say which verdicts caused the write.
func TestNewSelfSatisfyVerdictNamesPerspectives(t *testing.T) {
	v := NewSelfSatisfyVerdict(review.Aggregate{
		HeadSHA: selfSatisfyTestHead,
		Verdict: review.VerdictApprove,
		Perspectives: map[review.Perspective]review.Verdict{
			review.PerspectiveSecurity:    review.VerdictApprove,
			review.PerspectiveCorrectness: review.VerdictApprove,
		},
	})
	want := []string{"correctness=approve", "security=approve"}
	if len(v.Perspectives) != len(want) {
		t.Fatalf("perspectives = %v, want %v", v.Perspectives, want)
	}
	for i := range want {
		if v.Perspectives[i] != want[i] {
			t.Fatalf("perspectives = %v, want %v (sorted)", v.Perspectives, want)
		}
	}
}

// TestSelfSatisfyAskFactsFollowsTheRule is the "cannot disagree" guarantee of
// hivecommons/hive#28600: the pass states a candidate it has verified as the
// rule's facts, and askpolicy.MergeReady — the same answer the Activity
// Monitor row reads as "In the merge queue: it is ready" — decides whether
// the labels follow. A head whose facts the rule does not call ready is never
// labelled, however green it is.
func TestSelfSatisfyAskFactsFollowsTheRule(t *testing.T) {
	approving := selfSatisfyTestVerdict(review.VerdictApprove, selfSatisfyTestHead, true)
	base := func() selfSatisfyFacts {
		f := selfSatisfyTestFacts()
		f.Verdict, f.VerdictResolved = approving, true
		return f
	}
	for _, tc := range []struct {
		name  string
		facts func() selfSatisfyFacts
		ready bool
	}{
		{name: "hive authored, swarm approved", facts: base, ready: true},
		{name: "a lane takes the author", facts: func() selfSatisfyFacts {
			f := base()
			f.Labels = []string{stagelabels.ReviewPending.Label(), "size/M"}
			f.LaneTakesAuthor = true
			return f
		}, ready: true},
		{name: "an author no lane takes asks a person", facts: func() selfSatisfyFacts {
			f := base()
			f.Labels = []string{stagelabels.ReviewPending.Label(), "size/M"}
			return f
		}, ready: false},
		{name: "no review evidence", facts: func() selfSatisfyFacts {
			f := selfSatisfyTestFacts()
			f.Labels = []string{"author/hive", stagelabels.AwaitingMergeAdmission.Label(), "size/M"}
			f.VerdictResolved = false
			return f
		}, ready: true}, // the stage label is the historical approval evidence
		{name: "a draft is never ready", facts: func() selfSatisfyFacts {
			f := base()
			f.Draft = true
			return f
		}, ready: false},
		{name: "behind its base", facts: func() selfSatisfyFacts {
			f := base()
			f.MergeableState = "behind"
			return f
		}, ready: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.facts()
			if got := askpolicy.MergeReady(selfSatisfyAskFacts(f), nil); got != tc.ready {
				t.Fatalf("MergeReady(selfSatisfyAskFacts) = %v, want %v", got, tc.ready)
			}
		})
	}
}

// TestSelfSatisfyPassLabelsReadyPRs is the acceptance test of
// hivecommons/hive#28600: a PR driven to the hive's own "ready" state — CI
// green, the swarm's review approving the current head, no hold — gets both
// of Prow's labels without a person, whether the hive authored it or a
// contributor lane takes its author.
func TestSelfSatisfyPassLabelsReadyPRs(t *testing.T) {
	approving := func(repo string, number int, head, bodyDigest string) (SelfSatisfyVerdict, bool) {
		return selfSatisfyTestVerdict(review.VerdictApprove, head, true), true
	}
	contributorLane := func(o *Options) {
		o.ContributorLanePolicy = func() ContributorLanePolicy {
			return ContributorLanePolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}}
		}
	}
	engine, transport, _, events := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{
		// The hive's own PR: the App authored it, the stage engine has it
		// awaiting merge admission.
		{Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean"},
		// A contributor-lane PR: a person authored it, no author label, the
		// swarm's recorded aggregate approves the head. `blocked` is the
		// state GitHub reports for a green protected-branch PR that misses
		// lgtm/approved — exactly the row this issue is about.
		{Number: 8, Author: "sam", Labels: []string{"stage/050-review-pending", "size/M"}, Mergeable: "blocked"},
	}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3, Verdict: approving}, contributorLane)
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 2 {
		t.Fatalf("applied = %d, want 2 (result %+v)", result.Applied, result)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 2 {
		t.Fatalf("label writes = %+v, want one per pull request", transport.calls)
	}
	for _, call := range transport.calls {
		if len(call.Labels) != 2 || call.Labels[0] != "lgtm" || call.Labels[1] != "approved" {
			t.Fatalf("label call = %+v, want [lgtm approved]", call)
		}
	}
	if len(*events) != 2 {
		t.Fatalf("audit events = %+v, want one per labelled pull request", *events)
	}
}

// The same contributor-lane PR on a repository no lane serves keeps waiting
// for a person: the rule asks about an author it cannot place, so the pass
// must not label the head even though every mechanical gate passed.
func TestSelfSatisfyPassKeepsAnAuthorNoLaneTakesForAPerson(t *testing.T) {
	approving := func(repo string, number int, head, bodyDigest string) (SelfSatisfyVerdict, bool) {
		return selfSatisfyTestVerdict(review.VerdictApprove, head, true), true
	}
	// No ContributorLanePolicy: no lane takes "sam" on acme/widget.
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 8, Author: "sam", Labels: []string{"stage/050-review-pending", "size/M"}, Mergeable: "blocked",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3, Verdict: approving})
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 0 {
		t.Fatalf("label writes = %+v, want none: the rule asks a person about this author", transport.calls)
	}
}

// A row that carries only one of the two labels gets the other on the next
// sweep (hivecommons/hive#28600): Prow or a person may have left `lgtm` on a
// head the hive calls ready, and Tide still needs `approved`.
func TestSelfSatisfyPassReappliesMissingLabel(t *testing.T) {
	engine, transport, api, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage, "lgtm"}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	if len(transport.calls) != 1 || len(transport.calls[0].Labels) != 2 || transport.calls[0].Labels[0] != "lgtm" || transport.calls[0].Labels[1] != "approved" {
		transport.mu.Unlock()
		t.Fatalf("label calls = %+v, want one write of [lgtm approved] for the missing label", transport.calls)
	}
	transport.mu.Unlock()
	// GitHub now carries both labels: the next sweep settles.
	api.mu.Lock()
	spec := api.specs[7]
	spec.Labels = append(spec.Labels, "approved")
	api.specs[7] = spec
	api.mu.Unlock()
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("second pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 1 {
		t.Fatalf("label calls = %+v, want the second sweep to write nothing more", transport.calls)
	}
}
