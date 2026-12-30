package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The dashboard's own merge and queue answers refuse a held pull request before
// anything is approved, posted or merged (hivecommons/hive#28402).
func TestMergeDecisionsRefuseAHold(t *testing.T) {
	for _, decision := range []string{"merge-now", "queue-merge"} {
		for _, label := range []string{"hold", "do-not-merge/hold", "do-not-merge/needs-docs"} {
			mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge", label}}
			w := postRepoItemDecisionAs(t, newRepoItemDecisionServer(t, mock), 8, "writer", "merger", `{"decision":"`+decision+`","type":"pr"}`)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), label) || !strings.Contains(w.Body.String(), "on hold") {
				t.Errorf("%s, %s: code = %d body = %s, want 409 naming the hold", decision, label, w.Code, w.Body.String())
			}
			if len(mock.merges)+len(mock.reviews)+len(mock.comments)+len(mock.added) != 0 {
				t.Errorf("%s, %s: writes reached GitHub: merges=%v reviews=%v comments=%q labels=%v", decision, label, mock.merges, mock.reviews, mock.comments, mock.added)
			}
		}
	}
}

// The row of a pull request Prow holds says who asked for it and why.
func TestARowHeldByProwNamesThePerson(t *testing.T) {
	since := time.Date(2026, 12, 30, 1, 26, 12, 0, time.UTC)
	rec := stagelabels.Record{Hold: &stagelabels.HoldProvenance{By: "ann", Source: stagelabels.HoldSourceLabel, Reason: "the commit message first", Since: since, Label: "do-not-merge/hold"}}
	h := stageTrackerHoldFrom(rec, true, []string{"dco", "do-not-merge/hold"})
	if h == nil || h.By != "ann" || h.Reason != "the commit message first" || h.Since == nil || !h.Since.Equal(since) {
		t.Fatalf("hold = %+v, want who, when and why", h)
	}
	if h := stageTrackerHoldFrom(rec, true, []string{"dco"}); h != nil {
		t.Fatalf("hold = %+v after the label came off", h)
	}
	rec.Hold.Label = "decision-needed"
	if h := stageTrackerHoldFrom(rec, true, []string{"decision-needed"}); h != nil {
		t.Fatalf("hold = %+v, want none: the hive's own gate asks a question", h)
	}
}
