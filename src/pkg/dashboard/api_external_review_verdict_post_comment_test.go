package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// post_comment:false is the per-perspective delivery option: the route records
// the verdict exactly as before and posts nothing, so the reviewer's "Review
// n/5" chevrons advance for each judgement it finishes.
func TestExternalReviewVerdictPostCommentFalseRecordsWithoutPosting(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)

	var req map[string]any
	if err := json.Unmarshal([]byte(externalVerdictRouteBody(t, "o/r", 56,
		externalVerdictRouteReport("o/r", 56, "correctness"))), &req); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	req["post_comment"] = false
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	w := postExternalVerdictAsReviewer(srv, string(raw))

	if w.Code != http.StatusOK {
		t.Fatalf("suppressed status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != true || resp["recorded"] != true {
		t.Fatalf("suppressed response = %v, want ok and recorded", resp)
	}
	if resp["comment_posted"] != false || resp["comment_deferred"] != true {
		t.Fatalf("suppressed response = %v, want comment_posted=false and comment_deferred=true", resp)
	}
	if posted != 0 {
		t.Fatalf("posted %d reviews, want 0 for a suppressed submission", posted)
	}
}

// The GET on the verdict path is the capability probe the off-pod client sends
// before delivering perspectives one at a time: it names post_comment as
// supported, so a client never discovers an older hive by posting one comment
// per perspective.
func TestExternalReviewVerdictCapabilitiesAdvertisePostComment(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/review-verdict", nil)
	w := httptest.NewRecorder()

	srv.handleContributeReviewVerdictCapabilities(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("capability probe status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != true || resp["post_comment"] != true {
		t.Fatalf("capability response = %v, want ok=true and post_comment=true", resp)
	}
}
