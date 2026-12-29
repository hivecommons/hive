'use strict';

// Boots the real dashboard/server.js app for a test suite (#28150).
//
// server.js captures its environment at module load, so this helper points
// every path the server reads or writes at a fresh temp directory BEFORE
// requiring it, then serves the real Express app — and, when asked, the real
// contributor WebSocket surface — on an ephemeral loopback port. node --test
// runs each test file in its own process, so the require cache is never
// shared between suites.

const fs = require('fs');
const http = require('http');
const os = require('os');
const path = require('path');

function startRealServer(extraEnv = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-dashboard-test-'));
  const env = {
    // Missing config files are fine: _loadYaml try/catches to {}.
    HIVE_PROJECT_CONFIG: path.join(root, 'hive-project.yaml'),
    HIVE_RUNTIME_CONFIG: path.join(root, 'hive-runtime.yaml'),
    HIVE_METRICS_DIR: path.join(root, 'metrics'),
    HIVE_CONTRIBUTORS_DIR: path.join(root, 'contributors'),
    HIVE_FEDERATION_DIR: path.join(root, 'federation'),
    HIVE_RESTRICTIONS_DIR: path.join(root, 'restrictions'),
    NOUS_STATE_DIR: path.join(root, 'nous'),
    NOUS_CAMPAIGN_PATH: path.join(root, 'nous-campaign.yaml'),
    NOUS_OVERLAY_PATH: path.join(root, 'governor-experiment.env'),
    ...extraEnv,
  };
  for (const [key, value] of Object.entries(env)) process.env[key] = value;
  // Pre-create the dirs the server's save helpers would otherwise try to
  // `sudo mkdir` (saveContributor, saveHiveRegistry, ...).
  for (const key of ['HIVE_METRICS_DIR', 'HIVE_CONTRIBUTORS_DIR', 'HIVE_FEDERATION_DIR', 'HIVE_RESTRICTIONS_DIR', 'NOUS_STATE_DIR']) {
    fs.mkdirSync(env[key], { recursive: true });
  }

  const { app, attachContributeWebSocket } = require('../server');
  const server = http.createServer(app);
  const wss = attachContributeWebSocket(server);

  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      resolve({
        app,
        root,
        port: server.address().port,
        dirs: {
          metrics: env.HIVE_METRICS_DIR,
          contributors: env.HIVE_CONTRIBUTORS_DIR,
          federation: env.HIVE_FEDERATION_DIR,
          restrictions: env.HIVE_RESTRICTIONS_DIR,
          nous: env.NOUS_STATE_DIR,
        },
        close() {
          wss.close();
          server.close();
          fs.rmSync(root, { recursive: true, force: true });
        },
      });
    });
  });
}

module.exports = { startRealServer };
