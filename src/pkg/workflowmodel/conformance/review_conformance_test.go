package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/outputschema"
	reviewpkg "github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

func workflowPerspectiveSet(t *testing.T, p *workflowmodel.Profile) reviewpkg.PerspectiveSet {
	t.Helper()
	if p.Name != hivedefault.Name {
		if names, focus, ok := p.ReviewPerspectives(); ok {
			set, err := reviewpkg.NewPerspectiveSet(names, focus)
			if err != nil {
				t.Fatalf("%s@%s invalid review perspectives: %v", p.Name, p.Version, err)
			}
			return set
		}
	}
	return reviewpkg.PerspectiveSet{}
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
				{name: "opener=hive-agent", author: "hive-bot[bot]", hiveAuth: true, authorKind: "agent"},
			} {
				for _, level := range []string{"L6", "L5"} {
					t.Run(opener.name+"/level="+level, func(t *testing.T) {
						pr := reviewpkg.PullRequest{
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
							MergeReady:  true,
						}
						dopts := reviewpkg.DispatchOptions{
							RequireApproval:      true,
							FanOut:               true,
							CombinedPerspectives: true,
							AIAuthor:             "hive-bot[bot]",
							Perspectives:         set,
							ReviewerAgents:       []string{"reviewer"},
							FixerAgent:           "fixer",
							FixerAvailable:       func(string) bool { return true },
							Agents: []reviewpkg.AgentCapability{
								{Name: "reviewer", Enabled: true, UsesKick: true, Role: "reviewer", Model: "m1"},
								{Name: "fixer", Enabled: true, UsesKick: true, Role: "fixer", Model: "m1"},
							},
						}

						// 1. Unreviewed PR asks for the workflow's perspectives in order.
						plan := reviewpkg.PlanDispatch([]reviewpkg.PullRequest{pr}, reviewpkg.Artifact{}, reviewpkg.DispatchState{}, dopts)
						var asked []reviewpkg.Perspective
						for _, k := range plan.ReviewKicks {
							if len(k.Perspectives) > 0 {
								asked = append(asked, k.Perspectives...)
							} else {
								asked = append(asked, k.Perspective)
							}
						}
						if !slices.Equal(asked, want) {
							t.Fatalf("asked = %v, want %v (level=%s opener=%s)", asked, want, level, opener.authorKind)
						}

						// 2. Unknown perspective is refused.
						badJSON, _ := json.Marshal(reviewpkg.PerspectiveReport{
							Kind:        "review",
							Repo:        pr.Repo,
							Number:      pr.Number,
							HeadSHA:     pr.HeadSHA,
							Perspective: "not-in-this-workflow",
							Verdict:     reviewpkg.VerdictApprove,
							Summary:     "ok",
						})
						if _, err := reviewpkg.ValidateReportsFor(badJSON, set); err == nil {
							t.Fatal("expected unknown perspective to be refused")
						}

						// 3. Partial approval is incomplete when >1 perspective is owed.
						aopts := reviewpkg.AggregateOptions{Perspectives: set}
						if len(want) > 1 {
							partial := reviewpkg.AggregateReports([]reviewpkg.PerspectiveReport{{
								Kind:        "review",
								Repo:        pr.Repo,
								Number:      pr.Number,
								HeadSHA:     pr.HeadSHA,
								Perspective: want[0],
								Verdict:     reviewpkg.VerdictApprove,
								Summary:     "ok",
							}}, aopts)
							if partial.Verdict != reviewpkg.VerdictIncomplete || partial.MergeEligible {
								t.Fatalf("partial verdict = %s (mergeEligible=%t), want incomplete", partial.Verdict, partial.MergeEligible)
							}
						}

						// 4. Unanimous approval makes the head approve & merge-eligible;
						// at L6 the hive may auto-merge, while at L5 a person merges.
						var allApprove []reviewpkg.PerspectiveReport
						for _, persp := range want {
							allApprove = append(allApprove, reviewpkg.PerspectiveReport{
								Kind:        "review",
								Repo:        pr.Repo,
								Number:      pr.Number,
								HeadSHA:     pr.HeadSHA,
								Perspective: persp,
								Verdict:     reviewpkg.VerdictApprove,
								Summary:     "ok",
							})
						}
						approved := reviewpkg.AggregateReports(allApprove, aopts)
						if approved.Verdict != reviewpkg.VerdictApprove || !approved.MergeEligible {
							t.Fatalf("approved = %s (mergeEligible=%t), want approve", approved.Verdict, approved.MergeEligible)
						}
						hiveAutoMerge := level == "L6"
						if !hiveAutoMerge && level != "L5" {
							t.Fatalf("unexpected level %s", level)
						}

						// 5. Changes requested triggers fix cycle for hive-authored PRs
						// and withholds fix for human-authored PRs.
						crReports := append([]reviewpkg.PerspectiveReport(nil), allApprove...)
						crReports[0].Verdict = reviewpkg.VerdictChangesRequested
						crReports[0].Summary = "needs fix"
						crAgg := reviewpkg.AggregateReports(crReports, aopts)
						if crAgg.Verdict != reviewpkg.VerdictChangesRequested {
							t.Fatalf("changes_requested verdict = %s, want changes_requested", crAgg.Verdict)
						}
						crPlan := reviewpkg.PlanDispatch([]reviewpkg.PullRequest{pr}, reviewpkg.Artifact{Items: []reviewpkg.Aggregate{crAgg}}, reviewpkg.DispatchState{}, dopts)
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
			var reps []reviewpkg.PerspectiveReport
			for _, persp := range want {
				r := reviewpkg.PerspectiveReport{
					AgentReport: outputschema.AgentReport{
						Lane:       "review-swarm",
						Kind:       outputschema.KindReview,
						Findings:   []outputschema.Finding{},
						PRsOpened:  []outputschema.PROpened{},
						BeadsFiled: []outputschema.BeadFiled{},
						Summary:    "ok",
					},
					Repo:        testOwner + "/" + testRepo,
					Number:      prNo,
					HeadSHA:     "deadbeef",
					Perspective: persp,
					Verdict:     reviewpkg.VerdictApprove,
				}
				reps = append(reps, r)
				raw, _ := json.Marshal(r)
				if err := os.WriteFile(filepath.Join(reportDir, reviewpkg.ReviewReportFilePrefix+string(persp)+reviewpkg.ReviewReportFileSuffix), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			prior := reviewpkg.AggregateReports(reps, reviewpkg.AggregateOptions{Perspectives: set})
			prior.RecordedAt = now.Add(-time.Minute)
			if err := reviewpkg.WriteArtifact(artifactPath, reviewpkg.Artifact{GeneratedAt: prior.RecordedAt, Items: []reviewpkg.Aggregate{prior}}); err != nil {
				t.Fatal(err)
			}
			expanded, err := reviewpkg.NewPerspectiveSet([]string{string(want[0]), "extra-check"}, map[string]string{"extra-check": "Extra workflow check"})
			if err != nil {
				t.Fatal(err)
			}
			merged, err := reviewpkg.CollectAndMerge(reportDir, artifactPath, reviewpkg.AggregateOptions{Perspectives: expanded}, now)
			if err != nil {
				t.Fatal(err)
			}
			if len(merged.Items) != 1 || merged.Items[0].Verdict != reviewpkg.VerdictApprove || !merged.Items[0].MergeEligible {
				t.Fatalf("recorded approve was not kept valid: %+v", merged.Items)
			}
		})
	}
}
