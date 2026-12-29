package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25017: the hub asks GitHub itself whether a rework run
// pushed, and only a checked answer is charged.

// fixPushFakeCommit is one commit of a fake PR: its GitHub author and
// committer logins (empty string: no login GitHub can match) and its
// committer date (zero: no date).
type fixPushFakeCommit struct {
	sha            string
	authorLogin    string
	committerLogin string
	at             time.Time
	parent         string // empty: no parent listed
}

func (c fixPushFakeCommit) toJSON() string {
	date := ""
	if !c.at.IsZero() {
		date = `,"date":"` + c.at.UTC().Format(time.RFC3339) + `"`
	}
	author := ""
	if c.authorLogin != "" {
		author = `,"author":{"login":"` + c.authorLogin + `"}`
	}
	committer := ""
	if c.committerLogin != "" {
		committer = `,"committer":{"login":"` + c.committerLogin + `"}`
	}
	parents := ""
	if c.parent != "" {
		parents = `,"parents":[{"sha":"` + c.parent + `"}]`
	}
	return `{"sha":"` + c.sha + `","commit":{"author":{"name":"a"},"committer":{"name":"a"` + date + `}}` + author + committer + parents + `}`
}

// fixPushFakePR is one task PR as the fake GitHub serves it.
type fixPushFakePR struct {
	number    int
	state     string // "open" by default
	merged    bool
	headRef   string // "fix-7" style; "fix-N" by default
	headSHA   string // "h<N>" by default
	commits   []fixPushFakeCommit
	refSHA    string             // the branch ref's SHA; the PR head by default
	refCommit *fixPushFakeCommit // what GET /repos/.../commits/{sha} serves for the ref's SHA
	getPRCode int                // non-200 status for the PR read
}

// fixPushFake serves the four reads fixPushFromGitHub makes:
// /repos/{o}/{r}/pulls/{n}, /repos/{o}/{r}/pulls/{n}/commits,
// /repos/{o}/{r}/git/ref/heads/{branch} and /repos/{o}/{r}/commits/{sha}.
func fixPushFake(t *testing.T, prs ...fixPushFakePR) *httptest.Server {
	t.Helper()
	byNumber := map[int]*fixPushFakePR{}
	for i := range prs {
		if prs[i].state == "" {
			prs[i].state = "open"
		}
		if prs[i].headRef == "" {
			prs[i].headRef = "fix-" + strconv.Itoa(prs[i].number)
		}
		if prs[i].headSHA == "" {
			prs[i].headSHA = "h" + strconv.Itoa(prs[i].number)
		}
		if prs[i].refSHA == "" {
			prs[i].refSHA = prs[i].headSHA
		}
		byNumber[prs[i].number] = &prs[i]
	}
	commitBySHA := map[string]fixPushFakeCommit{}
	for _, pr := range prs {
		for _, c := range pr.commits {
			commitBySHA[c.sha] = c
		}
		if pr.refCommit != nil {
			commitBySHA[pr.refCommit.sha] = *pr.refCommit
		}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		write := func(code int, body string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
		prJSON := func(pr *fixPushFakePR) string {
			return `{"number":` + strconv.Itoa(pr.number) + `,"state":"` + pr.state + `","merged":` +
				strconv.FormatBool(pr.merged) + `,"head":{"ref":"` + pr.headRef + `","sha":"` + pr.headSHA +
				`","repo":{"name":"widgets","owner":{"login":"acme"}}}}`
		}
		switch {
		case len(segs) == 5 && segs[0] == "repos" && segs[3] == "pulls":
			n, err := strconv.Atoi(segs[4])
			if err != nil {
				t.Errorf("bad PR number in %q", r.URL.Path)
				write(http.StatusNotFound, "{}")
				return
			}
			pr := byNumber[n]
			if pr == nil {
				write(http.StatusNotFound, "{}")
				return
			}
			if pr.getPRCode != 0 {
				write(pr.getPRCode, "{}")
				return
			}
			write(http.StatusOK, prJSON(pr))
		case len(segs) == 6 && segs[0] == "repos" && segs[3] == "pulls" && segs[5] == "commits":
			n, err := strconv.Atoi(segs[4])
			if err != nil || byNumber[n] == nil {
				write(http.StatusNotFound, "[]")
				return
			}
			list := "["
			for i, c := range byNumber[n].commits {
				if i > 0 {
					list += ","
				}
				list += c.toJSON()
			}
			write(http.StatusOK, list+"]")
		case len(segs) == 7 && segs[0] == "repos" && segs[3] == "git" && segs[4] == "ref":
			// segs[6] is the branch; every PR keeps one branch of its own.
			n, err := strconv.Atoi(strings.TrimPrefix(segs[6], "fix-"))
			if err != nil || byNumber[n] == nil {
				write(http.StatusNotFound, "{}")
				return
			}
			write(http.StatusOK, `{"ref":"refs/heads/`+segs[6]+`","object":{"sha":"`+byNumber[n].refSHA+`","type":"commit"}}`)
		case len(segs) == 5 && segs[0] == "repos" && segs[3] == "commits":
			c, ok := commitBySHA[segs[4]]
			if !ok {
				write(http.StatusNotFound, "{}")
				return
			}
			write(http.StatusOK, c.toJSON())
		default:
			write(http.StatusNotFound, "{}")
		}
	}))
}

// fixPushHub wires a hub at a fake GitHub, like
// TestContributorCanPushUsesEffectiveGitHubPermission.
func fixPushHub(t *testing.T, api *httptest.Server) *ContributeWSHub {
	t.Helper()
	client := ghpkg.NewClientForTest(api.URL, "acme", []string{"widgets"}, slog.Default())
	return &ContributeWSHub{
		server: &Server{deps: &Dependencies{Ctx: context.Background(), GHClient: client}},
		logger: slog.Default(),
	}
}

// TestFixPushFromGitHub reads the push state from GitHub, not from the
// relay's terminal frame: every rule of the issue's list, as a table.
func TestFixPushFromGitHub(t *testing.T) {
	handOut := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	after := handOut.Add(30 * time.Minute)
	before := handOut.Add(-2 * time.Hour)
	hourOlder := handOut.Add(-time.Hour)
	old := fixPushFakeCommit{sha: "c1", authorLogin: "bob", committerLogin: "bob", at: before}
	untouched := fixPushFakePR{number: 7, commits: []fixPushFakeCommit{old}}
	// hivecommons/hive#28094: a commit of the login's inside the clock-skew
	// window before the hand-out.
	justBefore := handOut.Add(-time.Minute)
	earlier := fixPushFakeCommit{sha: "c2", parent: "c1", authorLogin: "bob", committerLogin: "bob", at: justBefore}

	cases := []struct {
		name       string
		prs        []fixPushFakePR
		taskHead   *string // the head the task remembered; the PR's head by default
		headUnread bool
		want       string
		checked    bool
	}{
		{
			name:    "an earlier task's commit is the handed head",
			prs:     []fixPushFakePR{{number: 7, headSHA: "c2", commits: []fixPushFakeCommit{old, earlier}}},
			want:    fixPushNone,
			checked: true,
		},
		{
			name: "an earlier task's commits below the handed head",
			prs: []fixPushFakePR{{number: 7, headSHA: "c3", commits: []fixPushFakeCommit{old, earlier,
				{sha: "c3", parent: "c2", authorLogin: "bob", committerLogin: "bob", at: justBefore}}}},
			want:    fixPushNone,
			checked: true,
		},
		{
			name: "a commit on top of the handed head, dated before the hand-out by a slow clock",
			prs: []fixPushFakePR{{number: 7, headSHA: "c3", commits: []fixPushFakeCommit{old, earlier,
				{sha: "c3", parent: "c2", authorLogin: "bob", committerLogin: "bob", at: justBefore}}}},
			taskHead: &[]string{"c2"}[0],
			want:     fixPushPushed,
			checked:  true,
		},
		{
			name: "a rebase dated before the hand-out by a slow clock",
			prs: []fixPushFakePR{{number: 7, headSHA: "r1", commits: []fixPushFakeCommit{
				{sha: "r1", authorLogin: "bob", committerLogin: "bob", at: justBefore}}}},
			taskHead: &[]string{"c2"}[0],
			want:     fixPushPushed,
			checked:  true,
		},
		{
			name:       "head unread at hand-out, a commit just before it",
			prs:        []fixPushFakePR{{number: 7, headSHA: "c2", commits: []fixPushFakeCommit{old, earlier}}},
			taskHead:   &[]string{"c1"}[0],
			headUnread: true,
			want:       "",
			checked:    false,
		},
		{
			name: "head unread at hand-out, a commit after it",
			prs: []fixPushFakePR{{number: 7, headSHA: "c2", commits: []fixPushFakeCommit{old,
				{sha: "c2", parent: "c1", authorLogin: "bob", committerLogin: "bob", at: after}}}},
			taskHead:   &[]string{"c1"}[0],
			headUnread: true,
			want:       fixPushPushed,
			checked:    true,
		},
		{
			name:    "no commit since the hand-out, branch ref equals the head",
			prs:     []fixPushFakePR{untouched},
			want:    fixPushNone,
			checked: true,
		},
		{
			name: "branch ref at a newer commit by the login (stale PR)",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{old},
				refSHA:    "h2",
				refCommit: &fixPushFakeCommit{sha: "h2", authorLogin: "bob", committerLogin: "bob", at: after}}},
			want:    fixPushPushed,
			checked: true,
		},
		{
			name: "branch ref at a newer commit by someone else",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{old},
				refSHA:    "h2",
				refCommit: &fixPushFakeCommit{sha: "h2", authorLogin: "carol", committerLogin: "carol", at: after}}},
			want:    "",
			checked: false,
		},
		{
			name: "commit after the hand-out authored by the login",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{
				old, {sha: "c2", authorLogin: "bob", committerLogin: "bob", at: after}}}},
			want:    fixPushPushed,
			checked: true,
		},
		{
			// hivecommons/hive#26253: a hive-opened PR a scanner worker was
			// handed. The branch's earlier commits are the App's; the
			// worker's commit on top is this run's push all the same, since
			// the check reads the commit's login and never the PR's opener.
			name: "hive-opened PR: the App's commits, then the worker's commit",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{
				{sha: "c1", authorLogin: "hive-bot[bot]", committerLogin: "hive-bot[bot]", at: before},
				{sha: "c2", authorLogin: "bob", committerLogin: "bob", at: after}}}},
			want:    fixPushPushed,
			checked: true,
		},
		{
			name: "commit after the hand-out with the login only as committer (a rebase)",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{
				old, {sha: "c2", committerLogin: "bob", at: after}}}},
			want:    fixPushPushed,
			checked: true,
		},
		{
			name: "the only new commit is by someone else",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{
				old, {sha: "c2", authorLogin: "carol", committerLogin: "carol", at: after}}}},
			want:    "",
			checked: false,
		},
		{
			// The task remembered head h0, the PR shows h1, and the newest
			// commit is older than the hand-out: the head moved without a new
			// commit (a force-push that dropped commits).
			name: "remembered head differs, newest commit an hour old",
			prs: []fixPushFakePR{{number: 7, headSHA: "h1", commits: []fixPushFakeCommit{
				{sha: "c1", authorLogin: "bob", committerLogin: "bob", at: hourOlder}}}},
			taskHead: &[]string{"h0"}[0],
			want:     "",
			checked:  false,
		},
		{
			name: "merged PR with the login's commit after the hand-out",
			prs: []fixPushFakePR{{number: 7, state: "closed", merged: true, commits: []fixPushFakeCommit{
				old, {sha: "c2", authorLogin: "bob", committerLogin: "bob", at: after}}}},
			want:    fixPushPushed,
			checked: true,
		},
		{
			name: "merged PR, no new commit",
			prs: []fixPushFakePR{{number: 7, state: "closed", merged: true,
				commits: []fixPushFakeCommit{old}}},
			want:    "",
			checked: false,
		},
		{
			name: "closed PR, no new commit",
			prs: []fixPushFakePR{{number: 7, state: "closed",
				commits: []fixPushFakeCommit{old}}},
			want:    "",
			checked: false,
		},
		{
			name:    "the PR read fails",
			prs:     []fixPushFakePR{{number: 7, getPRCode: http.StatusInternalServerError}},
			want:    "",
			checked: false,
		},
		{
			name: "two PRs, one pushed and one untouched",
			prs: []fixPushFakePR{untouched, {number: 9, commits: []fixPushFakeCommit{
				{sha: "c9", authorLogin: "bob", committerLogin: "bob", at: after}}}},
			want:    fixPushPushed,
			checked: true,
		},
		{
			name: "two PRs, one untouched and one unknown",
			prs: []fixPushFakePR{untouched, {number: 9, commits: []fixPushFakeCommit{
				{sha: "c9", authorLogin: "carol", committerLogin: "carol", at: after}}}},
			want:    "",
			checked: false,
		},
		{
			name: "empty remembered head, untouched PR",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{
				{sha: "c1", authorLogin: "bob", committerLogin: "bob", at: before}}}},
			taskHead: &[]string{""}[0],
			want:     fixPushNone,
			checked:  true,
		},
		{
			name: "commit after the hand-out with no GitHub login",
			prs: []fixPushFakePR{{number: 7, commits: []fixPushFakeCommit{
				old, {sha: "c2", at: after}}}},
			want:    "",
			checked: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := fixPushFake(t, tc.prs...)
			defer api.Close()
			hub := fixPushHub(t, api)
			prs := make([]WSFixPR, 0, len(tc.prs))
			for _, pr := range tc.prs {
				// The task remembers the head it was dispatched with, which
				// a row can override (a moved head, or none at all).
				head := pr.headSHA
				if tc.taskHead != nil {
					head = *tc.taskHead
				}
				prs = append(prs, WSFixPR{Repo: "acme/widgets", Number: pr.number, HeadSHA: head, headUnread: tc.headUnread})
			}
			got, checked := hub.fixPushFromGitHub(context.Background(), "bob", prs, handOut)
			if got != tc.want || checked != tc.checked {
				t.Fatalf("fixPushFromGitHub() = (%q, %v), want (%q, %v)", got, checked, tc.want, tc.checked)
			}
		})
	}

	t.Run("nothing to ask with", func(t *testing.T) {
		hub := &ContributeWSHub{}
		if got, checked := hub.fixPushFromGitHub(context.Background(), "bob", []WSFixPR{{Repo: "acme/widgets", Number: 7}}, handOut); got != "" || checked {
			t.Fatalf("no GitHub client: got (%q, %v), want unknown and unchecked", got, checked)
		}
		api := fixPushFake(t, untouched)
		defer api.Close()
		hub = fixPushHub(t, api)
		if got, checked := hub.fixPushFromGitHub(context.Background(), "", []WSFixPR{{Repo: "acme/widgets", Number: 7}}, handOut); got != "" || checked {
			t.Fatalf("empty login: got (%q, %v), want unknown and unchecked", got, checked)
		}
		if got, checked := hub.fixPushFromGitHub(context.Background(), "bob", []WSFixPR{{Repo: "acme/widgets", Number: 7}}, time.Time{}); got != "" || checked {
			t.Fatalf("zero dispatch time: got (%q, %v), want unknown and unchecked", got, checked)
		}
	})
}

// A completed run on someone else's PR that pushed is recorded as pushed:
// the relay's last message named no PR URL and carried no completion signal,
// so its own report would have said unknown.
func TestFixTaskCompletedRecordsGitHubPushState(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	dir := t.TempDir()
	hub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	// dir is removed before the hub's own cleanup, so drain the push checks
	// ahead of it on every exit path.
	t.Cleanup(hub.fixPushChecks.Wait)
	c.mu.Lock()
	c.model, c.cliBackend = "rework-model", "claude"
	c.mu.Unlock()
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) {
		return fixPushPushed, true
	}

	(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: fix.TaskID, TaskGen: fix.TaskGen,
	})
	hub.fixPushChecks.Wait()

	runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("rework records = %d, want 1: %+v", len(runs), runs)
	}
	rec := runs[0]
	if rec.FixPush != fixPushPushed || !rec.FixPushChecked {
		t.Fatalf("rework record push = (%q, checked %v), want (pushed, true)", rec.FixPush, rec.FixPushChecked)
	}
	st := onlyRunStats(t, runs)
	if st.ReworkRuns != 1 || st.ReworkPushedRuns != 1 || st.ReworkNoPushRuns != 0 {
		t.Fatalf("stats = rework %d, pushed %d, no push %d; want 1/1/0", st.ReworkRuns, st.ReworkPushedRuns, st.ReworkNoPushRuns)
	}
}

// The GitHub push check never runs on the session read loop: the terminal
// frame is handled while the check is still blocked, and the record lands
// once the check answers.
func TestFixTaskCompletedDoesNotWaitOnGitHub(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	hub.taskRunLogFile = filepath.Join(t.TempDir(), taskRunLogFileName)
	// The log dir is removed before the hub's own cleanup, so drain the push
	// checks ahead of it on every exit path.
	t.Cleanup(hub.fixPushChecks.Wait)
	release := make(chan struct{})
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) {
		<-release
		return fixPushPushed, true
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
			Type: "task_complete", TaskID: fix.TaskID, TaskGen: fix.TaskGen,
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("handleTaskComplete blocked on the GitHub push check")
	}
	close(release)
	hub.fixPushChecks.Wait()

	runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].FixPush != fixPushPushed || !runs[0].FixPushChecked {
		t.Fatalf("rework records = %+v, want one pushed and checked", runs)
	}
}

// The relay's word does not beat GitHub: a completion that names the task's
// PR (which fixRunPushState alone would read as pushed) is recorded with the
// state GitHub gave.
func TestFixTaskCompletedGitHubBeatsRelayReport(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	dir := t.TempDir()
	hub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	// dir is removed before the hub's own cleanup, so drain the push checks
	// ahead of it on every exit path.
	t.Cleanup(hub.fixPushChecks.Wait)
	c.mu.Lock()
	c.model, c.cliBackend = "rework-model", "claude"
	c.mu.Unlock()
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) {
		return fixPushNone, true
	}

	(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: fix.TaskID, TaskGen: fix.TaskGen,
		PRURL: "https://github.com/org/r/pull/7",
	})
	hub.fixPushChecks.Wait()

	runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("rework records = %d, want 1: %+v", len(runs), runs)
	}
	rec := runs[0]
	if rec.FixPush != fixPushNone || !rec.FixPushChecked {
		t.Fatalf("rework record push = (%q, checked %v), want (not_pushed, true)", rec.FixPush, rec.FixPushChecked)
	}
}

// When GitHub gives no clear answer the relay's own report is kept, so the
// run history still shows something — unchecked, so it is never charged.
func TestFixTaskCompletedKeepsRelayReportWhenGitHubSilent(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	dir := t.TempDir()
	hub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	// dir is removed before the hub's own cleanup, so drain the push checks
	// ahead of it on every exit path.
	t.Cleanup(hub.fixPushChecks.Wait)
	c.mu.Lock()
	c.model, c.cliBackend = "rework-model", "claude"
	c.mu.Unlock()
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) {
		return "", false
	}

	(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: fix.TaskID, TaskGen: fix.TaskGen,
		CompletionSignal: completionSignalVerdict,
	})
	hub.fixPushChecks.Wait()

	runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("rework records = %d, want 1: %+v", len(runs), runs)
	}
	rec := runs[0]
	if rec.FixPush != fixPushNone || rec.FixPushChecked {
		t.Fatalf("rework record push = (%q, checked %v), want (not_pushed, false)", rec.FixPush, rec.FixPushChecked)
	}
	st := onlyRunStats(t, runs)
	if st.ReworkRuns != 1 || st.ReworkNoPushRuns != 0 {
		t.Fatalf("stats = rework %d, no push %d; want the unchecked record counted as rework only", st.ReworkRuns, st.ReworkNoPushRuns)
	}
}

// A failed run that pushed is recorded pushed; a GitHub-confirmed no-push on
// a task-merits failure is recorded not_pushed and checked; an environment
// failure with no push keeps the failure's own state, unchecked.
func TestFixTaskFailedRecordsGitHubPushState(t *testing.T) {
	run := func(t *testing.T, pushState string, msg WSMessage, wantPush string, wantChecked bool) {
		t.Helper()
		hub, c, fix, _, _ := spawnedFixForDecline(t)
		dir := t.TempDir()
		hub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
		// dir is removed before the hub's own cleanup, so drain the push
		// checks ahead of it on every exit path.
		t.Cleanup(hub.fixPushChecks.Wait)
		c.mu.Lock()
		c.model, c.cliBackend = "rework-model", "claude"
		c.mu.Unlock()
		hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) {
			return pushState, true
		}
		msg.Type, msg.TaskID = "task_failed", fix.TaskID
		if !hub.failFixTask(c, msg) {
			t.Fatal("failFixTask did not settle the fix")
		}
		hub.fixPushChecks.Wait()
		runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 {
			t.Fatalf("rework records = %d, want 1: %+v", len(runs), runs)
		}
		rec := runs[0]
		if rec.Outcome != outcomeFailed || rec.FixPush != wantPush || rec.FixPushChecked != wantChecked {
			t.Fatalf("rework record = outcome %q, push (%q, checked %v), want failed, (%q, %v)",
				rec.Outcome, rec.FixPush, rec.FixPushChecked, wantPush, wantChecked)
		}
	}

	t.Run("failed run that pushed", func(t *testing.T) {
		run(t, fixPushPushed, WSMessage{FailureKind: TaskFailureKindTask, Message: "tests still red"}, fixPushPushed, true)
	})
	t.Run("task-merits failure GitHub says pushed nothing", func(t *testing.T) {
		run(t, fixPushNone, WSMessage{FailureKind: TaskFailureKindTask, Message: "tests still red"}, fixPushNone, true)
	})
	t.Run("environment failure with no push", func(t *testing.T) {
		run(t, fixPushNone, WSMessage{FailureKind: TaskFailureKindEnvironment, Message: "quota exhausted"}, "", false)
	})
}

// Unchecked records are not charged: a record with a push state and no
// fix_push_checked flag counts in rework_runs and in neither pushed count,
// with and without half_life weighting.
func TestUncheckedReworkRecordsNotCharged(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fix := func(push string, checked bool) TaskRunRecord {
		return TaskRunRecord{Kind: taskKindFixPR, Model: "split-model", Backend: "claude", Outcome: outcomeCompleted,
			FixPush: push, FixPushChecked: checked, TS: now.Format(time.RFC3339)}
	}
	runs := []TaskRunRecord{
		fix(fixPushPushed, false), // the relay alone said pushed: not charged
		fix(fixPushNone, false),   // the relay alone said not pushed: not charged
		fix(fixPushNone, true),    // GitHub confirmed: charged
	}
	st := onlyRunStats(t, runs)
	if st.ReworkRuns != 3 || st.ReworkPushedRuns != 0 || st.ReworkNoPushRuns != 1 {
		t.Fatalf("stats = rework %d, pushed %d, no push %d; want 3/0/1", st.ReworkRuns, st.ReworkPushedRuns, st.ReworkNoPushRuns)
	}

	// The same records under half_life weighting: the weighted rework factor
	// counts only the checked record too.
	runStats := aggregateEffectiveRunStats(runs, effectiveModelsFilterAll)
	addEffectiveRecencyWeights(runStats, runs, nil, effectiveModelsFilterAll, 7*24*time.Hour, now,
		effectiveRecencyPRModelKey, effectiveRecencyRunModelKey)
	w := runStats["split-model"]
	if w == nil {
		t.Fatal("no weighted stats for split-model")
	}
	// One checked record of three, fresh: its weight is exactly 1.
	if w.wReworkRuns != 1 || w.wReworkNoPushRuns != 1 {
		t.Fatalf("weighted rework runs = %.6f, no push = %.6f; want 1/1", w.wReworkRuns, w.wReworkNoPushRuns)
	}
}

// The rework factor waits for 10 known runs, then charges the lower bound:
// 0/1, 1/1 and 9/9 leave the score unchanged; 0/10 leaves it unchanged;
// 5/10 multiplies it by about 0.76 and 10/10 by about 0.28.
func TestEffectiveModelScoreReworkFactor(t *testing.T) {
	base := func(pushed, noPush int) contributeEffectiveModelRow {
		return contributeEffectiveModelRow{Model: "split-model", MergedPRs: 10, FirstPassMerged: 9,
			effectiveRunOutcomeSplit: effectiveRunOutcomeSplit{ReworkPushedRuns: pushed, ReworkNoPushRuns: noPush}}
	}
	cases := []struct {
		name      string
		pushed    int
		noPush    int
		wantRatio float64
	}{
		{"one run that pushed", 1, 0, 1},
		{"one run that pushed nothing", 0, 1, 1},
		{"nine runs that pushed nothing", 0, 9, 1},
		{"ten runs that all pushed", 10, 0, 1},
		{"five of ten pushed nothing", 5, 5, 1 - wilsonLowerBoundF(5, 10)},
		{"ten of ten pushed nothing", 0, 10, 1 - wilsonLowerBoundF(10, 10)},
	}
	clean := base(0, 0)
	cleanScore := effectiveModelScore(clean)
	if cleanScore <= 0 {
		t.Fatalf("base score = %v, want positive", cleanScore)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := base(tc.pushed, tc.noPush)
			got := effectiveModelScore(row) / cleanScore
			if d := got - tc.wantRatio; d > 0.01 || d < -0.01 {
				t.Fatalf("score ratio = %.4f, want %.4f", got, tc.wantRatio)
			}
		})
	}
	// A row whose rework is charged sits below the same row without rework.
	if charged, plain := effectiveModelScore(base(0, 10)), cleanScore; charged >= plain {
		t.Fatalf("score with 10 no-push rework runs = %v, want below %v", charged, plain)
	}
}
