package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

type dupFixComment struct {
	Body      string
	Author    string // "" defaults to the hive's own App login
	CreatedAt time.Time
}

type dupFixReview struct {
	State     string // APPROVED / CHANGES_REQUESTED / COMMENTED
	CommitSHA string // "" means the PR's own head
	At        time.Time
	// Association is the reviewer's author_association; "" serves NONE, the
	// verdict of a GitHub user with no standing relationship to the repo.
	Association string
}

type dupFixPR struct {
	Number    int
	Base      string // base branch; "" means main
	Body      string
	Author    string
	Human     bool // carries author/human
	CreatedAt time.Time
	UpdatedAt time.Time
	Checks    string // "green", "red", "pending", "" (none)
	Comments  []dupFixComment
	Labels    []string
	// Readiness scoring.
	Mergeable    bool
	ChangedFiles int
	Additions    int
	Deletions    int
	Reviews      []dupFixReview
	// ReopenedAt, when nonzero, is a reopened timeline event on the PR.
	ReopenedAt time.Time
	// Closed, when true, keeps the PR out of the open listing and answers
	// its single-PR read with state closed (an announced keeper that has
	// since closed without merging).
	Closed bool
	// HeadAt is the head commit's committer date the commits endpoint
	// answers; zero serves a commit with no date. The mutual-hold
	// arbitration's newest-head tie-break reads it.
	HeadAt time.Time
}

func (p dupFixPR) baseRef() string {
	if p.Base == "" {
		return "main"
	}
	return p.Base
}

type dupFixObs struct {
	mu       sync.Mutex
	comments map[int][]string
	labels   map[int][]string
	closed   []int
	pulls    int
	// edits maps a comment id to the body it was PATCHed to, so a second
	// sweep reads the rewritten notice the way the forge serves it.
	edits map[int]string
}

// dupFixClosed reports whether n was closed through the issues PATCH
// endpoint, so the open-PR listing can stop serving it the way the forge
// does.
func (o *dupFixObs) dupFixClosed(n int) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.closed {
		if c == n {
			return true
		}
	}
	return false
}

func dupFixServer(t *testing.T, prs []dupFixPR, issueState string) (*httptest.Server, *dupFixObs) {
	t.Helper()
	obs := &dupFixObs{comments: map[int][]string{}, labels: map[int][]string{}, edits: map[int]string{}}
	byNum := map[int]dupFixPR{}
	for _, pr := range prs {
		byNum[pr.Number] = pr
	}
	prJSON := func(pr dupFixPR, full bool) map[string]any {
		labels := []map[string]any{}
		if pr.Human {
			labels = append(labels, map[string]any{"name": duplicateFixHumanLabel})
		}
		for _, l := range pr.Labels {
			labels = append(labels, map[string]any{"name": l})
		}
		userType := "User"
		if strings.HasSuffix(pr.Author, "[bot]") {
			userType = "Bot"
		}
		state := "open"
		if pr.Closed {
			state = "closed"
		}
		out := map[string]any{
			"number": pr.Number, "state": state, "title": fmt.Sprintf("fix %d", pr.Number), "body": pr.Body,
			"html_url":   fmt.Sprintf("https://github.com/o/r/pull/%d", pr.Number),
			"created_at": pr.CreatedAt.UTC().Format(time.RFC3339),
			"updated_at": pr.UpdatedAt.UTC().Format(time.RFC3339),
			"user":       map[string]any{"login": pr.Author, "type": userType},
			"head":       map[string]any{"sha": fmt.Sprintf("sha%d", pr.Number)},
			"base":       map[string]any{"ref": pr.baseRef()},
			"labels":     labels,
		}
		if full {
			out["changed_files"] = pr.ChangedFiles
			out["additions"] = pr.Additions
			out["deletions"] = pr.Deletions
			out["mergeable"] = pr.Mergeable
		}
		return out
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/pulls", func(w http.ResponseWriter, r *http.Request) {
		obs.mu.Lock()
		obs.pulls++
		obs.mu.Unlock()
		out := []map[string]any{}
		for _, pr := range prs {
			if pr.Closed || obs.dupFixClosed(pr.Number) {
				continue
			}
			out = append(out, prJSON(pr, false))
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/repos/o/r/pulls/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/repos/o/r/pulls/")
		parts := strings.Split(rest, "/")
		var n int
		fmt.Sscanf(parts[0], "%d", &n)
		pr, ok := byNum[n]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(prJSON(pr, true))
		case len(parts) == 2 && parts[1] == "reviews" && r.Method == http.MethodGet:
			out := []map[string]any{}
			for i, rv := range pr.Reviews {
				sha := rv.CommitSHA
				if sha == "" {
					sha = fmt.Sprintf("sha%d", pr.Number)
				}
				assoc := rv.Association
				if assoc == "" {
					assoc = "NONE"
				}
				out = append(out, map[string]any{"id": i + 1, "state": rv.State, "commit_id": sha,
					"submitted_at": rv.At.UTC().Format(time.RFC3339), "author_association": assoc})
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			t.Errorf("unexpected pulls request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("/repos/o/r/issues/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues/")
		parts := strings.Split(rest, "/")
		// A comment edit (the arbitration rewriting a notice in place):
		// PATCH /repos/o/r/issues/comments/<id>. Comment ids are unique
		// across PRs, so the edit lands on the one comment it names.
		if parts[0] == "comments" && len(parts) == 2 && r.Method == http.MethodPatch {
			var id int
			fmt.Sscanf(parts[1], "%d", &id)
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			obs.mu.Lock()
			obs.edits[id] = body.Body
			obs.mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
			return
		}
		var n int
		fmt.Sscanf(parts[0], "%d", &n)
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": issueState})
		case len(parts) == 1 && r.Method == http.MethodPatch:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["state"] == "closed" {
				obs.mu.Lock()
				obs.closed = append(obs.closed, n)
				obs.mu.Unlock()
			}
			_, _ = io.WriteString(w, `{}`)
		case parts[1] == "comments" && r.Method == http.MethodGet:
			commentUser := func(author string) map[string]any {
				userType := "Bot"
				if !strings.HasSuffix(author, "[bot]") {
					userType = "User"
				}
				return map[string]any{"login": author, "type": userType}
			}
			out := []map[string]any{}
			obs.mu.Lock()
			existing := append([]dupFixComment{}, byNum[n].Comments...)
			posted := append([]string{}, obs.comments[n]...)
			edits := map[int]string{}
			for id, body := range obs.edits {
				edits[id] = body
			}
			obs.mu.Unlock()
			// ids are unique across PRs (n*10000 + index) so a comment edit
			// can name exactly one comment.
			for i, c := range existing {
				author := c.Author
				if author == "" {
					author = "hive-app[bot]"
				}
				id := n*10000 + i + 1
				body := c.Body
				if edited, ok := edits[id]; ok {
					body = edited
				}
				out = append(out, map[string]any{"id": id, "body": body,
					"created_at": c.CreatedAt.UTC().Format(time.RFC3339), "user": commentUser(author)})
			}
			// Comments the client posts land under the hive's own App login,
			// the way the forge attributes them.
			for i, body := range posted {
				out = append(out, map[string]any{"id": 1000000 + i, "body": body,
					"created_at": time.Now().UTC().Format(time.RFC3339), "user": commentUser("hive-app[bot]")})
			}
			_ = json.NewEncoder(w).Encode(out)
		case parts[1] == "comments" && r.Method == http.MethodPost:
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			obs.mu.Lock()
			obs.comments[n] = append(obs.comments[n], body.Body)
			obs.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":99}`)
		case parts[1] == "labels" && r.Method == http.MethodPost:
			var names []string
			_ = json.NewDecoder(r.Body).Decode(&names)
			obs.mu.Lock()
			obs.labels[n] = append(obs.labels[n], names...)
			obs.mu.Unlock()
			_, _ = io.WriteString(w, `[]`)
		case parts[1] == "timeline" && r.Method == http.MethodGet:
			events := []map[string]any{}
			if at := byNum[n].ReopenedAt; !at.IsZero() {
				events = append(events, map[string]any{"event": "reopened", "created_at": at.UTC().Format(time.RFC3339)})
			}
			_ = json.NewEncoder(w).Encode(events)
		default:
			t.Errorf("unexpected issues request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("/repos/o/r/commits/", func(w http.ResponseWriter, r *http.Request) {
		sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/commits/"), "/check-runs")
		var n int
		fmt.Sscanf(sha, "sha%d", &n)
		// A bare commit read (the arbitration dating a head for its
		// newest-head tie-break) answers the commit object; everything else
		// on this path is the check-run rollup.
		if !strings.HasSuffix(r.URL.Path, "/check-runs") {
			commit := map[string]any{"message": "fix"}
			if !byNum[n].HeadAt.IsZero() {
				commit["committer"] = map[string]any{"date": byNum[n].HeadAt.UTC().Format(time.RFC3339)}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "commit": commit})
			return
		}
		runs := []map[string]any{}
		switch byNum[n].Checks {
		case "green":
			runs = append(runs, map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "success"})
		case "red":
			runs = append(runs, map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "failure"})
		case "pending":
			runs = append(runs, map[string]any{"id": 1, "name": "build", "status": "in_progress"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
	})
	mux.HandleFunc("/repos/o/r/labels/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"name":"x"}`)
	})
	// GET /user answers 403 the way it structurally does for tokens that
	// carry no user identity, so a test client with no account configured
	// cannot name its own accounts (knowsOwnAccounts false).
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
	return httptest.NewServer(mux), obs
}

var dupT0 = time.Date(2026, 10, 27, 1, 0, 0, 0, time.UTC)

func dupNow() time.Time { return dupT0.Add(2 * time.Hour) }

func TestDecideDuplicateFix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts DuplicateFixFacts
		want  DuplicateFixVerdict
	}{
		{"keeper green, loser green", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksGreen, LaterChecks: DuplicateFixChecksGreen}, DuplicateFixVerdictClose},
		{"keeper pending, loser green", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksPending, LaterChecks: DuplicateFixChecksGreen}, DuplicateFixVerdictClose},
		{"keeper red, loser pending", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksRed, LaterChecks: DuplicateFixChecksPending}, DuplicateFixVerdictClose},
		{"keeper red, loser green", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksRed, LaterChecks: DuplicateFixChecksGreen}, DuplicateFixVerdictEscalate},
		{"keeper stale, loser green", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksGreen, EarlierStale: true, LaterChecks: DuplicateFixChecksGreen}, DuplicateFixVerdictEscalate},
		{"human loser", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksGreen, LaterChecks: DuplicateFixChecksGreen, LaterHuman: true}, DuplicateFixVerdictCommentOnly},
		{"human loser, keeper red", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksRed, LaterChecks: DuplicateFixChecksGreen, LaterHuman: true}, DuplicateFixVerdictEscalate},
		{"relay loser", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksGreen, LaterChecks: DuplicateFixChecksRed, LaterRelay: true}, DuplicateFixVerdictCommentOnly},
		{"relay loser, keeper red", DuplicateFixFacts{EarlierChecks: DuplicateFixChecksRed, LaterChecks: DuplicateFixChecksGreen, LaterRelay: true}, DuplicateFixVerdictEscalate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideDuplicateFix(tc.facts); got != tc.want {
				t.Fatalf("verdict = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDuplicateFixBetter(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b DuplicateFixCandidate
		want bool
	}{
		{"merge labels beat green checks", DuplicateFixCandidate{Number: 1, MergeLabels: true}, DuplicateFixCandidate{Number: 2, Green: true}, true},
		{"green checks lose to merge labels", DuplicateFixCandidate{Number: 1, Green: true}, DuplicateFixCandidate{Number: 2, MergeLabels: true}, false},
		{"head approval beats green checks", DuplicateFixCandidate{Number: 1, Approved: true}, DuplicateFixCandidate{Number: 2, Green: true}, true},
		{"green beats pending on mergeability", DuplicateFixCandidate{Number: 1, Green: true}, DuplicateFixCandidate{Number: 2, Green: true, Mergeable: true}, false},
		{"mergeable and fresh beats green alone", DuplicateFixCandidate{Number: 1, Green: true, Mergeable: true}, DuplicateFixCandidate{Number: 2, Green: true}, true},
		{"more complete wins between same-aged equals", DuplicateFixCandidate{Number: 1, Complete: 5, CreatedAt: dupT0}, DuplicateFixCandidate{Number: 2, Complete: 2, CreatedAt: dupT0}, true},
		{"older beats the more complete later one", DuplicateFixCandidate{Number: 1, Complete: 5, CreatedAt: dupT0}, DuplicateFixCandidate{Number: 2, Complete: 10 * duplicateFixCompleteCap, CreatedAt: dupT0.Add(time.Minute)}, true},
		{"completeness past the cap ties and falls to the number", DuplicateFixCandidate{Number: 1, Complete: duplicateFixCompleteCap + 1, CreatedAt: dupT0}, DuplicateFixCandidate{Number: 2, Complete: 10 * duplicateFixCompleteCap, CreatedAt: dupT0}, true},
		{"completeness under the cap still orders same-aged equals", DuplicateFixCandidate{Number: 1, Complete: duplicateFixCompleteCap - 1, CreatedAt: dupT0}, DuplicateFixCandidate{Number: 2, Complete: duplicateFixCompleteCap, CreatedAt: dupT0}, false},
		{"older wins between equals", DuplicateFixCandidate{Number: 2, CreatedAt: dupT0}, DuplicateFixCandidate{Number: 1, CreatedAt: dupT0.Add(time.Minute)}, true},
		{"lower number breaks a full tie", DuplicateFixCandidate{Number: 1}, DuplicateFixCandidate{Number: 2}, true},
		{"one missing creation date falls to the number", DuplicateFixCandidate{Number: 2, CreatedAt: dupT0}, DuplicateFixCandidate{Number: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DuplicateFixBetter(tc.a, tc.b); got != tc.want {
				t.Fatalf("DuplicateFixBetter(a=%+v, b=%+v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestSweepDuplicateFixPRs_EarlierGreenWinsLaterClosedOnce(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 14775, Body: "Fixes #14766", Author: "clubanderson", Human: true, CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		// A relay contributor's agent run (author/clanker) under a person's login.
		{Number: 14780, Body: "Fixes #14766", Author: "thatguywob", Labels: []string{"author/clanker"}, CreatedAt: dupT0.Add(9 * time.Minute), UpdatedAt: dupT0.Add(9 * time.Minute), Checks: "green"},
		{Number: 14771, Body: "Fixes #14763", Author: "clubanderson", Human: true, CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 14776, Body: "Fixes #14763", Author: "hive-app[bot]", CreatedAt: dupT0.Add(2 * time.Minute), UpdatedAt: dupT0.Add(2 * time.Minute), Checks: "pending"},
		{Number: 14790, Body: "Fixes #14700", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")

	var audited []DuplicateFixEvent
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow, Audit: func(e DuplicateFixEvent) { audited = append(audited, e) }})
	if err != nil {
		t.Fatalf("SweepDuplicateFixPRs: %v", err)
	}
	if res.Pairs != 2 || len(res.Closed) != 2 || len(res.Commented) != 0 || len(res.Escalated) != 0 {
		t.Fatalf("result = %+v, want two pairs both closed", res)
	}
	if len(obs.closed) != 2 || obs.closed[0] != 14776 || obs.closed[1] != 14780 {
		t.Fatalf("closed = %v, want [14776 14780]", obs.closed)
	}
	want := "Superseded by #14775 (fix for #14766). Closing as duplicate."
	if cs := obs.comments[14780]; len(cs) != 1 || !strings.Contains(cs[0], want) {
		t.Fatalf("comments on 14780 = %v, want exactly one: %q", cs, want)
	}
	if got := obs.labels[14780]; len(got) != 1 || got[0] != SupersededLabel {
		t.Fatalf("labels on 14780 = %v, want [%s]", got, SupersededLabel)
	}
	if len(obs.comments[14775])+len(obs.comments[14771])+len(obs.comments[14790]) != 0 {
		t.Fatal("keepers and the lone PR must be untouched")
	}
	if len(parkedPRs(rec)) != 0 {
		t.Fatalf("parked = %v, want none", parkedPRs(rec))
	}
	for _, e := range audited {
		if e.Action != DuplicateFixActionClosed || !strings.HasPrefix(e.Reason, "duplicate-of:") || e.KeeperPR == 0 {
			t.Fatalf("audit event %+v lacks the duplicate-of:<keeper> reason", e)
		}
	}
	if audited[1].Reason != "duplicate-of:14775" || audited[1].Issue != 14766 {
		t.Fatalf("audit = %+v", audited[1])
	}
	if res.Actions() != 2 {
		t.Fatalf("Actions = %d", res.Actions())
	}

	// Second sweep: the losers are closed, so the listing no longer carries
	// them and nothing is written.
	res, err = c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || len(obs.closed) != 2 || len(obs.comments[14780]) != 1 {
		t.Fatalf("second sweep = %+v closed=%v comments=%v, want idempotent", res, obs.closed, obs.comments[14780])
	}
}

// hivecommons/hive#26367: the red older PR loses the readiness pick to the
// green later one, so the pick is made instead of parking the pair.
func TestSweepDuplicateFixPRs_EarlierRedLaterGreenClosesEarlier(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "red"},
		{Number: 20, Body: "Closes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 10 || res.Closed[0].KeeperPR != 20 || res.Closed[0].Reason != "duplicate-of:20" {
		t.Fatalf("closed = %+v, want #10 closed as duplicate of the green #20", res.Closed)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 10 {
		t.Fatalf("closed = %v, want [10]", obs.closed)
	}
	if cs := obs.comments[10]; len(cs) != 1 || !strings.Contains(cs[0], "Superseded by #20 (fix for #1)") {
		t.Fatalf("comments on 10 = %v", cs)
	}
	if len(parkedPRs(rec)) != 0 {
		t.Fatalf("parked = %v, want none: the pick is mechanical", parkedPRs(rec))
	}
	if len(obs.comments[20]) != 0 {
		t.Fatalf("keeper must be untouched, comments = %v", obs.comments[20])
	}
}

// hivecommons/hive#26367 (pluk 707): a stale older PR loses the readiness
// pick to a green, freshly updated later one.
func TestSweepDuplicateFixPRs_EarlierStaleLaterGreenClosesEarlier(t *testing.T) {
	stale := dupNow().Add(-DuplicateFixStaleAfter - time.Minute)
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: stale, UpdatedAt: stale, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 10 || len(obs.closed) != 1 || obs.closed[0] != 10 {
		t.Fatalf("res=%+v closed=%v, want the stale #10 closed", res, obs.closed)
	}
	if len(parkedPRs(rec)) != 0 {
		t.Fatalf("parked = %v, want none: the pick is mechanical", parkedPRs(rec))
	}
	if cs := obs.comments[10]; len(cs) != 1 || !strings.Contains(cs[0], "Superseded by #20 (fix for #1)") {
		t.Fatalf("comments on 10 = %v", cs)
	}
}

// hivecommons/hive#26367: the survivor is the most ready PR, so a later PR
// with merge labels or a trusted approving head review wins over an
// equal-but-older one, and the more complete diff wins only between
// same-aged PRs (the raw diff size is untrusted — anyone can pad — so it
// never overrides age).
func TestSweepDuplicateFixPRs_ReadinessPicksSurvivor(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    dupFixPR // the older PR
		b    dupFixPR // the PR that should win
	}{
		{
			name: "merge labels win",
			a:    dupFixPR{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true},
			b:    dupFixPR{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", Labels: []string{"lgtm"}, CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true},
		},
		{
			name: "approving head review wins",
			a:    dupFixPR{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true},
			b: dupFixPR{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true,
				Reviews: []dupFixReview{{State: "APPROVED", At: dupT0.Add(30 * time.Minute), Association: "COLLABORATOR"}}},
		},
		{
			name: "more complete diff wins between same-aged PRs",
			a:    dupFixPR{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true, ChangedFiles: 1, Additions: 10},
			b:    dupFixPR{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0.Add(time.Minute), Checks: "green", Mergeable: true, ChangedFiles: 3, Additions: 40, Deletions: 5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, obs := dupFixServer(t, []dupFixPR{tc.a, tc.b}, "open")
			defer srv.Close()
			c, _ := newSupersessionTestClient(t, srv, "o", "r")
			res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Closed) != 1 || res.Closed[0].Number != tc.a.Number || res.Closed[0].KeeperPR != tc.b.Number {
				t.Fatalf("closed = %+v, want the older #%d closed as duplicate of the readier #%d", res.Closed, tc.a.Number, tc.b.Number)
			}
			if len(obs.closed) != 1 || obs.closed[0] != tc.a.Number {
				t.Fatalf("closed = %v, want [%d]", obs.closed, tc.a.Number)
			}
			if cs := obs.comments[tc.a.Number]; len(cs) != 1 || !strings.Contains(cs[0], fmt.Sprintf("Superseded by #%d (fix for #1)", tc.b.Number)) {
				t.Fatalf("comments on %d = %v", tc.a.Number, cs)
			}
		})
	}
}

// hivecommons/hive#26367 (review, security): an approving review any GitHub
// user can leave without write access must not buy readiness on the keeper
// pick — the pick decides which PR the hive closes. Only a review from a
// reviewer with a standing relationship to the repository counts, so a
// second-account approval on the later PR does not displace the older one.
func TestSweepDuplicateFixPRs_UntrustedApprovalDoesNotWinPick(t *testing.T) {
	for _, tc := range []struct {
		name        string
		association string
		keeper      int // the PR that must stay open
	}{
		{"second-account approval", "NONE", 10},
		{"first-time contributor approval", "FIRST_TIME_CONTRIBUTOR", 10},
		{"collaborator approval", "COLLABORATOR", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, obs := dupFixServer(t, []dupFixPR{
				{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true},
				{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true,
					Reviews: []dupFixReview{{State: "APPROVED", At: dupT0.Add(30 * time.Minute), Association: tc.association}}},
			}, "open")
			defer srv.Close()
			c, _ := newSupersessionTestClient(t, srv, "o", "r")
			res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
			if err != nil {
				t.Fatal(err)
			}
			loser := 30 - tc.keeper
			if len(res.Closed) != 1 || res.Closed[0].Number != loser || res.Closed[0].KeeperPR != tc.keeper {
				t.Fatalf("closed = %+v, want #%d closed as duplicate of #%d", res.Closed, loser, tc.keeper)
			}
			if len(obs.closed) != 1 || obs.closed[0] != loser {
				t.Fatalf("closed = %v, want [%d]", obs.closed, loser)
			}
		})
	}
}

// hivecommons/hive#26367 (review, security): the completeness score is
// changed files plus diff lines, a signal any GitHub user can manufacture by
// padding, so it is demoted below age (and capped for the tie-break): a
// padded later PR cannot displace the older real fix.
func TestSweepDuplicateFixPRs_PaddedDiffDoesNotWinPick(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Mergeable: true,
			ChangedFiles: 2, Additions: 40, Deletions: 5},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true,
			ChangedFiles: 900, Additions: 90 * duplicateFixCompleteCap, Deletions: 900},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 20 || res.Closed[0].KeeperPR != 10 {
		t.Fatalf("closed = %+v, want the padded #20 closed as duplicate of the real fix #10", res.Closed)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 20 {
		t.Fatalf("closed = %v, want [20]", obs.closed)
	}
}

// hivecommons/hive#26367 (review, security): on a hive that cannot name its
// own accounts, markerAuthorTrusted's legacy any-author fallback still lets
// a forged marker suppress the pair (the merge-base behaviour), but the
// announced-close retry must not turn it into a close-directing primitive:
// the notice's authorship cannot be verified, so the close is left
// unfinished.
func TestSweepDuplicateFixPRs_UnverifiedNoticeDirectsNoClose(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Author: "mallory", Body: RenderDuplicateFixComment(999, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	// No App login configured and /user answers 403, so the client cannot
	// name its own accounts and cannot attribute the notice.
	c := newTestClient(t, srv, "o", []string{"r"})
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[20]) != 0 || len(obs.labels[20]) != 0 {
		t.Fatalf("res=%+v closed=%v comments=%v labels=%v, want the unverified announced close left unfinished",
			res, obs.closed, obs.comments[20], obs.labels[20])
	}
}

// hivecommons/hive#26367: when the readiness pick keeps a PR for its merge
// labels while its checks are red or stale against a green loser, the owner
// still picks — the escalate verdict, with its own notice flavour, park and
// release path.
func TestSweepDuplicateFixPRs_LabeledKeeperVsGreenLoserEscalates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keeper dupFixPR
		want   string
		note   string
	}{
		{
			name:   "labeled red keeper",
			keeper: dupFixPR{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", Labels: []string{"lgtm"}, CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "red"},
			want:   "keeper-red-loser-green",
			note:   "The hive kept #10 but its checks are red",
		},
		{
			name: "labeled stale keeper",
			keeper: dupFixPR{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", Labels: []string{"lgtm"},
				CreatedAt: dupNow().Add(-DuplicateFixStaleAfter - time.Minute), UpdatedAt: dupNow().Add(-DuplicateFixStaleAfter - time.Minute), Checks: "green"},
			want: "keeper-stale-loser-green",
			note: "no update for over 24h",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, obs := dupFixServer(t, []dupFixPR{
				tc.keeper,
				{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true},
			}, "open")
			defer srv.Close()
			c, rec := newSupersessionTestClient(t, srv, "o", "r")
			res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Escalated) != 1 || res.Escalated[0].Number != 20 || res.Escalated[0].Reason != tc.want || res.Escalated[0].KeeperPR != 10 {
				t.Fatalf("escalated = %+v, want #20 parked with reason %q", res.Escalated, tc.want)
			}
			if len(obs.closed) != 0 {
				t.Fatalf("closed = %v, want none when the owner must pick", obs.closed)
			}
			if got := parkedPRs(rec); len(got) != 1 || got[0] != 20 {
				t.Fatalf("parked = %v, want [20]", got)
			}
			cs := obs.comments[20]
			if len(cs) != 1 || !strings.Contains(cs[0], tc.note) {
				t.Fatalf("comments on 20 = %v, want %q", cs, tc.note)
			}
			if keeper := duplicateFixEscalationKeeper(cs[0]); keeper != 10 {
				t.Fatalf("duplicateFixEscalationKeeper = %d, want 10 (the release must lift this park)", keeper)
			}
		})
	}
}

// hivecommons/hive#26367 (#26138, #26161): the sweep announced a close, the
// label or close write failed after the comment landed, and the marker used
// to make every later sweep skip the PR for good. The close is now retried
// until it lands, with no second comment.
func TestSweepDuplicateFixPRs_RetriesAnnouncedClose(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(10, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	var audited []DuplicateFixEvent
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow, Audit: func(e DuplicateFixEvent) { audited = append(audited, e) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 20 || res.Closed[0].KeeperPR != 10 || res.Closed[0].Reason != "duplicate-of:10" {
		t.Fatalf("closed = %+v, want the announced #20 finished as duplicate of #10", res.Closed)
	}
	if len(audited) != 1 || audited[0].Action != DuplicateFixActionClosed {
		t.Fatalf("audited = %+v, want one closed event", audited)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 20 {
		t.Fatalf("closed = %v, want [20]", obs.closed)
	}
	if got := obs.labels[20]; len(got) != 1 || got[0] != SupersededLabel {
		t.Fatalf("labels on 20 = %v, want [%s]", got, SupersededLabel)
	}
	if len(obs.comments[20]) != 0 {
		t.Fatalf("comments posted on 20 = %v, want none: the announcement is not repeated", obs.comments[20])
	}
	if len(parkedPRs(rec)) != 0 {
		t.Fatalf("parked = %v, want none", parkedPRs(rec))
	}
	// Second sweep: #20 is closed now, so the listing drops it and nothing
	// further is written.
	res, err = c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || len(obs.closed) != 1 || len(obs.comments[20]) != 0 {
		t.Fatalf("second sweep = %+v closed=%v, want nothing further", res, obs.closed)
	}
}

// The other notice flavours announced no close, so an unfinished-close
// retry never touches them.
func TestSweepDuplicateFixPRs_AnnouncedCloseOnlyRetriedForCloseFlavour(t *testing.T) {
	for _, tc := range []struct {
		name    string
		comment string
	}{
		{"human flavour", RenderDuplicateFixComment(10, 1, true)},
		{"relay flavour", RenderDuplicateFixRelayComment(10, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, obs := dupFixServer(t, []dupFixPR{
				{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
				{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
					Comments: []dupFixComment{{Body: tc.comment, CreatedAt: dupT0.Add(90 * time.Minute)}}},
			}, "open")
			defer srv.Close()
			c, _ := newSupersessionTestClient(t, srv, "o", "r")
			res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
			if err != nil {
				t.Fatal(err)
			}
			if res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[20]) != 0 || len(obs.labels[20]) != 0 {
				t.Fatalf("res=%+v closed=%v comments=%v labels=%v, want no writes", res, obs.closed, obs.comments[20], obs.labels[20])
			}
		})
	}
}

// hivecommons/hive#26367: a pull request a person reopened after the
// announcement is left alone — the retry only finishes closes nobody
// answered.
func TestSweepDuplicateFixPRs_PersonReopenedAfterAnnouncementLeftAlone(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments:   []dupFixComment{{Body: RenderDuplicateFixComment(10, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}},
			ReopenedAt: dupT0.Add(95 * time.Minute)},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[20]) != 0 || len(obs.labels[20]) != 0 {
		t.Fatalf("res=%+v closed=%v comments=%v labels=%v, want the reopened PR left alone", res, obs.closed, obs.comments[20], obs.labels[20])
	}
}

// hivecommons/hive#26367 (review): the announced-close retry must apply the
// same write-back gate forcing the fresh close path applies. An agent's PR
// under a person's login (author/clanker) is not a person's, so the fresh
// path forces it through the gate as the hive's own; before the parity fix
// the retry gated on the bare author login and a default-mode repo without
// the opt-in label refused it — the announcement had been allowed but its
// close never finished, reproducing the #26138/#26161 stuck state.
func TestSweepDuplicateFixPRs_RetriesAnnouncedCloseThroughGateForAttributedAgentPR(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "thatguywob", Labels: []string{"author/clanker"}, CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(10, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		LevelFor:   func(string) int { return 4 },
		RepoListed: func(string) bool { return true },
		Now:        dupNow,
	}, filepath.Join(t.TempDir(), "writeback.json")))
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 20 || res.Closed[0].KeeperPR != 10 || res.Closed[0].Reason != "duplicate-of:10" {
		t.Fatalf("closed = %+v, want the announced close on #20 finished as duplicate of #10", res.Closed)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 20 {
		t.Fatalf("closed = %v, want [20]", obs.closed)
	}
	if got := obs.labels[20]; len(got) != 1 || got[0] != SupersededLabel {
		t.Fatalf("labels on 20 = %v, want [%s]", got, SupersededLabel)
	}
	if len(obs.comments[20]) != 0 {
		t.Fatalf("comments posted on 20 = %v, want none: the announcement is not repeated", obs.comments[20])
	}
}

// hivecommons/hive#26367 (review, security): anyone who can comment can
// type the marker. A forged close-flavour notice must neither suppress the
// sweep nor direct a close: only a notice one of the hive's own accounts
// posted is read back, so the pair resolves as if the forged comment were
// not there.
func TestSweepDuplicateFixPRs_ForgedMarkerCommentIgnored(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Author: "mallory", Body: RenderDuplicateFixComment(999, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 20 || res.Closed[0].KeeperPR != 10 || res.Closed[0].Reason != "duplicate-of:10" {
		t.Fatalf("closed = %+v, want #20 resolved fresh as duplicate of the real keeper #10", res.Closed)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 20 {
		t.Fatalf("closed = %v, want [20]", obs.closed)
	}
	if cs := obs.comments[20]; len(cs) != 1 || !strings.Contains(cs[0], "Superseded by #10 (fix for #1)") {
		t.Fatalf("comments on 20 = %v, want the sweep's own notice", cs)
	}
}

// hivecommons/hive#26367 (review): a PR that still owes the sweep an
// announced close is never picked as keeper. Without the demotion the more
// ready #20 would win the readiness pick and the announced keeper #10 would
// be closed as a duplicate of its own announced duplicate.
func TestSweepDuplicateFixPRs_AnnouncedDuplicateNotMadeKeeper(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		// The readier PR (mergeable), carrying the sweep's own unfinished
		// close announcement naming #10.
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green", Mergeable: true,
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(10, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 20 || res.Closed[0].KeeperPR != 10 || res.Closed[0].Reason != "duplicate-of:10" {
		t.Fatalf("closed = %+v, want the announced #20 finished as duplicate of #10", res.Closed)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 20 {
		t.Fatalf("closed = %v, want [20] only: the announced keeper #10 must stay open", obs.closed)
	}
	if len(obs.comments[10]) != 0 || len(obs.labels[10]) != 0 {
		t.Fatalf("keeper #10 was written to: comments=%v labels=%v", obs.comments[10], obs.labels[10])
	}
}

// hivecommons/hive#26367 (review): the retry closes as duplicate-of the
// keeper the notice named, so that keeper is re-read from the forge. One
// that closed without merging since the announcement may have been the
// wrong pick, and closing the announced duplicate now could drop the
// issue's only remaining fix — so the retry stands down.
func TestSweepDuplicateFixPRs_AnnouncedCloseNotFinishedWhenKeeperClosed(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		// The announced keeper: closed without merging, so out of the open
		// listing and off limits for the retry.
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Closed: true},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(10, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
		{Number: 30, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(2 * time.Hour), UpdatedAt: dupT0.Add(2 * time.Hour), Checks: "green"},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[20]) != 0 || len(obs.labels[20]) != 0 {
		t.Fatalf("res=%+v closed=%v comments=%v labels=%v, want the announced close left unfinished", res, obs.closed, obs.comments[20], obs.labels[20])
	}
	if len(obs.comments[30]) != 0 || len(obs.labels[30]) != 0 {
		t.Fatalf("keeper #30 was written to: comments=%v labels=%v", obs.comments[30], obs.labels[30])
	}
}

// hivecommons/hive#26367 (review): when every member of a line already owes
// the sweep a close there is no keeper to resolve against, so each
// announcement is finished directly.
func TestSweepDuplicateFixPRs_AllMembersOwingAnnouncedClosesFinishedDirectly(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		// The still-open keeper both announcements name; alone on its own
		// issue, so no group forms around it.
		{Number: 5, Body: "Fixes #2", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(5, 1, false), CreatedAt: dupT0.Add(90 * time.Minute)}}},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(2 * time.Hour), UpdatedAt: dupT0.Add(2 * time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(5, 1, false), CreatedAt: dupT0.Add(95 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 2 || res.Closed[0].Number != 10 || res.Closed[1].Number != 20 {
		t.Fatalf("closed = %+v, want both announced closes finished", res.Closed)
	}
	for _, ev := range res.Closed {
		if ev.KeeperPR != 5 || ev.Reason != "duplicate-of:5" {
			t.Fatalf("event %+v names the wrong keeper", ev)
		}
	}
	if len(obs.closed) != 2 || obs.closed[0] != 10 || obs.closed[1] != 20 {
		t.Fatalf("closed = %v, want [10 20]", obs.closed)
	}
	if len(obs.comments[10]) != 0 || len(obs.comments[20]) != 0 || len(obs.comments[5]) != 0 {
		t.Fatalf("comments posted = %v %v %v, want none: announcements are not repeated", obs.comments[10], obs.comments[20], obs.comments[5])
	}
}

// hivecommons/hive#26367: the same fix on two base branches is the release
// process, not a duplicate — PRs only compete within one base line.
func TestSweepDuplicateFixPRs_DifferentBaseLinesDoNotCompete(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		// Same issue, different base lines: never resolved against each other.
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", Base: "main", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", Base: "v6", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
		// A second issue whose pair shares the main line: still resolved.
		{Number: 11, Body: "Fixes #2", Author: "hive-app[bot]", Base: "main", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 21, Body: "Fixes #2", Author: "hive-app[bot]", Base: "main", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 1 || res.Closed[0].Number != 21 || res.Closed[0].Issue != 2 {
		t.Fatalf("closed = %+v, want only the same-line #21 closed", res.Closed)
	}
	if len(obs.closed) != 1 || obs.closed[0] != 21 {
		t.Fatalf("closed = %v, want [21]", obs.closed)
	}
	if len(obs.comments[20]) != 0 || len(obs.labels[20]) != 0 {
		t.Fatalf("the release-line PR must be untouched, comments=%v labels=%v", obs.comments[20], obs.labels[20])
	}
}

func TestSweepDuplicateFixPRs_HumanLaterPRCommentedNotClosed(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "alice", Human: true, CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
		// No author/human label but a person's login: still a person.
		{Number: 30, Body: "Fixes #1", Author: "bob", CreatedAt: dupT0.Add(2 * time.Hour), UpdatedAt: dupT0.Add(2 * time.Hour), Checks: ""},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Commented) != 2 || len(res.Closed) != 0 || len(obs.closed) != 0 || len(parkedPRs(rec)) != 0 {
		t.Fatalf("res=%+v closed=%v parked=%v, want comment-only for both human PRs", res, obs.closed, parkedPRs(rec))
	}
	for _, n := range []int{20, 30} {
		cs := obs.comments[n]
		if len(cs) != 1 || !strings.Contains(cs[0], "Superseded by #10 (fix for #1)") || !strings.Contains(cs[0], "Leaving open") {
			t.Fatalf("comments on %d = %v", n, cs)
		}
		if len(obs.labels[n]) != 0 {
			t.Fatalf("labels on %d = %v, want none (no park, no superseded)", n, obs.labels[n])
		}
	}
	if res.Commented[0].Reason != "duplicate-of:10" {
		t.Fatalf("reason = %q", res.Commented[0].Reason)
	}
}

func TestSweepDuplicateFixPRs_SkipsClosedIssueHeldPRAndRespectsMaxActions(t *testing.T) {
	t.Run("closed issue", func(t *testing.T) {
		srv, obs := dupFixServer(t, []dupFixPR{
			{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
			{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
		}, "closed")
		defer srv.Close()
		c, _ := newSupersessionTestClient(t, srv, "o", "r")
		res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
		if err != nil || res.Actions() != 0 || res.Skipped != 1 || len(obs.closed) != 0 {
			t.Fatalf("res=%+v err=%v closed=%v, want the supersession sweep's case left alone", res, err, obs.closed)
		}
	})
	t.Run("held later PR", func(t *testing.T) {
		srv, obs := dupFixServer(t, []dupFixPR{
			{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
			{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", Labels: []string{"hold"}, CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
		}, "open")
		defer srv.Close()
		c, _ := newSupersessionTestClient(t, srv, "o", "r")
		res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
		if err != nil || res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[20]) != 0 {
			t.Fatalf("res=%+v err=%v, want an operator hold honoured", res, err)
		}
	})
	t.Run("held earlier PR is not made keeper", func(t *testing.T) {
		srv, obs := dupFixServer(t, []dupFixPR{
			{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", Labels: []string{"hold"}, CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
			{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
		}, "open")
		defer srv.Close()
		c, _ := newSupersessionTestClient(t, srv, "o", "r")
		res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
		if err != nil || res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[20]) != 0 {
			t.Fatalf("res=%+v err=%v closed=%v, want no resolution around a held PR", res, err, obs.closed)
		}
	})
	t.Run("max actions", func(t *testing.T) {
		srv, obs := dupFixServer(t, []dupFixPR{
			{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
			{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
			{Number: 11, Body: "Fixes #2", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
			{Number: 21, Body: "Fixes #2", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green"},
		}, "open")
		defer srv.Close()
		c, _ := newSupersessionTestClient(t, srv, "o", "r")
		res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow, MaxActions: 1})
		if err != nil || res.Actions() != 1 || len(obs.closed) != 1 {
			t.Fatalf("res=%+v err=%v closed=%v, want one action", res, err, obs.closed)
		}
	})
	t.Run("nil client", func(t *testing.T) {
		var c *Client
		if _, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{}); err == nil {
			t.Fatal("nil client must error")
		}
		var r *DuplicateFixSweepResult
		if r.Actions() != 0 {
			t.Fatal("nil result Actions must be 0")
		}
	})
}

func TestSweepDuplicateFixPRs_ListingErrorSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	if _, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{}); err == nil {
		t.Fatal("want the listing error surfaced")
	}
}

// hivecommons/hive#15469: a person filed #15469, hive dispatched its own
// relay contributor within seconds, and the person's PR (#15470) landed
// 45 s later; the relay's PR (#15473) followed. The relay's login carries
// no author/* label, so the sweep read it as a person's and the write-back
// gate (L4, no opt-in label) refused the notice — both PRs rode the merge
// train. With the relay registry installed the losing PR is the hive's own
// for the gate, gets exactly one superseded notice, and is left open
// (parked by the stage engine, never closed by this sweep).
func TestSweepDuplicateFixPRs_RelayLaterPRCommentedThroughGateNotClosed(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 15470, Body: "Fixes #15469", Author: "clubanderson", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "pending"},
		{Number: 15473, Body: "Fixes #15469", Author: "odttlnt", CreatedAt: dupT0.Add(8 * time.Minute), UpdatedAt: dupT0.Add(8 * time.Minute), Checks: "red"},
	}, "open")
	defer srv.Close()
	c, rec := newSupersessionTestClient(t, srv, "o", "r")
	c.SetRelayKnownFunc(func(login string) bool { return login == "odttlnt" })
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		LevelFor:   func(string) int { return 4 },
		RepoListed: func(string) bool { return true },
		Now:        dupNow,
	}, filepath.Join(t.TempDir(), "writeback.json")))

	run := func() *DuplicateFixSweepResult {
		t.Helper()
		res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := run()
	if len(res.Commented) != 1 || len(res.Closed) != 0 || len(res.Escalated) != 0 || len(obs.closed) != 0 || len(parkedPRs(rec)) != 0 {
		t.Fatalf("res=%+v closed=%v parked=%v, want one comment and nothing else", res, obs.closed, parkedPRs(rec))
	}
	if res.Commented[0].Number != 15473 || res.Commented[0].KeeperPR != 15470 || res.Commented[0].Reason != "duplicate-of:15470" {
		t.Fatalf("event = %+v", res.Commented[0])
	}
	cs := obs.comments[15473]
	if len(cs) != 1 || !strings.Contains(cs[0], duplicateFixMarker) || !strings.Contains(cs[0], "Superseded by #15470 (fix for #15469)") || !strings.Contains(cs[0], "held out of it") {
		t.Fatalf("comments on 15473 = %v", cs)
	}
	if len(obs.comments[15470]) != 0 || len(obs.labels[15473]) != 0 {
		t.Fatalf("keeper comments=%v later labels=%v, want none", obs.comments[15470], obs.labels[15473])
	}
	// A second pass finds the marker and writes nothing more.
	if res := run(); res.Actions() != 0 || len(obs.comments[15473]) != 1 {
		t.Fatalf("second sweep res=%+v comments=%v, want no further writes", res, obs.comments[15473])
	}
}

// The same pair without the relay registry: the losing PR reads as a
// person's and an L4 repo without the opt-in label suppresses the notice —
// the pre-fix behaviour, pinned so the registry wiring stays load-bearing.
func TestSweepDuplicateFixPRs_UnknownLoginSuppressedByGate(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 15470, Body: "Fixes #15469", Author: "clubanderson", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "pending"},
		{Number: 15473, Body: "Fixes #15469", Author: "odttlnt", CreatedAt: dupT0.Add(8 * time.Minute), UpdatedAt: dupT0.Add(8 * time.Minute), Checks: "red"},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		LevelFor:   func(string) int { return 4 },
		RepoListed: func(string) bool { return true },
		Now:        dupNow,
	}, filepath.Join(t.TempDir(), "writeback.json")))
	var events []DuplicateFixEvent
	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow, Audit: func(e DuplicateFixEvent) { events = append(events, e) }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions() != 0 || res.Pairs != 1 || len(obs.comments[15473]) != 0 {
		t.Fatalf("res=%+v comments=%v, want the pair suppressed", res, obs.comments[15473])
	}
	if len(events) != 1 || events[0].Action != DuplicateFixActionSuppressed {
		t.Fatalf("events = %+v, want one suppressed", events)
	}
}

// Seen on hivecommons/quorum#216 (2026-12-22): PR #299 fixed #239 and also
// named #216, which the earlier PR #283 fixed. The sweep closed #299 as a
// duplicate of #283 and #239 lost its only fix.
func TestSweepDuplicateFixPRs_LaterPRThatAlsoFixesAnotherIssueIsLeftOpen(t *testing.T) {
	srv, obs := dupFixServer(t, []dupFixPR{
		{Number: 283, Body: "Fixes #216", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "red"},
		{Number: 299, Body: "Fixes #216\nFixes #239", Author: "hive-app[bot]", CreatedAt: dupT0.Add(51 * time.Minute), UpdatedAt: dupT0.Add(51 * time.Minute), Checks: "red"},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")

	res, err := c.SweepDuplicateFixPRs(context.Background(), DuplicateFixSweepOptions{Now: dupNow})
	if err != nil {
		t.Fatalf("SweepDuplicateFixPRs: %v", err)
	}
	if len(obs.closed) != 0 {
		t.Fatalf("closed = %v, want none: PR #299 also fixes #239, which keeper #283 does not", obs.closed)
	}
	if len(obs.comments[299]) != 0 || len(obs.labels[299]) != 0 {
		t.Fatalf("PR #299 got comments %v and labels %v, want it untouched", obs.comments[299], obs.labels[299])
	}
	if res.Pairs != 1 || res.Actions() != 0 || res.Skipped != 1 {
		t.Fatalf("result = %+v, want one pair examined, no action, one skipped", res)
	}
}

// hivecommons/hive#26367: the merge train reads the sweep's settlement
// through DuplicateFixSupersededBy. Only a superseded notice one of the
// hive's own accounts posted settles a PR: the keeper it named comes back
// and is re-read first (a keeper that closed without merging may have been
// the wrong pick, and the loser may be the issue's only remaining fix).
// The escalation flavour announces no keeper (the owner is picking), a
// marker a stranger typed is not the hive's word, and no notice settles
// nothing.
func TestDuplicateFixSupersededBy(t *testing.T) {
	escalation := duplicateFixMarker + "\n" + renderDuplicateFixEscalationComment(10, 1, DuplicateFixChecksRed, false)
	srv, _ := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(90 * time.Minute)}}},
		{Number: 30, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: escalation, CreatedAt: dupT0.Add(90 * time.Minute)}}},
		{Number: 40, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Author: "mallory", Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(90 * time.Minute)}}},
		// 50's notice names a keeper that closed without merging: the
		// settlement is void, not a park behind a closed PR.
		{Number: 50, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixRelayComment(60, 1), CreatedAt: dupT0.Add(90 * time.Minute)}}},
		{Number: 60, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green", Closed: true},
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	for _, tc := range []struct {
		number      int
		wantKeeper  int
		wantSettled bool
	}{
		{number: 20, wantKeeper: 10, wantSettled: true},
		{number: 30, wantKeeper: 0, wantSettled: false},
		{number: 40, wantKeeper: 0, wantSettled: false},
		{number: 50, wantKeeper: 0, wantSettled: false},
		{number: 10, wantKeeper: 0, wantSettled: false},
	} {
		keeper, superseded, err := c.DuplicateFixSupersededBy(context.Background(), "o", "r", tc.number)
		if err != nil {
			t.Fatalf("#%d: %v", tc.number, err)
		}
		if keeper != tc.wantKeeper || superseded != tc.wantSettled {
			t.Fatalf("#%d: keeper=%d superseded=%v, want keeper=%d superseded=%v", tc.number, keeper, superseded, tc.wantKeeper, tc.wantSettled)
		}
	}
}

// A PR kept open after the notice is not settled by it, as the announced
// close is not finished on it: 29460 was reopened on a maintainer's decision
// and the old notice still held it. A reopen before the notice changes
// nothing.
func TestDuplicateFixSupersededByYieldsToAKeptOpenPR(t *testing.T) {
	noticeAt := dupT0.Add(90 * time.Minute)
	loser := func(number int, edit func(*dupFixPR)) dupFixPR {
		pr := dupFixPR{Number: number, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Body: RenderDuplicateFixComment(10, 1, false), CreatedAt: noticeAt}}}
		edit(&pr)
		return pr
	}
	srv, _ := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		loser(20, func(pr *dupFixPR) { pr.ReopenedAt = noticeAt.Add(time.Minute) }),
		loser(30, func(pr *dupFixPR) { pr.Labels = []string{SupersessionKeepOpenLabel} }),
		loser(40, func(pr *dupFixPR) { pr.ReopenedAt = noticeAt.Add(-time.Minute) }),
	}, "open")
	defer srv.Close()
	c, _ := newSupersessionTestClient(t, srv, "o", "r")
	for number, kept := range map[int]bool{20: true, 30: true, 40: false} {
		keeper, superseded, err := c.DuplicateFixSupersededBy(context.Background(), "o", "r", number)
		if err != nil || superseded == kept || (keeper == 10) == kept {
			t.Errorf("#%d: keeper=%d superseded=%v err=%v, want superseded %v", number, keeper, superseded, err, !kept)
		}
		overruled, err := c.DuplicateFixOverruledKeeper(context.Background(), "o", "r", number)
		if err != nil || (overruled == 10) != kept {
			t.Errorf("#%d: overruled keeper = #%d err=%v, want overruled %v", number, overruled, err, kept)
		}
	}
}

// The refusal the merge-path consumer owes its sibling
// (finishAnnouncedDuplicateFixClose): when the hive cannot name its own
// accounts, markerAuthorTrusted's legacy any-author fallback accepts any
// commenter's marker — the forged-marker case above never runs in that
// mode — so DuplicateFixSupersededBy must refuse the notice itself rather
// than let one untrusted comment park a PR out of review and admit its
// rival past the 085 claim-conflict gate (hivecommons/hive#26367).
func TestDuplicateFixSupersededByUnattributableNoticeSettlesNothing(t *testing.T) {
	srv, _ := dupFixServer(t, []dupFixPR{
		{Number: 10, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0, UpdatedAt: dupT0, Checks: "green"},
		{Number: 20, Body: "Fixes #1", Author: "hive-app[bot]", CreatedAt: dupT0.Add(time.Hour), UpdatedAt: dupT0.Add(time.Hour), Checks: "green",
			Comments: []dupFixComment{{Author: "mallory", Body: RenderDuplicateFixRelayComment(10, 1), CreatedAt: dupT0.Add(90 * time.Minute)}}},
	}, "open")
	defer srv.Close()
	// No SetAppBotLogin and /user answers 403 (dupFixServer), so the client
	// can name none of its own accounts: knowsOwnAccounts is false.
	c := newTestClient(t, srv, "o", []string{"r"})
	keeper, superseded, err := c.DuplicateFixSupersededBy(context.Background(), "o", "r", 20)
	if err != nil {
		t.Fatalf("DuplicateFixSupersededBy: %v", err)
	}
	if keeper != 0 || superseded {
		t.Fatalf("an unattributable notice settled the pair: keeper=%d superseded=%v, want 0/false", keeper, superseded)
	}
}
