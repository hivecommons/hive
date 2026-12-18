package dashboard

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The dashboard's own hold moved the row to the held lists with no hold
// sources, so until the next status refresh an operator's own pause read as
// "the hold's source is unknown, review it". The pause label is the
// dashboard pause source, as the enumeration reads it; plain `hold` (a hive
// without an ID) is left for the enumeration to attribute.
func TestApplyRepoHoldCarriesTheDashboardPauseSource(t *testing.T) {
	for _, tc := range []struct {
		label string
		want  []string
	}{
		{label: "hive-pause/h1", want: []string{github.HoldSourceDashboardPause}},
		{label: "hold"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			s := newTestServer()
			s.UpdateStatus(parityStatus9102(t))
			s.applyRepoHoldToStatus("octo/demo", 11, "pr", true, tc.label, nil)
			s.applyRepoHoldToStatus("octo/demo", 1, "issue", true, tc.label, nil)

			s.statusMu.RLock()
			defer s.statusMu.RUnlock()
			repo := s.status.Repos[0]
			var prSources, issueSources []string
			foundPR, foundIssue := false, false
			for _, raw := range repo.HeldPrs {
				if entry, ok := frontendPullRequest(raw); ok && entry.pr.Number == 11 {
					prSources, foundPR = entry.pr.HoldSources, true
				}
			}
			for _, raw := range repo.HeldIssues {
				if it, ok := raw.(github.HoldItem); ok && it.Number == 1 {
					issueSources, foundIssue = it.HoldSources, true
				}
			}
			if !foundPR || !foundIssue {
				t.Fatalf("held rows missing: prs=%+v issues=%+v", repo.HeldPrs, repo.HeldIssues)
			}
			if !reflect.DeepEqual(prSources, tc.want) || !reflect.DeepEqual(issueSources, tc.want) {
				t.Fatalf("held row sources: pr %v, issue %v, want %v", prSources, issueSources, tc.want)
			}
			summary := 0
			for _, raw := range s.status.Hold.Items {
				if it, ok := raw.(github.HoldItem); ok && (it.Number == 11 || it.Number == 1) {
					summary++
					if !reflect.DeepEqual(it.HoldSources, tc.want) {
						t.Fatalf("hold summary %s#%d sources %v, want %v", it.Type, it.Number, it.HoldSources, tc.want)
					}
				}
			}
			if summary != 2 {
				t.Fatalf("hold summary lists %d of the two moved rows: %+v", summary, s.status.Hold.Items)
			}
		})
	}
}
