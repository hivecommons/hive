package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#24823: repository.item_claim_release releases another
// person's claim through write_preview / write_confirm. The preview names the
// current holder, the release is audited with the reason, and a non-owner is
// refused by the endpoint with the claim left in place.
func TestAdminMCPClaimReleasePreviewNamesHolderAndReleases(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	s, deps := apiServer(t)
	s.authToken = "secret"
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	deps.IssueClaims = l
	s.deps.IssueClaims = l
	if res, err := l.Claim(claims.Request{Repo: "o/r", Issue: 24407, Holder: "kellyaa", HolderID: "c-ee340f0fe05a", Kind: claims.KindContributor}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("contributor claim = %+v, %v", res, err)
	}
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"repository.item_claim_release","args":{"owner":"o","repo":"r","number":24407,"reason":"work merged in #24520"}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}

	// A read-write member: whatever the preview says, nothing is released.
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "mallory", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	if text := member(preview); strings.Contains(text, "confirmation_id") {
		if got := member(confirm(confirmationID(t, text))); strings.Contains(got, `"write_result"`) {
			t.Fatalf("non-owner write_confirm released the claim: %s", got)
		}
	}
	if _, held := l.Lookup("o/r", 24407); !held {
		t.Fatal("a non-owner's MCP release dropped the claim")
	}

	before := time.Now().Add(-time.Second)
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	text := owner(preview)
	for _, want := range []string{"kellyaa", "contributor", "expires_at", "o/r#24407"} {
		if !strings.Contains(text, want) {
			t.Fatalf("owner preview does not name %q: %s", want, text)
		}
	}
	if got := owner(confirm(confirmationID(t, text))); !strings.Contains(got, `"write_result"`) || !strings.Contains(got, `"released":true`) {
		t.Fatalf("owner write_confirm = %s, want the claim released", got)
	}
	if _, held := l.Lookup("o/r", 24407); held {
		t.Fatal("claim survived the owner's MCP release")
	}
	audits := s.audit.RecentWithPrefixSince(before, "claim_release")
	if len(audits) != 1 || !strings.Contains(audits[0].Detail, "kellyaa (contributor)") || !strings.Contains(audits[0].Detail, "work merged in #24520") {
		t.Fatalf("claim_release audit rows = %+v", audits)
	}

	// Nothing left to release: the preview says so instead of offering a confirm.
	if text := owner(preview); strings.Contains(text, "confirmation_id") || !strings.Contains(text, "nothing to release") {
		t.Fatalf("preview with no claim = %s, want a refusal", text)
	}
}
