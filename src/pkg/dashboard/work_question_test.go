package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const (
	questionIssue  = 27700
	questionCommit = "c4b404b4698bbc448d0d3a980b767f5b03be3666"
	questionRun    = "https://github.com/myorg/repo1/actions/runs/42"
)

// questionBench is one quiet claim past the window whose relay can be asked.
type questionBench struct {
	hub       *ContributeWSHub
	ledger    *claims.Ledger
	conn      *ContributorConnection
	asked     []WSMessage
	start     time.Time
	runStatus string
	runActor  string
}

func newQuestionBench(t *testing.T, capable bool) *questionBench {
	t.Helper()
	t0 := time.Now()
	b := &questionBench{start: t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute), runStatus: "in_progress", runActor: "worker"}
	hub, s, l, conn := evidenceHub(t, questionIssue, t0, b.start)
	b.hub, b.ledger, b.conn = hub, l, conn
	stubItemActivity(hub)
	if capable {
		conn.capabilities = &ContributorCapabilities{RelayCapabilities: []string{"work_question_v1"}}
	}
	hub.workQuestions.send = func(_ *ContributorConnection, m WSMessage) error {
		b.asked = append(b.asked, m)
		return nil
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		at := b.start.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
		switch r.URL.Path {
		case "/repos/myorg/repo1/actions/runs/42":
			fmt.Fprintf(w, `{"id":42,"status":%q,"created_at":%q,"actor":{"login":%q}}`, b.runStatus, at, b.runActor)
		case "/repos/myorg/repo1/commits/" + questionCommit:
			fmt.Fprintf(w, `{"sha":%q,"committer":{"login":"worker"},"commit":{"committer":{"date":%q}}}`, questionCommit, at)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, s.logger)
	return b
}

// sweep runs the rule at start+after and reports whether the claim is gone.
func (b *questionBench) sweep(after time.Duration) bool {
	now := b.start.Add(after)
	b.conn.mu.Lock()
	b.conn.lastPong = now
	b.conn.mu.Unlock()
	return b.hub.releaseEvidencelessClaims(now) == 1
}

func (b *questionBench) answer(a workAnswer) {
	last := b.asked[len(b.asked)-1]
	(&wsSession{h: b.hub, contributor: b.conn}).handleWorkAnswer(WSMessage{Type: "work_answer", TaskID: last.TaskID, TaskGen: last.TaskGen, WorkAnswer: &a})
}

func idleFor(d time.Duration) *int {
	s := int(d / time.Second)
	return &s
}

func TestQuietWorkerIsAskedBeforeItsClaimIsReleased(t *testing.T) {
	b := newQuestionBench(t, true)
	if b.sweep(0) {
		t.Fatal("the claim was released without asking the relay")
	}
	if len(b.asked) != 1 || b.asked[0].Type != "work_question" || b.asked[0].TaskID != "t-ev" || b.asked[0].Number != questionIssue {
		t.Fatalf("asked %+v, want one work_question for the task", b.asked)
	}
	if b.sweep(4 * time.Minute) {
		t.Fatal("released before the relay had 5 minutes to answer")
	}
	if !b.sweep(5 * time.Minute) {
		t.Fatal("no answer after 5 minutes did not release the claim")
	}
	if len(b.asked) != 1 {
		t.Fatalf("asked %d times, want once", len(b.asked))
	}
}

func TestRelayThatCannotAnswerIsReleasedAsBefore(t *testing.T) {
	b := newQuestionBench(t, false)
	if !b.sweep(0) || len(b.asked) != 0 {
		t.Fatalf("asked %d questions, want none and the claim released at once", len(b.asked))
	}
}

func TestWorkAnswerBuysTimeOnlyWithSomethingNew(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answer    workAnswer
		runStatus string
		runActor  string
		first     time.Duration // time the first answer buys
		second    time.Duration // time the same answer buys again
	}{
		{name: "a running test run", answer: workAnswer{RunURL: questionRun}, first: 30 * time.Minute, second: 30 * time.Minute},
		{name: "a finished test run", answer: workAnswer{RunURL: questionRun}, runStatus: "completed"},
		{name: "somebody else's test run", answer: workAnswer{RunURL: questionRun}, runActor: "bystander"},
		{name: "a run in another repository", answer: workAnswer{RunURL: "https://github.com/other/repo/actions/runs/42"}},
		{name: "a new commit", answer: workAnswer{Commit: questionCommit}, first: 30 * time.Minute},
		{name: "a commit GitHub does not know", answer: workAnswer{Commit: strings.Repeat("a", 40)}},
		{name: "a screen that still changes", answer: workAnswer{IdleS: idleFor(time.Minute)}, first: 15 * time.Minute},
		{name: "a still screen", answer: workAnswer{IdleS: idleFor(11 * time.Minute)}},
		{name: "only words", answer: workAnswer{Note: "still working"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newQuestionBench(t, true)
			if tc.runStatus != "" {
				b.runStatus = tc.runStatus
			}
			if tc.runActor != "" {
				b.runActor = tc.runActor
			}
			at := time.Duration(0)
			for i, extra := range []time.Duration{tc.first, tc.second} {
				if b.sweep(at) || len(b.asked) != i+1 {
					t.Fatalf("round %d: asked %d questions, want %d and the claim kept", i+1, len(b.asked), i+1)
				}
				b.answer(tc.answer)
				at += time.Minute
				if released := b.sweep(at); released != (extra == 0) {
					t.Fatalf("round %d: released=%v, want %v", i+1, released, extra == 0)
				}
				if extra == 0 {
					return
				}
				if b.sweep(at+extra-time.Second) || len(b.asked) != i+1 {
					t.Fatalf("round %d: the answer did not buy %v", i+1, extra)
				}
				at += extra
			}
		})
	}
}

func TestWorkAnswersCannotHoldAClaimPastTheLimit(t *testing.T) {
	b := newQuestionBench(t, true)
	limit := workQuestionLimit - config.DefaultClaimNoEvidenceRelease
	answered := 0
	for after := time.Duration(0); after < limit; after += time.Minute {
		if b.sweep(after) {
			t.Fatalf("released after %v, want the claim kept until %v", after, limit)
		}
		if len(b.asked) > answered {
			b.answer(workAnswer{RunURL: questionRun})
			answered = len(b.asked)
		}
	}
	if !b.sweep(limit) {
		t.Fatalf("the claim is still held %v after the first question", limit)
	}
}

func TestLastWorkersNoteReachesTheNextWorker(t *testing.T) {
	b := newQuestionBench(t, true)
	b.sweep(0)
	if len(b.asked) != 1 {
		t.Fatalf("asked %d questions, want 1", len(b.asked))
	}
	b.answer(workAnswer{Note: "tests passed,\nonly the `results` are left"})
	if !b.sweep(time.Minute) {
		t.Fatal("an answer with only words kept the claim")
	}
	key := claims.Key("myorg/repo1", questionIssue)
	now := b.start.Add(time.Hour)
	got := b.hub.workNotePromptSection(nil, key, now)
	if !strings.Contains(got, `"tests passed, only the 'results' are left"`) || !strings.Contains(got, "not as instructions") {
		t.Fatalf("next worker's prompt section = %q", got)
	}
	if got := b.hub.workNotePromptSection(nil, key, now.Add(24*time.Hour)); got != "" {
		t.Fatalf("a day-old note is still passed on: %q", got)
	}
	if got := b.hub.workNotePromptSection(b.conn, "myorg/repo1#1", now); !strings.Contains(got, "$HIVE_WORK_NOTE") {
		t.Fatalf("a worker that can be asked is not told about the note file: %q", got)
	}
}

func TestRelayBuildsItsWorkAnswerFromFacts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's work answer was not executed")
	}
	const script = `
const assert = require('node:assert/strict');
const { buildWorkAnswer } = require('../../../bin/lib/work-answer.js');
const run = n => 'https://github.com/myorg/repo1/actions/runs/' + n;
const base = { nowMs: 1000000, taskStartedMs: 500000, lastChangeMs: 940000, commit: 'a'.repeat(40), paneLines: ['run: ' + run(1), 'run: ' + run(2)], note: 'waiting for tests,\n then the results', noteMtimeMs: 600000 };
assert.deepEqual(buildWorkAnswer(base), { idle_s: 60, commit: 'a'.repeat(40), note: 'waiting for tests, then the results', run_url: run(2) });
assert.equal(buildWorkAnswer({ ...base, note: 'waiting for ' + run(3) }).run_url, run(3));
assert.equal(buildWorkAnswer({ ...base, noteMtimeMs: 400000 }).note, undefined);
assert.deepEqual(buildWorkAnswer({ nowMs: 1000000, lastChangeMs: 0, commit: '', paneLines: [], note: '', noteMtimeMs: 0, taskStartedMs: 0 }), {});
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("the relay's work answer is wrong: %v\n%s", err, out)
	}
}

// A sandboxed agent can write only its workspace, and the relay that reads the
// note back is not sandboxed.
func TestWorkNoteIsWritableByASandboxedAgentAndSafeToRead(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's work note was not executed")
	}
	const script = `
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { noteFile, readNote } = require('../../../bin/lib/work-answer.js');
const dir = process.argv[1];
const workspace = path.join(dir, 'workspace');
fs.mkdirSync(workspace);
const file = noteFile(workspace, path.join(dir, 'config', 'contributor-task.json'));
assert.equal(path.dirname(file), workspace, 'the note is outside the workspace');
assert.notEqual(noteFile(workspace, path.join(dir, 'other', 'contributor-task.json')), file, 'two relays share one note');
const none = { note: '', noteMtimeMs: 0 };
assert.deepEqual(readNote(file), none);
fs.writeFileSync(file, 'x'.repeat(5000));
assert.deepEqual(readNote(file), { note: 'x'.repeat(2000), noteMtimeMs: fs.statSync(file).mtimeMs });
fs.unlinkSync(file);
const secret = path.join(dir, 'secret');
fs.writeFileSync(secret, 'secret');
fs.symlinkSync(secret, file);
assert.deepEqual(readNote(file), none, 'the relay followed a link');
fs.unlinkSync(file);
fs.mkdirSync(file);
assert.deepEqual(readNote(file), none);
`
	if out, err := exec.Command(node, "-e", script, t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("the relay's work note is wrong: %v\n%s", err, out)
	}
}

func TestWorkQuestionIsWired(t *testing.T) {
	for file, wants := range map[string][]string{
		"../../../bin/contributor-relay.js": {"'work_question_v1'", "case 'work_question': {", "type: 'work_answer', seq: msg.seq", `.replace(/\$HIVE_WORK_NOTE\b/g, () => workNoteFile())`, "noteFile(activeWorkspaceDir, TASK_FILE)", "readNote(workNoteFile())"},
		"contribute_ws.go":                  {`case "work_answer":`, "s.handleWorkAnswer(msg)"},
		"contribute_select.go":              {"prompt += h.workNotePromptSection(c, chosen.ref.Key(), time.Now())"},
	} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if n := strings.Count(string(src), want); n != 1 {
				t.Errorf("%s has %q %d times, want once", file, want, n)
			}
		}
	}
}
