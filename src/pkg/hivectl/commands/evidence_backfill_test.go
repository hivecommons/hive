package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// backfillAPI serves the recorded fixtures under testdata/evidence_backfill
// the way api.github.com would: one page of pulls (page 2 is empty) and the
// single-PR endpoint for merged PRs.
func backfillAPI(t *testing.T) (*httptest.Server, *int64) {
	t.Helper()
	var calls int64
	fixture := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", "evidence_backfill", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		if got := r.Header.Get("Authorization"); got != "Bearer fixture-token" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/acme/widgets/pulls":
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte("[]"))
				return
			}
			_, _ = w.Write(fixture("pulls_page1.json"))
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"):
			n := strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/pulls/")
			data, err := os.ReadFile(filepath.Join("testdata", "evidence_backfill", "pull_"+n+".json"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func runBackfill(t *testing.T, api *httptest.Server, args ...string) (map[string]any, string, error) {
	t.Helper()
	t.Setenv("GITHUB_TOKEN", "fixture-token")
	var stdout, stderr bytes.Buffer
	cmd := NewRootCommand(strings.NewReader(""), &stdout, &stderr)
	cmd.SetArgs(append([]string{"--output", "json", "evidence", "backfill", "--repo", "acme/widgets", "--github-api", api.URL}, args...))
	err := cmd.Execute()
	var summary map[string]any
	if stdout.Len() > 0 {
		if jerr := json.Unmarshal(stdout.Bytes(), &summary); jerr != nil {
			t.Fatalf("summary not JSON: %v\n%s", jerr, stdout.String())
		}
	}
	return summary, stderr.String(), err
}

func loadBackfilled(t *testing.T, root string, number int, head string) *evidence.Bundle {
	t.Helper()
	b, err := ghpkg.LoadReviewEvidence(ghpkg.ReviewEvidencePath(root, "acme/widgets", number, head))
	if err != nil {
		t.Fatalf("bundle %d: %v", number, err)
	}
	return b
}

func TestEvidenceBackfillWritesBundlesFromHistory(t *testing.T) {
	api, calls := backfillAPI(t)
	root := t.TempDir()
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--agent-login", "listed-agent", "--flag", "placeholder_hive")
	if err != nil {
		t.Fatalf("backfill: %v\n%s", err, stderr)
	}
	want := map[string]float64{"fetched": 7, "to_write": 7, "written": 7, "skipped": 0, "merged": 4, "closed": 1, "open": 2,
		"human": 3, "agent": 3, "bot": 1, "links": 2, "relinked": 0, "write_errors": 0}
	for k, v := range want {
		if got, _ := summary[k].(float64); got != v {
			t.Errorf("summary[%s] = %v, want %v (%v)", k, summary[k], v, summary)
		}
	}
	// Fewer than 10 merged → flagged, plus the operator's flag; nothing dropped.
	if got := summary["flags"]; got != "placeholder_hive,under_min_merged" {
		t.Errorf("flags = %v", got)
	}
	// One short list page (so no second page), one detail fetch per merged PR.
	if got := atomic.LoadInt64(calls); got != 5 {
		t.Errorf("api calls = %d, want 5", got)
	}

	merged := loadBackfilled(t, root, 105, "h105")
	if !merged.Backfilled || merged.Backfill == nil || merged.Backfill.State != evidence.BackfillStateMerged {
		t.Fatalf("105 not marked merged/backfilled: %+v", merged.Backfill)
	}
	if merged.Merge == nil || merged.Merge.Actor != "carol" || merged.Merge.Method != evidenceBackfillUnrecorded || merged.Merge.SHA != "m105" {
		t.Errorf("105 merge = %+v", merged.Merge)
	}
	if d, ok := merged.TimeToMerge(); !ok || d != 24*time.Hour || !merged.Merge.OpenedAt.Equal(merged.CreatedAt) {
		t.Errorf("105 time to merge = %v, %v (opened_at %v)", d, ok, merged.Merge.OpenedAt)
	}
	if merged.Author.Kind != evidence.AuthorHuman || merged.Backfill.AuthorKindRule != authorRuleHuman {
		t.Errorf("105 author = %+v rule %s", merged.Author, merged.Backfill.AuthorKindRule)
	}
	if !merged.CreatedAt.Equal(time.Date(2026, 2, 5, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("105 created_at = %v, want PR creation time", merged.CreatedAt)
	}
	if len(merged.Verdicts) != 0 || merged.Shadow != nil || len(merged.Sentinel) != 0 || !merged.CI.CapturedAt.IsZero() || merged.CI.Status != "" {
		t.Errorf("105 fabricated unavailable fields: %+v", merged)
	}
	if merged.Hash == "" || merged.Signed {
		t.Errorf("105 hash/signed = %q/%v", merged.Hash, merged.Signed)
	}
	if err := merged.Validate(); err != nil {
		t.Errorf("105 invalid: %v", err)
	}
	// Reverse links: #107 reverts 105, #106 fixes 105, both within 14 days.
	if got, want := merged.RevertedBy, []string{evidence.BundleID("acme/widgets", 107, "h107")}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("105 reverted_by = %v", got)
	}
	if got, want := merged.FollowedUpBy, []string{evidence.BundleID("acme/widgets", 106, "h106")}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("105 followed_up_by = %v", got)
	}

	revert := loadBackfilled(t, root, 107, "h107")
	if got := strings.Join(revert.RevertOf, ","); got != merged.ID {
		t.Errorf("107 revert_of = %q, want %q", got, merged.ID)
	}
	fix := loadBackfilled(t, root, 106, "h106")
	if got := strings.Join(fix.FollowupOf, ","); got != merged.ID {
		t.Errorf("106 followup_of = %q", got)
	}
	if fix.Author.Kind != evidence.AuthorAgent || fix.Author.Model != "gpt-5.6-luna" || fix.Backfill.AuthorKindRule != authorRuleTrailer {
		t.Errorf("106 author = %+v rule %s", fix.Author, fix.Backfill.AuthorKindRule)
	}
	if fix.Merge.Actor != evidenceBackfillUnrecorded {
		t.Errorf("106 merger without login should be unrecorded, got %q", fix.Merge.Actor)
	}

	closed := loadBackfilled(t, root, 104, "h104")
	if closed.Merge != nil || closed.Backfill.State != evidence.BackfillStateClosed || closed.Backfill.ClosedAt.IsZero() {
		t.Errorf("104 = %+v", closed.Backfill)
	}
	bot := loadBackfilled(t, root, 108, "h108")
	if bot.Author.Kind != evidence.AuthorBot || bot.Backfill.AuthorKindRule != authorRuleBot || bot.Backfill.State != evidence.BackfillStateOpen {
		t.Errorf("108 = %+v %+v", bot.Author, bot.Backfill)
	}
	footer := loadBackfilled(t, root, 103, "h103")
	if footer.Author.Kind != evidence.AuthorAgent || footer.Backfill.AuthorKindRule != authorRuleFooter {
		t.Errorf("103 = %+v %+v", footer.Author, footer.Backfill)
	}
	listed := loadBackfilled(t, root, 102, "h102")
	if listed.Author.Kind != evidence.AuthorAgent || listed.Backfill.AuthorKindRule != authorRuleAgentList {
		t.Errorf("102 = %+v %+v", listed.Author, listed.Backfill)
	}
	// "Fixes #50" names a PR with no bundle: nothing is linked, nothing invented.
	if len(listed.FollowupOf) != 0 {
		t.Errorf("102 linked an unknown PR: %v", listed.FollowupOf)
	}
	if _, err := os.Stat(ghpkg.ReviewEvidencePath(root, "acme/widgets", 101, "h101")); !os.IsNotExist(err) {
		t.Errorf("PR created before --since was written")
	}
	for _, b := range []*evidence.Bundle{merged, revert, fix, closed, bot, footer, listed} {
		if got := strings.Join(b.Backfill.Flags, ","); got != "placeholder_hive,under_min_merged" {
			t.Errorf("%s flags = %q", b.ID, got)
		}
	}
}

func TestEvidenceBackfillIsIdempotent(t *testing.T) {
	api, calls := backfillAPI(t)
	root := t.TempDir()
	if _, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root); err != nil {
		t.Fatalf("first run: %v\n%s", err, stderr)
	}
	before := loadBackfilled(t, root, 105, "h105")
	atomic.StoreInt64(calls, 0)
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, stderr)
	}
	if summary["skipped"].(float64) != 7 || summary["written"].(float64) != 0 || summary["relinked"].(float64) != 0 {
		t.Errorf("second run summary = %v", summary)
	}
	// No per-PR detail fetches when every bundle already exists.
	if got := atomic.LoadInt64(calls); got != 1 {
		t.Errorf("second run api calls = %d, want 1", got)
	}
	after := loadBackfilled(t, root, 105, "h105")
	if after.Hash != before.Hash || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("second run rewrote an existing bundle")
	}
}

func TestEvidenceBackfillBacklinksExistingBundle(t *testing.T) {
	api, _ := backfillAPI(t)
	root := t.TempDir()
	// A live bundle for #105 already exists (written by the hive, not backfilled).
	live := &evidence.Bundle{
		SchemaVersion: evidence.SchemaVersion,
		ID:            evidence.BundleID("acme/widgets", 105, "h105"),
		Repo:          "acme/widgets",
		Number:        105,
		Author:        evidence.Author{Login: "alice", Kind: evidence.AuthorHuman},
		BaseSHA:       "b105",
		HeadSHA:       "h105",
		Merge:         &evidence.MergeEvent{Actor: "carol", Method: "squash", At: time.Date(2026, 2, 6, 10, 0, 0, 0, time.UTC), SHA: "m105"},
		CreatedAt:     time.Date(2026, 2, 5, 10, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 2, 6, 10, 0, 0, 0, time.UTC),
	}
	if err := writeBackfillBundle(ghpkg.ReviewEvidencePath(root, "acme/widgets", 105, "h105"), live, nil); err != nil {
		t.Fatal(err)
	}
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--skip-mergers")
	if err != nil {
		t.Fatalf("backfill: %v\n%s", err, stderr)
	}
	if summary["skipped"].(float64) != 1 || summary["written"].(float64) != 6 || summary["relinked"].(float64) != 1 {
		t.Errorf("summary = %v", summary)
	}
	got := loadBackfilled(t, root, 105, "h105")
	if got.Backfilled || got.Merge.Method != "squash" {
		t.Errorf("live bundle was replaced: %+v", got)
	}
	if len(got.RevertedBy) != 1 || len(got.FollowedUpBy) != 1 {
		t.Errorf("live bundle backlinks = %v / %v", got.RevertedBy, got.FollowedUpBy)
	}
	if err := got.Validate(); err != nil {
		t.Error(err)
	}
	// --skip-mergers leaves the merger unrecorded rather than guessing.
	if m := loadBackfilled(t, root, 107, "h107").Merge; m.Actor != evidenceBackfillUnrecorded {
		t.Errorf("107 merger = %q", m.Actor)
	}
}

func TestEvidenceBackfillSupplementsLiveBundleWithoutMerge(t *testing.T) {
	api, _ := backfillAPI(t)
	root := t.TempDir()
	// A live bundle for #104 (closed on GitHub) was written at review start
	// and never got a merge event or a close.
	live := &evidence.Bundle{
		SchemaVersion: evidence.SchemaVersion,
		ID:            evidence.BundleID("acme/widgets", 104, "h104"),
		Repo:          "acme/widgets",
		Number:        104,
		Author:        evidence.Author{Login: "alice", Kind: evidence.AuthorHuman},
		BaseSHA:       "b104",
		HeadSHA:       "h104",
		CreatedAt:     time.Date(2026, 2, 4, 10, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 2, 4, 10, 0, 0, 0, time.UTC),
	}
	livePath := ghpkg.ReviewEvidencePath(root, "acme/widgets", 104, "h104")
	if err := writeBackfillBundle(livePath, live, nil); err != nil {
		t.Fatal(err)
	}
	liveBefore, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--skip-mergers")
	if err != nil {
		t.Fatalf("backfill: %v\n%s", err, stderr)
	}
	if summary["supplemented"].(float64) != 1 || summary["skipped"].(float64) != 0 || summary["written"].(float64) != 7 {
		t.Errorf("summary = %v", summary)
	}
	supPath := backfillSupplementPath(livePath)
	sup, err := ghpkg.LoadReviewEvidence(supPath)
	if err != nil {
		t.Fatalf("supplement not written: %v", err)
	}
	if !sup.Backfilled || sup.Backfill == nil || sup.Backfill.State != evidence.BackfillStateClosed {
		t.Errorf("supplement = %+v", sup.Backfill)
	}
	if liveAfter, _ := os.ReadFile(livePath); !bytes.Equal(liveAfter, liveBefore) {
		t.Errorf("live bundle was rewritten")
	}
	entries, err := ghpkg.ListReviewEvidence(root, "acme/widgets", 104)
	if err != nil || len(entries) != 2 {
		t.Fatalf("PR dir entries = %d, %v; want live + backfilled", len(entries), err)
	}

	// Second run: the backfilled record for that head already exists.
	summary, stderr, err = runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--skip-mergers")
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, stderr)
	}
	if summary["supplemented"].(float64) != 0 || summary["skipped"].(float64) != 7 || summary["written"].(float64) != 0 {
		t.Errorf("second run summary = %v", summary)
	}
}

func TestEvidenceBackfillDryRunWritesNothing(t *testing.T) {
	api, calls := backfillAPI(t)
	root := t.TempDir()
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--until", "2026-02-08", "--root", root, "--dry-run")
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, stderr)
	}
	if summary["dry_run"] != true || summary["fetched"].(float64) != 5 || summary["to_write"].(float64) != 5 {
		t.Errorf("summary = %v", summary)
	}
	if _, ok := summary["written"]; ok {
		t.Errorf("dry run reported writes: %v", summary)
	}
	if got := atomic.LoadInt64(calls); got != 1 {
		t.Errorf("dry run made %d api calls, want 1 (no per-PR fetches)", got)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("dry run wrote %d entries under root", len(entries))
	}
}

func TestEvidenceBackfillHiveOnHiveAutoFlag(t *testing.T) {
	api, _ := backfillAPI(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.Replace(r.URL.Path, "/repos/hivecommons/hive", "/repos/acme/widgets", 1)
		api.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	t.Setenv("GITHUB_TOKEN", "fixture-token")
	var stdout, stderr bytes.Buffer
	cmd := NewRootCommand(strings.NewReader(""), &stdout, &stderr)
	cmd.SetArgs([]string{"--output", "json", "evidence", "backfill", "--repo", "hivecommons/hive", "--github-api", srv.URL, "--since", "2026-01-01", "--dry-run", "--min-merged", "1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"flags": "hive_on_hive"`) {
		t.Errorf("hive repo not flagged: %s", stdout.String())
	}
}

func TestEvidenceBackfillUsageErrors(t *testing.T) {
	api, _ := backfillAPI(t)
	for name, args := range map[string][]string{
		"no repo":      {"--repo", "", "--since", "2026-01-01"},
		"bad repo":     {"--repo", "nope", "--since", "2026-01-01"},
		"no since":     {},
		"bad since":    {"--since", "yesterday"},
		"until first":  {"--since", "2026-02-01", "--until", "2026-01-01"},
		"unknown flag": {"--since", "2026-01-01", "--flag", "tiny"},
		"neg acmm":     {"--since", "2026-01-01", "--acmm-level", "-1"},
		"bad refresh":  {"--since", "2026-01-01", "--refresh-fields", "merge.actor"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runBackfill(t, api, args...)
			if ExitCode(err) != ExitUsage {
				t.Fatalf("err = %v, exit %d, want usage", err, ExitCode(err))
			}
		})
	}
}

func TestEvidenceBackfillAPIErrorSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	_, _, err := runBackfill(t, srv, "--since", "2026-01-01", "--root", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v", err)
	}
}

func TestBackfillFetcherWaitsForRateLimit(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	f := newBackfillFetcher(srv.URL, "")
	var slept time.Duration
	f.sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
	var out []backfillPR
	if err := f.get(context.Background(), "/repos/o/r/pulls", nil, &out); err != nil {
		t.Fatal(err)
	}
	if slept != 7*time.Second || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("slept %v after %d hits", slept, hits)
	}
}

func TestBackfillRateLimitWait(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	mk := func(status int, h map[string]string) *http.Response {
		r := &http.Response{StatusCode: status, Header: http.Header{}}
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return r
	}
	if _, ok := backfillRateLimitWait(mk(200, nil), now); ok {
		t.Error("200 treated as limited")
	}
	if _, ok := backfillRateLimitWait(mk(403, map[string]string{"X-RateLimit-Remaining": "5"}), now); ok {
		t.Error("403 with remaining budget treated as limited")
	}
	if d, ok := backfillRateLimitWait(mk(403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1000090"}), now); !ok || d != 91*time.Second {
		t.Errorf("reset wait = %v %v", d, ok)
	}
	if d, ok := backfillRateLimitWait(mk(429, nil), now); !ok || d != time.Minute {
		t.Errorf("default wait = %v %v", d, ok)
	}
	if d, _ := backfillRateLimitWait(mk(429, map[string]string{"Retry-After": "3"}), now); d != 3*time.Second {
		t.Errorf("retry-after wait = %v", d)
	}
}

func TestBackfillAuthorRules(t *testing.T) {
	pr := func(login, typ, body string) backfillPR {
		var p backfillPR
		p.User.Login, p.User.Type, p.Body = login, typ, body
		return p
	}
	tests := []struct {
		name string
		pr   backfillPR
		kind string
		rule string
	}{
		{"trailer beats bot", pr("hive[bot]", "Bot", "x\n\n-- hive: agent=a backend=b model=m"), evidence.AuthorAgent, authorRuleTrailer},
		{"listed login", pr("Robo", "User", ""), evidence.AuthorAgent, authorRuleAgentList},
		{"footer", pr("x", "User", "y\n---\n🐝 **Hive Agent**: `a` | **SHA:** `s`\n"), evidence.AuthorAgent, authorRuleFooter},
		{"plain footer", pr("x", "User", "y\n---\n**Hive Agent**: `a` | **SHA:** `s`\n"), evidence.AuthorAgent, authorRuleFooter},
		{"inline plain marker", pr("alice", "User", "Reported via **Hive Agent** relay"), evidence.AuthorHuman, authorRuleHuman},
		{"bot type", pr("dependabot", "Bot", ""), evidence.AuthorBot, authorRuleBot},
		{"bot suffix", pr("renovate[bot]", "User", ""), evidence.AuthorBot, authorRuleBot},
		{"human", pr("alice", "User", "Fixes #1"), evidence.AuthorHuman, authorRuleHuman},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, rule := backfillAuthor("o/r", tc.pr, []string{"robo"}, nil)
			if a.Kind != tc.kind || rule != tc.rule {
				t.Errorf("got %s/%s, want %s/%s", a.Kind, rule, tc.kind, tc.rule)
			}
		})
	}
}

func TestParseBackfillDate(t *testing.T) {
	if d, err := parseBackfillDate("2026-02-01"); err != nil || !d.Equal(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("date = %v %v", d, err)
	}
	if d, err := parseBackfillDate("2026-02-01T05:00:00+02:00"); err != nil || !d.Equal(time.Date(2026, 2, 1, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("rfc3339 = %v %v", d, err)
	}
	if _, err := parseBackfillDate("Feb 1"); err == nil {
		t.Error("accepted junk")
	}
}

// TestEvidenceBackfillIsRegistered pins the one AddCommand line a conflict
// resolution could drop: `hivectl evidence backfill` must exist on the root.
func TestEvidenceBackfillIsRegistered(t *testing.T) {
	root := NewRootCommand(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	for _, command := range root.Commands() {
		if command.Name() != "evidence" {
			continue
		}
		for _, sub := range command.Commands() {
			if sub.Name() == "backfill" && sub.Short != "" && sub.Example != "" {
				return
			}
		}
		t.Fatal("`evidence` has no `backfill` subcommand")
	}
	t.Fatal("no `evidence` subcommand registered on the hivectl root")
}

func TestBackfillListPRsPagesUntilOlderThanSince(t *testing.T) {
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	page := func(first, count int) []map[string]any {
		out := make([]map[string]any, 0, count)
		for i := 0; i < count; i++ {
			n := first - i
			out = append(out, map[string]any{
				"number": n, "title": "t", "body": "", "state": "open",
				"created_at": base.Add(-time.Duration(300-n) * time.Hour).Format(time.RFC3339),
				"updated_at": base.Format(time.RFC3339),
				"user":       map[string]any{"login": "a", "type": "User"},
				"head":       map[string]any{"sha": "h"}, "base": map[string]any{"sha": "b"},
			})
		}
		return out
	}
	pages := map[string][]map[string]any{
		"1": page(300, evidenceBackfillPerPage),
		"2": page(200, evidenceBackfillPerPage),
		"3": page(100, evidenceBackfillPerPage),
	}
	var served []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("page")
		served = append(served, p)
		_ = json.NewEncoder(w).Encode(pages[p])
	}))
	defer srv.Close()
	f := newBackfillFetcher(srv.URL, "")
	// since falls inside page 2: page 1 is fully in range, page 2 partially,
	// page 3 must not be requested.
	since := base.Add(-150 * time.Hour)
	prs, err := f.listPRs(context.Background(), "o/r", since, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 151 || prs[0].Number != 150 || prs[len(prs)-1].Number != 300 {
		t.Errorf("got %d PRs [%d..%d]", len(prs), prs[0].Number, prs[len(prs)-1].Number)
	}
	if strings.Join(served, ",") != "1,2,3" {
		// Page 2 still had in-window rows, so page 3 is fetched and found
		// entirely older; that is the stop condition.
		t.Errorf("pages served = %v", served)
	}
	// --until trims the newest side without extra requests.
	served = nil
	prs, err = f.listPRs(context.Background(), "o/r", since, base.Add(-100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 50 || prs[len(prs)-1].Number != 199 {
		t.Errorf("until: got %d PRs, last %d", len(prs), prs[len(prs)-1].Number)
	}
}

// stripOpenedAt rewrites the bundle for number/head as a pre-#12465 backfill
// would have left it: merged, backfilled, no merge.opened_at.
func stripOpenedAt(t *testing.T, root string, number int, head string) *evidence.Bundle {
	t.Helper()
	b := loadBackfilled(t, root, number, head)
	b.Merge.OpenedAt = time.Time{}
	if err := writeBackfillBundle(ghpkg.ReviewEvidencePath(root, "acme/widgets", number, head), b, nil); err != nil {
		t.Fatal(err)
	}
	return loadBackfilled(t, root, number, head)
}

func TestEvidenceBackfillRefreshFieldsFillsOpenedAtOnly(t *testing.T) {
	api, calls := backfillAPI(t)
	root := t.TempDir()
	if _, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root); err != nil {
		t.Fatalf("first run: %v\n%s", err, stderr)
	}
	legacy105 := stripOpenedAt(t, root, 105, "h105")
	legacy107 := stripOpenedAt(t, root, 107, "h107")
	if _, ok := legacy105.TimeToMerge(); ok {
		t.Fatal("fixture still has a time to merge")
	}
	untouched106 := loadBackfilled(t, root, 106, "h106")

	// Dry run: counts only, one list call, nothing on disk changes.
	atomic.StoreInt64(calls, 0)
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--refresh-fields", "merge.opened_at", "--dry-run")
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, stderr)
	}
	if summary["to_refresh"].(float64) != 2 || summary["skipped"].(float64) != 7 || summary["refresh_fields"] != "merge.opened_at" {
		t.Errorf("dry-run summary = %v", summary)
	}
	if _, ok := summary["refreshed"]; ok {
		t.Errorf("dry run reported refreshes: %v", summary)
	}
	if got := atomic.LoadInt64(calls); got != 1 {
		t.Errorf("dry run api calls = %d, want 1", got)
	}
	if got := loadBackfilled(t, root, 105, "h105"); got.Hash != legacy105.Hash {
		t.Error("dry run rewrote a bundle")
	}

	// Write: the two legacy bundles gain opened_at from the list page and
	// nothing else; the bundle that already had it is not rewritten.
	atomic.StoreInt64(calls, 0)
	summary, stderr, err = runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--refresh-fields", "merge.opened_at")
	if err != nil {
		t.Fatalf("refresh: %v\n%s", err, stderr)
	}
	if summary["refreshed"].(float64) != 2 || summary["written"].(float64) != 0 || summary["write_errors"].(float64) != 0 {
		t.Errorf("refresh summary = %v", summary)
	}
	if got := atomic.LoadInt64(calls); got != 1 {
		t.Errorf("refresh api calls = %d, want 1 (list page only, no per-PR fetches)", got)
	}
	for _, tc := range []struct {
		before *evidence.Bundle
		head   string
	}{{legacy105, "h105"}, {legacy107, "h107"}} {
		got := loadBackfilled(t, root, tc.before.Number, tc.head)
		if !got.Merge.OpenedAt.Equal(got.CreatedAt) {
			t.Errorf("%d opened_at = %v, want created_at %v", got.Number, got.Merge.OpenedAt, got.CreatedAt)
		}
		if _, ok := got.TimeToMerge(); !ok {
			t.Errorf("%d still has no time to merge", got.Number)
		}
		if got.Merge.Actor != tc.before.Merge.Actor || got.Merge.Method != tc.before.Merge.Method || !got.Merge.At.Equal(tc.before.Merge.At) || got.Merge.SHA != tc.before.Merge.SHA {
			t.Errorf("%d merge changed beyond opened_at: %+v vs %+v", got.Number, got.Merge, tc.before.Merge)
		}
		if !got.UpdatedAt.Equal(tc.before.UpdatedAt) || !got.Backfill.At.Equal(tc.before.Backfill.At) || got.Author != tc.before.Author ||
			got.Backfill.State != tc.before.Backfill.State || len(got.RevertedBy) != len(tc.before.RevertedBy) || len(got.FollowedUpBy) != len(tc.before.FollowedUpBy) {
			t.Errorf("%d fields beyond opened_at changed", got.Number)
		}
		if err := got.Validate(); err != nil {
			t.Error(err)
		}
	}
	if got := loadBackfilled(t, root, 106, "h106"); got.Hash != untouched106.Hash {
		t.Error("bundle that already had opened_at was rewritten")
	}

	// Idempotent: a second refresh finds nothing to fill and rewrites nothing.
	after105 := loadBackfilled(t, root, 105, "h105")
	summary, stderr, err = runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--refresh-fields", "merge.opened_at")
	if err != nil {
		t.Fatalf("second refresh: %v\n%s", err, stderr)
	}
	if summary["refreshed"].(float64) != 0 || summary["to_refresh"].(float64) != 0 {
		t.Errorf("second refresh summary = %v", summary)
	}
	if got := loadBackfilled(t, root, 105, "h105"); got.Hash != after105.Hash {
		t.Error("second refresh rewrote a bundle")
	}
}

func TestEvidenceBackfillRefreshFieldsLeavesLiveBundlesAlone(t *testing.T) {
	api, _ := backfillAPI(t)
	root := t.TempDir()
	// A live bundle (not backfilled) recorded the merge without opened_at.
	live := &evidence.Bundle{
		SchemaVersion: evidence.SchemaVersion,
		ID:            evidence.BundleID("acme/widgets", 105, "h105"),
		Repo:          "acme/widgets",
		Number:        105,
		Author:        evidence.Author{Login: "alice", Kind: evidence.AuthorHuman},
		BaseSHA:       "b105",
		HeadSHA:       "h105",
		Merge:         &evidence.MergeEvent{Actor: "carol", Method: "squash", At: time.Date(2026, 2, 6, 10, 0, 0, 0, time.UTC), SHA: "m105"},
		CreatedAt:     time.Date(2026, 2, 5, 10, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 2, 6, 10, 0, 0, 0, time.UTC),
	}
	path := ghpkg.ReviewEvidencePath(root, "acme/widgets", 105, "h105")
	if err := writeBackfillBundle(path, live, nil); err != nil {
		t.Fatal(err)
	}
	before := loadBackfilled(t, root, 105, "h105")
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--until", "2026-02-06", "--root", root, "--refresh-fields", "merge.opened_at", "--skip-mergers")
	if err != nil {
		t.Fatalf("refresh: %v\n%s", err, stderr)
	}
	if summary["to_refresh"].(float64) != 0 || summary["refreshed"].(float64) != 0 || summary["skipped"].(float64) != 1 {
		t.Errorf("summary = %v", summary)
	}
	got := loadBackfilled(t, root, 105, "h105")
	if got.Backfilled || !got.Merge.OpenedAt.IsZero() {
		t.Errorf("live bundle was refreshed: %+v", got.Merge)
	}
	// Backlinks from the newly written bundles may touch the live bundle;
	// only the reverse-link lists are allowed to differ.
	if got.Merge.Method != before.Merge.Method || got.Author != before.Author {
		t.Errorf("live bundle changed: %+v", got)
	}
}

func TestEvidenceBackfillRefreshFieldsSupplementSibling(t *testing.T) {
	api, _ := backfillAPI(t)
	root := t.TempDir()
	// A live bundle without a merge was supplemented by an earlier pass whose
	// sibling record predates opened_at.
	live := &evidence.Bundle{
		SchemaVersion: evidence.SchemaVersion,
		ID:            evidence.BundleID("acme/widgets", 105, "h105"),
		Repo:          "acme/widgets",
		Number:        105,
		Author:        evidence.Author{Login: "alice", Kind: evidence.AuthorHuman},
		BaseSHA:       "b105",
		HeadSHA:       "h105",
		CreatedAt:     time.Date(2026, 2, 5, 10, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 2, 5, 10, 0, 0, 0, time.UTC),
	}
	path := ghpkg.ReviewEvidencePath(root, "acme/widgets", 105, "h105")
	if err := writeBackfillBundle(path, live, nil); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root); err != nil {
		t.Fatalf("supplement: %v\n%s", err, stderr)
	}
	sup, err := ghpkg.LoadReviewEvidence(backfillSupplementPath(path))
	if err != nil {
		t.Fatal(err)
	}
	sup.Merge.OpenedAt = time.Time{}
	if err := writeBackfillBundle(backfillSupplementPath(path), sup, nil); err != nil {
		t.Fatal(err)
	}
	summary, stderr, err := runBackfill(t, api, "--since", "2026-01-01", "--root", root, "--refresh-fields", "merge.opened_at")
	if err != nil {
		t.Fatalf("refresh: %v\n%s", err, stderr)
	}
	if summary["refreshed"].(float64) != 1 {
		t.Errorf("summary = %v", summary)
	}
	got, err := ghpkg.LoadReviewEvidence(backfillSupplementPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Merge.OpenedAt.Equal(got.CreatedAt) {
		t.Errorf("sibling opened_at = %v", got.Merge.OpenedAt)
	}
	if l := loadBackfilled(t, root, 105, "h105"); l.Backfilled || l.Merge != nil {
		t.Errorf("live bundle touched: %+v", l)
	}
}
