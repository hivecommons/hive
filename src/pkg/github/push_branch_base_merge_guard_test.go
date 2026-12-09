package github

import (
	"context"
	"os"
	"strings"
	"testing"
)

// scriptedPushExec answers the guard's git calls from a map keyed on the
// first git argument.
func scriptedPushExec(t *testing.T, answers map[string]string, failing ...string) {
	t.Helper()
	old := pushBranchExec
	pushBranchExec = func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, error) {
		for _, f := range failing {
			if args[0] == f {
				return "boom", os.ErrInvalid
			}
		}
		return answers[args[0]], nil
	}
	t.Cleanup(func() { pushBranchExec = old })
}

func guardClient(t *testing.T, mode string, gated bool) *Client {
	t.Helper()
	c := pushTestClient(t, "http://127.0.0.1:1")
	p, _, _ := fakeQueueGateProbe(mode, gated)
	c.queueGateOnce.Do(func() { c.queueGate = p })
	return c
}

func TestPushBranchBaseMergeRefusal(t *testing.T) {
	const sha, p1, p2, tree = "m1", "a1", "b2", "t3"
	merge := sha + " " + p1 + " " + p2
	base := map[string]string{
		"rev-list":     merge,
		"for-each-ref": "refs/remotes/origin/main",
		"merge-tree":   tree + "\n",
		"rev-parse":    tree,
	}
	with := func(over map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		name    string
		mode    string
		answers map[string]string
		failing []string
		refuse  bool
	}{
		{"clean base merge, enforce", QueueAwareBaseSyncEnforce, base, nil, true},
		{"shadow never refuses", QueueAwareBaseSyncShadow, base, nil, false},
		{"merge that resolved conflicts", QueueAwareBaseSyncEnforce, with(map[string]string{"rev-parse": "other"}), nil, false},
		{"conflicting merge-tree", QueueAwareBaseSyncEnforce, base, []string{"merge-tree"}, false},
		{"non-merge commit", QueueAwareBaseSyncEnforce, with(map[string]string{"rev-list": sha + " " + p1}), nil, false},
		{"merge plus another commit", QueueAwareBaseSyncEnforce, with(map[string]string{"rev-list": merge + "\nc4 " + sha}), nil, false},
		{"second parent not on base", QueueAwareBaseSyncEnforce, with(map[string]string{"for-each-ref": "refs/remotes/origin/other"}), nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := guardClient(t, tc.mode, true)
			if tc.mode == QueueAwareBaseSyncEnforce {
				c.SetQueueAwareBaseSync(tc.mode, 0)
			}
			scriptedPushExec(t, tc.answers, tc.failing...)
			got := c.pushBranchBaseMergeRefusal(context.Background(), "/x", nil, "o/r", "main", sha)
			if (got != "") != tc.refuse {
				t.Fatalf("refusal = %q, want refuse=%v", got, tc.refuse)
			}
			if tc.refuse && !strings.Contains(got, "clean merge of main") {
				t.Fatalf("refusal %q does not explain itself", got)
			}
		})
	}
	t.Run("ungated base pushes", func(t *testing.T) {
		c := guardClient(t, QueueAwareBaseSyncEnforce, false)
		c.SetQueueAwareBaseSync(QueueAwareBaseSyncEnforce, 0)
		scriptedPushExec(t, base)
		if got := c.pushBranchBaseMergeRefusal(context.Background(), "/x", nil, "o/r", "main", sha); got != "" {
			t.Fatalf("refusal = %q on an ungated base", got)
		}
	})
}

func TestPushBranchRequestRefusesCleanBaseMergeEndToEnd(t *testing.T) {
	c := guardClient(t, QueueAwareBaseSyncEnforce, true)
	c.SetQueueAwareBaseSync(QueueAwareBaseSyncEnforce, 0)
	scriptedPushExec(t, map[string]string{
		"rev-parse": "t3", "rev-list": "m1 a1 b2", "for-each-ref": "refs/remotes/origin/main", "merge-tree": "t3\n",
	})
	dir := withPushDir(t)
	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())
	resp := readPushBranchResult(t, reqPath)
	if resp.OK || !strings.Contains(resp.Error, "clean merge of main") {
		t.Fatalf("result = %+v, want the clean base merge refused with a reason", resp)
	}
}
