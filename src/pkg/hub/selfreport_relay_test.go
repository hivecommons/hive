package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
)

func resetSelfReportRate(t *testing.T) {
	t.Helper()
	clear := func() {
		selfReportRate.mu.Lock()
		selfReportRate.hives = nil
		selfReportRate.mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func selfReportIngest(s *HubServer, body, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, selfReportIngestPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	s.handleSelfReportIngest(rec, req)
	return rec
}

const selfReportValidBody = `{"hive_id":"h1","fingerprint":"abc123","class":"restart_storm","title":"[selfreport] restart_storm: agent restarted N times","body":"<!-- hive-fleet-fingerprint:abc123 -->\nbody","labels":["fleet-report","hive/selfreport"],"version":"v5.1.0"}`

// selfReportGitHubScript answers the GitHub calls the relay makes: the search
// (hit or miss), then either a comment+labels or a create.
func selfReportGitHubScript(searchHit bool) (http.HandlerFunc, *[]string) {
	var mu sync.Mutex
	var paths []string
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/search/issues":
			items := []map[string]any{}
			if searchHit {
				items = append(items, map[string]any{"number": 7, "html_url": "https://github.com/hivecommons/hive/issues/7", "body": "<!-- hive-fleet-fingerprint:abc123 -->\n" + fleetreport.RenderAffectedBlock([]string{"other-hive"}, 1)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/hivecommons/hive/issues/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "html_url": "https://github.com/hivecommons/hive/issues/42"})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
		}
	}, &paths
}

func TestHubSelfReportIngestRejectsBadBearer(t *testing.T) {
	resetSelfReportRate(t)
	handler, _ := selfReportGitHubScript(false)
	gh := interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportValidBody, "nope")
	if rec.Code != http.StatusUnauthorized || gh.count() != 0 {
		t.Fatalf("status=%d github calls=%d", rec.Code, gh.count())
	}
	rec = selfReportIngest(s, selfReportValidBody, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer status=%d", rec.Code)
	}
}

func TestHubSelfReportIngestRejectsUnregisteredHiveAndBadPayload(t *testing.T) {
	resetSelfReportRate(t)
	handler, _ := selfReportGitHubScript(false)
	gh := interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := strings.Replace(selfReportValidBody, `"hive_id":"h1"`, `"hive_id":"ghost"`, 1)
	if rec := selfReportIngest(s, body, s.heartbeatKeyFor("ghost")); rec.Code != http.StatusForbidden {
		t.Fatalf("unregistered hive status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := selfReportIngest(s, `{"hive_id":"h1","fingerprint":"","title":"x","body":"y"}`, s.heartbeatKeyFor("h1")); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty fingerprint status=%d", rec.Code)
	}
	if rec := selfReportIngest(s, strings.Replace(selfReportValidBody, `"version":"v5.1.0"`, `"version":"v5.1.0","repo":"not-a-repo"`, 1), s.heartbeatKeyFor("h1")); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad repo status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gh.count() != 0 {
		t.Fatalf("GitHub was called for rejected requests: %d", gh.count())
	}
}

func TestHubSelfReportIngestCreatesUnderAppIdentity(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportGitHubScript(false)
	gh := interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.Number != 42 || out.Joined {
		t.Fatalf("response = %s (%v)", rec.Body.String(), err)
	}
	if strings.Join(*paths, ",") != "GET /search/issues,GET /search/issues,GET /search/issues,POST /repos/hivecommons/hive/issues" {
		t.Fatalf("github calls = %v", *paths)
	}
	for _, req := range gh.requests {
		if got := req.Header.Get("Authorization"); got != "******" && got != "Bearer hub-app-token" {
			t.Fatalf("Authorization = %q want the minted App token", got)
		}
	}
	var payload struct {
		Labels []string `json:"labels"`
		Body   string   `json:"body"`
	}
	_ = json.Unmarshal(gh.bodies[len(gh.bodies)-1], &payload)
	if !strings.Contains(strings.Join(payload.Labels, ","), selfReportRelayLabel) || !strings.Contains(payload.Body, "hive-fleet-fingerprint:abc123") {
		t.Fatalf("issue payload = %+v", payload)
	}
}

// hivecommons/hive#27467: a hive whose App installation does not cover the
// report repo can open an issue there but not label it, so the park was lost.
// The hub's own repo is written through a hive of that org; any other repo a
// spoke names keeps the reporting hive's own installation.
func TestHubSelfReportUsesReportRepoOrgInstallation(t *testing.T) {
	cases := []struct {
		name, repo string
		unmintable string
		wantToken  string
	}{
		{"default repo uses the org's hive", "", "", "token-home"},
		{"org hive cannot mint, falls back to the reporter", "", "home", "token-h1"},
		{"another repo never borrows the org's token", "acme/widgets", "", "token-h1"},
		{"another repo of the same org never borrows it either", "hivecommons/private", "", "token-h1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetSelfReportRate(t)
			gh := interceptFeedbackGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/search/issues" {
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"number": 42})
			})
			mintHubFeedbackAppToken = func(_ context.Context, _ *HubServer, id string) (string, string) {
				if id == tc.unmintable {
					return "", ""
				}
				return "token-" + id, "hub-bot"
			}
			s := npsTestHub("h1")
			s.registry.Hives[0].Org = "acme"
			s.registry.Hives = append(s.registry.Hives, RegistryEntry{ID: "home", Org: "hivecommons", GitHubAppID: 1, GitHubInstallationID: 2})
			body := selfReportValidBody
			if tc.repo != "" {
				body = strings.Replace(body, `"version":"v5.1.0"`, `"version":"v5.1.0","repo":"`+tc.repo+`"`, 1)
			}
			if rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1")); rec.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			for _, req := range gh.requests {
				if got := req.Header.Get("Authorization"); got != "Bearer "+tc.wantToken {
					t.Fatalf("%s %s Authorization = %q, want %q", req.Method, req.URL.Path, got, "Bearer "+tc.wantToken)
				}
			}
		})
	}
}

func TestHubSelfReportObservationCreatesThenJoins(t *testing.T) {
	resetSelfReportRate(t)
	oldSaaSHivesDir := saasHivesDir
	saasHivesDir = t.TempDir()
	t.Cleanup(func() { saasHivesDir = oldSaaSHivesDir })
	decisionLabel := "owner-call"
	if err := saveSaaSHive(&SaaSHive{
		ID: "h1",
		IssueFilter: &config.IssueFilterConfig{
			HardSuppressLabels: config.HardSuppressLabelsConfig{NeedsDecision: []string{decisionLabel}},
		},
	}); err != nil {
		t.Fatalf("save hive config: %v", err)
	}

	var mu sync.Mutex
	searches := 0
	creates := 0
	comments := 0
	var createdBody struct {
		Labels []string `json:"labels"`
		Body   string   `json:"body"`
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/issues":
			mu.Lock()
			searches++
			hit := searches > 1
			mu.Unlock()
			items := []map[string]any{}
			if hit {
				items = append(items, map[string]any{
					"number":   42,
					"html_url": "https://github.com/hivecommons/hive/issues/42",
					"body":     "<!-- hive-fleet-fingerprint:h1:queue-growth -->",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues":
			mu.Lock()
			creates++
			mu.Unlock()
			if err := json.NewDecoder(r.Body).Decode(&createdBody); err != nil {
				t.Fatalf("decode create payload: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "html_url": "https://github.com/hivecommons/hive/issues/42"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			mu.Lock()
			comments++
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := `{"hive_id":"h1","fingerprint":"h1:queue-growth","class":"observation","title":"Queue depth is growing","body":"<!-- hive-fleet-fingerprint:h1:queue-growth -->\nproject organization: acme\nseries: [15,18,30]","labels":["fleet-report"],"version":"v5.1.0","repo":"acme/widgets","observation":{"kind":"queue-growth","series":[15,18,30]}}`

	first := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if first.Code != http.StatusCreated {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	var firstOut selfReportRelayResponse
	if err := json.Unmarshal(first.Body.Bytes(), &firstOut); err != nil || !firstOut.OK || firstOut.Joined {
		t.Fatalf("first response=%s (%v)", first.Body.String(), err)
	}

	second := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if second.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", second.Code, second.Body.String())
	}
	var secondOut selfReportRelayResponse
	if err := json.Unmarshal(second.Body.Bytes(), &secondOut); err != nil || !secondOut.OK || !secondOut.Joined {
		t.Fatalf("second response=%s (%v)", second.Body.String(), err)
	}
	if creates != 1 || comments != 1 {
		t.Fatalf("creates=%d comments=%d, want one create and one join comment", creates, comments)
	}
	if strings.Contains(createdBody.Body, "acme/widgets") || strings.Contains(createdBody.Body, "foo.go") {
		t.Fatalf("observation body leaked project repo identity: %q", createdBody.Body)
	}
	labels := strings.Join(createdBody.Labels, ",")
	for _, want := range []string{selfReportObservationLabel, selfReportRelayLabel, decisionLabel} {
		if !strings.Contains(labels, want) {
			t.Fatalf("create labels=%v missing %q", createdBody.Labels, want)
		}
	}
}

func TestHubSelfReportIngestJoinsExistingFingerprint(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportGitHubScript(true)
	gh := interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.OK || !out.Joined || out.Number != 7 {
		t.Fatalf("response = %s", rec.Body.String())
	}
	joined := strings.Join(*paths, ",")
	if !strings.Contains(joined, "POST /repos/hivecommons/hive/issues/7/comments") || !strings.Contains(joined, "POST /repos/hivecommons/hive/issues/7/labels") || strings.Contains(joined, "POST /repos/hivecommons/hive/issues,") || strings.HasSuffix(joined, "POST /repos/hivecommons/hive/issues") {
		t.Fatalf("github calls = %v", *paths)
	}
	var comment map[string]string
	_ = json.Unmarshal(gh.bodies[2], &comment)
	if !strings.Contains(comment["body"], fleetreport.SeenLogMarker) || !strings.Contains(comment["body"], "hive:selfreport-seen hive=h1 fp=abc123") || !strings.Contains(comment["body"], "Also seen on **h1**") {
		t.Fatalf("comment = %q", comment["body"])
	}
	var labels map[string][]string
	_ = json.Unmarshal(gh.bodies[3], &labels)
	if strings.Join(labels["labels"], ",") != "hive/selfreport" {
		t.Fatalf("labels = %v", labels)
	}
	// The affected block is edited in place: the joining hive gets its own
	// line (owners unknown here: the payload carried none and no SaaS record
	// exists) and seen_count is bumped.
	if !strings.Contains(joined, "PATCH /repos/hivecommons/hive/issues/7") {
		t.Fatalf("github calls = %v", *paths)
	}
	var patch map[string]string
	_ = json.Unmarshal(gh.bodies[4], &patch)
	if !strings.Contains(patch["body"], "**Affected hives (2):**\n- h1 — owner(s): unknown — seen 1, last ") || !strings.Contains(patch["body"], "\n- other-hive — owner(s): unknown — seen 1\n") || !strings.Contains(patch["body"], "seen_count: 2") {
		t.Fatalf("patched body = %q", patch["body"])
	}
}

// TestHubSelfReportIngestJoinNamesOwners: the spoke's owners field lands on
// the hive's affected line, and a spoke that predates the field is named
// from the hub's own SaaS owner record.
// A later relayed sighting edits the hub's one seen-log comment instead of
// posting a new comment per join (#18608). A seen log written by another
// account is left alone and the hub posts its own.
func TestHubSelfReportIngestJoinEditsSeenLogInPlace(t *testing.T) {
	for _, tc := range []struct {
		name, author string
		wantEdit     bool
	}{
		{"own seen log is edited", "hub-bot", true},
		{"another account's seen log is not", "someone-else", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetSelfReportRate(t)
			previous := fleetreport.SeenLog("", "<!-- hive:selfreport-seen hive=other-hive fp=abc123 --> Also seen on **other-hive** (v5.0.0) at 2026-11-01T00:00:00Z — relayed via hub.")
			var mu sync.Mutex
			var paths []string
			var edited, posted string
			handler := func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.Method+" "+r.URL.Path)
				mu.Unlock()
				switch {
				case r.URL.Path == "/search/issues":
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"number": 7, "html_url": "https://github.com/hivecommons/hive/issues/7", "body": "<!-- hive-fleet-fingerprint:abc123 -->"}}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/hivecommons/hive/issues/7/comments":
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"id": 11, "body": "unrelated", "user": map[string]any{"login": "hub-bot"}},
						{"id": 12, "body": previous, "user": map[string]any{"login": tc.author}},
					})
				case r.Method == http.MethodPatch && r.URL.Path == "/repos/hivecommons/hive/issues/comments/12":
					var p map[string]string
					_ = json.NewDecoder(r.Body).Decode(&p)
					edited = p["body"]
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 12})
				case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues/7/comments":
					var p map[string]string
					_ = json.NewDecoder(r.Body).Decode(&p)
					posted = p["body"]
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 13})
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
					_ = json.NewEncoder(w).Encode([]any{})
				default:
					http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
				}
			}
			interceptFeedbackGitHub(t, handler)
			s := npsTestHub("h1")
			rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1"))
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if tc.wantEdit {
				if posted != "" || edited == "" {
					t.Fatalf("posted=%q edited=%q, want an edit only (calls %v)", posted, edited, paths)
				}
				if !strings.Contains(edited, "Also seen on **h1**") || !strings.Contains(edited, "Also seen on **other-hive**") || strings.Index(edited, "hive=h1 ") > strings.Index(edited, "hive=other-hive ") {
					t.Fatalf("edited seen log = %q, want h1 first and other-hive kept", edited)
				}
				return
			}
			if edited != "" || !strings.Contains(posted, fleetreport.SeenLogMarker) || !strings.Contains(posted, "Also seen on **h1**") {
				t.Fatalf("posted=%q edited=%q, want a new seen log (calls %v)", posted, edited, paths)
			}
		})
	}
}

func TestHubSelfReportIngestJoinNamesOwners(t *testing.T) {
	resetSelfReportRate(t)
	oldHives := saasHivesDir
	saasHivesDir = t.TempDir()
	t.Cleanup(func() { saasHivesDir = oldHives })
	if err := os.MkdirAll(filepath.Join(saasHivesDir, "h1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saasHivesDir, "h1", "meta.json"), []byte(`{"id":"h1","owner":"Dana"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, extra, want string
	}{
		{"spoke owners", `"instance_id":"b04ca59b7312017e","owners":["@Alice","github:bob","ibmid:123"],`, "- h1 (instance b04ca59b7312017e) — owner(s): @alice, @bob — seen 1, last "},
		{"hub fallback", ``, "- h1 — owner(s): @dana — seen 1, last "},
		{"anonymous opt-out", `"owners_hidden":true,`, "- h1 — owner(s): (anonymous) — seen 1, last "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _ := selfReportGitHubScript(true)
			gh := interceptFeedbackGitHub(t, handler)
			s := npsTestHub("h1")
			body := strings.Replace(selfReportValidBody, `"hive_id":"h1",`, `"hive_id":"h1",`+tc.extra, 1)
			rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var patch map[string]string
			_ = json.Unmarshal(gh.bodies[4], &patch)
			if !strings.Contains(patch["body"], tc.want) {
				t.Fatalf("patched body = %q, want line %q", patch["body"], tc.want)
			}
			if strings.Contains(patch["body"], "ibmid") || (tc.name == "anonymous opt-out" && strings.Contains(patch["body"], "dana")) {
				t.Fatalf("patched body leaked an identity: %q", patch["body"])
			}
		})
	}
}

// TestHubSelfReportIngestCreateFillsOwnersForLegacySpoke: a spoke whose body
// still carries the inline hive list gets its line filled from the hub's
// owner record before the issue is created.
func TestHubSelfReportIngestCreateFillsOwnersForLegacySpoke(t *testing.T) {
	resetSelfReportRate(t)
	oldHives := saasHivesDir
	saasHivesDir = t.TempDir()
	t.Cleanup(func() { saasHivesDir = oldHives })
	if err := os.MkdirAll(filepath.Join(saasHivesDir, "h1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saasHivesDir, "h1", "meta.json"), []byte(`{"id":"h1","owner":"dana"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	handler, paths := selfReportGitHubScript(false)
	gh := interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	legacyBlock := strings.ReplaceAll(fleetreport.AffectedBlockStart+"\n**Affected hives (1):** h1\nseen_count: 1\n"+fleetreport.AffectedBlockEnd, "\n", `\n`)
	body := strings.Replace(selfReportValidBody, `\nbody"`, `\nbody\n\n`+legacyBlock+`"`, 1)
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Join(*paths, ",") != "GET /search/issues,GET /search/issues,GET /search/issues,POST /repos/hivecommons/hive/issues" {
		t.Fatalf("github calls = %v", *paths)
	}
	var payload struct {
		Body string `json:"body"`
	}
	_ = json.Unmarshal(gh.bodies[len(gh.bodies)-1], &payload)
	if !strings.Contains(payload.Body, "**Affected hives (1):**\n- h1 — owner(s): @dana — seen 1, last ") || !strings.Contains(payload.Body, "seen_count: 1") {
		t.Fatalf("created body = %q", payload.Body)
	}
}

func TestHubSelfReportRecoverUnknownFingerprintIsNoop(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportGitHubScript(false)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := `{"action":"recover","hive_id":"h1","fingerprint":"h1:queue-growth","class":"observation","body":"<!-- hive-fleet-fingerprint:h1:queue-growth -->\nrecovered"}`
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OK || out.Reason != "unknown_fingerprint" {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	if strings.Join(*paths, ",") != "GET /search/issues" {
		t.Fatalf("github calls = %v", *paths)
	}
}

func TestHubSelfReportRecoverCommentsAndClosesOpenObservation(t *testing.T) {
	resetSelfReportRate(t)
	var paths []string
	var commentBody string
	var closePayload map[string]string
	handler := func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/search/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
				"number": 7, "html_url": "https://github.com/hivecommons/hive/issues/7",
				"body":   "<!-- hive-fleet-fingerprint:h1:queue-growth -->\n| hive id | h1 |",
				"labels": []map[string]any{{"name": "hive/selfreport"}, {"name": "hive-observation"}},
			}}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode recovery comment: %v", err)
			}
			commentBody = payload["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/hivecommons/hive/issues/7":
			if err := json.NewDecoder(r.Body).Decode(&closePayload); err != nil {
				t.Fatalf("decode close payload: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "closed"})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := `{"action":"recover","hive_id":"h1","fingerprint":"h1:queue-growth","class":"observation","repo":"acme/widgets","body":"<!-- hive-fleet-fingerprint:h1:queue-growth -->\n\n| before | 15 |\n| after | 30 |"}`
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.Number != 7 {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	if !strings.Contains(commentBody, "before") || !strings.Contains(commentBody, "after") {
		t.Fatalf("recovery comment = %q", commentBody)
	}
	if closePayload["state"] != "closed" || closePayload["state_reason"] != "completed" {
		t.Fatalf("close payload = %#v", closePayload)
	}
	if strings.Join(paths, ",") != "GET /search/issues,POST /repos/hivecommons/hive/issues/7/comments,PATCH /repos/hivecommons/hive/issues/7" {
		t.Fatalf("github calls = %v", paths)
	}
}

func TestHubSelfReportRecoverRequiresMatchedIssueHive(t *testing.T) {
	for _, tt := range []struct {
		name        string
		fingerprint string
		evidence    string
		wantOK      bool
	}{
		{"other hive", "h2:queue-growth", "| hive id | h2 |", false},
		{"request prefix cannot override owner", "h1:queue-growth", "| hive id | h2 |", false},
		{"missing owner", "h1:queue-growth", "", false},
		{"empty owner", "h1:queue-growth", "| hive id | |", false},
		{"partial owner match", "h1:queue-growth", "| hive id | h10 |", false},
		{"conflicting owners", "h1:queue-growth", "| hive id | h1 |\n| hive id | h2 |", false},
		{"duplicate owners", "h1:queue-growth", "| hive id | h1 |\n| hive id | h1 |", false},
		{"malformed owner", "h1:queue-growth", "| hive id | h1 | extra |", false},
		{"custom fingerprint", "detector-custom-key", "| hive id | h1 |", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetSelfReportRate(t)
			var paths []string
			interceptFeedbackGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.Path)
				if r.URL.Path == "/search/issues" {
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
						"number": 7,
						"body":   "<!-- hive-fleet-fingerprint:" + tt.fingerprint + " -->\n" + tt.evidence,
						"labels": []map[string]any{{"name": "hive-observation"}},
					}}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "id": 1})
			})
			s := npsTestHub("h1")
			// Even a caller-supplied body claiming h1 must not override the
			// ownership evidence on the matched GitHub issue.
			body, err := json.Marshal(map[string]string{
				"action": "recover", "hive_id": "h1", "class": "observation",
				"fingerprint": tt.fingerprint, "body": "recovered\n| hive id | h1 |",
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := selfReportIngest(s, string(body), s.heartbeatKeyFor("h1"))
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var out selfReportRelayResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OK != tt.wantOK {
				t.Fatalf("response=%s err=%v", rec.Body.String(), err)
			}
			wantPaths := "GET /search/issues"
			if tt.wantOK {
				wantPaths += ",POST /repos/hivecommons/hive/issues/7/comments,PATCH /repos/hivecommons/hive/issues/7"
			} else if out.Reason != "hive_mismatch" || out.Number != 0 {
				t.Fatalf("response=%s", rec.Body.String())
			}
			if strings.Join(paths, ",") != wantPaths {
				t.Fatalf("github calls = %v, want %s", paths, wantPaths)
			}
		})
	}
}

// TestHubSelfReportRecoverIgnoresNonObservationIssue: every hive-filed fleet
// issue carries the fingerprint marker, and fingerprints are deterministic and
// fleet-wide, so a spoke's recover must not comment on or close a matched
// issue unless the hub filed it as an observation (hive-observation label).
func TestHubSelfReportRecoverIgnoresNonObservationIssue(t *testing.T) {
	resetSelfReportRate(t)
	var paths []string
	handler := func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/search/issues" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
				"number": 9, "html_url": "https://github.com/hivecommons/hive/issues/9",
				"body":   "<!-- hive-fleet-fingerprint:runtime:panic:v5.1 -->\n" + fleetreport.AffectedBlockStart + "\n**Affected hives (2):** h1, h2\n" + fleetreport.AffectedBlockEnd,
				"labels": []map[string]any{{"name": "hive/selfreport"}, {"name": "bug"}},
			}}})
			return
		}
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
	}
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := `{"action":"recover","hive_id":"h1","fingerprint":"runtime:panic:v5.1","class":"observation","body":"<!-- hive-fleet-fingerprint:runtime:panic:v5.1 -->\nrecovered"}`
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OK || out.Number != 0 || out.Reason != "not_observation" {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	if strings.Join(paths, ",") != "GET /search/issues" {
		t.Fatalf("github calls = %v, want search only (no comment, no close)", paths)
	}
}

func TestHubSelfReportIngestRateLimitsCreatesNotJoins(t *testing.T) {
	resetSelfReportRate(t)
	handler, _ := selfReportGitHubScript(false)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	for i := 0; i < feedbackHubMaxPerHivePerWindow; i++ {
		if rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1")); rec.Code != http.StatusCreated {
			t.Fatalf("create %d status=%d", i, rec.Code)
		}
	}
	if rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over-cap status=%d", rec.Code)
	}
}

func TestHubSelfReportIngestJoinOnlyDefersCreate(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportGitHubScript(false)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := strings.Replace(selfReportValidBody, `"version"`, `"join_only":true,"version"`, 1)
	for i := 0; i < feedbackHubMaxPerHivePerWindow+1; i++ {
		rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out selfReportRelayResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.OK || out.Reason != "create_deferred" {
			t.Fatalf("response = %s", rec.Body.String())
		}
	}
	if joined := strings.Join(*paths, ","); strings.Contains(joined, "POST /repos/hivecommons/hive/issues") {
		t.Fatalf("join_only created an issue: %v", *paths)
	}
	// The deferrals did not consume the hub budget.
	if rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1")); rec.Code != http.StatusCreated {
		t.Fatalf("create after deferrals status=%d", rec.Code)
	}
}

func TestHubSelfReportIngestJoinOnlyStillJoinsExisting(t *testing.T) {
	resetSelfReportRate(t)
	handler, _ := selfReportGitHubScript(true)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := strings.Replace(selfReportValidBody, `"version"`, `"join_only":true,"version"`, 1)
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	var out selfReportRelayResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || !out.OK || !out.Joined || out.Number != 7 {
		t.Fatalf("status=%d response = %s", rec.Code, rec.Body.String())
	}
}

func TestHubSelfReportIngestErrorPaths(t *testing.T) {
	resetSelfReportRate(t)
	// No hub secret → 503 before any auth work.
	bare := newTestHubServer("")
	if rec := selfReportIngest(bare, selfReportValidBody, "x"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no secret status=%d", rec.Code)
	}
	// Oversized / malformed payloads.
	s := npsTestHub("h1")
	if rec := selfReportIngest(s, "{nope", s.heartbeatKeyFor("h1")); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed status=%d", rec.Code)
	}
	if rec := selfReportIngest(s, `{"hive_id":"h1","fingerprint":"f","title":"t","body":"`+strings.Repeat("x", selfReportMaxRequestBytes)+`"}`, s.heartbeatKeyFor("h1")); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d", rec.Code)
	}
	// Missing App token → 503 after auth.
	handler, _ := selfReportGitHubScript(false)
	gh := interceptFeedbackGitHub(t, handler)
	prevMint := mintHubFeedbackAppToken
	mintHubFeedbackAppToken = func(_ context.Context, _ *HubServer, _ string) (string, string) { return "", "" }
	t.Cleanup(func() { mintHubFeedbackAppToken = prevMint })
	if rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1")); rec.Code != http.StatusServiceUnavailable || gh.count() != 0 {
		t.Fatalf("no app token status=%d calls=%d", rec.Code, gh.count())
	}
}

func TestHubSelfReportIngestCreateFailureIs502AndReleasesBudget(t *testing.T) {
	resetSelfReportRate(t)
	interceptFeedbackGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search/issues" {
			http.Error(w, "search down", http.StatusBadGateway)
			return
		}
		http.Error(w, "nope", http.StatusInternalServerError)
	})
	s := npsTestHub("h1")
	if rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1")); rec.Code != http.StatusBadGateway {
		t.Fatalf("create failure status=%d body=%s", rec.Code, rec.Body.String())
	}
	selfReportRate.mu.Lock()
	n := len(selfReportRate.hives["h1"])
	selfReportRate.mu.Unlock()
	if n != 0 {
		t.Fatalf("failed create kept a rate-limit reservation: %d", n)
	}
}

func TestHubSelfReportIngestCommentFailureIs502(t *testing.T) {
	resetSelfReportRate(t)
	interceptFeedbackGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search/issues" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"number": 7, "html_url": "u", "body": "<!-- hive-fleet-fingerprint:abc123 -->"}}})
			return
		}
		http.Error(w, "nope", http.StatusForbidden)
	})
	s := npsTestHub("h1")
	if rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1")); rec.Code != http.StatusBadGateway {
		t.Fatalf("comment failure status=%d", rec.Code)
	}
}

// TestHubSelfReportIngestNamesHiveAndLinksSpoke (#13211): the hub fills the
// hive's display name and dashboard URL on the affected line and in the
// evidence table — its own project_name / vanity URL win over the spoke's
// view, the spoke's values are kept when the hub has none, and a hive the
// hub has no record of keeps the id only.
func TestHubSelfReportIngestNamesHiveAndLinksSpoke(t *testing.T) {
	resetSelfReportRate(t)
	oldHives := saasHivesDir
	saasHivesDir = t.TempDir()
	t.Cleanup(func() { saasHivesDir = oldHives })
	writeMeta := func(id, meta string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(saasHivesDir, id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(saasHivesDir, id, "meta.json"), []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeMeta("h1", `{"id":"h1","owner":"dana","project_name":"kellya","status":"running","vanity_url":"https://kellya.hive.example.dev/"}`)
	writeMeta("h2", `{"id":"h2","owner":"dana","org":"acme","primary_repo":"widgets","status":"running"}`)
	table := `## Evidence\n\n| Field | Value |\n|---|---|\n| hive | HIVE |\n| anonymous instance | abcd |\n`
	for _, tc := range []struct {
		name, hive, extra, wantLine, wantRows string
	}{
		{"hub overlays spoke", "h1", `"hive_name":"stale name","spoke_url":"https://placeholder.example.dev",`,
			"- kellya (h1) — [open](https://kellya.hive.example.dev) — owner(s): @dana — seen 1, last ",
			"| hive | h1 |\n| hive name | kellya |\n| spoke | [kellya](https://kellya.hive.example.dev) |\n| anonymous instance | abcd |"},
		{"hub fills legacy spoke", "h1", ``,
			"- kellya (h1) — [open](https://kellya.hive.example.dev) — owner(s): @dana — seen 1, last ",
			"| hive | h1 |\n| hive name | kellya |\n| spoke | [kellya](https://kellya.hive.example.dev) |\n| anonymous instance | abcd |"},
		{"spoke values kept, org fallback", "h2", `"spoke_url":"https://h2.spoke.example.dev/",`,
			"- acme (h2) — [open](https://h2.spoke.example.dev) — owner(s): @dana — seen 1, last ",
			"| hive | h2 |\n| hive name | acme |\n| spoke | [acme](https://h2.spoke.example.dev) |\n| anonymous instance | abcd |"},
		{"unknown hive stays id only", "h3", ``,
			"- h3 — owner(s): unknown — seen 1, last ",
			"| hive | h3 |\n| anonymous instance | abcd |"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetSelfReportRate(t)
			handler, _ := selfReportGitHubScript(false)
			gh := interceptFeedbackGitHub(t, handler)
			s := npsTestHub(tc.hive)
			block := strings.ReplaceAll(fleetreport.AffectedBlockStart+"\n**Affected hives (1):** "+tc.hive+"\nseen_count: 1\n"+fleetreport.AffectedBlockEnd, "\n", `\n`)
			body := strings.Replace(selfReportValidBody, `"hive_id":"h1",`, `"hive_id":"`+tc.hive+`",`+tc.extra, 1)
			body = strings.Replace(body, `\nbody"`, `\n`+strings.ReplaceAll(table, "HIVE", tc.hive)+`\n`+block+`"`, 1)
			rec := selfReportIngest(s, body, s.heartbeatKeyFor(tc.hive))
			if rec.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.Unmarshal(gh.bodies[len(gh.bodies)-1], &payload)
			if !strings.Contains(payload.Body, tc.wantLine) || !strings.Contains(payload.Body, tc.wantRows) {
				t.Fatalf("created body = %q\nwant line %q\nwant rows %q", payload.Body, tc.wantLine, tc.wantRows)
			}
			if tc.name == "hub overlays spoke" && strings.Contains(payload.Body, "placeholder.example.dev") {
				t.Fatalf("spoke placeholder URL survived the hub overlay: %q", payload.Body)
			}
		})
	}
}

// TestSelfReportHiveIdentityFallsBackToRegistryAndPlaceholder: with no
// vanity URL and no spoke URL the hub uses the heartbeat-reported dashboard
// URL, then the placeholder host of the hive's cluster.
func TestSelfReportHiveIdentityFallsBackToRegistryAndPlaceholder(t *testing.T) {
	s := npsTestHub("h1")
	s.registry.Hives[0].DashboardURL = "https://h1.reported.example.dev/"
	hive := &SaaSHive{ID: "h1", Status: "running", PrimaryRepo: "acme/widgets"}
	name, u := s.selfReportHiveIdentity(selfReportRelayRequest{HiveID: "h1"}, hive)
	if name != "acme/widgets" || u != "https://h1.reported.example.dev" {
		t.Fatalf("registry fallback = %q %q", name, u)
	}
	s.registry.Hives[0].DashboardURL = ""
	s.clusters = map[string]ClusterConfig{defaultClusterID: {ID: defaultClusterID, Domain: "hive.example.dev."}}
	if _, u := s.selfReportHiveIdentity(selfReportRelayRequest{HiveID: "h1"}, hive); u != "https://h1.hive.example.dev" {
		t.Fatalf("placeholder fallback = %q", u)
	}
	// An unclaimed placeholder's vanity URL is not used (claimedVanityURL).
	if _, u := s.selfReportHiveIdentity(selfReportRelayRequest{HiveID: "h1", SpokeURL: "https://spoke.example.dev"}, &SaaSHive{ID: "h1", Status: statusAvailable, VanityURL: "https://vanity.example.dev"}); u != "https://spoke.example.dev" {
		t.Fatalf("unclaimed vanity leaked = %q", u)
	}
	if name, u := s.selfReportHiveIdentity(selfReportRelayRequest{HiveID: "h9"}, nil); name != "" || u != "" {
		t.Fatalf("unknown hive = %q %q", name, u)
	}
}

// When GitHub rejects the spoke's label set (422: unknown label), the relay
// retries with the core self-report labels and finally hive/selfreport
// alone — never with no labels, which is how hivecommons/hive#13465 landed
// unlabelled (#13470).
func TestHubSelfReportIngestCreateRetriesWithKnownLabelsNeverNone(t *testing.T) {
	resetSelfReportRate(t)
	var mu sync.Mutex
	var labelSets [][]string
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues":
			var payload struct {
				Labels []string `json:"labels"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &payload)
			mu.Lock()
			labelSets = append(labelSets, payload.Labels)
			n := len(labelSets)
			mu.Unlock()
			if n < 3 {
				http.Error(w, `{"message":"Validation Failed"}`, http.StatusUnprocessableEntity)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 43, "html_url": "https://github.com/hivecommons/hive/issues/43"})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
		}
	}
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := strings.Replace(selfReportValidBody, `"labels":["fleet-report","hive/selfreport"]`, `"labels":["fleet-report","hive/selfreport","class:agent-stall","severity:medium"]`, 1)
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(labelSets) != 3 {
		t.Fatalf("create attempts = %d, want 3: %v", len(labelSets), labelSets)
	}
	core := strings.Join(fleetreport.CoreSelfReportLabels(), ",")
	if strings.Join(labelSets[1], ",") != core {
		t.Fatalf("second attempt labels = %v, want core set %q", labelSets[1], core)
	}
	if len(labelSets[2]) != 1 || labelSets[2][0] != selfReportRelayLabel {
		t.Fatalf("final attempt labels = %v, want just %s", labelSets[2], selfReportRelayLabel)
	}
	for i, ls := range labelSets {
		if len(ls) == 0 {
			t.Fatalf("attempt %d sent no labels", i+1)
		}
	}
	obs := selfReportFallbackLabels(selfReportObservationClass)
	if !strings.Contains(strings.Join(obs, ","), selfReportObservationLabel) {
		t.Fatalf("observation fallback labels = %v", obs)
	}
}

// TestSelfReportObservationFallbackLabelsKeepObservationAndPark: a fleet
// observation must never be created without its observation label, and must be
// parked at stage/045-needs-decision so it cannot enter the contributor queue,
// even when the spoke's label set is rejected and the relay falls back.
func TestSelfReportObservationFallbackLabelsKeepObservationAndPark(t *testing.T) {
	for name, labels := range map[string][]string{
		"fallback": selfReportFallbackLabels(selfReportObservationClass),
		"minimal":  selfReportMinimalLabels(selfReportObservationClass),
	} {
		joined := strings.Join(labels, ",")
		for _, want := range []string{selfReportObservationLabel, config.DefaultNeedsDecisionLabel} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s labels = %v, missing %q", name, labels, want)
			}
		}
	}
	if got := selfReportMinimalLabels("agent_stall"); strings.Join(got, ",") != selfReportRelayLabel {
		t.Fatalf("non-observation minimal labels = %v, want just %s", got, selfReportRelayLabel)
	}
}

// TestHubSelfReportRecoverKeepsFleetIssueOpenWhileOtherHivesRemain: one hive
// recovering from a fleet observation clears only its own affected line. The
// issue closes only when the last affected hive clears.
func TestHubSelfReportRecoverKeepsFleetIssueOpenWhileOtherHivesRemain(t *testing.T) {
	resetSelfReportRate(t)
	var paths []string
	var patchedBody string
	body := "<!-- hive-fleet-fingerprint:h1:queue-growth -->\n" +
		fleetreport.AffectedBlock{Hives: []fleetreport.AffectedHive{
			{Hive: "h1", Owners: []string{"alice"}, Seen: 1},
			{Hive: "h2", Owners: []string{"bob"}, Seen: 1},
		}, Seen: 2}.Render()
	handler := func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/search/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
				"number": 7, "html_url": "https://github.com/hivecommons/hive/issues/7",
				"body":   body,
				"labels": []map[string]any{{"name": "hive-observation"}},
			}}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/hivecommons/hive/issues/7":
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode patch: %v", err)
			}
			patchedBody = payload["body"]
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	req := `{"action":"recover","hive_id":"h1","fingerprint":"h1:queue-growth","class":"observation","repo":"acme/widgets","body":"cleared"}`
	rec := selfReportIngest(s, req, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.Reason != selfReportStillAffectedReason {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	blk, ok := fleetreport.ParseAffected(patchedBody)
	if !ok || len(blk.Hives) != 1 || blk.Hives[0].Hive != "h2" {
		t.Fatalf("patched affected block = %+v ok=%t:\n%s", blk, ok, patchedBody)
	}
	// The fingerprint marker still carries "h1:queue-growth"; the hive bullet
	// is what must be gone.
	if strings.Contains(patchedBody, "- h1 ") {
		t.Fatalf("cleared hive still named in the affected block:\n%s", patchedBody)
	}
	// The recovery made one body patch and no second (close) patch.
	if strings.Join(paths, ",") != "GET /search/issues,POST /repos/hivecommons/hive/issues/7/comments,PATCH /repos/hivecommons/hive/issues/7" {
		t.Fatalf("github calls = %v", paths)
	}
}

// selfReportLegacyBody is what a spoke still on a pre-#13470 build sends for
// a standalone ACMM-shortfall report: a "Fleet report:" title and no class
// (hivecommons/hive#13567 was one, from 5.186.4-22-g20cec0241).
const selfReportLegacyBody = `{"hive_id":"h1","fingerprint":"3669d5d395e864a651596cae","title":"Fleet report: agent-runtime blocks Green-CI streak [3669d5d395e864a651596cae]","body":"<!-- hive-fleet-fingerprint:3669d5d395e864a651596cae -->\n<!-- hive-fleet-instance:15c62508b5ccd73e -->\n\nA spoke reports that a hive-attributable condition is preventing it from satisfying an ACMM criterion.","labels":["fleet-report","hive/selfreport","criterion:green-ci-streak"],"version":"5.186.4-22-g20cec0241"}`

// legacySelfReportGitHubScript answers the two searches the legacy path makes
// (fingerprint miss, then the hive's tracker: hit or miss) and the comment.
func legacySelfReportGitHubScript(t *testing.T, trackerHit bool) (http.HandlerFunc, *[]string, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var paths, comments []string
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/search/issues":
			q := r.URL.Query().Get("q")
			items := []map[string]any{}
			if strings.Contains(q, "label:"+selfReportRelayLabel) && trackerHit {
				// A stale legacy issue must never be picked as the tracker,
				// even when the search returns it first.
				items = append(items,
					map[string]any{"number": 5, "html_url": "https://github.com/hivecommons/hive/issues/5", "title": "Fleet report: merge hive-code defect [x]", "body": fleetreport.SelfReportMarker("x", "h1")},
					map[string]any{"number": 64, "html_url": "https://github.com/hivecommons/hive/issues/64", "title": "[selfreport] advisory_post_failed: digest post failed", "body": "<!-- hive-fleet-fingerprint:zz -->\n" + fleetreport.SelfReportMarker("zz", "h1") + "\n\nbody"},
				)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			comments = append(comments, payload.Body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues":
			t.Errorf("legacy standalone report must never create an issue")
			http.Error(w, "no", http.StatusTeapot)
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
		}
	}, &paths, &comments
}

func TestHubSelfReportIngestLegacyStandaloneFoldsOntoTracker(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths, comments := legacySelfReportGitHubScript(t, true)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportLegacyBody, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.Number != 64 || !out.Joined {
		t.Fatalf("response = %s (%v)", rec.Body.String(), err)
	}
	if strings.Join(*paths, ",") != "GET /search/issues,GET /search/issues,POST /repos/hivecommons/hive/issues/64/comments" {
		t.Fatalf("github calls = %v", *paths)
	}
	if len(*comments) != 1 {
		t.Fatalf("comments = %v", *comments)
	}
	for _, want := range []string{fleetreport.SeenMarker("3669d5d395e864a651596cae", "h1"), "5.186.4-22-g20cec0241", "#13470", "Fleet report: agent-runtime blocks Green-CI streak", "hive-fleet-instance:15c62508b5ccd73e"} {
		if !strings.Contains((*comments)[0], want) {
			t.Errorf("fold-in comment missing %q: %s", want, (*comments)[0])
		}
	}
}

func TestHubSelfReportIngestLegacyStandaloneWithoutTrackerIsGone(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths, comments := legacySelfReportGitHubScript(t, false)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportLegacyBody, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusGone {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OK || out.Reason != selfReportLegacyRetiredReason {
		t.Fatalf("response = %s (%v)", rec.Body.String(), err)
	}
	if strings.Join(*paths, ",") != "GET /search/issues,GET /search/issues" || len(*comments) != 0 {
		t.Fatalf("github calls = %v comments = %v", *paths, *comments)
	}
}

// A legacy title whose fingerprint already has an open issue still takes
// the join path (comment, label, affected block): nothing new is created
// and the sweep retires the old issue on its own.
func TestHubSelfReportIngestLegacyStandaloneJoinsFingerprintMatch(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportGitHubScript(true)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := strings.Replace(selfReportLegacyBody, "3669d5d395e864a651596cae", "abc123", -1)
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(strings.Join(*paths, ","), "POST /repos/hivecommons/hive/issues,") || strings.HasSuffix(strings.Join(*paths, ","), "POST /repos/hivecommons/hive/issues") {
		t.Fatalf("legacy report created an issue: %v", *paths)
	}
}

// selfReportClosedGitHubScript answers the fingerprint search with a single
// closed issue closed at the given time, then counts creates.
func selfReportClosedGitHubScript(closedAt time.Time) (http.HandlerFunc, *[]string) {
	var mu sync.Mutex
	var paths []string
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/search/issues":
			if strings.Contains(r.URL.RawQuery, "is%3Aopen") {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
				"number": 14256, "state": "closed", "closed_at": closedAt.UTC().Format(time.RFC3339),
				"html_url": "https://github.com/hivecommons/hive/issues/14256",
				"body":     "<!-- hive-fleet-fingerprint:abc123 -->\nbody",
			}}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 43, "html_url": "https://github.com/hivecommons/hive/issues/43"})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
		}
	}, &paths
}

// The relay used to search open issues only, so a maintainer closing a
// selfreport was followed by a brand-new issue on the next relayed report
// (#14256 → #14255 → #14270 …). A recently closed fingerprint now answers
// closed_upstream with no GitHub write so the spoke records the close.
func TestHubSelfReportIngestHonoursRecentClose(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportClosedGitHubScript(time.Now().Add(-2 * time.Hour))
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.Number != 14256 || out.Reason != "closed_upstream" || out.ClosedAt.IsZero() {
		t.Fatalf("response = %s (%v)", rec.Body.String(), err)
	}
	if strings.Join(*paths, ",") != "GET /search/issues" {
		t.Fatalf("github calls = %v (a closed match must not create or comment)", *paths)
	}
}

func TestHubSelfReportIngestRefilesAfterClosedCooldown(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportClosedGitHubScript(time.Now().Add(-selfReportClosedCooldown - 24*time.Hour))
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	rec := selfReportIngest(s, selfReportValidBody, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Join(*paths, ",") != "GET /search/issues,GET /search/issues,GET /search/issues,POST /repos/hivecommons/hive/issues" {
		t.Fatalf("github calls = %v", *paths)
	}
}

// selfReportClassJoinScript answers the fingerprint search with nothing and
// the class-level searches with classHit (an open hive/selfreport issue).
func selfReportClassJoinScript(classHit bool) (http.HandlerFunc, *[]string) {
	var mu sync.Mutex
	var paths []string
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/search/issues":
			items := []map[string]any{}
			if classHit && !strings.Contains(r.URL.RawQuery, "hive-fleet-fingerprint") {
				items = append(items,
					map[string]any{"number": 5, "html_url": "https://github.com/hivecommons/hive/pull/5", "pull_request": map[string]any{}},
					map[string]any{"number": 7, "state": "open", "html_url": "https://github.com/hivecommons/hive/issues/7", "body": "<!-- hive-fleet-fingerprint:other -->\n" + fleetreport.RenderAffectedBlock([]string{"other-hive"}, 1)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/hivecommons/hive/issues/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "html_url": "https://github.com/hivecommons/hive/issues/42"})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
		}
	}, &paths
}

// Two keyword phrasings of one class have different fingerprints; the relay
// must still land them on one open issue (#16954, #16955).
func TestHubSelfReportIngestJoinsOpenIssueOfSameKeywordedClass(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportClassJoinScript(true)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := `{"hive_id":"h1","fingerprint":"76a28c15535e297434078127","class":"ioscan_classifier_unavailable","title":"[selfreport] ioscan_classifier_unavailable: ioscan classifier failed closed; text withheld","body":"<!-- hive-fleet-fingerprint:76a28c15535e297434078127 -->\nbody","labels":["hive/selfreport"],"version":"v5.1.0"}`
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.OK || !out.Joined || out.Number != 7 {
		t.Fatalf("response = %s", rec.Body.String())
	}
	joined := strings.Join(*paths, ",")
	if !strings.Contains(joined, "POST /repos/hivecommons/hive/issues/7/comments") || !strings.Contains(joined, "PATCH /repos/hivecommons/hive/issues/7") || strings.HasSuffix(joined, "POST /repos/hivecommons/hive/issues") {
		t.Fatalf("github calls = %v", *paths)
	}
}

// A class without keywords (the catch-all) says nothing about the defect: it
// must not join by class alone (#14256), so the relay still creates.
func TestHubSelfReportIngestKeywordlessClassDoesNotJoinByClass(t *testing.T) {
	resetSelfReportRate(t)
	handler, paths := selfReportClassJoinScript(true)
	interceptFeedbackGitHub(t, handler)
	s := npsTestHub("h1")
	body := `{"hive_id":"h1","fingerprint":"abc123","class":"unclassified_error_repeated","title":"[selfreport] unclassified_error_repeated: something odd","body":"<!-- hive-fleet-fingerprint:abc123 -->\nbody","labels":["hive/selfreport"],"version":"v5.1.0"}`
	rec := selfReportIngest(s, body, s.heartbeatKeyFor("h1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out selfReportRelayResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.OK || out.Joined || out.Number != 42 {
		t.Fatalf("response = %s", rec.Body.String())
	}
	if strings.Join(*paths, ",") != "GET /search/issues,POST /repos/hivecommons/hive/issues" {
		t.Fatalf("github calls = %v", *paths)
	}
}
