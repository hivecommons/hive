package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// workflowFollowUpServer serves the one issue a follow-up acts on (author,
// labels) and records every write request. A posted comment is replayed in
// the comment list so the reconciling write observes its own effect.
func workflowFollowUpServer(t *testing.T, issue map[string]any) (*httptest.Server, *workflowFollowUpWrites) {
	t.Helper()
	w := &workflowFollowUpWrites{}
	var comments []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/testorg/testrepo/issues/7", func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(rw).Encode(issue)
			return
		}
		w.record(r.Method + " " + r.URL.Path)
		_ = json.NewEncoder(rw).Encode(map[string]any{"id": 1})
	})
	mux.HandleFunc("/repos/testorg/testrepo/issues/7/comments", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(rw).Encode(comments)
			return
		}
		w.writes = append(w.writes, r.Method+" "+r.URL.Path)
		var posted map[string]any
		_ = json.NewDecoder(r.Body).Decode(&posted)
		if body, _ := posted["body"].(string); body != "" {
			w.bodies = append(w.bodies, body)
		}
		posted["id"] = len(comments) + 1
		comments = append(comments, posted)
		_ = json.NewEncoder(rw).Encode(posted)
	})
	labelWrites := func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.record(r.Method + " " + r.URL.Path)
		}
		_ = json.NewEncoder(rw).Encode(issue["labels"])
	}
	mux.HandleFunc("/repos/testorg/testrepo/issues/7/labels", labelWrites)
	mux.HandleFunc("/repos/testorg/testrepo/issues/7/labels/", labelWrites)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, w
}

type workflowFollowUpWrites struct {
	mu     sync.Mutex
	writes []string
	bodies []string
}

func (w *workflowFollowUpWrites) record(entry string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, entry)
}

func (w *workflowFollowUpWrites) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.writes...)
}

func (w *workflowFollowUpWrites) commentBodies() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.bodies...)
}

func workflowFollowUpGate(t *testing.T, level int) *writeback.Gate {
	t.Helper()
	return writeback.New(writeback.Config{}, writeback.Deps{
		LevelFor:    func(string) int { return level },
		OptInLabels: func(string) []string { return []string{"hive-review"} },
		RepoListed:  func(string) bool { return true },
	}, filepath.Join(t.TempDir(), "writeback.json"))
}

func workflowFollowUpRef() stageengine.Ref {
	return stageengine.Ref{Owner: "testorg", Repo: "testrepo", Number: 7, Kind: stagelabels.IssueItem}
}

func workflowFollowUpRequest(run bool) stageengine.FollowUpRequest {
	return stageengine.FollowUpRequest{
		Ref:      workflowFollowUpRef(),
		Workflow: "cncf-techdocs-assessment",
		From:     "requested",
		To:       "accepted",
		Effect:   workflowmodel.Effect{On: "accepted", Action: workflowmodel.EffectComment, Params: map[string]string{"body": "the validated project contacts, before drafting"}},
		Run:      run,
	}
}

// TestApplyWorkflowFollowUp_HeldBelowLevel: an action the write-back gate
// keeps below the repository's level is held, not run and not an error —
// the journal and the log must be able to tell it from one that ran
// (hivecommons/hive#28727).
func TestApplyWorkflowFollowUp_HeldBelowLevel(t *testing.T) {
	srv, w := workflowFollowUpServer(t, map[string]any{
		"number": 7, "state": "open", "created_at": "2027-01-01T12:00:00Z",
		"user":   map[string]any{"login": "someone", "type": "User"},
		"labels": []map[string]any{{"name": "bug"}},
	})
	c := newTestClient(t, srv, "testorg", []string{"testrepo"})
	c.SetWritebackGate(workflowFollowUpGate(t, 1))

	res, err := c.ApplyWorkflowFollowUp(context.Background(), workflowFollowUpRequest(true))
	if err != nil {
		t.Fatalf("ApplyWorkflowFollowUp: %v", err)
	}
	if !res.Held || res.Changed {
		t.Fatalf("result %+v, want held and not changed", res)
	}
	if got := w.all(); len(got) != 0 {
		t.Fatalf("a held action touched GitHub: %v", got)
	}
}

// TestApplyWorkflowFollowUp_CommentsOnceAdmitted: on an item a person opted
// in, at the gate_comment kind's level, the compiled comment lands.
func TestApplyWorkflowFollowUp_CommentsOnceAdmitted(t *testing.T) {
	srv, w := workflowFollowUpServer(t, map[string]any{
		"number": 7, "state": "open", "created_at": "2027-01-01T12:00:00Z",
		"user":   map[string]any{"login": "someone", "type": "User"},
		"labels": []map[string]any{{"name": "hive-review"}},
	})
	c := newTestClient(t, srv, "testorg", []string{"testrepo"})
	c.SetWritebackGate(workflowFollowUpGate(t, 5))

	res, err := c.ApplyWorkflowFollowUp(context.Background(), workflowFollowUpRequest(true))
	if err != nil {
		t.Fatalf("ApplyWorkflowFollowUp: %v", err)
	}
	if res.Held {
		t.Fatalf("result %+v, want the admitted write to run", res)
	}
	if got := w.all(); len(got) != 1 || got[0] != "POST /repos/testorg/testrepo/issues/7/comments" {
		t.Fatalf("writes %v, want exactly the comment", got)
	}
}

// TestApplyWorkflowFollowUp_RollbackNeverWrites: Run false is the workflow
// rollback mode — the adapter answers before it reads the item or asks the
// gate, and nothing reaches GitHub.
func TestApplyWorkflowFollowUp_RollbackNeverWrites(t *testing.T) {
	srv, w := workflowFollowUpServer(t, map[string]any{
		"number": 7, "state": "open", "created_at": "2027-01-01T12:00:00Z",
		"user":   map[string]any{"login": "someone", "type": "User"},
		"labels": []map[string]any{{"name": "hive-review"}},
	})
	c := newTestClient(t, srv, "testorg", []string{"testrepo"})
	// The gate would admit the write; the switch must still keep it dry.
	c.SetWritebackGate(workflowFollowUpGate(t, 5))

	res, err := c.ApplyWorkflowFollowUp(context.Background(), workflowFollowUpRequest(false))
	if err != nil {
		t.Fatalf("ApplyWorkflowFollowUp: %v", err)
	}
	if res.Held || res.Changed {
		t.Fatalf("result %+v, want a dry no-op", res)
	}
	if got := w.all(); len(got) != 0 {
		t.Fatalf("rollback wrote to GitHub: %v", got)
	}
}

// The write-back gate refuses an unlabelled person's item even at the
// kind's level: needs-opt-in-label, not held-below-level, is a hold the
// operator lifts on the item.
func TestApplyWorkflowFollowUp_NeedsOptInLabel(t *testing.T) {
	srv, w := workflowFollowUpServer(t, map[string]any{
		"number": 7, "state": "open", "created_at": "2027-01-01T12:00:00Z",
		"user":   map[string]any{"login": "someone", "type": "User"},
		"labels": []map[string]any{{"name": "bug"}},
	})
	c := newTestClient(t, srv, "testorg", []string{"testrepo"})
	c.SetWritebackGate(workflowFollowUpGate(t, 5))

	res, err := c.ApplyWorkflowFollowUp(context.Background(), workflowFollowUpRequest(true))
	if err != nil {
		t.Fatalf("ApplyWorkflowFollowUp: %v", err)
	}
	if !res.Held || res.Changed {
		t.Fatalf("result %+v, want held and not changed", res)
	}
	if got := w.all(); len(got) != 0 || strings.Contains(strings.Join(got, " "), "comments") {
		t.Fatalf("an opted-out item was written to: %v", got)
	}
}

// TestApplyWorkflowFollowUp_CommentSanitisedAtWrite: the compiler refuses
// an over-long or @-mentioning comment body, and the executor re-checks
// both at the write — the same defense in depth as its action-name switch —
// so a journal entry that reached the forge past Compile can neither flood
// an item nor ping a user or team with the hive's credentials
// (hivecommons/hive#28727).
func TestApplyWorkflowFollowUp_CommentSanitisedAtWrite(t *testing.T) {
	srv, w := workflowFollowUpServer(t, map[string]any{
		"number": 7, "state": "open", "created_at": "2027-01-01T12:00:00Z",
		"user":   map[string]any{"login": "someone", "type": "User"},
		"labels": []map[string]any{{"name": "hive-review"}},
	})
	c := newTestClient(t, srv, "testorg", []string{"testrepo"})
	c.SetWritebackGate(workflowFollowUpGate(t, 5))

	req := workflowFollowUpRequest(true)
	req.Effect.Params["body"] = "ping @everyone and mail ops@example.com " + strings.Repeat("y", followUpCommentMaxBytes)
	res, err := c.ApplyWorkflowFollowUp(context.Background(), req)
	if err != nil {
		t.Fatalf("ApplyWorkflowFollowUp: %v", err)
	}
	if res.Held {
		t.Fatalf("result %+v, want the admitted write to run", res)
	}
	bodies := w.commentBodies()
	if len(bodies) != 1 {
		t.Fatalf("comment bodies %q, want exactly one", bodies)
	}
	if strings.Contains(bodies[0], "@") {
		t.Fatalf("an @ survived into the posted body: %q", bodies[0])
	}
	if !strings.Contains(bodies[0], "(at)everyone") || !strings.Contains(bodies[0], "(at)example.com") {
		t.Fatalf("mentions were not visibly neutralised: %q", bodies[0])
	}
	if got := len([]rune(bodies[0])); got > followUpCommentMaxBytes {
		t.Fatalf("posted body is %d runes, want at most %d", got, followUpCommentMaxBytes)
	}
}

// TestApplyWorkflowFollowUp_RefusesMergeControlLabels: the executor refuses a
// merge-control label on its own, even where the write-back gate would admit
// the write, so an action that got past Compile cannot apply or lift a merge
// gate (hivecommons/hive#29564).
func TestApplyWorkflowFollowUp_RefusesMergeControlLabels(t *testing.T) {
	for _, label := range []string{
		"lgtm", "approved", "approve", "hold", "on-hold", "hold/review",
		"do-not-merge", "do-not-merge/hold", "do-not-merge/work-in-progress",
		"needs-human", "needs-decision", "decision-needed", "ready-for-review",
		"needs-owner-merge", "hive-pause/some-hive", "merge-method/merge", "LGTM",
	} {
		for _, action := range []string{workflowmodel.EffectAddLabel, workflowmodel.EffectRemoveLabel} {
			t.Run(action+" "+label, func(t *testing.T) {
				itemLabels := []map[string]any{{"name": "hive-review"}}
				if action == workflowmodel.EffectRemoveLabel {
					itemLabels = append(itemLabels, map[string]any{"name": label})
				}
				srv, w := workflowFollowUpServer(t, map[string]any{
					"number": 7, "state": "open", "created_at": "2027-01-01T12:00:00Z",
					"user":   map[string]any{"login": "someone", "type": "User"},
					"labels": itemLabels,
				})
				c := newTestClient(t, srv, "testorg", []string{"testrepo"})
				c.SetWritebackGate(workflowFollowUpGate(t, 5))

				req := workflowFollowUpRequest(true)
				req.Effect = workflowmodel.Effect{On: "accepted", Action: action, Params: map[string]string{"label": label}}
				res, err := c.ApplyWorkflowFollowUp(context.Background(), req)
				if err == nil || !strings.Contains(err.Error(), "merge-control") {
					t.Fatalf("err = %v, want a merge-control refusal", err)
				}
				if res.Changed {
					t.Fatalf("result %+v, want no change", res)
				}
				if got := w.all(); len(got) != 0 {
					t.Fatalf("a refused action touched GitHub: %v", got)
				}
			})
		}
	}
}
