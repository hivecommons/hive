package dashboard

import (
	"net/http"
	"testing"
)

func TestLaneIssueHolderNamesTheLaneWorker(t *testing.T) {
	issue := map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
		"labels": []any{"stage/010-actionable"}}
	s := roleWorkTestServer(t, issue)
	if holder, held := s.LaneIssueHolder("myorg/repo1", 1); held {
		t.Fatalf("unclaimed issue: holder=%q held=true, want nobody", holder)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "farm-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	const want = "lane claim held by alice#farm-1 (scanner lane)"
	holder, held := s.LaneIssueHolder("myorg/repo1", 1)
	if !held || holder != want {
		t.Fatalf("lane-held issue: holder=%q held=%v, want %q", holder, held, want)
	}
	if holder, held := s.LaneIssueHolder("myorg/other", 1); held {
		t.Fatalf("the same number in another repository: holder=%q held=true, want nobody", holder)
	}
}
