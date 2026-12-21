'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { replyFor, marker, RELAY_DOCS_URL } = require('./assignment-helper.cjs');

test('a non-maintainer /assign gets the notice', () => {
  const got = replyFor({ body: '/assign', association: 'NONE', login: 'Hell1213', priorBodies: [] });
  assert.ok(got, 'expected a reply');
  assert.ok(got.startsWith(marker('Hell1213')), 'reply starts with the per-person marker');
  assert.ok(got.includes('login=hell1213 -->'), 'marker login is lower-cased');
  assert.ok(got.includes('@Hell1213'), 'reply mentions the commenter');
  assert.ok(got.includes('`/assign` does not reserve issues'), 'reply says /assign is ignored');
  assert.ok(got.includes(RELAY_DOCS_URL), 'reply links the relay setup');
});

test('/assign on its own line inside a longer comment counts', () => {
  const got = replyFor({ body: 'I can fix this.\n/assign\n', association: 'CONTRIBUTOR', login: 'someone', priorBodies: [] });
  assert.ok(got, 'expected a reply');
});

test('maintainers get no reply', () => {
  for (const association of ['OWNER', 'MEMBER', 'COLLABORATOR', 'member']) {
    assert.equal(replyFor({ body: '/assign', association, login: 'andy', priorBodies: [] }), null, association);
  }
});

test('one reply per person per issue', () => {
  const prior = [`${marker('Hell1213')}\nHi @Hell1213.`];
  assert.equal(replyFor({ body: '/assign', association: 'NONE', login: 'hell1213', priorBodies: prior }), null);
  assert.ok(replyFor({ body: '/assign', association: 'NONE', login: 'other', priorBodies: prior }), 'another person still gets a reply');
});

test('a plain-words request gets the notice, not advice to use /assign', () => {
  const got = replyFor({ body: 'Hi, can I work on this?', association: 'NONE', login: 'newcomer', priorBodies: [] });
  assert.ok(got, 'expected a reply');
  assert.ok(got.includes('not reserved by assignment'), 'reply says assignment does not reserve the issue');
  assert.ok(!got.includes('To assign yourself'), 'reply does not tell them to use /assign');
  for (const body of ['Could you assign this to me?', 'can someone assign it to me please', 'Please assign me']) {
    assert.ok(replyFor({ body, association: 'NONE', login: 'newcomer', priorBodies: [] }), JSON.stringify(body));
  }
});

test('unrelated comments and lookalikes get no reply', () => {
  for (const body of ['/unassign', '/assignee foo', 'LGTM', '', 'We should reassign the owner of this module later', 'Could we reassign this to someone else?', 'Can we reassign this to someone?']) {
    assert.equal(replyFor({ body, association: 'NONE', login: 'someone', priorBodies: [] }), null, JSON.stringify(body));
  }
});
