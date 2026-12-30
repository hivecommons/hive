package github

import (
	"strings"
	"sync"
	"time"
)

// ciRerunRefusedFor is how long a refused re-run stands for its head. The
// stage pass asks again well inside it for as long as the head needs the
// re-run, and a new head or a green one ends it at once.
const ciRerunRefusedFor = 6 * time.Hour

// CIRerunNoWay is why a re-run GitHub refuses the hive's App could not be asked
// of the repository's own workflow either (ci_rerun_request.go).
type CIRerunNoWay string

const (
	// CIRerunNoWayNoWorkflow: the repository has no ci-rerun-request.yml.
	CIRerunNoWayNoWorkflow CIRerunNoWay = "no-workflow"
	// CIRerunNoWayWorkflowDisabled: it has one, and it is disabled.
	CIRerunNoWayWorkflowDisabled CIRerunNoWay = "workflow-disabled"
	// CIRerunNoWayRequestsOff: auto_merge.ci_rerun.request_workflow is false.
	CIRerunNoWayRequestsOff CIRerunNoWay = "requests-off"
	// CIRerunNoWayRequestRefused: the App may not start it (Contents write).
	CIRerunNoWayRequestRefused CIRerunNoWay = "request-refused"
	// CIRerunNoWayUnanswered: it was asked ciRerunRequestMaxAsks times and the
	// run did not start.
	CIRerunNoWayUnanswered CIRerunNoWay = "unanswered"
)

// CIRerunRefusal is a re-run GitHub refused the hive on one head.
type CIRerunRefusal struct {
	// NoWay is why the repository's workflow did not help, "" when not known.
	NoWay CIRerunNoWay
	// RunID is a red run on the head, 0 when not known.
	RunID int64

	head string
	at   time.Time
}

// ciFailedAgain is a head whose re-run failed on the same checks.
type ciFailedAgain struct {
	head   string
	checks []string
	at     time.Time
}

var (
	ciRerunRefusedMu    sync.Mutex
	ciRerunRefusedHeads = map[string]CIRerunRefusal{}
	ciFailedAgainHeads  = map[string]ciFailedAgain{}
)

// NoteCIRerunRefused records that this head needs only a re-run of its checks
// and GitHub refused the hive that re-run: the App has no Actions write.
func NoteCIRerunRefused(repo string, number int, head string, why CIRerunNoWay, runID int64) {
	now := time.Now()
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	for key, r := range ciRerunRefusedHeads {
		if now.Sub(r.at) >= ciRerunRefusedFor {
			delete(ciRerunRefusedHeads, key)
		}
	}
	ciRerunRefusedHeads[noChangeHeadKey(repo, number)] = CIRerunRefusal{NoWay: why, RunID: runID, head: strings.TrimSpace(head), at: now}
}

// ClearCIRerunRefused ends a refusal: the re-run was accepted after all.
func ClearCIRerunRefused(repo string, number int) {
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	delete(ciRerunRefusedHeads, noChangeHeadKey(repo, number))
}

// CIRerunRefusedAt is the refusal that stands for repo#number at head.
func CIRerunRefusedAt(repo string, number int, head string) (CIRerunRefusal, bool) {
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	r, ok := ciRerunRefusedHeads[noChangeHeadKey(repo, number)]
	if !ok || head == "" || !strings.EqualFold(r.head, strings.TrimSpace(head)) || time.Since(r.at) >= ciRerunRefusedFor {
		return CIRerunRefusal{}, false
	}
	return r, true
}

// NoteCIFailedAgain records that the same checks failed again on this head
// after a re-run: the failure is real, so no further re-run is asked of
// anybody and the head is a worker's (hivecommons/hive#28298).
func NoteCIFailedAgain(repo string, number int, head string, checks []string) {
	now := time.Now()
	key := noChangeHeadKey(repo, number)
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	for k, f := range ciFailedAgainHeads {
		if now.Sub(f.at) >= ciRerunRefusedFor {
			delete(ciFailedAgainHeads, k)
		}
	}
	delete(ciRerunRefusedHeads, key)
	ciFailedAgainHeads[key] = ciFailedAgain{head: strings.TrimSpace(head), checks: checks, at: now}
}

// CIFailedAgainAt lists the checks that failed again on repo#number at head,
// nil when none did.
func CIFailedAgainAt(repo string, number int, head string) []string {
	ciRerunRefusedMu.Lock()
	defer ciRerunRefusedMu.Unlock()
	f, ok := ciFailedAgainHeads[noChangeHeadKey(repo, number)]
	if !ok || head == "" || !strings.EqualFold(f.head, strings.TrimSpace(head)) || time.Since(f.at) >= ciRerunRefusedFor {
		return nil
	}
	return f.checks
}
