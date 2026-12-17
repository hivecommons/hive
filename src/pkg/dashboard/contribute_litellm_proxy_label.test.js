'use strict';

// A LiteLLM alias resolved from the proxy's /model/info (#24853) shows the
// upstream model with dashed version numbers read as dotted, never rewrites a
// date-stamped model ID, and keeps the configured alias and backend in the
// tooltip on the fleet card and the Live Activity line.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'contribute_landing.go'), 'utf8');

function extract(name) {
  const start = source.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found in contribute_landing.go');
  let depth = 0;
  for (let i = source.indexOf('{', start); i < source.length; i++) {
    if (source[i] === '{') depth++;
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  throw new Error(name + ' is not closed');
}

const context = {};
vm.runInNewContext(['esc', 'ccModelWithSource', 'ccEffortWithSource', 'ccPrewalkLabel', 'ccAdvisorLabel', 'ccFormatLoadout']
  .map(extract).join('\n'), context);

const proxy = (resolved, extra = {}) => Object.assign({
  model: 'team/alias', model_source: 'router_alias', resolved_model: resolved, resolved_model_source: 'proxy_config',
}, extra);
const shown = html => html.replace(/<[^>]*>/g, '');

test('dashed version numbers read as dotted', () => {
  assert.equal(shown(context.ccModelWithSource(proxy('anthropic/claude-opus-4-5'))), 'claude-opus-4.5 via LiteLLM');
  assert.equal(shown(context.ccModelWithSource(proxy('openai/glm-5.3'))), 'glm-5.3 via LiteLLM');
  assert.equal(shown(context.ccModelWithSource(proxy('llama-3-1-70b'))), 'llama-3.1-70b via LiteLLM');
});

test('date-stamped model IDs are left intact', () => {
  for (const [id, want] of [
    ['openai/gpt-4o-2024-08-06', 'gpt-4o-2024-08-06'],
    ['anthropic/claude-sonnet-4-5-20250929', 'claude-sonnet-4.5-20250929'],
    ['claude-3-5-sonnet-20241022', 'claude-3.5-sonnet-20241022'],
    ['gpt-4-0613', 'gpt-4-0613'],
  ]) {
    assert.equal(shown(context.ccModelWithSource(proxy(id))), want + ' via LiteLLM', id);
  }
});

test('the configured alias and backend stay in the tooltip', () => {
  const fleet = context.ccModelWithSource(proxy('openai/gpt-4o-2024-08-06', { cli_backend: 'litellm' }));
  assert.match(fleet, /title="LiteLLM alias team\/alias, resolved to openai\/gpt-4o-2024-08-06 from the proxy configuration \(backend litellm\)"/);
  const activity = context.ccFormatLoadout(proxy('anthropic/claude-opus-4-5', { cli: 'litellm' }), 'ref');
  assert.match(activity, /title="LiteLLM alias team\/alias, resolved to anthropic\/claude-opus-4-5 from the proxy configuration \(backend litellm\)">claude-opus-4\.5 via LiteLLM</);
  const escaped = context.ccModelWithSource(proxy('openai/glm-5.3', { model: '"><b>' }));
  assert.ok(!escaped.includes('"><b>'), escaped);
});

test('other router aliases keep their alias in the visible text', () => {
  assert.equal(context.ccModelWithSource({ model: '9router/hive-free', model_source: 'router_alias', resolved_model: 'gpt-4o-2024-08-06' }),
    '9router/hive-free &rarr; gpt-4o-2024-08-06');
});
