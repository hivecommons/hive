package dashboard

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// readFixFrames collects every frame the relay receives within d.
func readFixFrames(t *testing.T, client *websocket.Conn, d time.Duration) []map[string]any {
	t.Helper()
	var out []map[string]any
	deadline := time.Now().Add(d)
	for {
		_ = client.SetReadDeadline(deadline)
		_, raw, err := client.ReadMessage()
		if err != nil {
			return out
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		out = append(out, m)
	}
}

// revokedTaskIDs returns the task IDs of every task_revoke frame.
func revokedTaskIDs(frames []map[string]any) []string {
	var revoked []string
	for _, f := range frames {
		if f["type"] == "task_revoke" {
			id, _ := f["task_id"].(string)
			revoked = append(revoked, id)
		}
	}
	return revoked
}

// hivecommons/hive#21901: a fix-pr handed out at a task boundary runs as the
// relay's primary task and reports progress like one once its grace period
// ends. It is tracked in fixTasks and holds no lease, so that progress must
// not be read as a resume claim and answered with task_revoke (which killed
// the fix mid-run). A task the hub never issued is still revoked; its frame
// doubles as the marker that the fix progress was handled (frames arrive in
// order).
func TestBoundaryFixTaskProgressIsNotRevoked(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	hub.fixQueue().Enqueue("alice", fixqueue.Item{
		Repo: "hivecommons/hive", Number: 21833, HeadSHA: "abc123", OpenedAt: time.Now(),
		Cause: fixqueue.Cause{Signature: "check-failing:build", Check: "build"},
	})
	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	task := hub.selectFixTask(relay)
	if task == nil || task.Kind != taskKindFixPR || task.TaskID == "" {
		t.Fatalf("selectFixTask = %+v, want a fix-pr task at the boundary", task)
	}
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want 1", len(*got))
	}

	server, client := wsPipe(t)
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: task.TaskID, TaskGen: task.TaskGen, Repo: task.Repo, Number: task.Number})
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: task.TaskID, TaskGen: task.TaskGen, Repo: task.Repo, Number: task.Number})
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: "not-mine", Repo: task.Repo, Number: 1})

	if revoked := revokedTaskIDs(readFixFrames(t, client, time.Second)); len(revoked) != 1 || revoked[0] != "not-mine" {
		t.Fatalf("task_revoke frames for %v, want only [not-mine] (never the boundary fix %s)", revoked, task.TaskID)
	}
	relay.mu.Lock()
	_, held := relay.fixTasks[task.TaskID]
	relay.mu.Unlock()
	if !held {
		t.Fatalf("the boundary fix task %s is no longer tracked after its progress", task.TaskID)
	}
}

// A fix-pr the scheduler books in flight survives the relay's 1006
// reconnect: the new connection never saw the task_assign, yet its
// task_progress is a resume, not a claim to revoke. A fix-pr the scheduler
// no longer holds is still refused.
func TestFixTaskProgressAfterReconnectIsNotRevoked(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Millisecond
	got := captureFixDispatch(hub)
	old := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	hub.Nudge(context.Background(), fixNudge("hive", 21833, "build"))
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want 1", len(*got))
	}
	task := (*got)[0]
	// The socket drops; the relay reconnects on a fresh connection.
	hub.mu.Lock()
	delete(hub.connections, old.connID)
	hub.mu.Unlock()
	server, client := wsPipe(t)
	relay := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	relay.ws = server
	sess := &wsSession{h: hub, conn: server, contributor: relay}

	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: task.TaskID, Repo: task.Repo, Number: task.Number})
	sess.handleTaskProgress(WSMessage{Type: "task_progress", TaskID: "fix-alice-99", Repo: task.Repo, Number: task.Number})
	if revoked := revokedTaskIDs(readFixFrames(t, client, time.Second)); len(revoked) != 1 || revoked[0] != "fix-alice-99" {
		t.Fatalf("task_revoke frames for %v, want only [fix-alice-99] (never the in-flight %s)", revoked, task.TaskID)
	}
	relay.mu.Lock()
	_, adopted := relay.fixTasks[task.TaskID]
	relay.mu.Unlock()
	if !adopted {
		t.Fatalf("the resumed fix task was not adopted by the new connection")
	}
}
