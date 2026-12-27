package dashboard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The escalation ledger is the only trace of a needs-human the sweep asked for
// while the label was already on, so a ledger that cannot be read keeps it on.
func TestSettledParkLiftReadsTheEscalationLedger(t *testing.T) {
	entry := func(after time.Duration) string {
		return fmt.Sprintf(`{"myorg/repo1#7":{"red_shas":[],"escalated":true,"label_applied":true,"label_applied_at":%q}}`,
			lift305StallAt.Add(after).Format(time.RFC3339))
	}
	write := func(data string) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
		want  int
	}{
		{"no ledger was written yet", func(*testing.T, string) {}, 1},
		{"the ledger has no entry", write(`{}`), 1},
		{"escalated before the park", write(entry(-time.Hour)), 1},
		{"escalated after the park", write(entry(time.Hour)), 0},
		{"the ledger is corrupt", write(`{"myorg/repo1#7":`), 0},
		{"the ledger is empty", write(""), 0},
		{"the ledger cannot be read", func(t *testing.T, path string) {
			t.Helper()
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := ownershipEscalationLedgerPath
			t.Cleanup(func() { ownershipEscalationLedgerPath = orig })
			ownershipEscalationLedgerPath = filepath.Join(t.TempDir(), "ledger.json")
			tc.setup(t, ownershipEscalationLedgerPath)

			forge := &liftForge{}
			s, _, _ := liftServer(t, forge)
			simpleMode(s, true)
			it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: movedHead, Stage: stagelabels.NeedsDecision.Number(),
				Reason: "label:needs-human", Labels: []string{"needs-human", "stage/085-needs-decision"}, Modifiers: []string{modNeedsHuman},
				CIActivity: &StageTrackerActivity{Head: movedHead, State: "unknown"}}
			s.stageStore = stagelabels.NewStore("", nil)
			key := stagelabels.Key(it.Repo, it.Number)
			s.stageStore.ObserveHead(key, it.Head, stagelabels.NeedsDecision, it.Reason)
			s.stageStore.NoteStallFallback(key, simpleUnmovedReason, parkedHead, stagelabels.StallActionNeedsHuman, clankerLaneOutcomeNoWorkNeeded, 5, lift305StallAt)
			setListedPR(s, listedHead(movedHead, "failure", nil, map[string]string{"unit": "success"}))

			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, lift305StallAt.Add(2*time.Hour))
			if got := forge.removals(); got != tc.want {
				t.Fatalf("needs-human removals = %d, want %d", got, tc.want)
			}
		})
	}
}
