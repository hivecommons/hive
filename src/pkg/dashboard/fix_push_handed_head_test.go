package dashboard

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#28094: a task rebuilt from the scheduler's dispatch asks
// about the head it was handed, not the one the PR was enqueued at again while
// the task ran, which may be the run's own push.
func TestRebuiltFixTaskKeepsHandedHead(t *testing.T) {
	cases := []struct {
		name   string
		read   string // the head the hand-out reads; empty: the read fails
		want   string
		unread bool
	}{
		{name: "head read at hand-out", read: "handed", want: "handed"},
		{name: "head read fails", want: "queued", unread: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, srv := covK2Hub(t)
			srv.deps.Config.Contribute.MaxParallelFixes = 4
			hub.fixSched = fixqueue.New(fixqueue.Options{Now: time.Now})
			hub.taskRunLogFile = filepath.Join(t.TempDir(), taskRunLogFileName)
			t.Cleanup(hub.fixPushChecks.Wait)
			hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
				return fixPRStateOpen, "", nil
			}
			hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
				if tc.read == "" {
					return nil, errors.New("read failed")
				}
				return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(tc.read)}}, nil
			}
			c := fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())
			c.currentTask = &WSTaskAssign{TaskID: "issue-1", Kind: "issue", Repo: "org/r", Number: 1}
			got := captureFixDispatch(hub)
			hub.fixQueue().Enqueue("bob", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "queued", Title: "red"})
			hub.rememberFixOwner("bob", "org/r#7")
			hub.dispatchFixes([]*ContributorConnection{c}, false)
			if len(*got) != 1 {
				t.Fatalf("dispatches = %+v, want one", *got)
			}
			taskID := (*got)[0].TaskID

			hub.fixQueue().Enqueue("bob", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "pushed", Title: "red"})
			c.mu.Lock()
			c.dropFixTaskLocked(taskID) // the socket that was handed the task is gone
			c.mu.Unlock()
			var asked []WSFixPR
			hub.fixPushCheckHook = func(_ string, prs []WSFixPR, _ time.Time) (string, bool) {
				asked = prs
				return fixPushNone, true
			}
			if !hub.completeFixTask(c, taskID, "") {
				t.Fatal("completeFixTask did not settle the fix")
			}
			hub.fixPushChecks.Wait()

			if len(asked) != 1 || asked[0].HeadSHA != tc.want || asked[0].headUnread != tc.unread {
				t.Fatalf("push check asked about %+v, want head %q, unread %v", asked, tc.want, tc.unread)
			}
		})
	}
}
