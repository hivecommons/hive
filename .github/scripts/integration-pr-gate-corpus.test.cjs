'use strict';
// Replays the shared golden corpus of PR title verdicts against the JS
// verifier. The Go port in src/pkg/prgate replays the SAME file
// (verdict_corpus_test.go), so the hive-posted `PR Type` / `PR Issue` gate and
// the workflow verifier cannot drift apart: change either implementation and
// one of the two tests fails until the corpus (or the code) is reconciled.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const policy = require('./integration-governance.cjs');

const corpus = JSON.parse(fs.readFileSync(path.join(__dirname, 'testdata', 'pr-gate', 'verdict-corpus.json'), 'utf8'));

test('the corpus is large enough to mean something', () => {
  assert.ok(Array.isArray(corpus) && corpus.length >= 50);
  assert.ok(corpus.some(c => c.type.conclusion === 'failure'));
  assert.ok(corpus.some(c => c.issue.conclusion === 'failure'));
});

test('JS verdicts match the shared golden corpus', () => {
  for (const c of corpus) {
    assert.deepEqual(policy.prTypeVerdict(c.title), c.type, `PR Type for ${JSON.stringify(c.title)}`);
    assert.deepEqual(policy.prIssueVerdict(c.title), c.issue, `PR Issue for ${JSON.stringify(c.title)}`);
  }
});

// The accepted set comes from the module's own PR_TYPES table, so this test
// cannot drift from the parser: every spelling in the table must pass in both
// its emoji and its :shortcode: form, and a title outside the table must fail
// with the accepted set named in full (hivecommons/hive: a `🔒 security:`
// title used to fail with an opaque "no matching PR type").
test('every accepted PR type indicator passes, emoji and shortcode', () => {
  assert.ok(policy.PR_TYPES.length >= 8, 'PR_TYPES must carry every accepted spelling');
  for (const [type, code, emoji] of policy.PR_TYPES) {
    for (const prefix of [emoji, code]) {
      const v = policy.prTypeVerdict(`${prefix} describe the change`);
      assert.equal(v.conclusion, 'success', `${JSON.stringify(prefix)} (${type}) must be accepted`);
      assert.equal(v.text, 'Final title:\n\n\tdescribe the change\n');
    }
  }
});

test('a rejected or missing indicator fails and names the accepted set', () => {
  const accepted = [...new Set(policy.PR_TYPES.map(([, , emoji]) => emoji))];
  for (const title of ['💥 unknown emoji', ':tada: unknown shortcode', 'no indicator at all']) {
    const v = policy.prTypeVerdict(title);
    assert.equal(v.conclusion, 'failure', `${JSON.stringify(title)} must be rejected`);
    assert.match(v.text, /Your PR title must start with one of: /);
    for (const emoji of accepted) {
      assert.ok(v.text.includes(emoji), `${JSON.stringify(title)}: failure text must name ${emoji}`);
    }
    for (const [, code] of policy.PR_TYPES) {
      assert.ok(v.text.includes(code), `${JSON.stringify(title)}: failure text must name ${code}`);
    }
  }
});
