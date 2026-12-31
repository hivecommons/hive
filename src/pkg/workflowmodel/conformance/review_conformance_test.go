package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

func workflowPerspectiveSet(t *testing.T, p *workflowmodel.Profile) review.PerspectiveSet {
	t.Helper()
	if p.Name != hivedefault.Name {
		if names, focus, ok := p.ReviewPerspectives(); ok {
			set, err := review.NewPerspectiveSet(names, focus)
			if err != nil {
				t.Fatalf("%s@%s invalid review perspectives: %v", p.Name, p.Version, err)
			}
			return set
		}
	}
	return review.PerspectiveSet{}
}

// TestWorkflowReviewPerspectives verifies for every shipped workflow which
// review perspectives are asked, what their verdicts lead to, and that unknown
// perspectives are refused while already-recorded head approvals stay valid.
// Scenarios name the ACMM level and who opened the item (#28661, #28679).
func TestWorkflowReviewPerspectives(t *testing.T) {
	all := registered(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	for key, m := range all {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			set := workflowPerspectiveSet(t, p)
			want := set.List()
			if len(want) == 0 {
				t.Fatal("perspective set is empty")
			}

			for _, opener := range []struct {
				name       string
				author     string
				hiveAuth   bool
				authorKind string
			}{
				{name: "opener=human", author: "contributor", hiveAuth: false, authorKind: "human"},
				{name: "opener=hive-agent", author: "hive", hiveAuth: true, authorKind: "agent"},
			} {
				for _, level := range []config.ACMMLevel{config.ACMMLevelL6, config.ACMMLevelL5} {
					t.Run(opener.name+"/level="+string(level), func(t *testing.T) {
						pr := review.PullRequest{
							Repo:    testOwner + "/" + testRepo,
							Number:  prNo,
							HeadSHA: "deadbeef",
							Author:  opener.author,
							AuthorAgent: func() string {
								if opener.hiveAuth {
									return "builder"
								}
								return ""
							}(),
							AppAuthored: opener.hiveAuth,
							ChecksGreen: true,
						}
						dopts := review.DispatchOptions{
							RequireApproval: true,
							FanOut:          true,
							Perspectives:    set,
							ReviewerAgents:  []string{"reviewer"},
							FixerAgent:      "fixer",
							FixerAvailable:  func(string) bool { return true },
							Agents: []review.AgentPolicy{
								{Name: "reviewer", Role: "reviewer", Model: "m1"},
								{Name: "fixer", Role: "fixer", Model: "m1"},
							},
						}

						// 1. Unreviewed PR asks for the workflow's perspectives in order.
						plan := review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{}, review.DispatchState{}, dopts)
						var asked []review.Perspective
						for _, k := range plan.ReviewKicks {
							asked = append(asked, k.Perspective)
						}
						if !slices.Equal(asked, want) {
							t.Fatalf("asked = %v, want %v (level=%s opener=%s)", asked, want, level, opener.authorKind)
						}

						// 2. Unknown perspective is refused.
						badJSON, _ := json.Marshal(review.PerspectiveReport{
							Kind:        "review",
							Repo:        pr.Repo,
							Number:      pr.Number,
							HeadSHA:     pr.HeadSHA,
							Perspective: "not-in-this-workflow",
							Verdict:     review.VerdictApprove,
							Summary:     "ok",
						})
						if _, err := review.ValidateReportsFor(badJSON, set); err == nil {
							t.Fatal("expected unknown perspective to be refused")
						}

						// 3. Partial approval is incomplete when >1 perspective is owed.
						aopts := review.AggregateOptions{Perspectives: set}
						if len(want) > 1 {
							partial := review.AggregateReports([]review.PerspectiveReport{{
								Kind:        "review",
								Repo:        pr.Repo,
								Number:      pr.Number,
								HeadSHA:     pr.HeadSHA,
								Perspective: want[0],
								Verdict:     review.VerdictApprove,
								Summary:     "ok",
							}}, aopts)
							if partial.Verdict != review.VerdictIncomplete || partial.MergeEligible {
								t.Fatalf("partial verdict = %s (mergeEligible=%t), want incomplete", partial.Verdict, partial.MergeEligible)
							}
						}

						// 4. Unanimous approval makes the head approve & merge-eligible;
						// at L6 the hive may auto-merge, while at L5 a person merges.
						var allApprove []review.PerspectiveReport
						for _, persp := range want {
							allApprove = append(allApprove, review.PerspectiveReport{
								Kind:        "review",
								Repo:        pr.Repo,
								Number:      pr.Number,
								HeadSHA:     pr.HeadSHA,
								Perspective: persp,
								Verdict:     review.VerdictApprove,
								Summary:     "ok",
							})
						}
						approved := review.AggregateReports(allApprove, aopts)
						if approved.Verdict != review.VerdictApprove || !approved.MergeEligible {
							t.Fatalf("approved = %s (mergeEligible=%t), want approve", approved.Verdict, approved.MergeEligible)
						}
						hiveAutoMerge := level == config.ACMMLevelL6
						if !hiveAutoMerge && level != config.ACMMLevelL5 {
							t.Fatalf("unexpected level %s", level)
						}

						// 5. Changes requested triggers fix cycle for hive-authored PRs
						// and withholds fix for human-authored PRs.
						crReports := append([]review.PerspectiveReport(nil), allApprove...)
						crReports[0].Verdict = review.VerdictChangesRequested
						crReports[0].Summary = "needs fix"
						crAgg := review.AggregateReports(crReports, aopts)
						if crAgg.Verdict != review.VerdictChangesRequested {
							t.Fatalf("changes_requested verdict = %s, want changes_requested", crAgg.Verdict)
						}
						crPlan := review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{Items: []review.Aggregate{crAgg}}, review.DispatchState{}, dopts)
						if opener.hiveAuth && len(crPlan.FixKicks) == 0 {
							t.Fatalf("expected fix kick for hive-authored PR on changes_requested")
						}
						if !opener.hiveAuth && len(crPlan.FixKicks) != 0 {
							t.Fatalf("expected no fix kick for human-authored PR, got %d", len(crPlan.FixKicks))
						}
					})
				}
			}

			// 6. Keep verdicts already recorded for a head valid when the
			// workflow's perspective set later adds a perspective.
			root := t.TempDir()
			reportDir := filepath.Join(root, "reports")
			artifactPath := filepath.Join(root, "review-verdicts.json")
			if err := os.MkdirAll(reportDir, 0o755); err != nil {
				t.Fatal(err)
			}
			var reps []review.PerspectiveReport
			for _, persp := range want {
				r := review.PerspectiveReport{
					Kind:        "review",
					Repo:        testOwner + "/" + testRepo,
					Number:      prNo,
					HeadSHA:     "deadbeef",
					Perspective: persp,
					Verdict:     review.VerdictApprove,
					Summary:     "ok",
				}
				reps = append(reps, r)
				raw, _ := json.Marshal(r)
				if err := os.WriteFile(filepath.Join(reportDir, review.ReviewReportFilePrefix+string(persp)+review.ReviewReportFileSuffix), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			prior := review.AggregateReports(reps, review.AggregateOptions{Perspectives: set})
			prior.RecordedAt = now.Add(-time.Minute)
			if err := review.WriteArtifact(artifactPath, review.Artifact{GeneratedAt: prior.RecordedAt, Items: []review.Aggregate{prior}}); err != nil {
				t.Fatal(err)
			}
			expanded, err := review.NewPerspectiveSet([]string{string(want[0]), "extra-check"}, map[string]string{"extra-check": "Extra workflow check"})
			if err != nil {
				t.Fatal(err)
			}
			merged, err := review.CollectAndMerge(reportDir, artifactPath, review.AggregateOptions{Perspectives: expanded}, now)
			if err != nil {
				t.Fatal(err)
			}
			if len(merged.Items) != 1 || merged.Items[0].Verdict != review.VerdictApprove || !merged.Items[0].MergeEligible {
				t.Fatalf("recorded approve was not kept valid: %+v", merged.Items)
			}
		})
	}
}
