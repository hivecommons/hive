package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The hive learns of a fix task on a new connection only from a progress report
// that arrives before the primary task's resume. A later one is judged against
// the primary task's generation and revoked, which would stop a healthy
// parallel fix session (hivecommons/hive#27910).
const relayParallelFixReconnectCheck = `
const before = sent.length;
relay.handleMessage(JSON.stringify({ type: 'auth_ok', contributor_id: 'c-1', trust_tier: 'newcomer' }), hub);
const reports = sent.slice(before).filter(m => m.type === 'task_progress').map(m => m.task_id);
const first = reports.indexOf('fix-1');
end(first !== -1 && first < reports.indexOf('primary') ? '' : 'a reconnect did not report the parallel fix session before the primary task: ' + JSON.stringify(reports));
`

func TestRelayReportsAParallelFixSessionFirstAfterAReconnect(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's reconnect was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	const marker = "const check = process.argv[2];"
	if !strings.Contains(relayParallelFixScript, marker) {
		t.Fatalf("the parallel fix script no longer has %q", marker)
	}
	script := strings.Replace(relayParallelFixScript, marker, relayParallelFixReconnectCheck+marker, 1)
	home := t.TempDir()
	cmd := exec.Command(node, "-e", script, relay)
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"HIVE_WORKSPACE_DIR="+home,
		"HIVE_TASK_FILE="+filepath.Join(home, "task.json"),
		"HIVE_RELAY_PR_DIR="+home,
		"HIVE_GH_TOKEN_CACHE="+filepath.Join(home, "gh-token"),
		"HIVE_CONTRIBUTOR_FOOTER_FILE="+filepath.Join(home, "footer"),
		"HIVE_RELAY_ACTIVITY_FILE="+filepath.Join(home, "activity.jsonl"),
		"HIVE_RELAY_STATUS_FILE="+filepath.Join(home, "status.json"),
		"HIVE_RELAY_AUDIT_DIR="+filepath.Join(home, "audit"),
		"HIVE_RELAY_TEST_MODE=1",
		"HIVE_RELAY_TEST_TIMING=1",
		"HIVE_RELAY_VERSION=v6.0.0",
		"HIVE_REGISTRATION_TOKEN=test-token",
		"HIVE_HUB=",
		"AGENT_BACKEND=claude",
		"HIVE_MAX_PARALLEL_FIXES=1",
		"HIVE_CONTRIBUTOR_QUOTA_GUARD=off",
		"HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s", strings.TrimSpace(string(out)))
	}
}
