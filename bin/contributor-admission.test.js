// hivecommons/hive#24860: refuse inside an agent pane, isolate tmux.
require('./lib/test-agent-pane-guard.js');
const assert = require('node:assert/strict');
const { execFile } = require('node:child_process');
const fs = require('node:fs/promises');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { test } = require('node:test');
const { promisify } = require('node:util');
const run = promisify(execFile);

test('launcher checks model admission before starting work', async t => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'hive-admission-'));
  const config = path.join(home, '.config/hive');
  const bin = path.join(home, 'bin');
  const calls = path.join(home, 'calls');
  await fs.mkdir(config, { recursive: true });
  await fs.mkdir(bin);
  await fs.writeFile(path.join(config, 'gh-auth.env'), 'GH_TOKEN=fixture\n');
  for (const name of ['docker', 'podman', 'tmux', 'gh']) {
    await fs.writeFile(path.join(bin, name), `#!/bin/sh\necho '${name}' "$@" >> '${calls}'\nexit 1\n`, { mode: 0o755 });
  }
  const requests = [];
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    requests.push({ url, authorization: req.headers.authorization });
    if (!/^\/(allow|deny)\/api\/contribute\/check$/.test(url.pathname)) {
      res.writeHead(404).end();
      return;
    }
    res.setHeader('Content-Type', 'application/json');
    const guidance = { accepted_models: ['Claude Opus 5'], min_reasoning_effort: 'low', model_request_url: 'https://github.com/example/repo/issues/new' };
    if (url.pathname.startsWith('/allow/') || req.headers.authorization === 'Bearer excepted') res.end(JSON.stringify({ allowed: true }));
    else if (!url.searchParams.get('model')) res.end(JSON.stringify({ allowed: true, note: 'No model reported', ...guidance }));
    else res.end(JSON.stringify({ allowed: false, reason: 'Model is not accepted', ...guidance }));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const hub = `ws://127.0.0.1:${server.address().port}`;
  t.after(async () => {
    await new Promise(resolve => server.close(resolve));
    await fs.rm(home, { recursive: true, force: true });
  });
  async function launch(hubs, mode = 'krun', model = 'gpt-6.1-terra', tokens = hubs.split(',').map((_, i) => `token-${i}`).join(',')) {
    await fs.writeFile(calls, '');
    await fs.writeFile(path.join(config, 'contributor.env'), `HIVE_HUB=${hubs}\nHIVE_REGISTRATION_TOKEN=${tokens}\n`);
    const result = await run('just', ['contribute-hive', 'claude', mode], {
      cwd: path.join(__dirname, '..'), timeout: 8000,
      env: { HOME: home, PATH: `${bin}:${process.env.PATH}`, HIVE_SKIP_VERSION_CHECK: 'true', AGENT_MODEL: model, AGENT_REASONING_EFFORT: 'low' },
    }).catch(error => error);
    assert.equal(typeof result.code, 'number', result.message); // the runtime stub also refuses startup
    return { terminal: result.stderr + result.stdout, calls: await fs.readFile(calls, 'utf8') };
  }
  for (const mode of ['docker', 'krun', 'local']) {
    const denied = await launch(`${hub}/deny/contribute`, mode);
    assert.match(denied.terminal, /Model is not accepted/);
    assert.match(denied.terminal, /Claude Opus 5/);
    assert.match(denied.terminal, /Minimum reasoning effort: low/);
    assert.match(denied.terminal, /request with a maintainer: https:\/\/github.com\/example\/repo\/issues\/new/);
    assert.doesNotMatch(denied.calls, /docker run|podman |tmux new-session/);
  }
  for (const hubs of [`${hub}/allow/contribute`, `${hub}/deny/contribute,${hub}/allow/contribute`, `${hub}/old/contribute`, 'ws://127.0.0.1:0/contribute']) {
    const result = await launch(hubs);
    assert.match(result.calls, /podman info/);
    if (hubs.includes('/deny/')) assert.match(result.terminal, /deny\/contribute.*Model is not accepted/);
    if (hubs.includes(':0/') || hubs.includes('/old/')) assert.match(result.terminal, /admission.*unavailable/i);
  }
  const excepted = await launch(`${hub}/deny/contribute`, 'krun', 'gpt-6.1-terra', 'excepted');
  assert.match(excepted.calls, /podman info/, 'a model exception starts');
  // Last, so the entrypoint cases below read a saved token with no exception.
  const missing = await launch(`${hub}/deny/contribute`, 'krun', '');
  assert.match(missing.terminal, /No model reported/);
  assert.match(missing.terminal, /Claude Opus 5/);
  assert.match(missing.calls, /podman info/, 'a missing model warns and starts');
  for (const mode of ['interactive', 'headless']) {
    await fs.writeFile(calls, '');
    const container = await run('bash', ['bin/contributor-agent.sh'], {
      cwd: path.join(__dirname, '..'), timeout: 8000,
      env: {
        HOME: home, PATH: `${bin}:${process.env.PATH}`, AGENT_BACKEND: 'claude',
        AGENT_MODEL: 'gpt-6.1-terra', CONTRIBUTOR_MODE: mode,
        HIVE_ENTRYPOINT_HOOK_DIR: path.join(home, 'no-hooks'),
      },
    }).catch(error => error);
    assert.equal(container.code, 1, container.message);
    assert.match(container.stderr, /The contributor was not started/);
    assert.doesNotMatch(await fs.readFile(calls, 'utf8'), /tmux new-session/);
  }
  assert.equal(requests[0].url.searchParams.get('model'), 'gpt-6.1-terra');
  assert.equal(requests[0].url.searchParams.get('effort'), 'low');
  // Each hive sees only its own token, and never in the URL.
  requests.length = 0;
  await launch(`${hub}/deny/contribute,${hub}/allow/contribute`);
  assert.deepEqual(requests.map(req => [req.url.pathname.split('/')[1], req.authorization]).sort(),
    [['allow', 'Bearer token-1'], ['deny', 'Bearer token-0']]);
  assert.ok(requests.every(req => !req.url.href.includes('token-')));
  // A saved token is not sent to a different hive named with HIVE_HUB, and
  // without one token per hive none is sent.
  const env = { HOME: home, PATH: `${bin}:${process.env.PATH}`, AGENT_BACKEND: 'claude', AGENT_MODEL: 'gpt-6.1-terra' };
  requests.length = 0;
  await run('node', ['bin/contributor-relay.js', '--check-admission'], {
    cwd: path.join(__dirname, '..'), timeout: 8000,
    env: { ...env, HIVE_HUB: `${hub}/deny/contribute,${hub}/allow/contribute`, HIVE_REGISTRATION_TOKEN: 'token-0' },
  });
  assert.equal(requests.length, 2);
  assert.ok(requests.every(req => req.authorization === undefined));
  requests.length = 0;
  await fs.writeFile(path.join(bin, 'claude'), '#!/bin/sh\necho OK\n', { mode: 0o755 });
  await run('just', ['contribute-check', 'claude'], {
    cwd: path.join(__dirname, '..'), timeout: 8000,
    env: { ...env, HIVE_HUB: `${hub}/allow/contribute` },
  }).catch(error => error);
  assert.ok(requests.length > 0, 'contribute-check asks the hive');
  assert.ok(requests.every(req => req.authorization === undefined));
});
