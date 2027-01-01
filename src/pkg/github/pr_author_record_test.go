package github

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/evidence"
)

const prAuthorTestAuditTS = "2026-12-29T13:00:00Z"

func prAuthorTestLine(action, detail, agent, repo string, target int) string {
	raw, _ := json.Marshal(map[string]any{"ts": prAuthorTestAuditTS, "user": "alice", "action": action, "detail": detail, "agent": agent, "repo": repo, "target": target})
	return string(raw) + "\n"
}

func prAuthorTestLookup(t *testing.T, lines ...string) PRAuthorLookup {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	return OpenPRAuthorLookup(path)
}

func TestPRAuthorResolve(t *testing.T) {
	reconciled := prAuthorTestLine("pr_attribution_reconciled", "repo=o/r, number=5, url=u, reconciled=true, backend=copilot, model=claude-sonnet-5.6, effort=high, copilot=GitHub Copilot CLI 1.0.129.", "", "o/r", 5)
	completed := prAuthorTestLine("relay_task_completed", "model=claude-sonnet-5.6, duration_s=600, pr_url=https://github.com/o/r/pull/5, task=ct-1, verdict=shipped", "c-1", "o/r", 4)
	declared := prAuthorTestLine("pr_author_recorded", "repo=o/r, number=5, source=declared, login=alice, agent=local, backend=claude, model=claude-opus-5", "local", "o/r", 5)
	refuted := prAuthorTestLine("pr_author_recorded", "repo=o/r, number=5, source=relay, opened_by_run=false, login=alice, backend=copilot, model=claude-sonnet-5.6", "", "o/r", 5)
	created := prAuthorTestLine("agent_pr_created", "repo=o/r, number=5, reused=false, agent=coder, backend=codex, model=gpt-6.2-sol", "coder", "o/r", 5)
	during := time.Date(2026, 12, 29, 12, 55, 0, 0, time.UTC)
	before := time.Date(2026, 12, 29, 12, 30, 0, 0, time.UTC)
	stamped := "text\n\n-- hive: backend=copilot model=claude-sonnet-5.6 effort=high"
	tests := []struct {
		name        string
		lines       []string
		openedAt    time.Time
		body        string
		wantModel   string
		wantOK      bool
		wantUnknown bool
	}{
		{name: "reconciled entry without an agent names the model when the footer is gone", lines: []string{reconciled, completed}, openedAt: during, wantModel: "claude-sonnet-5.6", wantOK: true},
		{name: "a completion alone names the model", lines: []string{completed}, openedAt: during, wantModel: "claude-sonnet-5.6", wantOK: true},
		{name: "the record outranks an edited footer", lines: []string{reconciled}, openedAt: during, body: "-- hive: backend=claude model=claude-opus-5", wantModel: "claude-sonnet-5.6", wantOK: true},
		{name: "a PR older than the run is not the run's, nor is the footer it stamped", lines: []string{reconciled, completed}, openedAt: before, body: stamped, wantUnknown: true},
		{name: "same for the new entry", lines: []string{refuted}, openedAt: before, body: stamped, wantUnknown: true},
		{name: "an author's own footer survives a refuted run", lines: []string{refuted}, openedAt: before, body: "-- hive: agent=local backend=claude model=claude-opus-5", wantModel: "claude-opus-5", wantOK: true},
		{name: "a declaration outranks the relay", lines: []string{reconciled, declared}, openedAt: during, body: stamped, wantModel: "claude-opus-5", wantOK: true},
		{name: "a hive-opened PR outranks everything", lines: []string{declared, created}, openedAt: during, wantModel: "gpt-6.2-sol", wantOK: true},
		{name: "no record falls back to the footer", body: stamped, wantModel: "claude-sonnet-5.6", wantOK: true},
		{name: "nothing at all"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta, ok, unknown := prAuthorTestLookup(t, tt.lines...).Resolve("O/R", 5, tt.openedAt, tt.body)
			if ok != tt.wantOK || unknown != tt.wantUnknown || meta.Model != tt.wantModel {
				t.Fatalf("got model=%q ok=%v unknown=%v, want %q %v %v", meta.Model, ok, unknown, tt.wantModel, tt.wantOK, tt.wantUnknown)
			}
		})
	}
}

func TestPRAuthorRelayPushed(t *testing.T) {
	openedAt := time.Date(2026, 12, 29, 12, 55, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{
			name: "current relay record",
			line: prAuthorTestLine("pr_author_recorded", "repo=o/r, number=5, source=relay, opened_by_run=true, login=alice, backend=copilot, model=claude-sonnet-5.6", "", "o/r", 5),
			want: true,
		},
		{
			name: "declared attribution",
			line: prAuthorTestLine("pr_author_recorded", "repo=o/r, number=5, source=declared, login=alice, backend=claude, model=claude-opus-5", "", "o/r", 5),
		},
		{
			name: "legacy relay reconciliation",
			line: prAuthorTestLine("pr_attribution_reconciled", "repo=o/r, number=5, url=u, reconciled=true, backend=copilot, model=claude-sonnet-5.6", "", "o/r", 5),
			want: true,
		},
		{
			name: "native hive creation",
			line: prAuthorTestLine("agent_pr_created", "repo=o/r, number=5, reused=false, agent=coder, backend=codex, model=gpt-6.2-sol", "coder", "o/r", 5),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := prAuthorTestLookup(t, tc.line).Author("o/r", 5, openedAt).RelayPushed(); got != tc.want {
				t.Fatalf("RelayPushed = %v, want %v", got, tc.want)
			}
		})
	}
}

// A relay reports its own model text. A comma in it must not create a record
// for a PR the relay did not open.
func TestPRAuthorRecordCannotBeForgedThroughTheModelText(t *testing.T) {
	forged := prAuthorTestLine("relay_task_completed", "model=x, pr_url=https://github.com/o/r/pull/99, duration_s=5, task=ct-1, verdict=idle", "c-1", "o/r", 4)
	if rec := prAuthorTestLookup(t, forged).Author("o/r", 99, time.Time{}); rec.Known {
		t.Fatalf("forged completion accepted: %+v", rec)
	}
	typed := prAuthorTestLine("pr_attribution_reconciled", "repo=o/r, number=5, model=x, repo=o/r, number=99", "", "o/r", 5)
	if rec := prAuthorTestLookup(t, typed).Author("o/r", 99, time.Time{}); rec.Known {
		t.Fatalf("forged number accepted: %+v", rec)
	}
	detail := InvocationMeta{Backend: "claude", Model: "x, number=99"}.AuditDetail("number", "5")
	if strings.Count(detail, ",") != 2 {
		t.Fatalf("reported text added an audit pair: %q", detail)
	}
}

func TestPRAuthorLogReadsAppendsAndRotatedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	line := func(n string) string {
		return `{"ts":"` + prAuthorTestAuditTS + `","action":"agent_pr_created","detail":"repo=o/r, number=` + n + `, model=m` + n + `, backend=b","agent":"coder"}` + "\n"
	}
	f, err := os.Create(strings.TrimSuffix(path, ".jsonl") + "-old.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	_, _ = zw.Write([]byte(line("1")))
	_ = zw.Close()
	_ = f.Close()
	half := line("3")[:40]
	if err := os.WriteFile(path, []byte(line("2")+half), 0o644); err != nil {
		t.Fatal(err)
	}
	known := func(n int) bool { return OpenPRAuthorLookup(path).Author("o/r", n, time.Time{}).Known }
	if !known(1) || !known(2) || known(3) {
		t.Fatalf("first read: 1=%v 2=%v 3=%v", known(1), known(2), known(3))
	}
	a, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = a.WriteString(line("3")[40:])
	_ = a.Close()
	if !known(2) || !known(3) {
		t.Fatalf("after append: 2=%v 3=%v", known(2), known(3))
	}
}

// Relay PRs were recorded as a person's: evidenceAuthor read only
// agent_pr_created, and relay entries name no agent (hivecommons/hive#28260).
func TestEvidenceAuthorForRelayPR(t *testing.T) {
	withEvidenceRoot(t)
	lines := prAuthorTestLine("pr_attribution_reconciled", "repo=o/r, number=5, reconciled=true, backend=copilot, model=claude-sonnet-5.6", "", "o/r", 5) +
		prAuthorTestLine("pr_author_recorded", "repo=o/r, number=6, source=relay, opened_by_run=false, backend=copilot, model=claude-sonnet-5.6", "", "o/r", 6)
	if err := os.WriteFile(reviewVerdictAuditPath, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	pr := &gh.PullRequest{User: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")}, CreatedAt: &gh.Timestamp{Time: time.Now()}}
	var c *Client
	want := map[int]evidence.Author{
		5: {Login: "alice", Kind: evidence.AuthorAgent, Agent: "contributor", Backend: "copilot", Model: "claude-sonnet-5.6"},
		6: {Login: "alice", Kind: evidence.AuthorHuman, Model: "unknown"},
		7: {Login: "alice", Kind: evidence.AuthorHuman},
	}
	for number, w := range want {
		if got := c.evidenceAuthorForPR("o/r", number, pr); got != w {
			t.Errorf("#%d author = %+v, want %+v", number, got, w)
		}
	}
}

// The last 100 pull requests merged in hivecommons/hive on 2026-12-29 with
// the hive's own audit entries for them, resolved the old way (footer only)
// and the new way.
func TestLastHundredMergedPRsModels(t *testing.T) {
	dir := filepath.Join("testdata", "pr_author_record")
	raw, err := os.ReadFile(filepath.Join(dir, "merged_100.json"))
	if err != nil {
		t.Fatal(err)
	}
	var prs []struct {
		Number    int       `json:"number"`
		Login     string    `json:"login"`
		CreatedAt time.Time `json:"created_at"`
		MergedAt  time.Time `json:"merged_at"`
		BodyTail  string    `json:"body_tail"`
	}
	if err := json.Unmarshal(raw, &prs); err != nil {
		t.Fatal(err)
	}
	workers := []string{"clubanderson", "Danathar", "Karibhou", "hanthor"}
	registered := func(login string) bool { return slices.Contains(workers, login) }
	c := &Client{appBotLogin: "hivecommons-hive[bot]"}
	authors := OpenPRAuthorLookup(filepath.Join(dir, "audit.jsonl"))
	type tally struct{ model, unknown, uncounted int }
	var before, after tally
	var gained, lost, left []int
	add := func(c *tally, counted bool, model string) bool {
		switch {
		case !counted:
			c.uncounted++
		case model == "" || model == "unknown" || model == "none":
			c.unknown++
		default:
			c.model++
			return true
		}
		return false
	}
	for _, p := range prs {
		pr := &gh.PullRequest{Number: gh.Ptr(p.Number), User: &gh.User{Login: gh.Ptr(p.Login)}, Body: gh.Ptr(p.BodyTail),
			CreatedAt: &gh.Timestamp{Time: p.CreatedAt}, MergedAt: &gh.Timestamp{Time: p.MergedAt}}
		footer, hasFooter := ParseAttributionTrailer(p.BodyTail)
		had := add(&before, hasFooter || registered(p.Login), footer.Model)
		rec, ok := c.attributedPRRecordFor("hivecommons/hive", pr, authors, registered)
		has := add(&after, ok, rec.HiveModel)
		switch {
		case has && !had:
			gained = append(gained, p.Number)
		case had && !has:
			lost = append(lost, p.Number)
		}
		if !ok {
			left = append(left, p.Number)
		}
	}
	t.Logf("before %+v, after %+v, gained %v, corrected to unknown %v, uncounted %v", before, after, gained, lost, left)
	if want := (tally{model: 57, unknown: 40, uncounted: 3}); before != want {
		t.Errorf("before = %+v, want %+v", before, want)
	}
	if want := (tally{model: 54, unknown: 45, uncounted: 1}); after != want {
		t.Errorf("after = %+v, want %+v", after, want)
	}
	// Two footers that were edited away are read from the log instead.
	if !slices.Equal(gained, []int{28096, 28102}) {
		t.Errorf("gained = %v", gained)
	}
	// Each of these was opened minutes before the run credited with it began.
	if slices.Sort(lost); !slices.Equal(lost, []int{28016, 28021, 28022, 28169, 28171}) {
		t.Errorf("corrected to unknown = %v", lost)
	}
	// The release-line sync a workflow opens: no worker wrote it.
	if !slices.Equal(left, []int{27877}) {
		t.Errorf("uncounted = %v", left)
	}
}

// The statistics' own entry point: a PR whose footer was edited away keeps
// the model the audit log recorded.
func TestCollectAttributedPRsReadsTheAuditLog(t *testing.T) {
	withEvidenceRoot(t)
	line := prAuthorTestLine("pr_attribution_reconciled", "repo=o/r, number=5, reconciled=true, backend=copilot, model=claude-sonnet-5.6", "", "o/r", 5)
	if err := os.WriteFile(reviewVerdictAuditPath, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	prs := collectAttributedPRsFromList("o/r", []*gh.PullRequest{{Number: gh.Ptr(5), Body: gh.Ptr("rewritten"), User: &gh.User{Login: gh.Ptr("alice")}}})
	if len(prs) != 1 || prs[0].HiveModel != "claude-sonnet-5.6" || prs[0].HiveBackend != "copilot" {
		t.Fatalf("PRs = %+v, want the recorded model", prs)
	}
}
