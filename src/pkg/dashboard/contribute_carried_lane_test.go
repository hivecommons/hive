package dashboard

import (
	"net/http"
	"strings"
	"testing"
)

// hivecommons/hive#28122: a scanner was given a pull request an open stack pull
// request carries. The issue lane neither offers it nor grants a claim on it
// while the carry holds at its current head.
func TestIssueLaneWithholdsStackCarriedPR(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	const stack, carried = hiveReworkRedCheck, hiveReworkConflict
	carriedHead := hiveReworkHead(carried)
	hub.fixCarriedHook = func(_ string, number int, head string) (int, bool) {
		return stack, number == carried && head == carriedHead
	}

	items, withheld, _ := hiveReworkLane(t, s)
	if it, offered := items[carried]; offered {
		t.Fatalf("carried PR offered: %+v", it)
	}
	if w := withheld[carried]; w.Reason != withheldReasonInFlight || !strings.Contains(w.Detail, "stack pull request #26002") {
		t.Fatalf("carried PR withheld row = %+v, want in_flight naming the stack", w)
	}
	if _, offered := items[stack]; !offered {
		t.Fatalf("the stack PR itself is not offered: %+v", withheld[stack])
	}
	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, carried)
	reason, _ := body["reason"].(string)
	if body["status"] != "not_in_lane" || body["withheld_reason"] != withheldReasonInFlight || !strings.Contains(reason, "stack pull request #26002") {
		t.Fatalf("claim on a carried PR = %d %v, want not_in_lane naming the stack", code, body)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", oneFixerRepo, carried); held {
		t.Fatal("a refused claim was written to the ledger")
	}

	// The PR's head moved past the one the stack carries, or the stack ended.
	carriedHead = "older-head"
	items, withheld, _ = hiveReworkLane(t, s)
	if _, offered := items[carried]; !offered {
		t.Fatalf("PR no longer carried is not offered: %+v", withheld[carried])
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, carried); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim on a PR no longer carried = %d %v, want claimed", code, body)
	}
}
