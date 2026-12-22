package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// lapsedHolderFixture is the incident: worker A claimed o/r#50, its claim
// lapsed while it was still reviewing, and worker B of the same login took
// the claim. A is alive when aAlive is set: its heartbeat names the item.
func lapsedHolderFixture(t *testing.T, posted *int, aAlive bool) *Server {
	t.Helper()
	srv := newExternalVerdictRouteServer(t, posted)
	st := srv.clankerLaneClaims()
	if _, status, _, _ := st.ClaimCapped("reviewer", "o/r", 50, "review_queue", "granted#worker-a", 0); status != "claimed" {
		t.Fatalf("worker A claim = %q, want claimed", status)
	}
	future := time.Now().Add(clankerLaneClaimTTL + time.Minute)
	previous := st.now
	st.now = func() time.Time { return future }
	if _, status, _, _ := st.ClaimCapped("reviewer", "o/r", 50, "review_queue", "granted#worker-b", 0); status != "claimed" {
		t.Fatalf("worker B takeover = %q, want claimed", status)
	}
	st.now = previous
	if aAlive {
		heartbeatOn(srv, "worker-a")
	}
	return srv
}

// heartbeatOn records a live heartbeat from instance naming o/r#50.
func heartbeatOn(srv *Server, instance string) {
	srv.workerPresence().Announce("granted", "reviewer", instance,
		[]externalWorkerPresenceItem{{Repo: "o/r", Number: 50, Kind: "review", State: "working"}}, true, time.Minute)
}

// suppressedHolderVerdict is one perspective from instance, recorded without
// a comment, as a farm worker delivers them.
func suppressedHolderVerdict(t *testing.T, instance, perspective string) string {
	t.Helper()
	return strings.Replace(staleHolderVerdictBody(t, instance, perspective), `{`, `{"post_comment":false,`, 1)
}

func verdictStatus(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("verdict body is not JSON (%d): %s", w.Code, w.Body.String())
	}
	return out.Status
}

// recordedPerspectives counts the report files on disk per perspective.
func recordedPerspectives(t *testing.T) map[review.Perspective]int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(review.DefaultReportDir, review.ReviewReportFilePrefix+"*"+review.ReviewReportFileSuffix))
	out := map[review.Perspective]int{}
	for _, f := range files {
		report, _, ok := review.ReadReportFile(f)
		if !ok {
			t.Fatalf("unreadable report file %s", f)
		}
		out[report.Perspective]++
	}
	return out
}

func assertOneVerdictPerPerspective(t *testing.T) {
	t.Helper()
	got := recordedPerspectives(t)
	for _, p := range review.DefaultPerspectives {
		if got[p] != 1 {
			t.Fatalf("perspective %s has %d recorded verdicts, want exactly 1 (all: %v)", p, got[p], got)
		}
	}
	if len(got) != len(review.DefaultPerspectives) {
		t.Fatalf("recorded perspectives = %v, want exactly the configured set", got)
	}
}

// A worker whose claim lapsed while it was alive and reviewing delivers its
// full set first and wins: every perspective is recorded and the one comment
// is posted. The second reviewer, which holds the claim, is refused as a
// stale holder while the first is still on the item, and once the first has
// left its later set is refused as the duplicate it is.
func TestLapsedLiveHolderDeliversItsFullSetAndWins(t *testing.T) {
	posted := 0
	srv := lapsedHolderFixture(t, &posted, true)
	for _, p := range review.DefaultPerspectives {
		w := postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, "worker-a", string(p)))
		if w.Code != http.StatusOK {
			t.Fatalf("lapsed live holder's %s verdict = %d %s, want 200", p, w.Code, w.Body.String())
		}
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews for the full set, want the 1 aggregated comment", posted)
	}
	assertOneVerdictPerPerspective(t)

	// B holds the claim, but A is delivering this head and is still on it.
	w := postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, "worker-b", "correctness"))
	if w.Code != http.StatusConflict || verdictStatus(t, w) != "stale_holder" || !strings.Contains(w.Body.String(), "granted#worker-a") {
		t.Fatalf("second reviewer while the first is on the item = %d %s, want 409 stale_holder naming granted#worker-a", w.Code, w.Body.String())
	}

	// A finishes and leaves the item. B's set is now the duplicate guard's.
	srv.workerPresence().Remove("granted", "reviewer", "worker-a")
	for _, p := range review.DefaultPerspectives {
		w := postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, "worker-b", string(p)))
		if w.Code != http.StatusConflict || verdictStatus(t, w) != "duplicate" {
			t.Fatalf("second reviewer's later %s verdict = %d %s, want 409 duplicate", p, w.Code, w.Body.String())
		}
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews after the second reviewer's set, want still 1", posted)
	}
	assertOneVerdictPerPerspective(t)
}

// Two reviewers of one login delivering in turns never leave more than one
// verdict per perspective: the first to deliver owns the head while it is on
// the item, whichever of them holds the claim.
func TestInterleavedDeliveriesKeepOneVerdictPerPerspective(t *testing.T) {
	for _, first := range []string{"worker-a", "worker-b"} {
		t.Run("first="+first, func(t *testing.T) {
			posted := 0
			srv := lapsedHolderFixture(t, &posted, true)
			second := "worker-b"
			if first == "worker-b" {
				second = "worker-a"
			}
			for i, p := range review.DefaultPerspectives {
				order := []string{first, second}
				if i%2 == 1 {
					// The second reviewer gets in ahead on odd perspectives.
					order = []string{second, first}
				}
				if i == 0 {
					order = []string{first, second}
				}
				for _, instance := range order {
					w := postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, instance, string(p)))
					switch {
					case instance == first && w.Code != http.StatusOK:
						t.Fatalf("%s (delivering) %s = %d %s, want 200", instance, p, w.Code, w.Body.String())
					case instance == second && (w.Code != http.StatusConflict || verdictStatus(t, w) != "stale_holder"):
						t.Fatalf("%s (second) %s = %d %s, want 409 stale_holder", instance, p, w.Code, w.Body.String())
					}
				}
			}
			assertOneVerdictPerPerspective(t)
			if posted != 1 {
				t.Fatalf("posted %d reviews, want exactly 1", posted)
			}
		})
	}
}

// The same holds when the two deliver at the same instant: exactly one of
// them is admitted for the head.
func TestRacingReviewersOnOneHeadAdmitOneInstance(t *testing.T) {
	posted := 0
	srv := lapsedHolderFixture(t, &posted, true)
	perspectives := review.DefaultPerspectives
	codes := make([]int, 2*len(perspectives))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, p := range perspectives {
		for j, instance := range []string{"worker-a", "worker-b"} {
			wg.Add(1)
			go func(slot int, instance, perspective string) {
				defer wg.Done()
				body := suppressedHolderVerdict(t, instance, perspective)
				<-start
				codes[slot] = postExternalVerdictAsReviewer(srv, body).Code
			}(2*i+j, instance, string(p))
		}
	}
	close(start)
	wg.Wait()
	admitted := map[int]int{}
	for slot, code := range codes {
		if code == http.StatusOK {
			admitted[slot%2]++
		}
	}
	if len(admitted) != 1 {
		t.Fatalf("both instances had verdicts admitted for one head (per instance: %v, codes %v)", admitted, codes)
	}
	for _, n := range admitted {
		if n != len(perspectives) {
			t.Fatalf("the delivering instance had %d of %d perspectives admitted (codes %v)", n, len(perspectives), codes)
		}
	}
	assertOneVerdictPerPerspective(t)
}

// An instance that was admitted but recorded nothing does not keep the head:
// the claim holder delivers next. And a worker with no claim and no heartbeat
// on the item is still the dead worker of a takeover, refused as before.
func TestInstanceThatRecordedNothingDoesNotKeepTheHead(t *testing.T) {
	posted := 0
	srv := lapsedHolderFixture(t, &posted, true)
	// A's verdict is for a head the PR is not at: admitted to ask, refused
	// by the route, nothing recorded.
	stale := strings.Replace(suppressedHolderVerdict(t, "worker-a", "correctness"), externalVerdictRouteHead, strings.Repeat("9", len(externalVerdictRouteHead)), -1)
	if w := postExternalVerdictAsReviewer(srv, stale); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a verdict for another head = %d %s, want 422", w.Code, w.Body.String())
	}
	// A stops. B, the claim holder, delivers.
	srv.workerPresence().Remove("granted", "reviewer", "worker-a")
	if w := postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, "worker-b", "correctness")); w.Code != http.StatusOK {
		t.Fatalf("claim holder after the other instance recorded nothing = %d %s, want 200", w.Code, w.Body.String())
	}
	// A, now without claim or heartbeat, is the stale holder.
	w := postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, "worker-a", "security"))
	if w.Code != http.StatusConflict || verdictStatus(t, w) != "stale_holder" {
		t.Fatalf("a worker with no claim and no heartbeat = %d %s, want 409 stale_holder", w.Code, w.Body.String())
	}
	// A heartbeat alone does not displace the delivering claim holder.
	heartbeatOn(srv, "worker-a")
	w = postExternalVerdictAsReviewer(srv, suppressedHolderVerdict(t, "worker-a", "security"))
	if w.Code != http.StatusConflict || verdictStatus(t, w) != "stale_holder" {
		t.Fatalf("a second instance against a delivering claim holder = %d %s, want 409 stale_holder", w.Code, w.Body.String())
	}
}

// The head a request names is its own head_sha, else the first report's.
func TestExternalVerdictRequestHead(t *testing.T) {
	for _, tc := range []struct{ name, head, report, want string }{
		{"request", " abc ", `{"head_sha":"def"}`, "abc"},
		{"object", "", `{"head_sha":"def"}`, "def"},
		{"array", "", `[{"perspective":"x"},{"head_sha":"fed"}]`, "fed"},
		{"none", "", `{"perspective":"x"}`, ""},
		{"malformed", "", `{`, ""},
	} {
		if got := externalVerdictRequestHead(externalVerdictHTTPRequest{HeadSHA: tc.head, Report: json.RawMessage(tc.report)}); got != tc.want {
			t.Errorf("%s: head = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The record map stays bounded: old records go first, then arbitrary ones.
func TestVerdictDeliverersPruneBoundsTheMap(t *testing.T) {
	now := time.Now()
	d := &verdictDeliverers{byID: map[string]verdictDeliverer{}}
	for i := 0; i < verdictDeliverersMax; i++ {
		at := now
		if i%2 == 0 {
			at = now.Add(-verdictDelivererMaxAge - time.Minute)
		}
		d.byID[verdictDelivererKey("l", "o/r", i, "h")] = verdictDeliverer{instance: "w", at: at}
	}
	d.pruneLocked(now)
	if got := len(d.byID); got != verdictDeliverersMax/2 {
		t.Fatalf("after pruning old records the map holds %d, want %d", got, verdictDeliverersMax/2)
	}
	for _, rec := range d.byID {
		if now.Sub(rec.at) > verdictDelivererMaxAge {
			t.Fatal("an old record survived the prune")
		}
	}
	for i := 0; i < verdictDeliverersMax; i++ {
		d.byID[verdictDelivererKey("m", "o/r", i, "h")] = verdictDeliverer{instance: "w", at: now}
	}
	d.pruneLocked(now)
	if got := len(d.byID); got >= verdictDeliverersMax {
		t.Fatalf("a full map of fresh records was not cut below the cap: %d", got)
	}
	small := &verdictDeliverers{byID: map[string]verdictDeliverer{"k": {instance: "w", at: now.Add(-2 * verdictDelivererMaxAge)}}}
	small.pruneLocked(now)
	if len(small.byID) != 1 {
		t.Fatal("a map under the cap was pruned")
	}
}
