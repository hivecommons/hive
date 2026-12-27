package mergelane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ghub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The lane merges the target branch into an approved front. A clean merge does
// not change the pull request's own patch, so the approval must follow the
// head, as it does on every other update-branch path (hivecommons/hive#27233).
func TestUpdateBranchCarriesApprovalAcrossCleanBaseMerge(t *testing.T) {
	const (
		reviewedHead  = "0f27d51900000000000000000000000000000000"
		mergedHead    = "f662a19b00000000000000000000000000000000"
		reviewedPatch = "@@ -1,2 +1,2 @@\n-old\n+new"
	)
	for _, tc := range []struct {
		name       string
		mergePatch string
		want       bool
	}{
		{"clean merge", reviewedPatch, true},
		{"merge that changed the patch", "@@ -1,2 +1,2 @@\n-old\n+conflict", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parents := func(shas ...string) []map[string]string {
				out := []map[string]string{}
				for _, sha := range shas {
					out = append(out, map[string]string{"sha": sha})
				}
				return out
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var body any = map[string]any{"message": "Not Found"}
				code := http.StatusOK
				switch {
				case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/7/update-branch":
					code, body = http.StatusAccepted, map[string]any{"message": "updating"}
				case r.URL.Path == "/repos/acme/widgets/pulls/7":
					body = map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": mergedHead}}
				case r.URL.Path == "/repos/acme/widgets/pulls/7/commits":
					body = []map[string]any{
						{"sha": reviewedHead, "parents": parents("base0")},
						{"sha": mergedHead, "parents": parents(reviewedHead, "base1")},
					}
				case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/compare/"):
					patch := reviewedPatch
					if strings.HasSuffix(r.URL.Path, "..."+mergedHead) {
						patch = tc.mergePatch
					}
					body = map[string]any{"files": []map[string]any{{"filename": "main.go", "status": "modified", "patch": patch}}}
				default:
					code = http.StatusNotFound
				}
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(body)
			}))
			t.Cleanup(srv.Close)

			path := filepath.Join(t.TempDir(), review.ReviewVerdictsFile)
			t.Cleanup(review.SetVerdictsPathForTest(path))
			approved := review.Aggregate{
				Repo: testRepo, Number: 7, HeadSHA: reviewedHead,
				Verdict: review.VerdictApprove, MergeEligible: true,
				Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove},
				RecordedAt:   time.Date(2026, 12, 26, 15, 38, 14, 0, time.UTC),
			}
			if err := review.WriteArtifact(path, review.Artifact{Items: []review.Aggregate{approved}}); err != nil {
				t.Fatalf("write artifact: %v", err)
			}

			client := ghub.NewClientForTest(srv.URL, "acme", []string{"widgets"}, nil)
			g := &RESTGitHub{Client: func() *ghub.Client { return client }}
			if err := g.UpdateBranch(context.Background(), testRepo, 7, reviewedHead); err != nil {
				t.Fatalf("UpdateBranch: %v", err)
			}
			artifact, err := review.LoadArtifact(path)
			if err != nil {
				t.Fatalf("load artifact: %v", err)
			}
			if got := artifact.HasAggregateApproval(testRepo, 7, mergedHead); got != tc.want {
				t.Fatalf("approval on the merged head = %v, want %v", got, tc.want)
			}
		})
	}
}
