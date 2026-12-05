package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A ruleset-only repository must not pay a billed 404 on every pass
// (hivecommons/hive#21580).
func TestBranchNotProtectedIsCachedUntilProtectionRuleWebhook(t *testing.T) {
	var protectionCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/protection/required_status_checks") {
			protectionCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Branch not protected"}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()

	ctx := context.Background()
	c := NewClientForTest(srv.URL, "o", []string{"o/r"}, nil)
	lookup := func() {
		t.Helper()
		set, known, _, _, source, _ := RequiredStatusCheckPolicy(ctx, c.client, "o", "r", "main", nil, false)
		if !known || len(set) != 0 || source != "protection-unprotected" {
			t.Fatalf("got set=%v known=%v source=%q, want a known empty unprotected set", set, known, source)
		}
	}

	lookup()
	lookup()
	if read := classicRequiresConversationResolution(ctx, c.client, "o", "r", "main"); !read.known || read.required {
		t.Fatalf("conversation rule = %+v, want known and not required", read)
	}
	if got := protectionCalls.Load(); got != 1 {
		t.Fatalf("protection calls = %d, want 1", got)
	}

	if _, err := c.HandleWebhookEvent("branch_protection_rule", []byte(`{"action":"created","repository":{"full_name":"o/r"}}`)); err != nil {
		t.Fatal(err)
	}
	lookup()
	if got := protectionCalls.Load(); got != 2 {
		t.Fatalf("protection calls after webhook = %d, want 2", got)
	}
}
