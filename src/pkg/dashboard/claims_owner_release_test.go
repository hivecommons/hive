package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// hivecommons/hive#24823: an owner releases another person's claim from the
// dashboard (and the admin MCP, which sends the same request); anyone else's
// forced release is refused outright, and every release is audited with the
// caller, the previous holder and the reason.
func TestClaims_OwnerForceReleaseOfContributorClaim(t *testing.T) {
	_, s, l := claimsHub(t)
	do := func(body string, hdr map[string]string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, "/api/claims/o/r/24407", strings.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if res, err := l.Claim(claims.Request{Repo: "o/r", Issue: 24407, Holder: "kellyaa", HolderID: "c-ee340f0fe05a", Kind: claims.KindContributor}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("contributor claim = %+v, %v", res, err)
	}
	before := time.Now().Add(-time.Second)

	// A signed-in non-owner asking for force is refused, and the claim stays.
	code, out := do(`{"force":true,"reason":"looks stale"}`, map[string]string{"X-Hive-User": "mallory"})
	if code != http.StatusForbidden || out["released"] != false {
		t.Fatalf("non-owner forced release: code=%d out=%v; want 403", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "hive owner") {
		t.Fatalf("non-owner refusal = %q, want it to say only an owner can", msg)
	}
	// An unverified owner role header is not an owner either.
	if code, _ := do(`{"force":true}`, map[string]string{"X-Hive-User": "mallory", "X-Hive-Role": "owner"}); code != http.StatusForbidden {
		t.Fatalf("unverified owner role forced release code=%d, want 403", code)
	}
	if _, held := l.Lookup("o/r", 24407); !held {
		t.Fatal("a refused release dropped the claim")
	}
	if got := s.audit.RecentWithPrefixSince(before, "claim_release"); len(got) != 0 {
		t.Fatalf("refused releases were audited: %+v", got)
	}

	// The owner's release goes through with the reason as an owner override.
	owner := map[string]string{"X-Hive-User": "andy", "X-Hive-Role": "owner", ownerRoleVerifiedHeader: "true"}
	code, out = do(`{"force":true,"reason":"work merged in #24520"}`, owner)
	if code != http.StatusOK || out["released"] != true || out["owner_override"] != true {
		t.Fatalf("owner release: code=%d out=%v", code, out)
	}
	if _, held := l.Lookup("o/r", 24407); held {
		t.Fatal("claim survived the owner's release")
	}
	audits := s.audit.RecentWithPrefixSince(before, "claim_release")
	if len(audits) != 1 {
		t.Fatalf("claim_release audit rows = %+v, want 1", audits)
	}
	a := audits[0]
	if a.User != "andy" || !strings.Contains(a.Detail, "o/r#24407") || !strings.Contains(a.Detail, "kellyaa (contributor)") || !strings.Contains(a.Detail, "work merged in #24520 (owner override)") {
		t.Fatalf("audit row = %+v, want caller, previous holder and reason", a)
	}
}

// An owner's `/unclaim` comment releases the claim in cmd/hive's admission
// check; the dashboard's release hook audits it with the owner as the actor.
func TestClaims_OwnerUnclaimCommentReleaseIsAudited(t *testing.T) {
	_, s, l := claimsHub(t)
	before := time.Now().Add(-time.Second)
	if res, err := l.Claim(claims.Request{Repo: "o/r", Issue: 9, Holder: "kellyaa", HolderID: "c-1", Kind: claims.KindContributor}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("contributor claim = %+v, %v", res, err)
	}
	c, _ := l.Lookup("o/r", 9)
	if !l.ForceReleaseClaim(c, "andy", claims.OwnerUnclaimReason("andy")) {
		t.Fatal("ForceReleaseClaim did not release the claim")
	}
	audits := s.audit.RecentWithPrefixSince(before, "claim_release")
	if len(audits) != 1 || audits[0].User != "andy" || !strings.Contains(audits[0].Detail, "kellyaa (contributor)") || !strings.Contains(audits[0].Detail, "/unclaim comment by andy") {
		t.Fatalf("owner /unclaim audit rows = %+v", audits)
	}
	// A holder's own release is not an owner /unclaim and is not audited here.
	if _, err := l.Claim(claims.Request{Repo: "o/r", Issue: 10, Holder: "kellyaa", HolderID: "c-1", Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := l.Release("o/r", 10, "kellyaa", claims.KindContributor, claims.OwnerUnclaimReason("andy")); !ok || err != nil {
		t.Fatalf("holder release ok=%v err=%v", ok, err)
	}
	if got := s.audit.RecentWithPrefixSince(before, "claim_release"); len(got) != 1 {
		t.Fatalf("a holder's release whose reason names an owner was audited as that owner: %+v", got)
	}
}

// A holder releasing their own claim through the API cannot attribute the
// release to an owner by writing an owner /unclaim reason: the one audit row
// names the caller, and the server strips the owner-override marker.
func TestClaims_SpoofedOwnerUnclaimReasonIsNotAttributed(t *testing.T) {
	_, s, l := claimsHub(t)
	before := time.Now().Add(-time.Second)
	if res, err := l.Claim(claims.Request{Repo: "o/r", Issue: 11, Holder: "mallory", Kind: claims.KindHuman}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("human claim = %+v, %v", res, err)
	}
	body, _ := json.Marshal(map[string]any{"reason": claims.OwnerUnclaimReason("andy")})
	req := httptest.NewRequest(http.MethodDelete, "/api/claims/o/r/11", strings.NewReader(string(body)))
	req.Header.Set("X-Hive-User", "mallory")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("holder release code=%d body=%s", w.Code, w.Body.String())
	}
	if _, held := l.Lookup("o/r", 11); held {
		t.Fatal("holder's release did not drop the claim")
	}
	audits := s.audit.RecentWithPrefixSince(before, "claim_release")
	if len(audits) != 1 || audits[0].User != "mallory" {
		t.Fatalf("audit rows = %+v, want one row naming the caller", audits)
	}
	if strings.Contains(audits[0].Detail, "owner override") {
		t.Fatalf("caller-supplied owner-override marker survived: %q", audits[0].Detail)
	}
}
