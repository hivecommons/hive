package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/redmain"
)

const sharedCIIssueZizmorLine = "zizmor: unit-tests.yml:45: action's hash pin has mismatched or missing version comment: tag points to commit cfdb7ed4ccc7"

// zizmorPR is a red PR shaped like projectbluefin/server on 2026-11-10:
// zizmor failing on a head whose own diff did not touch the pin.
func zizmorPR(number int, fork bool) PullRequest {
	return PullRequest{
		Repo: "widget", Number: number, CIStatus: "failure", FromFork: fork,
		FailingChecks:        []string{"zizmor"},
		CIFailureExcerpt:     sharedCIIssueZizmorLine,
		CIFailureAnnotations: sharedCIIssueZizmorLine,
	}
}

// One check red on N+ open PRs is a cluster, whoever authored them; a check
// red on fewer PRs is not; a fork-publication guard (red on every fork PR by
// design) never counts; a tripped red-main fact is a cluster even with no
// red PR.
func TestSharedCIClustersFindsCheckFailingAcrossPRs(t *testing.T) {
	both := zizmorPR(649, true)
	both.FailingChecks = []string{"zizmor", "unit"}
	both.CIFailureExcerpt = sharedCIIssueZizmorLine + "\nunit: TestBoot failed"
	both.CIFailureAnnotations = both.CIFailureExcerpt
	prs := []PullRequest{zizmorPR(642, false), zizmorPR(594, true), zizmorPR(613, true), both}
	for _, n := range []int{972, 978, 980} {
		prs = append(prs, PullRequest{
			Repo: "widget", Number: n, CIStatus: "failure", FromFork: true,
			FailingChecks:    []string{"Canary"},
			CIFailureExcerpt: "Canary: a fork pull request cannot publish the canary image",
		})
	}
	prs = append(prs, PullRequest{Repo: "widget", Number: 700, CIStatus: "success"})
	since := time.Date(2026, 11, 9, 6, 16, 0, 0, time.UTC)
	facts := map[string]*redmain.Fact{"acme/other": {Repo: "acme/other", Branch: "main", Check: "build", Since: since, RunURL: "https://github.test/acme/other/runs/1"}}
	repoKey := func(r string) string {
		if strings.Contains(r, "/") {
			return r
		}
		return "acme/" + r
	}

	got := SharedCIClusters(prs, facts, repoKey, 3)
	if len(got) != 2 {
		t.Fatalf("clusters = %+v, want zizmor on acme/widget and build on acme/other", got)
	}
	z := got[0]
	if z.Repo != "acme/widget" || z.Check != "zizmor" || z.Main != nil || z.BaseRed {
		t.Fatalf("first cluster = %+v", z)
	}
	if want := []int{594, 613, 642, 649}; len(z.PRs) != len(want) || z.PRs[0] != 594 || z.PRs[3] != 649 {
		t.Fatalf("zizmor PRs = %v, want %v", z.PRs, want)
	}
	if len(z.Excerpt) != 1 || !strings.HasPrefix(z.Excerpt[0], "unit-tests.yml:45: action's hash pin") {
		t.Fatalf("excerpt = %q, want the one distinct zizmor line without its check prefix", z.Excerpt)
	}
	m := got[1]
	if m.Repo != "acme/other" || m.Check != "build" || m.Main == nil || len(m.PRs) != 0 {
		t.Fatalf("red-main cluster = %+v", m)
	}

	body := RenderSharedCIIssueBody(z)
	for _, want := range []string{SharedCIIssueMarker, "`zizmor` check is failing on 4 open pull requests in acme/widget", "#594, #613, #642, #649", "unit-tests.yml:45", "base branch is not red"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %q:\n%s", want, body)
		}
	}
	if span, bad := bodyPlaceholder(body); bad {
		t.Fatalf("body trips the issue template guard on %q", span)
	}
	if mb := RenderSharedCIIssueBody(m); !strings.Contains(mb, "red on `main` of acme/other since 2026-11-09 06:16 UTC") || !strings.Contains(mb, "runs/1") {
		t.Fatalf("red-main body:\n%s", mb)
	}
	if line := sharedCIIssueExcerptLine("expected <some value here> got ```x```"); strings.ContainsAny(line, "<>") || strings.Contains(line, "```") {
		t.Fatalf("excerpt line not made safe: %q", line)
	}
	if title := SharedCIIssueTitle("zizmor", "acme/widget"); title != "[shared-ci] zizmor failing across acme/widget" {
		t.Fatalf("title = %q", title)
	} else if check, ok := SharedCITrackingCheck(title, "acme/widget"); !ok || check != "zizmor" {
		t.Fatalf("the title must parse as the incident the red-main breaker and the rerun sweep read: %q %v", check, ok)
	}
	if check, ok := sharedCIIncidentCheck("[scanner] [shared-ci] zizmor failing across acme/widget", "acme/widget"); !ok || check != "zizmor" {
		t.Fatalf("an agent-tagged incident title must count as the incident: %q %v", check, ok)
	}
	if _, ok := sharedCIIncidentCheck("[scanner] zizmor is red", "acme/widget"); ok {
		t.Fatal("an ordinary agent issue is not an incident")
	}
	if got := SharedCIClusters(prs, nil, repoKey, 5); len(got) != 0 {
		t.Fatalf("min 5 PRs: clusters = %+v", got)
	}
}

// A check that says its red is the pull request's own state or provider verdict
// is no shared failure, however many pull requests print it, while their other
// red checks still are (hivecommons/hive#27963).
func TestSharedCIClustersSkipsAPullRequestsOwnVerdict(t *testing.T) {
	const held = "native-queue-policy: Unhandled error: Error: #7 is held by label needs-human; not eligible for admission (PR state, not a CI failure: re-evaluated on the next synchronize, ready_for_review or hold-label change)"
	const provider = "native-queue-policy: DCO: failure on abc123 (per-PR provider verdict, not a shared CI incident: fix it on this PR; the next push re-evaluates)"
	const broken = "native-queue-policy: Unhandled error: TypeError: policy.evaluate is not a function"
	red := func(number int, line string) PullRequest {
		return PullRequest{Repo: "acme/widget", Number: number, CIStatus: "failure",
			FailingChecks: []string{"native-queue-policy"}, CIFailureExcerpt: line, CIFailureAnnotations: line}
	}
	var prs []PullRequest
	for n, line := range []string{held, held, held, provider, provider, provider} {
		prs = append(prs, red(n+1, line))
	}
	// A snapshot read back from disk keeps the excerpt only.
	restored := red(7, held)
	restored.CIFailureAnnotations = ""
	prs = append(prs, restored)
	if got := SharedCIClusters(prs, nil, nil, 3); len(got) != 0 {
		t.Fatalf("clusters = %+v, want none for per-PR verdicts", got)
	}

	for i := range prs[:3] {
		prs[i].FailingChecks = []string{"native-queue-policy", "zizmor"}
		prs[i].CIFailureExcerpt += "\n" + sharedCIIssueZizmorLine
		prs[i].CIFailureAnnotations += "\n" + sharedCIIssueZizmorLine
	}
	got := SharedCIClusters(prs, nil, nil, 3)
	if len(got) != 1 || got[0].Check != "zizmor" || len(got[0].PRs) != 3 {
		t.Fatalf("clusters = %+v, want only zizmor on the three held PRs", got)
	}

	prs = append(prs, red(8, broken), red(9, broken), red(10, broken))
	got = SharedCIClusters(prs, nil, nil, 3)
	if len(got) != 2 || got[0].Check != "native-queue-policy" || !slices.Equal(got[0].PRs, []int{8, 9, 10}) {
		t.Fatalf("clusters = %+v, want native-queue-policy on 8, 9 and 10 only, then zizmor", got)
	}
}

// A check red on the base branch is a shared failure on the base's own
// evidence (hivecommons/hive#27774): one pull request is enough, below
// min_prs and without signature agreement, while a check red on one pull
// request off the base is that pull request's own.
func TestSharedCIClustersKeepsABaseRedCheckBelowTheThreshold(t *testing.T) {
	baseRed := zizmorPR(642, false)
	baseRed.BaseRedChecks = []string{"zizmor"}
	got := SharedCIClusters([]PullRequest{baseRed}, nil, nil, 3)
	if len(got) != 1 || got[0].Check != "zizmor" || !got[0].BaseRed || got[0].Main != nil {
		t.Fatalf("clusters = %+v, want the one base-red zizmor cluster", got)
	}
	if len(got[0].PRs) != 1 || got[0].PRs[0] != 642 {
		t.Fatalf("PRs = %v, want only #642", got[0].PRs)
	}
	body := RenderSharedCIIssueBody(got[0])
	// The signature rule marked the check base red without reading a run
	// there, so the body names the shared base commit, not a red run.
	for _, want := range []string{"`zizmor` check is failing on 1 open pull request", "#642", "no run of this check was read on the base branch"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %q:\n%s", want, body)
		}
	}
	if span, bad := bodyPlaceholder(body); bad {
		t.Fatalf("body trips the issue template guard on %q", span)
	}

	// The same single PR red off the base is not a cluster.
	if got := SharedCIClusters([]PullRequest{zizmorPR(642, false)}, nil, nil, 3); len(got) != 0 {
		t.Fatalf("a single PR red off the base: clusters = %+v", got)
	}

	// min_prs PRs failing the check on different errors, the check red on the
	// base: still one incident, exactly as a red-main fact is.
	shards := []PullRequest{
		{Repo: "widget", Number: 1, CIStatus: "failure", FailingChecks: []string{"coverage"}, BaseRedChecks: []string{"coverage"}, CIFailureExcerpt: "coverage: Failing shard(s): test-rest."},
		{Repo: "widget", Number: 2, CIStatus: "failure", FailingChecks: []string{"coverage"}, BaseRedChecks: []string{"coverage"}, CIFailureExcerpt: "coverage: Failing shard(s): test-sliced."},
		{Repo: "widget", Number: 3, CIStatus: "failure", FailingChecks: []string{"coverage"}, BaseRedChecks: []string{"coverage"}, CIFailureExcerpt: "coverage: Failing shard(s): test-other."},
	}
	if got := SharedCIClusters(shards, nil, nil, 3); len(got) != 1 || !got[0].BaseRed {
		t.Fatalf("a base-red cluster needs no signature agreement: %+v", got)
	}
}

func TestSharedCIClustersRequiresOneFailureSignature(t *testing.T) {
	pr := func(number int, excerpt string) PullRequest {
		return PullRequest{
			Repo: "widget", Number: number, CIStatus: "failure",
			FailingChecks:        []string{"coverage"},
			CIFailureExcerpt:     excerpt,
			CIFailureAnnotations: excerpt,
		}
	}
	cases := []struct {
		name string
		prs  []PullRequest
		want int
	}{
		{
			name: "different shard failures are not one incident",
			prs: []PullRequest{
				pr(1, "coverage: Failing shard(s): test-rest. Coverage cannot be scored until every test shard passes; fix the failing test, not the coverage floor."),
				pr(2, "coverage: Failing shard(s): test-sliced. Coverage cannot be scored until every test shard passes; fix the failing test, not the coverage floor."),
				pr(3, "coverage: Failing shard(s): test-rest. Coverage cannot be scored until every test shard passes; fix the failing test, not the coverage floor."),
			},
			want: 0,
		},
		{
			name: "the same failure on every PR is one incident",
			prs: []PullRequest{
				pr(1, "coverage: Failing shard(s): test-rest."),
				pr(2, "coverage: Failing shard(s): test-rest."),
				pr(3, "coverage: Failing shard(s): test-rest."),
			},
			want: 1,
		},
		{
			name: "no annotations keeps the check-name rule",
			prs:  []PullRequest{pr(1, ""), pr(2, ""), pr(3, "")},
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SharedCIClusters(tc.prs, nil, nil, 3)
			if len(got) != tc.want {
				t.Fatalf("clusters = %+v, want %d", got, tc.want)
			}
		})
	}
}

// TestSharedCIClustersTellsTwoErrorsInOneCheckApart: two different errors in
// one check are two groups. The tracker lists only the pull requests with
// the dominant signature (plus those with no signature) and records that
// signature in its hidden body marker; under the threshold neither group
// files.
func TestSharedCIClustersTellsTwoErrorsInOneCheckApart(t *testing.T) {
	pr := func(number int, message string) PullRequest {
		return PullRequest{
			Repo: "widget", Number: number, CIStatus: "failure",
			FailingChecks:        []string{"docker"},
			CIFailureExcerpt:     "docker: " + message,
			CIFailureAnnotations: "docker: " + message,
		}
	}
	build := []PullRequest{pr(1, "building image failed (exit 12)"), pr(2, "building image failed (exit 31)"), pr(3, "building image failed (exit 12)")}
	publish := []PullRequest{pr(4, "publishing the image was refused"), pr(5, "publishing the image was refused"), pr(6, "publishing the image was refused")}

	// Six pull requests red on docker, three on each error: one cluster,
	// listing one group of three, not six, and recording its signature.
	// Messages differing only in numbers share it.
	got := SharedCIClusters(append(append([]PullRequest{}, build...), publish...), nil, nil, 3)
	if len(got) != 1 {
		t.Fatalf("clusters = %+v, want the one dominant error group", got)
	}
	cl := got[0]
	wantSig := askpolicy.FailureSignature("docker", "docker: building image failed (exit 12)")
	if cl.Signature != wantSig {
		t.Fatalf("signature = %q, want %q", cl.Signature, wantSig)
	}
	if len(cl.PRs) != 3 || cl.PRs[0] != 1 || cl.PRs[2] != 3 {
		t.Fatalf("PRs = %v, want the three that print the dominant error", cl.PRs)
	}
	if len(cl.Excerpt) != 2 || !strings.HasPrefix(cl.Excerpt[0], "building image failed") {
		t.Fatalf("excerpt = %q, want the dominant error's two lines", cl.Excerpt)
	}
	body := RenderSharedCIIssueBody(cl)
	if !strings.Contains(body, sharedCISignatureMarker(cl.Signature)) {
		t.Fatalf("body must record the signature in its hidden marker:\n%s", body)
	}
	if parsed := parseSharedCISignatureMarker(body); parsed != cl.Signature {
		t.Fatalf("parsed signature = %q, want %q", parsed, cl.Signature)
	}
	if strings.Contains(body, "#4") {
		t.Fatalf("body must not list the pull requests of the other error:\n%s", body)
	}

	// Two pull requests on each error (threshold 3): neither group reaches
	// it, so no tracker is filed.
	if got := SharedCIClusters([]PullRequest{build[0], build[1], publish[0], publish[1]}, nil, nil, 3); len(got) != 0 {
		t.Fatalf("two errors of two pull requests each file nothing: %+v", got)
	}

	// A pull request with no signature counts with the dominant group.
	noSig := PullRequest{Repo: "widget", Number: 7, CIStatus: "failure", FailingChecks: []string{"docker"}}
	got = SharedCIClusters([]PullRequest{build[0], build[1], noSig}, nil, nil, 3)
	if len(got) != 1 || len(got[0].PRs) != 3 || got[0].PRs[2] != 7 {
		t.Fatalf("a head with no signature counts with the dominant group: %+v", got)
	}

	// The check is red on the base branch too: that is the check's incident,
	// not one error's, so both errors' pull requests are listed and no
	// signature is recorded, even under the threshold.
	baseRed := build[0]
	baseRed.BaseRedChecks = []string{"docker"}
	got = SharedCIClusters([]PullRequest{baseRed, publish[0]}, nil, nil, 3)
	if len(got) != 1 || !got[0].BaseRed || got[0].Signature != "" || len(got[0].PRs) != 2 || len(got[0].Excerpt) != 2 {
		t.Fatalf("a base-red check lists every pull request failing it: %+v", got)
	}
}

// sharedCIIssueServer serves acme/widget's issue list and records creates
// and edits. open is what the open-issue listing returns; closed what the
// closed-issue listing returns.
type sharedCIIssueServer struct {
	mu      sync.Mutex
	open    []map[string]any
	closed  []map[string]any
	created []map[string]any
	edits   []string
}

func (s *sharedCIIssueServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/user":
			_, _ = io.WriteString(w, `{"login":"hive-bot"}`)
		case strings.Contains(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues":
			list := []map[string]any{}
			switch r.URL.Query().Get("state") {
			case "open", "":
				list = s.open
			case "closed":
				list = s.closed
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			s.created = append(s.created, req)
			_, _ = io.WriteString(w, `{"id":7701,"number":77,"html_url":"https://github.test/acme/widget/issues/77"}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/widget/issues/77":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			body, _ := req["body"].(string)
			s.edits = append(s.edits, body)
			_, _ = io.WriteString(w, `{"number":77}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// The sweep files ONE tracking issue for a settled cluster, under the title
// the agents and the red-main breaker use, then keeps that issue's body in
// step (one edit per change, none when nothing changed) and never edits an
// incident it did not file.
func TestSweepSharedCIIssuesFilesOnceThenUpdatesOwnIssue(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	tracker := NewSharedCIIssueTracker()
	t0 := time.Date(2026, 11, 10, 2, 0, 0, 0, time.UTC)
	snap := &ActionableResult{}
	snap.PRs.Items = []PullRequest{zizmorPR(594, true), zizmorPR(637, false), zizmorPR(642, false)}
	var events []SharedCIIssueEvent
	pass := func(at time.Time) {
		t.Helper()
		if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{
			Tracker: tracker, Now: func() time.Time { return at },
			Audit: func(ev SharedCIIssueEvent) { events = append(events, ev) },
		}); err != nil {
			t.Fatal(err)
		}
	}

	pass(t0)
	if len(s.created) != 0 {
		t.Fatalf("filed on first sight, before the cluster settled: %+v", s.created)
	}
	pass(t0.Add(sharedCIIssueSettle + time.Minute))
	if len(s.created) != 1 {
		t.Fatalf("creates = %d, want 1", len(s.created))
	}
	if title := s.created[0]["title"]; title != "[shared-ci] zizmor failing across acme/widget" {
		t.Fatalf("title = %v", title)
	}
	body, _ := s.created[0]["body"].(string)
	if !strings.Contains(body, SharedCIIssueMarker) || !strings.Contains(body, "#594, #637, #642") {
		t.Fatalf("body:\n%s", body)
	}
	labels, _ := json.Marshal(s.created[0]["labels"])
	if !strings.Contains(string(labels), "agent/ci-maintainer") {
		t.Fatalf("labels = %s, want the ci-maintainer lane", labels)
	}
	if len(events) != 1 || events[0].Action != "filed" || events[0].Issue != 77 {
		t.Fatalf("events = %+v", events)
	}

	// GitHub now lists the issue. The same failure costs no edit.
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": body, "user": map[string]any{"login": "hive-bot"}}}
	s.mu.Unlock()
	pass(t0.Add(time.Hour))
	if len(s.created) != 1 || len(s.edits) != 0 {
		t.Fatalf("unchanged failure: creates=%d edits=%d", len(s.created), len(s.edits))
	}

	// A fourth PR goes red: one edit, naming it.
	snap.PRs.Items = append(snap.PRs.Items, zizmorPR(645, true))
	pass(t0.Add(75 * time.Minute))
	if len(s.created) != 1 || len(s.edits) != 1 || !strings.Contains(s.edits[0], "#645") {
		t.Fatalf("grown failure: creates=%d edits=%v", len(s.created), s.edits)
	}
	if last := events[len(events)-1]; last.Action != "updated" || len(last.PRs) != 4 {
		t.Fatalf("last event = %+v", last)
	}

	// An incident an agent or a person opened is theirs: never edited,
	// never duplicated.
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": "Filed by hand.", "user": map[string]any{"login": "kylerankin"}}}
	s.mu.Unlock()
	snap.PRs.Items = append(snap.PRs.Items, zizmorPR(647, true))
	pass(t0.Add(90 * time.Minute))
	if len(s.created) != 1 || len(s.edits) != 1 {
		t.Fatalf("foreign incident: creates=%d edits=%d", len(s.created), len(s.edits))
	}
}

// One pull request red only on a base-red check files one tracker after the
// settle time, lists it, and files nothing on a second pass; the same check
// already tracked by the threshold or red-main path gets no second tracker
// (hivecommons/hive#27774).
func TestSweepSharedCIIssuesFilesOneTrackerForASingleBaseRedPR(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	tracker := NewSharedCIIssueTracker()
	t0 := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	pr := zizmorPR(594, true)
	pr.BaseRedChecks = []string{"zizmor"}
	snap := &ActionableResult{}
	snap.PRs.Items = []PullRequest{pr}
	var events []SharedCIIssueEvent
	pass := func(at time.Time) {
		t.Helper()
		if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{
			Tracker: tracker, Now: func() time.Time { return at },
			Audit: func(ev SharedCIIssueEvent) { events = append(events, ev) },
		}); err != nil {
			t.Fatal(err)
		}
	}

	pass(t0)
	if len(s.created) != 0 {
		t.Fatalf("filed on first sight, before the cluster settled: %+v", s.created)
	}
	pass(t0.Add(sharedCIIssueSettle + time.Minute))
	if len(s.created) != 1 {
		t.Fatalf("creates = %d, want 1", len(s.created))
	}
	if title := s.created[0]["title"]; title != "[shared-ci] zizmor failing across acme/widget" {
		t.Fatalf("title = %v", title)
	}
	body, _ := s.created[0]["body"].(string)
	if !strings.Contains(body, "#594") || !strings.Contains(body, "no run of this check was read on the base branch") {
		t.Fatalf("body must list the pull request and say no base run was read:\n%s", body)
	}
	if len(events) != 1 || events[0].Action != "filed" || events[0].Issue != 77 || !sharedCIIssueEventLists(events[0], 594) {
		t.Fatalf("events = %+v", events)
	}

	// GitHub now lists the tracker: a second pass files nothing and, on the
	// same failure, edits nothing — the dedup the threshold and red-main
	// paths rely on covers the base-red path too.
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": body, "user": map[string]any{"login": "hive-bot"}}}
	s.mu.Unlock()
	pass(t0.Add(time.Hour))
	if len(s.created) != 1 || len(s.edits) != 0 {
		t.Fatalf("second pass: creates=%d edits=%d, want no new tracker and no edit", len(s.created), len(s.edits))
	}
	if len(events) != 1 {
		t.Fatalf("events = %+v, want still the one filing", events)
	}
}

// sharedCIIssueEventLists reports whether ev lists pull request n.
func sharedCIIssueEventLists(ev SharedCIIssueEvent, n int) bool {
	for _, pr := range ev.PRs {
		if pr == n {
			return true
		}
	}
	return false
}

// A recently closed incident for the same check holds a new filing back; a
// red-main fact files at once (the breaker already waited) and tells the
// breaker its tracking issue.
func TestSweepSharedCIIssuesRespectsRecentCloseAndFilesRedMain(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

	since := now.Add(-30 * time.Hour)
	c.ObserveRedMain("widget", "main", map[string]redmain.RedRun{"build": {URL: "https://github.test/acme/widget/runs/9", CompletedAt: since}}, since)
	fact := c.RedMainFact("widget", now)
	if fact == nil {
		t.Fatal("red-main fact not tripped")
	}
	snap := &ActionableResult{RedMain: map[string]*redmain.Fact{"acme/widget": fact}}
	snap.PRs.Items = []PullRequest{zizmorPR(594, true), zizmorPR(637, false), zizmorPR(642, false)}

	s.closed = []map[string]any{{
		"number": 70, "title": "[shared-ci] zizmor failing across acme/widget",
		"state": "closed", "state_reason": "completed", "closed_at": now.Add(-2 * time.Hour).Format(time.RFC3339),
	}}
	res, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.created) != 1 || s.created[0]["title"] != "[shared-ci] build failing across acme/widget" {
		t.Fatalf("creates = %+v, want only the red-main build incident (zizmor closed 2h ago)", s.created)
	}
	if res.Clusters != 2 || len(res.Events) != 1 || !res.Events[0].OnMain {
		t.Fatalf("result = %+v", res)
	}
	if f := c.RedMainFact("widget", now); f == nil || f.TrackingIssue != 77 {
		t.Fatalf("red-main fact after filing = %+v, want tracking issue 77", f)
	}
}

// A tracker closed for one error does not hold back a tracker for a
// different error in the same check: the refile wait applies only when the
// closed tracker has the same signature, or either side has none.
func TestSweepSharedCIIssuesFilesNewErrorWhenOtherErrorClosedRecently(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	now := time.Date(2026, 11, 12, 6, 0, 0, 0, time.UTC)

	red := func(number int, message string) PullRequest {
		return PullRequest{
			Repo: "widget", Number: number, CIStatus: "failure",
			FailingChecks:        []string{"docker"},
			CIFailureExcerpt:     "docker: " + message,
			CIFailureAnnotations: "docker: " + message,
		}
	}
	other := RenderSharedCIIssueBody(SharedCICluster{
		Repo: "acme/widget", Check: "docker", PRs: []int{1, 2, 3},
		Signature: askpolicy.FailureSignature("docker", "docker: network is unreachable"),
	})
	s.closed = []map[string]any{{
		"number": 70, "title": "[shared-ci] docker failing across acme/widget",
		"state": "closed", "state_reason": "completed", "closed_at": now.Add(-2 * time.Hour).Format(time.RFC3339),
		"body": other,
	}}

	// Three pull requests on a different error, the other error's tracker
	// closed two hours ago: filed at once.
	snap := &ActionableResult{}
	snap.PRs.Items = []PullRequest{red(11, "disk is full"), red(12, "disk is full"), red(13, "disk is full")}
	if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{Now: func() time.Time { return now }}); err != nil {
		t.Fatal(err)
	}
	if len(s.created) != 1 {
		t.Fatalf("creates = %d, want 1: a different error in the check files at once", len(s.created))
	}
	body, _ := s.created[0]["body"].(string)
	if !strings.Contains(body, "#11, #12, #13") || !strings.Contains(body, sharedCISignatureMarker(askpolicy.FailureSignature("docker", "docker: disk is full"))) {
		t.Fatalf("body:\n%s", body)
	}

	// The same error the closed tracker carried still waits out the refile
	// period.
	s.created = nil
	snap.PRs.Items = []PullRequest{red(21, "network is unreachable"), red(22, "network is unreachable"), red(23, "network is unreachable")}
	if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{Now: func() time.Time { return now }}); err != nil {
		t.Fatal(err)
	}
	if len(s.created) != 0 {
		t.Fatalf("creates = %d, want 0: the same error recently closed waits", len(s.created))
	}
}

// The sweep remembers, on the client, the open trackers it owns and the
// pull requests their bodies list, so the red-PR enrichment can hold a
// listed pull request on its tracker without a marker
// (hivecommons/hive#27772). A tracker this pass created is remembered only
// once a later listing reads its author; an incident an agent or a person
// filed is never remembered, since anyone can open an issue with that
// title.
func TestSweepSharedCIIssuesRemembersOwnedTrackers(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	tracker := NewSharedCIIssueTracker()
	t0 := time.Date(2026, 11, 10, 2, 0, 0, 0, time.UTC)
	snap := &ActionableResult{}
	snap.PRs.Items = []PullRequest{zizmorPR(594, true), zizmorPR(637, false), zizmorPR(642, false)}
	pass := func(at time.Time) {
		t.Helper()
		if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{
			Tracker: tracker, Now: func() time.Time { return at },
		}); err != nil {
			t.Fatal(err)
		}
	}
	remembered := func() []sharedCIOwnedTracker {
		c.sharedCITrackersMu.RLock()
		defer c.sharedCITrackersMu.RUnlock()
		return append([]sharedCIOwnedTracker(nil), c.sharedCITrackers...)
	}

	pass(t0)
	pass(t0.Add(sharedCIIssueSettle + time.Minute))
	if mem := remembered(); len(mem) != 0 {
		t.Fatalf("a tracker this pass created is remembered only once a listing reads its author: %+v", mem)
	}

	body, _ := s.created[0]["body"].(string)
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": body, "user": map[string]any{"login": "hive-bot"}}}
	s.mu.Unlock()
	pass(t0.Add(time.Hour))
	mem := remembered()
	if len(mem) != 1 || mem[0].repo != "acme/widget" || mem[0].check != "zizmor" || mem[0].issue != 77 {
		t.Fatalf("remembered = %+v, want the owned zizmor tracker acme/widget#77", mem)
	}
	for _, n := range []int{594, 637, 642} {
		if !mem[0].prs[n] {
			t.Fatalf("tracker memory = %+v, want PR %d listed", mem[0].prs, n)
		}
	}

	// A fourth PR goes red: the edit that names it also updates the memory.
	snap.PRs.Items = append(snap.PRs.Items, zizmorPR(645, true))
	pass(t0.Add(75 * time.Minute))
	if mem := remembered(); len(mem) != 1 || !mem[0].prs[645] {
		t.Fatalf("tracker memory after the edit = %+v, want PR 645 listed", mem)
	}

	// An incident somebody else filed holds pull requests through the marker
	// an agent stamped only: it is not remembered.
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": "Filed by hand.", "user": map[string]any{"login": "kylerankin"}}}
	s.mu.Unlock()
	pass(t0.Add(90 * time.Minute))
	if mem := remembered(); len(mem) != 0 {
		t.Fatalf("a foreign incident must not be remembered: %+v", mem)
	}
}

// Checks failing on the same pull requests share one tracker, titled after one
// of them. That tracker covers the checks folded into it as well, or a pull
// request red on both is held on nothing and sent to a fix lane
// (hivecommons/hive#27711).
func TestSweepSharedCIIssuesHoldsFoldedChecksOnTheOneTracker(t *testing.T) {
	red := func(number int, validateError string) PullRequest {
		pr := zizmorPR(number, false)
		pr.FailingChecks = []string{"zizmor", "validate"}
		pr.CIFailureAnnotations += "\nvalidate: " + validateError
		return pr
	}
	both := func(number int) PullRequest { return red(number, "manifest is invalid") }
	otherError := red(643, "schema download was refused")
	unlisted := both(700)
	unlisted.FailingChecks = []string{"validate"}
	snap := &ActionableResult{}
	snap.PRs.Items = []PullRequest{both(594), both(637), both(642), otherError}
	body := RenderSharedCIIssueBody(SharedCICluster{Repo: "acme/widget", Check: "zizmor", PRs: []int{594, 637, 642, 643}})
	// Fails validate like the others, but the tracker does not list it yet.
	snap.PRs.Items = append(snap.PRs.Items, unlisted)

	s := &sharedCIIssueServer{open: []map[string]any{{
		"number": 77, "title": "[shared-ci] zizmor failing across acme/widget",
		"body": body, "user": map[string]any{"login": "hive-bot"},
	}}}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(s.created) != 0 {
		t.Fatalf("validate must be folded into #77, filed %+v", s.created)
	}

	ownCheck := both(594)
	ownCheck.FailingChecks = append(ownCheck.FailingChecks, "lint")
	for name, tc := range map[string]struct {
		pr   PullRequest
		want int
	}{
		"listed, red on both checks":  {both(594), 77},
		"has a red check of its own":  {ownCheck, 0},
		"different error in validate": {otherError, 0},
		"not listed on the tracker":   {unlisted, 0},
	} {
		if got := c.sharedCIOwnedTrackerForPR(&tc.pr); got != tc.want {
			t.Errorf("%s: held on #%d, want #%d", name, got, tc.want)
		}
	}
}

// hivecommons/hive#27773: the rerun sweep re-runs every PR the tracker body
// lists, so a cluster wider than the old 30-PR cap left the rest waiting
// forever. The body now lists every waiting PR up to a bound that still fits
// an issue body.
func TestRenderSharedCIIssueBodyListsEveryWaitingPR(t *testing.T) {
	prs := make([]int, 235)
	for i := range prs {
		prs[i] = 100 + i
	}
	body := RenderSharedCIIssueBody(SharedCICluster{Repo: "acme/widget", Check: "zizmor", PRs: prs})
	if !strings.Contains(body, "(235): #100, #101") || !strings.Contains(body, "#299") {
		t.Fatalf("body does not list the first 200 waiting PRs:\n%s", body)
	}
	if !strings.Contains(body, "and 35 more") || strings.Contains(body, "#300") {
		t.Fatalf("body must cap at 200 listed PRs and name the rest:\n%s", body)
	}
	if span, bad := bodyPlaceholder(body); bad {
		t.Fatalf("body trips the issue template guard on %q", span)
	}
}

// The Flow panel's Start a fix button (hivecommons/hive#28743) files the
// same tracker the sweep would, with no settling and no minimum of pull
// requests — a check red on the base is shared on the base's own evidence —
// and a second click reuses the first issue instead of filing another.
// The board reads the base's own runs, so the cluster carries
// BaseRedRunRead and the tracker body may say the base branch is red
// (hivecommons/hive#29016).
func TestEnsureSharedCIIssue(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	pr := zizmorPR(594, true)
	pr.BaseRedChecks = []string{"zizmor"}
	cl := SharedCICluster{Repo: "acme/widget", Check: "zizmor", BaseRed: true, BaseRedRunRead: true, PRs: []int{594}}

	// No tracker open: the click files one, labelled with the lane the fix
	// is routed to.
	res, err := c.EnsureSharedCIIssue(context.Background(), cl)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "filed" || res.Issue != 77 || len(s.created) != 1 {
		t.Fatalf("first click = %+v, creates = %d", res, len(s.created))
	}
	if title := s.created[0]["title"]; title != "[shared-ci] zizmor failing across acme/widget" {
		t.Fatalf("title = %v", title)
	}
	body, _ := s.created[0]["body"].(string)
	if !strings.Contains(body, "red on the base branch") || !strings.Contains(body, "#594") {
		t.Fatalf("body:\n%s", body)
	}
	labels, _ := json.Marshal(s.created[0]["labels"])
	if !strings.Contains(string(labels), "agent/ci-maintainer") {
		t.Fatalf("labels = %s, want the ci-maintainer lane", labels)
	}

	// The second click finds the open tracker and reuses it: no second issue.
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": body, "user": map[string]any{"login": "hive-bot"}}}
	s.mu.Unlock()
	res, err = c.EnsureSharedCIIssue(context.Background(), cl)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "reused" || res.Issue != 77 || len(s.created) != 1 {
		t.Fatalf("second click = %+v, creates = %d, want the same issue reused", res, len(s.created))
	}

	// A grown failure is brought up to date, still without a second issue.
	snapPR := zizmorPR(645, true)
	snapPR.BaseRedChecks = []string{"zizmor"}
	cl.PRs = []int{594, 645}
	res, err = c.EnsureSharedCIIssue(context.Background(), cl)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "updated" || res.Issue != 77 || len(s.created) != 1 || len(s.edits) != 1 || !strings.Contains(s.edits[0], "#645") {
		t.Fatalf("grown failure = %+v, creates = %d, edits = %v", res, len(s.created), s.edits)
	}

	// An incident someone else opened is theirs: reused, never edited or
	// duplicated.
	s.mu.Lock()
	s.open = []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "body": "Filed by hand.", "user": map[string]any{"login": "kylerankin"}}}
	s.mu.Unlock()
	if res, err = c.EnsureSharedCIIssue(context.Background(), cl); err != nil || res.Action != "reused" || res.Issue != 77 || len(s.created) != 1 || len(s.edits) != 1 {
		t.Fatalf("foreign incident = %+v (%v), creates = %d, edits = %v", res, err, len(s.created), s.edits)
	}

	// A recently closed incident is not re-filed: the note says so.
	s.mu.Lock()
	s.open, s.closed = nil, []map[string]any{{"number": 77, "title": "[shared-ci] zizmor failing across acme/widget", "state_reason": "not_planned",
		"closed_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)}}
	s.mu.Unlock()
	res, err = c.EnsureSharedCIIssue(context.Background(), cl)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "not-filed" || res.Issue != 0 || len(s.created) != 1 {
		t.Fatalf("recently closed = %+v, creates = %d, want nothing filed", res, len(s.created))
	}

	// A cluster without a repository or check is a caller's mistake.
	if _, err := c.EnsureSharedCIIssue(context.Background(), SharedCICluster{Check: "zizmor"}); err == nil {
		t.Fatal("a cluster with no repository must be refused")
	}
}

// The Flow panel reads the trackers the sweep remembers to know a fix is
// already under way before the red-main breaker trips
// (hivecommons/hive#28743): the lookup makes no GitHub call and matches the
// repository and check without case.
func TestOpenSharedCITracker(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if n := c.OpenSharedCITracker("acme/widget", "zizmor"); n != 0 {
		t.Fatalf("nothing read yet: %d", n)
	}
	open := map[string]map[string]*gh.Issue{"acme/widget": {
		"zizmor": {Number: gh.Ptr(77), Title: gh.Ptr("[shared-ci] zizmor failing across acme/widget"), Body: gh.Ptr(SharedCIIssueMarker), User: &gh.User{Login: gh.Ptr("hive-bot")}},
	}}
	c.rememberSharedCITrackers(open, nil)
	if n := c.OpenSharedCITracker("ACME/Widget", "Zizmor"); n != 77 {
		t.Fatalf("tracker = %d, want 77 matched without case", n)
	}
	if n := c.OpenSharedCITracker("acme/widget", "lint"); n != 0 {
		t.Fatalf("another check's tracker = %d, want none", n)
	}
	if n := c.OpenSharedCITracker("acme/other", "zizmor"); n != 0 {
		t.Fatalf("another repository's tracker = %d, want none", n)
	}
}

// A credit line is in each PR's own commit messages: four PRs failing the AI
// credit check are no shared CI failure, while an ordinary check still is
// (#29016).
func TestSharedCIClustersSkipsTheAICreditCheck(t *testing.T) {
	var prs []PullRequest
	for n := 1; n <= 4; n++ {
		prs = append(prs, PullRequest{Repo: "acme/widget", Number: n, CIStatus: "failure",
			FailingChecks: []string{AICreditCheck, "unit"}})
	}
	got := SharedCIClusters(prs, nil, nil, 3)
	if len(got) != 1 || got[0].Check != "unit" {
		t.Fatalf("clusters = %+v, want only unit", got)
	}
}

// A squash sign-off check failing on a credit line in each PR's own commit
// messages is no shared CI failure either, while the same check failing for
// another reason still is (#29016): the tracker that would hold such PRs for
// a repair that cannot come never opens.
func TestSharedCIClustersSkipsCreditLineFailuresOfTheSquashSignoffCheck(t *testing.T) {
	var prs []PullRequest
	for n := 11; n <= 16; n++ {
		pr := zizmorPR(n, false)
		pr.FailingChecks = []string{SquashSignoffCheck, "unit"}
		prs = append(prs, pr)
	}
	// 11-13 fail the check on a credit line in their own commit messages;
	// 14-16 fail it for a reason a repair on the base could clear.
	for _, n := range []int{11, 12, 13} {
		prs[n-11].AICreditLineChecks = []string{SquashSignoffCheck}
	}
	got := SharedCIClusters(prs, nil, nil, 3)
	if len(got) != 2 {
		t.Fatalf("clusters = %+v, want the squash sign-off check and unit", got)
	}
	for _, cl := range got {
		if cl.Check == SquashSignoffCheck && !slices.Equal(cl.PRs, []int{14, 15, 16}) {
			t.Fatalf("squash sign-off cluster = %+v, want only the PRs without a credit line", cl)
		}
	}
}

// A tracker may call the base branch red only when a run on it was read: the
// signature rule marks a check base red with no base read at all, and the
// tracker body must not claim a red run for it (#29016).
func TestRenderSharedCIIssueBodyNamesTheBaseRunOnlyWhenRead(t *testing.T) {
	sig := SharedCICluster{Repo: "acme/widget", Check: "zizmor", PRs: []int{594, 637}, BaseRed: true}
	if body := RenderSharedCIIssueBody(sig); strings.Contains(body, "red on the base branch") || strings.Contains(body, "is red too") {
		t.Fatalf("body claims a red base run that was not read:\n%s", body)
	} else if !strings.Contains(body, "no run of this check was read on the base branch") {
		t.Fatalf("body does not say no base run was read:\n%s", body)
	}
	read := sig
	read.BaseRedRunRead = true
	body := RenderSharedCIIssueBody(read)
	if !strings.Contains(body, "red on the base branch") || !strings.Contains(body, "is red too") {
		t.Fatalf("body must name the red base run it read:\n%s", body)
	}
	if span, bad := bodyPlaceholder(body); bad {
		t.Fatalf("body trips the issue template guard on %q", span)
	}
}

// The PR whose failing check is a credit line in its own commit messages
// stays with whoever may rewrite them: an open tracker that lists it and
// covers the check does not hold it (#29016).
func TestSharedCIOwnedTrackerForPRKeepsACreditLineFailureWithItsAuthor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.sharedCITrackersMu.Lock()
	c.sharedCITrackers = []sharedCIOwnedTracker{{repo: "acme/widget", check: strings.ToLower(SquashSignoffCheck), issue: 77, prs: map[int]bool{594: true}}}
	c.sharedCITrackersMu.Unlock()

	credit := zizmorPR(594, false)
	credit.FailingChecks = []string{SquashSignoffCheck}
	credit.AICreditLineChecks = []string{SquashSignoffCheck}
	if got := c.sharedCIOwnedTrackerForPR(&credit); got != 0 {
		t.Fatalf("a credit line failure is held on tracker #%d, want none", got)
	}
	other := zizmorPR(594, false)
	other.FailingChecks = []string{SquashSignoffCheck}
	if got := c.sharedCIOwnedTrackerForPR(&other); got != 77 {
		t.Fatalf("the same check failing for a shared reason must stay held on #%d, got #%d", 77, got)
	}
}
