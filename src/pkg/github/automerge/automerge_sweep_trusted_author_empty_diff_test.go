package automerge

import (
	"context"
	"net/http"
	"testing"
)

func TestTrustedAuthorSweepEmptyDiff(t *testing.T) {
	for _, tc := range []struct {
		name        string
		files       []string
		filesStatus int
		wantReason  string
		wantMerges  int
	}{
		{name: "empty diff", wantReason: "empty-diff"},
		{name: "changed file", files: []string{"src/example.go"}, wantMerges: 1},
		{name: "file list error fails open", filesStatus: http.StatusInternalServerError, wantMerges: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := trustedSweepFixture{}
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			front := newDecisionFront(t, api.URL, &decisionFront{files: tc.files, filesStatus: tc.filesStatus})
			defer front.Close()

			policy := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
			engine := newTrustedSweepEngine(front.URL, policy, Options{})
			event, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if reason != tc.wantReason || fx.merges != tc.wantMerges {
				t.Fatalf("reason = %q, merges = %d; want %q, %d", reason, fx.merges, tc.wantReason, tc.wantMerges)
			}
			if (event.MergeSHA != "") != (tc.wantMerges == 1) {
				t.Fatalf("merge SHA = %q, want merged = %t", event.MergeSHA, tc.wantMerges == 1)
			}
		})
	}
}
