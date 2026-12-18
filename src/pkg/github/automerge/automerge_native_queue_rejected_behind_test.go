package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/convergence/proof"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// NativeQueueRejectedBehind is what the dependency-bot sweep reads to ask a
// bot to rebase a head the merge queue rejected for being behind its base.
// It must answer from the lanes' own mark, through a fresh engine over the
// same client (the sweep builds one), for a rejection the lane watched and
// for one it rebuilt from the journal after a restart. It names only that
// head, and only once a lane's compare found the head behind: a rejected
// head that is up to date with its base is not one.
func TestNativeQueueRejectedBehindIsTheLanesMarkForThatHead(t *testing.T) {
	const bot = "renovate[bot]"
	for _, tc := range []struct {
		name       string
		behindBy   int
		restart    bool
		wantThird  string
		wantBehind bool
	}{
		{name: "behind, watched in process", behindBy: 2, wantThird: "behind", wantBehind: true},
		{name: "behind, rebuilt from the journal after a restart", behindBy: 2, restart: true, wantThird: "behind", wantBehind: true},
		{name: "up to date with its base", behindBy: 0, wantThird: nativeQueueReasonRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var merged []int
			api := newAutoMergeSweepAPI(t, "", []sweepPR{{number: 7, nodeID: "PR_7", author: bot, baseRef: "main", baseSHA: "base1", mergeableState: "blocked", statusState: "success", checkStatus: "completed", checkConclusion: "success"}}, &merged, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/compare/"):
					_ = json.NewEncoder(w).Encode(map[string]any{"behind_by": tc.behindBy, "ahead_by": 1, "base_commit": map[string]string{"sha": "base1"}})
				case r.Method == http.MethodGet:
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected write %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			defer api.Close()
			dir := t.TempDir()
			engine := func() (*Engine, *hgithub.Client) {
				c := newAutoMergeSweepClient(api.URL)
				client := c.transport.(*hgithub.Client)
				c.trustedBotAuthors = func() map[string]bool { return map[string]bool{bot: true} }
				enableNativeQueue(c, NativeMergeQueuePolicy{Enabled: true, SkipCurrentBaseGate: true})
				c.mutation = queueJournal(t, dir, proof.ModeShadow)
				return c, client
			}
			pass := func(c *Engine) string {
				t.Helper()
				_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
				if err != nil {
					t.Fatalf("reason=%q error=%v", reason, err)
				}
				return reason
			}

			c, client := engine()
			f := &nativeQueueFake{Transport: c.transport, state: hgithub.NativeMergeQueueState{ID: "PR_7", HeadRefOid: "sha7", IsMergeQueueEnabled: true}}
			c.transport = f
			// What the sweep reads: a one-shot engine over the lanes' client.
			sweepSees := func(head string) bool {
				return New(client, Options{}).NativeQueueRejectedBehind("acme/widget", 7, head)
			}

			if reason := pass(c); !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 1 {
				t.Fatalf("first pass: reason=%q enqueues=%d, want the bypass to enqueue", reason, f.enqueues)
			}
			if sweepSees("sha7") {
				t.Fatal("queued head reported rejected as behind before any rejection")
			}
			removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")
			if tc.restart {
				c, client = engine()
				c.transport = f
			}
			if reason := pass(c); reason != nativeQueueReasonRejected || f.enqueues != 1 {
				t.Fatalf("second pass: reason=%q enqueues=%d, want %q and no new enqueue", reason, f.enqueues, nativeQueueReasonRejected)
			}
			if sweepSees("sha7") {
				t.Fatal("rejection reported behind before a lane compared the head with its base")
			}
			if reason := pass(c); reason != tc.wantThird || f.enqueues != 1 {
				t.Fatalf("third pass: reason=%q enqueues=%d, want %q and no new enqueue", reason, f.enqueues, tc.wantThird)
			}
			if got := sweepSees("sha7"); got != tc.wantBehind {
				t.Fatalf("NativeQueueRejectedBehind(sha7) = %v, want %v", got, tc.wantBehind)
			}
			if sweepSees("sha8") || New(client, Options{}).NativeQueueRejectedBehind("acme/widget", 8, "sha7") {
				t.Fatal("the mark must name only PR 7's rejected head")
			}
			if len(merged) != 0 {
				t.Fatalf("merged=%v, want none", merged)
			}
		})
	}
}
