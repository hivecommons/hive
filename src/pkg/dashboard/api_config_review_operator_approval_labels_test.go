package dashboard

import (
	"net/http"
	"strings"
	"testing"
)

// review.operator_approval_labels.label_write (hivecommons/hive#27979) is
// off by default, owner only, set by PUT /api/config/review sub-object
// operator_approval_labels, left alone when the key is absent, and read
// back by GET. It is the owner's confirmation that the hive may write
// Prow's approval labels itself; the ruled option B default keeps the
// checks and the plain refusal only.
func TestReviewConfigPut_OperatorApprovalLabelsLabelWrite(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Review.OperatorApprovalLabels.LabelWrite {
		t.Fatal("review.operator_approval_labels.label_write must default off")
	}

	if rec := doPutNoRole(s, "/api/config/review", `{"operator_approval_labels":{"label_write":true}}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT operator_approval_labels: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Review.OperatorApprovalLabels.LabelWrite {
		t.Fatal("refused write still turned label_write on")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"operator_approval_labels": map[string]any{"label_write": true}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT label_write=true: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.OperatorApprovalLabels.LabelWrite {
		t.Fatal("label_write=true not applied")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"operator_approval_labels": map[string]any{}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT without the key: expected 200, got %d", rec.Code)
	}
	if !s.deps.Config.Review.OperatorApprovalLabels.LabelWrite {
		t.Fatal("an absent label_write key changed the stored value")
	}

	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"operator_approval_labels":{"label_write":true}`) {
		t.Fatalf("GET review must expose the setting: %d %s", rec.Code, rec.Body.String())
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"operator_approval_labels": map[string]any{"label_write": false}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT label_write=false: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.Review.OperatorApprovalLabels.LabelWrite {
		t.Fatal("label_write=false not applied")
	}
}
