package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/pkg/config"
)

// allowlistServer fakes the App-JWT endpoints the installation allowlist
// uses: GET /app, GET /app/installations, GET and DELETE
// /app/installations/{id}, and POST .../access_tokens.
type allowlistServer struct {
	mu       sync.Mutex
	ownerID  int64
	installs map[int64]int64 // installation ID -> account ID
	deleted  []string
	minted   []string
}

func (f *allowlistServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case path == "/app":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"slug":  "example-app",
				"owner": map[string]any{"login": "example-owner", "id": f.ownerID, "type": "Organization"},
			})
		case path == "/app/installations" && r.Method == http.MethodGet:
			var list []map[string]any
			for id, acct := range f.installs {
				list = append(list, map[string]any{"id": id, "account": map[string]any{"id": acct, "login": "acct"}})
			}
			_ = json.NewEncoder(w).Encode(list)
		case strings.HasSuffix(path, "/access_tokens"):
			f.minted = append(f.minted, path)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_test", "expires_at": "2099-01-01T00:00:00Z"})
		case strings.HasPrefix(path, "/app/installations/") && r.Method == http.MethodDelete:
			f.deleted = append(f.deleted, strings.TrimPrefix(path, "/app/installations/"))
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(path, "/app/installations/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/app/installations/"), 10, 64)
			acct, ok := f.installs[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "account": map[string]any{"id": acct, "login": "acct"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func allowlistTestAuth(t *testing.T, srv *httptest.Server, installationID int64) *AppAuth {
	t.Helper()
	return &AppAuth{appID: 5686, installationID: installationID, key: discoveryTestKey(t), logger: discoveryTestLogger(), apiURL: srv.URL}
}

func setTestAllowlist(t *testing.T, removeOffList bool, protected []int64, ids ...int64) {
	t.Helper()
	var accts []config.AllowedInstallationAccount
	for _, id := range ids {
		accts = append(accts, config.AllowedInstallationAccount{ID: id, Login: "ok"})
	}
	SetInstallationAllowlist(accts, removeOffList, protected...)
	t.Cleanup(resetInstallationAllowlistForTest)
}

func TestMintRefusedForOffListInstallation(t *testing.T) {
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{20: 999}}
	srv := f.start(t)
	setTestAllowlist(t, false, nil, 1)
	auth := allowlistTestAuth(t, srv, 20)

	_, _, err := auth.MintInstallationToken(context.Background(), nil)
	if !errors.Is(err, ErrInstallationNotAllowed) {
		t.Fatalf("MintInstallationToken err = %v, want ErrInstallationNotAllowed", err)
	}
	if _, err := auth.ScopedTokenForRepos(context.Background(), agentmode.TokenTierSharedUIDRead, nil); !errors.Is(err, ErrInstallationNotAllowed) {
		t.Fatalf("ScopedTokenForRepos err = %v, want ErrInstallationNotAllowed", err)
	}
	if len(f.minted) != 0 {
		t.Fatalf("a token was minted for an off-list installation: %v", f.minted)
	}
	snap := InstallationAllowlistState()
	if len(snap.Rejected) != 1 || snap.Rejected[0].InstallationID != 20 || snap.Rejected[0].AccountID != 999 {
		t.Fatalf("rejected history = %+v, want installation 20 / account 999", snap.Rejected)
	}
}

func TestMintRefusedWhenAccountLookupFails(t *testing.T) {
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{}}
	srv := f.start(t)
	setTestAllowlist(t, false, nil, 1)
	auth := allowlistTestAuth(t, srv, 20)
	if _, _, err := auth.MintInstallationToken(context.Background(), nil); !errors.Is(err, ErrInstallationNotAllowed) {
		t.Fatalf("err = %v, want fail-closed ErrInstallationNotAllowed", err)
	}
	if len(f.minted) != 0 {
		t.Fatalf("minted despite an unconfirmed account: %v", f.minted)
	}
}

func TestMintAllowedForListedInstallation(t *testing.T) {
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{10: 1}}
	srv := f.start(t)
	setTestAllowlist(t, false, nil, 1)
	auth := allowlistTestAuth(t, srv, 10)
	tok, _, err := auth.MintInstallationToken(context.Background(), nil)
	if err != nil || tok != "ghs_test" {
		t.Fatalf("mint = %q, %v; want ghs_test", tok, err)
	}
}

func TestMintUnaffectedWithoutAllowlist(t *testing.T) {
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{20: 999}}
	srv := f.start(t)
	t.Cleanup(resetInstallationAllowlistForTest)
	auth := allowlistTestAuth(t, srv, 20)
	if _, _, err := auth.MintInstallationToken(context.Background(), nil); err != nil {
		t.Fatalf("mint without allowlist: %v", err)
	}
}

func TestEnforceInstallationAllowlistRemovesOffListButNotProtected(t *testing.T) {
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{10: 1, 20: 2, 30: 3}}
	srv := f.start(t)
	setTestAllowlist(t, true, []int64{30}, 1)
	auth := allowlistTestAuth(t, srv, 30)

	rejected, err := auth.EnforceInstallationAllowlist(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rejected) != 2 {
		t.Fatalf("rejected = %+v, want installations 20 and 30", rejected)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "20" {
		t.Fatalf("deleted = %v, want only installation 20 (30 is the configured one)", f.deleted)
	}
	for _, r := range rejected {
		if r.InstallationID == 30 && r.Removed {
			t.Fatalf("protected installation reported removed: %+v", r)
		}
		if r.InstallationID == 20 && (!r.Removed || r.Source != "startup") {
			t.Fatalf("installation 20 = %+v, want removed at startup", r)
		}
	}
}

func TestInstallationAllowlistReportOnlyByDefault(t *testing.T) {
	// Without github.remove_off_list_installations the allowlist refuses and
	// reports off-list installations but never calls DELETE, even when the
	// App owner is listed and nothing else would block removal.
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{10: 1, 20: 2}}
	srv := f.start(t)
	setTestAllowlist(t, false, nil, 1)
	auth := allowlistTestAuth(t, srv, 10)

	rejected, err := auth.EnforceInstallationAllowlist(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rejected) != 1 || rejected[0].InstallationID != 20 || rejected[0].Removed {
		t.Fatalf("rejected = %+v, want installation 20 reported, not removed", rejected)
	}
	if !strings.Contains(rejected[0].Detail, "report-only") {
		t.Fatalf("detail = %q, want the report-only reason", rejected[0].Detail)
	}
	if len(f.deleted) != 0 {
		t.Fatalf("report-only allowlist deleted installations: %v", f.deleted)
	}
	if snap := InstallationAllowlistState(); snap.RemoveOffList || len(snap.Rejected) != 1 {
		t.Fatalf("snapshot = %+v, want report-only with installation 20 recorded", snap)
	}
}

func TestRejectInstallationLeavesSharedAppInstallsAlone(t *testing.T) {
	// The App is owned by account 77, which is not on this hive's list: the
	// hive runs on someone else's (shared) App and must not uninstall other
	// tenants.
	f := &allowlistServer{ownerID: 77, installs: map[int64]int64{20: 2}}
	srv := f.start(t)
	setTestAllowlist(t, true, nil, 1)
	auth := allowlistTestAuth(t, srv, 10)
	r := auth.RejectInstallation(context.Background(), 20, 2, "stranger", "webhook")
	if r.Removed || len(f.deleted) != 0 {
		t.Fatalf("removed an installation of a shared App: %+v, deleted=%v", r, f.deleted)
	}
	if !strings.Contains(r.Detail, "not removed") {
		t.Fatalf("detail = %q, want a not-removed reason", r.Detail)
	}
}

func TestRejectInstallationProtectsAdoptedInstallation(t *testing.T) {
	// The hive booted on installation 10 but self-healed onto 20 via
	// AdoptInstallationID. Installation 20 is not in the boot-time protected
	// set, yet it is the one the hive is running on: an allowlist typo must
	// not delete it.
	f := &allowlistServer{ownerID: 1, installs: map[int64]int64{10: 1, 20: 2}}
	srv := f.start(t)
	setTestAllowlist(t, true, []int64{10}, 1)
	auth := allowlistTestAuth(t, srv, 10)
	auth.AdoptInstallationID(20)
	r := auth.RejectInstallation(context.Background(), 20, 2, "typo-org", "webhook")
	if r.Removed || len(f.deleted) != 0 {
		t.Fatalf("removed the installation the hive is using: %+v, deleted=%v", r, f.deleted)
	}
	if !strings.Contains(r.Detail, "own configured installation") {
		t.Fatalf("detail = %q, want the own-installation reason", r.Detail)
	}
}

func TestCheckWebhookInstallation(t *testing.T) {
	t.Cleanup(resetInstallationAllowlistForTest)
	created := `{"action":"created","installation":{"id":20,"account":{"id":2,"login":"stranger"}}}`
	if v := CheckWebhookInstallation("installation", []byte(created)); !v.Allowed {
		t.Fatalf("no allowlist must allow every delivery: %+v", v)
	}

	setTestAllowlist(t, false, nil, 1)
	cases := []struct {
		name, event, body string
		allowed, reject   bool
	}{
		{"off-list install created", "installation", created, false, true},
		{"off-list install deleted", "installation", `{"action":"deleted","installation":{"id":21,"account":{"id":2}}}`, false, false},
		{"repos added on off-list install", "installation_repositories", `{"action":"added","installation":{"id":22,"account":{"id":2}}}`, false, true},
		{"listed install", "installation", `{"action":"created","installation":{"id":10,"account":{"id":1}}}`, true, false},
		{"off-list repo event", "pull_request", `{"installation":{"id":23},"repository":{"owner":{"id":2,"login":"stranger"}}}`, false, false},
		{"listed repo event", "pull_request", `{"installation":{"id":10},"repository":{"owner":{"id":1}}}`, true, false},
		{"off-list org event", "projects_v2_item", `{"installation":{"id":24},"organization":{"id":2}}`, false, false},
		{"installation without account", "issues", `{"installation":{"id":99}}`, false, false},
		{"cached account", "issues", `{"installation":{"id":20}}`, false, false},
		{"ping", "ping", `{"zen":"hi","hook_id":1}`, true, false},
		{"undecodable", "issues", `not json`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := CheckWebhookInstallation(tc.event, []byte(tc.body))
			if v.Allowed != tc.allowed || v.RejectInstall != tc.reject {
				t.Fatalf("verdict = %+v, want allowed=%v reject=%v", v, tc.allowed, tc.reject)
			}
		})
	}
}

func TestInstallationAllowlistHistoryBounded(t *testing.T) {
	t.Cleanup(resetInstallationAllowlistForTest)
	for i := 0; i < rejectedInstallationHistoryMax+10; i++ {
		installAllowlist.record(RejectedInstallation{InstallationID: int64(i + 1), AccountID: 2})
	}
	// A repeat replaces the earlier entry rather than adding one.
	installAllowlist.record(RejectedInstallation{InstallationID: int64(rejectedInstallationHistoryMax + 10), AccountID: 2, Removed: true})
	snap := InstallationAllowlistState()
	if len(snap.Rejected) != rejectedInstallationHistoryMax {
		t.Fatalf("history len = %d, want %d", len(snap.Rejected), rejectedInstallationHistoryMax)
	}
	if snap.Rejected[0].InstallationID != int64(rejectedInstallationHistoryMax+10) || !snap.Rejected[0].Removed {
		t.Fatalf("newest entry = %+v", snap.Rejected[0])
	}
}
