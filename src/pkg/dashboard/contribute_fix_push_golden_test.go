package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// fixPushGoldenPath is the lent push fixture shared with the relay's tests
// (bin/lib/fix-push.test.js, bin/contributor-relay.test.js).
var fixPushGoldenPath = filepath.Join("..", "..", "..", "testdata", "fix-push-credential.golden.json")

// asJSONMap is v as it goes over the wire.
func asJSONMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// onlyKeys is got cut down to want's keys.
func onlyKeys(got, want map[string]any) map[string]any {
	out := map[string]any{}
	for k := range want {
		if v, ok := got[k]; ok {
			out[k] = v
		}
	}
	return out
}

// The relay's tests feed testdata/fix-push-credential.golden.json to its
// validator. This pins that fixture to what the hub really sends for a lent
// task, so neither side can change alone (hivecommons/hive#26510).
func TestFixPushCredentialGolden(t *testing.T) {
	raw, err := os.ReadFile(fixPushGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Assign     map[string]any `json:"task_assign"`
		Credential map[string]any `json:"fix_push_credential"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	goldenPR := golden.Assign["fix_prs"].([]any)[0].(map[string]any)
	head := goldenPR["head_sha"].(string)

	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.hub.fixPushMintHook = func(string, string) (string, error) {
		return golden.Credential["github_token"].(string), nil
	}
	lp.seedFacts(fixPushFactsEntry{author: "alice", headRepo: "org/r", headRef: goldenPR["head_ref"].(string), headSHA: head})
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: head, OpenedAt: time.Now().Add(-time.Hour)})
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil {
		t.Fatal("no lent task")
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	creds := lp.frames("fix_push_credential")
	if len(creds) != 1 {
		t.Fatalf("got %d credential frames, want 1", len(creds))
	}
	if creds[0].TaskID != msg.TaskID || creds[0].TaskGen != msg.TaskGen || msg.TaskGen == 0 {
		t.Fatal("the credential does not name the assigned task and generation")
	}
	if _, err := time.Parse(time.RFC3339, creds[0].TokenExpiresAt); err != nil {
		t.Fatalf("token_expires_at: %v", err)
	}

	// The task id, generation, sequence and expiry differ on every run.
	assign, cred := asJSONMap(t, msg), asJSONMap(t, creds[0])
	for _, k := range []string{"task_id", "task_gen"} {
		assign[k] = golden.Assign[k]
	}
	for _, k := range []string{"seq", "task_id", "task_gen", "token_expires_at"} {
		if _, ok := cred[k]; !ok {
			t.Fatalf("the credential frame has no %s", k)
		}
		cred[k] = golden.Credential[k]
	}
	if !reflect.DeepEqual(cred, golden.Credential) {
		t.Errorf("credential frame differs from the golden one:\n got %v\nwant %v", cred, golden.Credential)
	}
	// The assignment also carries the prompt and display fields; compare
	// what the relay builds its record from.
	assign = onlyKeys(assign, golden.Assign)
	prs, _ := assign["fix_prs"].([]any)
	if len(prs) != 1 {
		t.Fatalf("fix_prs = %v, want one", assign["fix_prs"])
	}
	assign["fix_prs"] = []any{onlyKeys(prs[0].(map[string]any), goldenPR)}
	if !reflect.DeepEqual(assign, golden.Assign) {
		t.Errorf("task_assign differs from the golden one:\n got %v\nwant %v", assign, golden.Assign)
	}
}

// A relay that cannot use its key never tried the fix: the PR goes back with
// no attempt counted and stays lendable, and the key is revoked.
func TestFixLentPushUnusableReturnsWithoutAttempt(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil {
		t.Fatal("no lent task")
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	lp.hub.failFixTask(lp.reader, WSMessage{Type: "task_failed", TaskID: msg.TaskID, FailureKind: "environment",
		Reason: "the relay could not use the lent push key (token)", LentPushResult: fixLentPushUnusable, LentPushDetail: "token"})
	queued := lp.hub.fixQueue().Queued("")
	if len(queued) != 1 || queued[0].Number != 7 || queued[0].Attempts != 0 {
		t.Fatalf("queued = %+v, want the PR back with no attempt counted", queued)
	}
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, time.Now()); got != "" {
		t.Fatalf("refusal = %q, want the PR still lendable", got)
	}
	if got := lp.revokedKeys(); len(got) != 1 {
		t.Fatalf("revoked %d keys, want the task's one", len(got))
	}
}
