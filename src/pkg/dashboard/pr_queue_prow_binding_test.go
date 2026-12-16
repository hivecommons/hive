package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#24356: the operator approved and merged, the dashboard said
// the PR was queued, and Prow never had it: the `prow/lgtm` commit status write
// had failed and Tide kept answering "Not mergeable. Needs approved label."
// The label and the review stand in that case, so the status stays "queued",
// but the response has to carry the gap instead of dropping it.
func TestQueueResponseCarriesProwBindingFailure(t *testing.T) {
	const head = "8a03bf2ac0c53b9346e4d69ed10d2f1dfc517c43"
	const refused = "Prow status reporting: the GitHub App lacks the statuses: write permission"

	bound := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: head, ReviewSubmitted: true}, "lgtm")
	if bound["status"] != "queued" {
		t.Fatalf("a bound queue action reports %v", bound["status"])
	}
	if bound["head"] != head || bound["review_submitted"] != true || bound["label"] != "lgtm" {
		t.Fatalf("a bound queue action lost its facts: %v", bound)
	}
	if _, ok := bound["warning"]; ok {
		t.Fatalf("a bound queue action warns: %v", bound)
	}
	if _, ok := bound["prow_reporting_error"]; ok {
		t.Fatalf("a bound queue action carries a Prow error: %v", bound)
	}

	unbound := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: head, ReportingError: refused}, "lgtm")
	if unbound["status"] != "queued" {
		t.Fatalf("an unbound Prow status is not a lost approval, status = %v", unbound["status"])
	}
	if unbound["prow_reporting_error"] != refused {
		t.Fatalf("the Prow reporting error is dropped: %v", unbound)
	}
	warning, _ := unbound["warning"].(string)
	if !strings.Contains(warning, refused) {
		t.Fatalf("the warning does not name the failure: %q", warning)
	}
	if !strings.Contains(warning, "OWNERS") {
		t.Fatalf("the warning does not name the step a person still owes: %q", warning)
	}
}
