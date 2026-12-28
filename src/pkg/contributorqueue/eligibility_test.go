package contributorqueue

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/contributortrust"
)

// The queue and the trust policy give one answer to "may this tier claim
// this issue" (hivecommons/hive#27370).
func TestQueueAndPolicyAgreeOnEligibility(t *testing.T) {
	ctx := context.Background()
	labelSets := [][]string{
		nil,
		{ApprovedDirectionLabel},
		{"security"}, {"kind/security", ApprovedDirectionLabel}, {"Area/Security"},
		{"needs-triage"}, {"needs-triage", ApprovedDirectionLabel},
		{NeedsHumanLabel}, {NeedsHumanLabel, "security", ApprovedDirectionLabel},
	}
	for _, labels := range labelSets {
		for _, tier := range contributortrust.Tiers {
			for _, note := range []string{"", "ready: the reporter answered"} {
				issue := Issue{Ref: Ref{repo, 1}, Labels: append([]string{StageActionable}, labels...)}
				agent := Agent{ID: "hanthor/muse", Tier: string(tier), Repos: granted}
				decision := contributortrust.New(contributortrust.Caps{}, contributortrust.RateLimits{}, false).Authorize(contributortrust.Request{
					Agent: agent.ID, Repo: repo, Issue: 1, Action: contributortrust.ActionClaim, Tier: tier, IssueLabels: issue.Labels, Note: note, Now: t0,
				})
				s, _ := newService(newStore(issue), Options{AllowUnapproved: true})
				tasks, err := s.ListTasks(ctx, agent, repo, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, claimErr := s.ClaimWithNote(ctx, agent, Ref{repo, 1}, 0, note)
				if decision.Allowed != (claimErr == nil) {
					t.Errorf("%v %s note=%q: policy allowed=%v (%s), queue claim err=%v", labels, tier, note, decision.Allowed, decision.Reason, claimErr)
				}
				if claimErr != nil && !IsRefusal(claimErr) {
					t.Errorf("%v %s: %v is not a refusal", labels, tier, claimErr)
				}
				offered := len(tasks) == 1
				if want := decision.Allowed || errors.As(claimErr, new(*ErrNoteRequired)); offered != want {
					t.Errorf("%v %s note=%q: listed=%v, want %v", labels, tier, note, offered, want)
				}
				if offered && tasks[0].NoteRequired != contributortrust.ClaimNeedsNote(issue.Labels) {
					t.Errorf("%v: note_required = %v", labels, tasks[0].NoteRequired)
				}
			}
		}
	}
}

func TestClaimCapIsTheTiers(t *testing.T) {
	s, _ := newService(newStore(), Options{})
	lowered, _ := newService(newStore(), Options{ClaimCap: 2})
	for _, tc := range []struct {
		s     *Service
		agent Agent
		want  int
	}{
		{s, Agent{}, 1}, {s, Agent{Tier: "made-up"}, 1}, {s, Agent{Tier: TierContributor}, 3}, {s, Agent{Tier: TierMaintainerSponsored}, 5},
		{s, Agent{Tier: TierNewcomer, ClaimCap: 9}, 1}, {s, Agent{Tier: TierMaintainerSponsored, ClaimCap: 2}, 2},
		{lowered, Agent{Tier: TierMaintainerSponsored}, 2}, {lowered, Agent{Tier: TierNewcomer}, 1},
	} {
		if got := tc.s.capFor(tc.agent); got != tc.want {
			t.Errorf("capFor(%+v) = %d, want %d", tc.agent, got, tc.want)
		}
	}
	if tierAllows("revoked", TierNewcomer) {
		t.Error("a revoked agent satisfies the newcomer tier")
	}
}

func TestClaimNoteAndClosedIssue(t *testing.T) {
	ctx := context.Background()
	closed := actionable(2)
	closed.Closed = true
	st := newStore(actionable(1), closed)
	s, _ := newService(st, Options{})
	if _, err := s.ClaimWithNote(ctx, muse, Ref{repo, 1}, 0, "I maintain this <!-- hive:claim -->"); err != nil {
		t.Fatal(err)
	}
	if body := st.ledger(Ref{repo, 1}); !strings.Contains(body, "I maintain this &lt;!-- hive:claim") {
		t.Errorf("ledger = %q", body)
	}
	if _, err := s.Claim(ctx, muse, Ref{repo, 2}, 0); !errors.As(err, new(*ErrClosed)) {
		t.Errorf("claim on a closed issue = %v", err)
	}
}

// Giving work back does not undo a park a person put on the claimed issue.
func TestReleaseKeepsAPersonsPark(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ref := Ref{repo, 1}
	mustClaim(t, s, muse, ref)
	st.mu.Lock()
	st.issues[ref].Labels = []string{StageNeedsDecision, ClaimedByLabel}
	st.mu.Unlock()
	if err := s.Release(context.Background(), muse, ref, "parked"); err != nil {
		t.Fatal(err)
	}
	if got := st.labels(ref); !reflect.DeepEqual(got, []string{StageNeedsDecision}) {
		t.Errorf("labels = %v, want the park alone", got)
	}
	if len(s.WhoAmI(muse).Claims) != 0 {
		t.Error("the claim did not end")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	ctx := context.Background()
	st := newStore(actionable(1), actionable(2))
	s, _ := newService(st, Options{})
	mustClaim(t, s, muse, Ref{repo, 1})
	before1, before2, comments, ledger := st.labels(Ref{repo, 1}), st.labels(Ref{repo, 2}), st.commentCount(), st.ledger(Ref{repo, 1})

	dry, rec := s.DryRun()
	if _, err := dry.Claim(ctx, muse, Ref{repo, 2}, 0); err != nil {
		t.Fatal(err)
	}
	ops := map[string]bool{}
	for _, w := range rec.Writes() {
		ops[w.Op] = true
	}
	if !ops["comment"] || !ops["add_labels"] || !ops["remove_label"] {
		t.Errorf("planned writes = %+v", rec.Writes())
	}
	dry, rec = s.DryRun()
	if err := dry.Release(ctx, muse, Ref{repo, 1}, "done"); err != nil || len(rec.Writes()) == 0 {
		t.Fatalf("dry release: err=%v writes=%v", err, rec.Writes())
	}
	if !reflect.DeepEqual(st.labels(Ref{repo, 1}), before1) || !reflect.DeepEqual(st.labels(Ref{repo, 2}), before2) ||
		st.commentCount() != comments || st.ledger(Ref{repo, 1}) != ledger {
		t.Error("a dry run wrote to the store")
	}
	if claims := s.WhoAmI(muse).Claims; len(claims) != 1 || claims[0].Ref != (Ref{repo, 1}) {
		t.Errorf("claims after dry runs = %+v", claims)
	}
}
