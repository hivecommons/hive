package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A review finding is read on one head. Observed 2026-12-29 on
// hivecommons/hive#27890 (hive v6): a queued finding was handed to a relay
// 3 seconds after the webhook that reported a new head, with the old head, and
// the task was dropped 31 seconds later.
func TestQueuedReviewFixIsDroppedWhenTheHeadMoved(t *testing.T) {
	const queued, moved = "ebf4196de3f7", "3dbd48acf655"
	review := stagelabels.LaneReasonChangesRequested
	for _, tc := range []struct {
		name, reason, summary, head string
		drop                        bool
	}{
		{"reviewer verdict, new head", review, "", moved, true},
		{"contributor-lane verdict, new head", "contributor-lane:changes-requested", "", moved, true},
		{"review finding under another reason, new head", "label:needs-human", laneReworkReviewLead, moved, true},
		{"reviewer verdict, same head", review, laneReworkReviewLead, queued, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/org/r/pulls/7" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"state":"open","head":{"sha":%q}}`, tc.head)
			}))
			defer api.Close()
			hub, srv, _ := reworkHub(t)
			srv.deps.GHClient = github.NewClientForTest(api.URL, "org", []string{"r"}, hub.logger)
			sched := hub.fixQueue()
			sched.Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: queued, Summary: tc.summary, Cause: fixqueue.Cause{Signature: tc.reason}})
			dropped, hold := hub.dropClosedFixes("", sched.Queued(""))
			if dropped != tc.drop || hold {
				t.Fatalf("dropped = %v hold = %v, want %v false", dropped, hold, tc.drop)
			}
			if left := len(sched.Queued("")); (left == 0) != tc.drop {
				t.Fatalf("queued = %d, want the item dropped = %v", left, tc.drop)
			}
		})
	}
}
