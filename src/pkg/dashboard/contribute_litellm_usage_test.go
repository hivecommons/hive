package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// litellmUsageCheck runs the relay's own usage code, from USAGE_SCAN_MAX_BYTES
// up to detectRunningModel, on a made-up Claude Code transcript. argv: the relay
// source, the transcript to write.
const litellmUsageCheck = `
const fs = require('fs');
const [source, transcript] = process.argv.slice(1);
const lines = fs.readFileSync(source, 'utf8').split('\n');
const from = lines.findIndex((l) => l.startsWith('const USAGE_SCAN_MAX_BYTES'));
const to = lines.findIndex((l) => l.startsWith('// detectRunningModel reads'));
if (from < 0 || to < from) throw new Error('the usage code was not found in the relay source');
const turn = (time, input, output) => JSON.stringify({ type: 'assistant', timestamp: '2026-12-26T' + time + ':00Z',
  message: { model: 'claude-sonnet-5-5', usage: { input_tokens: input, output_tokens: output } } });
// The first turn is from before the task.
fs.writeFileSync(transcript, [turn('09:50', 4000, 400), turn('10:05', 1000, 100), turn('10:10', 2000, 200)].join('\n') + '\n');
const relay = {
  fs, path: require('path'), relayStartedAt: '2026-12-26T09:00:00Z', currentTaskStartedAt: '2026-12-26T10:00:00Z',
  MODEL_DETECT_TAIL_BYTES: 65536, claudeTranscriptFiles: () => [transcript], newestByMtime: (files) => files[0],
  looksLikeModelName: Boolean, sanitizeDeclaredValue: String, newestOmpSession: () => null,
  detectedPrewalk: {}, ompSessionRecordModel: () => '',
};
const code = lines.slice(from, to).join('\n') + '\nreturn usageFields();';
const usage = (BACKEND) => JSON.stringify(new Function('BACKEND', ...Object.keys(relay), code)(BACKEND, ...Object.values(relay)));
const counted = '{"usage":{"executor":{"input_tokens":3000,"output_tokens":300}}}';
for (const [backend, want] of [['claude', counted], ['litellm', counted], ['codex', '{}']]) {
  if (usage(backend) !== want) { console.log(backend + ' usage: got ' + usage(backend) + ', want ' + want); process.exitCode = 1; }
}
`

// A litellm relay runs Claude Code against the contributor's proxy, so its
// token counts are in the same transcript a claude relay reads. Without them
// every task costs nothing in the audit log and a monthly cap is never reached.
func TestRelayCountsTokensForLitellm(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the relay's usage code was not executed")
	}
	relay, err := filepath.Abs("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(relay); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "-e", litellmUsageCheck, relay, filepath.Join(t.TempDir(), "session.jsonl")).CombinedOutput()
	if err != nil {
		t.Fatalf("%s (%v)", strings.TrimSpace(string(out)), err)
	}
}
