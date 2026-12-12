package automerge

import (
	"strings"
	"testing"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The Sentinel sweep judges a superseding PR by the adopted PR's author,
// which it reads from this body (hgithub.AdoptedFrom). Every supersede path
// must keep writing a line it can read, or the App's copy of a flagged head
// goes back to a trusted-author notice.
func TestAdoptionPRBodyNamesTheAdoptedAuthorForSentinel(t *testing.T) {
	obs := stageObservation{Number: 930, HeadSHA: "44428f31f051", Author: "kylerankin", BaseRef: "main", Display: "o/r", Body: "Closes #918", Reason: "check-failing:unit"}
	for _, reason := range []string{AdoptReasonGrace, AdoptReasonOffline, AdoptReasonUnregistered, AdoptReasonDCORehome, AdoptReasonSignoffRehome, AdoptReasonInPlaceStalled} {
		for _, fence := range []string{"", contributorLaneReasonWorkflowPath} {
			for _, dco := range []bool{false, true} {
				body := AdoptionPRBody(obs, stagelabels.Record{AdoptReason: reason, AdoptDiffFence: fence}, dco, "")
				n, author, ok := hgithub.AdoptedFrom(body)
				if !ok || n != 930 || author != "kylerankin" {
					t.Fatalf("reason=%s fence=%q dco=%v: AdoptedFrom = (%d, %q, %v), want (930, kylerankin):\n%s", reason, fence, dco, n, author, ok, body)
				}
			}
		}
	}
}

// A supersede copy must carry the `-- hive: agent=` signature line on a line
// of its own, outside any code block, even when the body ends in one
// (hivecommons/hive#23272).
func TestSignAdoptionCopyBodyAddsSignatureLineOutsideCodeBlock(t *testing.T) {
	obs := stageObservation{Number: 7, HeadSHA: "44428f31f051", Author: "mallory", BaseRef: "main", Display: "o/r", Title: "x", Reason: "check-failing:dco"}
	obs.Detail.DCOUnsigned = 2
	body := signAdoptionCopyBody(AdoptionPRBody(obs, stagelabels.Record{Reason: "check-failing:dco"}, true, ""))
	inFence, found := false, false
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.HasPrefix(line, "-- hive:") && strings.Contains(line, "agent=") {
			found = true
		}
	}
	if !found || inFence {
		t.Fatalf("body has no signature line outside a code block:\n%s", body)
	}
	if again := signAdoptionCopyBody(body); again != body {
		t.Fatalf("signing twice changed the body:\n%s", again)
	}
}
