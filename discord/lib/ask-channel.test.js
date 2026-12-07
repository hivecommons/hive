const test = require('node:test');
const assert = require('node:assert/strict');

const { shouldHandle, formatAnswer, formatRefusal, formatAskResponse } = require('./ask-channel');

test('shouldHandle: off when no ask channel is configured', () => {
  assert.equal(shouldHandle({
    askChannelId: '', channelId: '123', parentId: null, authorIsBot: false,
  }), false);
});

test('shouldHandle: ignores a bot author even in the ask channel', () => {
  assert.equal(shouldHandle({
    askChannelId: '123', channelId: '123', parentId: null, authorIsBot: true,
  }), false);
});

test('shouldHandle: ignores a message in an unrelated channel', () => {
  assert.equal(shouldHandle({
    askChannelId: '123', channelId: '999', parentId: null, authorIsBot: false,
  }), false);
});

test('shouldHandle: matches a message posted directly in the ask channel', () => {
  assert.equal(shouldHandle({
    askChannelId: '123', channelId: '123', parentId: null, authorIsBot: false,
  }), true);
});

test('shouldHandle: matches a forum thread parented to the ask channel', () => {
  assert.equal(shouldHandle({
    askChannelId: '123', channelId: '456', parentId: '123', authorIsBot: false,
  }), true);
});

test('shouldHandle: a thread parented elsewhere does not match', () => {
  assert.equal(shouldHandle({
    askChannelId: '123', channelId: '456', parentId: '999', authorIsBot: false,
  }), false);
});

test('formatAnswer: renders the answer, a numbered Sources list, and the AI label verbatim', () => {
  const text = formatAnswer({
    outcome: 'ok',
    answer: 'Set the label on the issue.',
    sources: [
      { title: 'Labels guide', url: 'https://docs.hivecommons.dev/labels' },
      { title: 'Stage labels', url: 'https://docs.hivecommons.dev/stage-labels' },
    ],
    ai_label: 'AI generated, may be wrong.',
  });
  assert.match(text, /Set the label on the issue\./);
  assert.match(text, /1\. \[Labels guide\]\(https:\/\/docs\.hivecommons\.dev\/labels\)/);
  assert.match(text, /2\. \[Stage labels\]\(https:\/\/docs\.hivecommons\.dev\/stage-labels\)/);
  assert.match(text, /AI generated, may be wrong\./);
});

test('formatAnswer: omits the Sources section when there are no sources', () => {
  const text = formatAnswer({ outcome: 'ok', answer: 'Hello.', sources: [] });
  assert.doesNotMatch(text, /Sources/);
});

test('formatRefusal: shows the server message and docs link', () => {
  const text = formatRefusal({
    outcome: 'rate_limited',
    message: 'Busy, try again in 30 seconds.',
    docs_url: 'https://docs.hivecommons.dev/',
  });
  assert.match(text, /Busy, try again in 30 seconds\./);
  assert.match(text, /https:\/\/docs\.hivecommons\.dev\//);
});

test('formatRefusal: tolerates a result with no docs_url', () => {
  const text = formatRefusal({ outcome: 'upstream_error', message: 'Could not reach the dashboard ask service.' });
  assert.equal(text, 'Could not reach the dashboard ask service.');
});

test('formatAskResponse: dispatches ok to formatAnswer and everything else to formatRefusal', () => {
  const ok = formatAskResponse({ outcome: 'ok', answer: 'Yes.', sources: [] });
  assert.equal(ok, 'Yes.');

  const refused = formatAskResponse({
    outcome: 'refused_secret_shape',
    message: 'This looks like it contains a password, token or key, so it was not sent. Remove it and ask again.',
  });
  assert.match(refused, /not sent/);
});

test('formatAskResponse: tolerates a missing result', () => {
  const text = formatAskResponse(undefined);
  assert.equal(text, 'Ask is unavailable right now.');
});
