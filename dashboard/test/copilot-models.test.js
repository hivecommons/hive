// hivecommons/hive#7365 — the dashboard's Copilot model dropdown served a
// legacy chat-completions catalog (gpt-4o, gpt-3.5-turbo, …) while the CLI
// offered the real agent catalog (Claude Opus 5, GPT-5.6 Sol, …).
//
// Cause: bin/copilot-models.mjs pinned the SDK's runtime connection to
// "<pkg>/index.js", a file @github/copilot has never shipped — not in 1.0.78,
// not in 1.0.59. The package contains exactly four files. So existsSync() was
// always false, no cliPath was ever passed, and the SDK fell back to resolving
// a platform package from its OWN directory, which cannot see the one nested
// under @github/copilot/node_modules. Probe #1 failed every cycle on every
// spoke and discovery silently fell through to the raw-HTTP catalog.
//
// These tests use REAL directories rather than mocked fs, so they exercise the
// same path.resolve/existsSync behaviour the image does.

import { test } from "node:test";
import assert from "node:assert/strict";
import { copyFileSync, mkdtempSync, mkdirSync, writeFileSync, symlinkSync, rmSync, realpathSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

import { resolveCopilotCliEntry, buildClientOptions, isProtocolMismatchError } from "../../bin/copilot-models.mjs";

// The exact file list shipped by @github/copilot@1.0.78, verified with
// `npm pack @github/copilot@1.0.78 && tar tzf`. Note the absence of index.js.
const REAL_PACKAGE_FILES = ["npm-loader.js", "package.json", "LICENSE.md", "README.md"];

function makeTempRoot(t) {
  const root = mkdtempSync(path.join(tmpdir(), "hive-7365-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  return root;
}

test("watchdog reports the stalled discovery phase without emitting a partial catalog", (t) => {
  const root = makeTempRoot(t);
  const helper = path.join(root, "copilot-models.mjs");
  copyFileSync(fileURLToPath(new URL("../../bin/copilot-models.mjs", import.meta.url)), helper);
  const sdk = path.join(root, "node_modules", "@github", "copilot-sdk");
  mkdirSync(sdk, { recursive: true });
  writeFileSync(path.join(sdk, "index.js"), `
    const hang = () => new Promise(() => {});
    exports.RuntimeConnection = { forStdio: () => ({}) };
    exports.CopilotClient = class {
      start() { return process.env.HANG_PHASE === "start" ? hang() : Promise.resolve(); }
      listModels() { return process.env.HANG_PHASE === "list" ? hang() : Promise.resolve([{ id: "example" }]); }
      stop() { return process.env.HANG_PHASE === "stop" ? hang() : Promise.resolve(); }
    };
  `);
  const preload = path.join(root, "watchdog.cjs");
  writeFileSync(preload, `
    const original = global.setTimeout;
    global.setTimeout = (fn, ms, ...args) => original(fn, ms === 30000 ? 100 : ms, ...args);
  `);
  for (const [hang, phase] of [["start", "starting Copilot CLI"], ["list", "listing models"], ["stop", "stopping Copilot CLI"]]) {
    const result = spawnSync(process.execPath, ["--require", preload, helper], {
      env: { ...process.env, NODE_OPTIONS: "", COPILOT_CLI_PATH: "/fake/copilot.js", HANG_PHASE: hang },
      encoding: "utf8",
      timeout: 3000,
    });
    assert.equal(result.status, 1, result.stderr);
    assert.equal(result.stdout, "");
    assert.match(result.stderr, new RegExp(`timed out after 30000ms while ${phase}`));
  }
  const success = spawnSync(process.execPath, [helper], {
    env: { ...process.env, NODE_OPTIONS: "", COPILOT_CLI_PATH: "/fake/copilot.js", HANG_PHASE: "" },
    encoding: "utf8",
    timeout: 3000,
  });
  assert.equal(success.status, 0, success.stderr);
  assert.deepEqual(JSON.parse(success.stdout), { models: [{ id: "example" }] });
});

// Builds a package dir that mirrors a real install. `bin` mirrors the real
// manifest's { "copilot": "npm-loader.js" }.
function makePackageDir(root, { files = REAL_PACKAGE_FILES, bin = { copilot: "npm-loader.js" } } = {}) {
  const dir = path.join(root, "lib", "node_modules", "@github", "copilot");
  mkdirSync(dir, { recursive: true });
  for (const f of files) {
    if (f === "package.json") continue;
    writeFileSync(path.join(dir, f), "");
  }
  if (files.includes("package.json")) {
    writeFileSync(path.join(dir, "package.json"), JSON.stringify({ name: "@github/copilot", bin }));
  }
  return dir;
}

// THE regression test. A package dir holding exactly what 1.0.78 ships must
// resolve. The pre-fix code looked only for index.js and returned undefined.
test("#7365: resolves an entry from a package containing exactly the real 1.0.78 file set", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root);

  const entry = resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") });

  assert.equal(entry, path.join(dir, "npm-loader.js"));
  assert.ok(!entry.endsWith("index.js"), "must not resolve to index.js — that file does not exist upstream");
});

// The manifest is the mechanism that survives the NEXT rename. If upstream
// renames the entry again, reading bin keeps working with no code change —
// which is the whole point of the fix, rather than swapping one constant.
test("#7365: prefers the package's own package.json bin field over hardcoded basenames", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root, {
    files: ["npm-loader.js", "package.json", "future-entry.js"],
    bin: { copilot: "future-entry.js" },
  });

  const entry = resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") });

  assert.equal(entry, path.join(dir, "future-entry.js"),
    "a renamed upstream entry must be picked up from the manifest, not ignored in favour of a known basename");
});

test("#7365: accepts a string bin field as well as an object", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root, { files: ["npm-loader.js", "package.json"], bin: "npm-loader.js" });

  assert.equal(
    resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") }),
    path.join(dir, "npm-loader.js"),
  );
});

// A manifest that names a file which is not there must not win — otherwise the
// helper hands the SDK a path that cannot spawn, which is a worse failure than
// the one #7365 fixed.
test("#7365: falls back to a known basename when the manifest names a missing file", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root, {
    files: ["npm-loader.js", "package.json"],
    bin: { copilot: "gone.js" },
  });

  assert.equal(
    resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") }),
    path.join(dir, "npm-loader.js"),
  );
});

test("#7365: falls back to a known basename when package.json is unreadable", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root, { files: ["npm-loader.js"] }); // no package.json at all

  assert.equal(
    resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") }),
    path.join(dir, "npm-loader.js"),
  );
});

// Dev checkouts have no pinned CLI. Letting the SDK resolve its own bundled CLI
// is correct there, so this must stay undefined rather than throwing.
test("#7365: returns undefined when the pinned package is not installed", () => {
  assert.equal(
    resolveCopilotCliEntry({ env: {}, packageDir: "/nonexistent/hive-7365", binSymlink: "/nonexistent/copilot" }),
    undefined,
  );
});

test("#7365: COPILOT_CLI_PATH overrides everything", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root);

  assert.equal(
    resolveCopilotCliEntry({ env: { COPILOT_CLI_PATH: "/custom/entry.js" }, packageDir: dir }),
    "/custom/entry.js",
  );
});

// The loud-failure requirement. #7365 stayed hidden because an unusable pinned
// CLI was indistinguishable from "not in the image": both produced undefined,
// both handed off to the SDK, both surfaced as the SDK's misleading
// "platform package not found".
test("#7365: throws when the package is installed but has no runnable entry", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root, { files: ["README.md"] }); // installed, but nothing runnable

  assert.throws(
    () => resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") }),
    (err) => {
      assert.match(err.message, /installed at/);
      assert.match(err.message, /no runnable entry/);
      assert.match(err.message, /COPILOT_CLI_PATH/, "the error must name the operator's escape hatch");
      return true;
    },
    "an installed-but-unusable CLI must be loud, not silently downgraded to the HTTP catalog",
  );
});

// The image's /usr/local/bin/copilot is a symlink to the real entry. It is the
// last resort, and it must be resolved through realpath: the SDK only spawns
// `node <entry>` when the path ends in ".js", so handing it the bare "copilot"
// symlink path would have it exec the file directly instead.
test("#7365: resolves the bin symlink to its real .js target as a last resort", (t) => {
  const root = makeTempRoot(t);
  // Package dir exists but holds no recognised entry, forcing the symlink path.
  const dir = makePackageDir(root, { files: ["README.md"] });
  const realEntry = path.join(dir, "actual-loader.js");
  writeFileSync(realEntry, "");
  const binDir = path.join(root, "bin");
  mkdirSync(binDir, { recursive: true });
  const link = path.join(binDir, "copilot");
  symlinkSync(realEntry, link);

  const entry = resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: link });

  // Compare against the realpath of the target, not the constructed path: on
  // macOS the tmpdir itself sits behind a /var -> /private/var symlink, so the
  // resolved entry is correct but spelled differently.
  assert.equal(entry, realpathSync(realEntry));
  assert.ok(entry.endsWith(".js"), "the SDK only spawns `node <entry>` for a .js path");
});

// Every resolution route must end in .js for the same reason.
test("#7365: every resolved entry ends in .js so the SDK spawns it under node", (t) => {
  const root = makeTempRoot(t);
  const dir = makePackageDir(root);

  const entry = resolveCopilotCliEntry({ env: {}, packageDir: dir, binSymlink: path.join(root, "absent") });
  assert.ok(entry.endsWith(".js"), `resolved ${entry}, which the SDK would exec directly rather than run under node`);
});

// ---- #21106: Copilot CLI/SDK protocol coupling ----
//
// The CLI and the model-discovery SDK negotiate a JSON-RPC protocol version.
// The legacy @github/copilot-sdk speaks 3-3; @microsoft/copilot-sdk speaks
// 4-4; the CLI moved from 3 (1.0.88) to 4 (1.0.118). A hive whose CLI pin
// advanced while its SDK pin stayed on the legacy package failed every probe
// with "SDK protocol version mismatch … server reports version 4", degraded
// to the HTTP chat-completions catalog, and self-reported
// model_discovery_degraded. The helper must pick whichever installed SDK can
// negotiate with the installed CLI.


const V2_MODULE = {
  RuntimeConnection: { forSpawnedStdio: (opts) => ({ kind: "spawned-stdio", ...opts }) },
  CopilotClient: function CopilotClient() {},
};
const LEGACY_MODULE = {
  RuntimeConnection: { forStdio: (opts) => ({ kind: "stdio", ...opts }) },
  CopilotClient: function CopilotClient() {},
};

test("#21106: v2 SDK options use forSpawnedStdio, github.token and the required mode", () => {
  const opts = buildClientOptions("v2", V2_MODULE, { cliPath: "/pinned/copilot.js", token: "t0ken" });
  assert.deepEqual(opts, {
    mode: "coding-agent",
    runtime: { kind: "spawned-stdio", path: "/pinned/copilot.js" },
    github: { token: "t0ken" },
  });
  assert.equal(buildClientOptions("v2", V2_MODULE, {}).mode, "coding-agent", "mode is required by the SDK");
});

test("#21106: legacy SDK options keep forStdio and gitHubToken", () => {
  const opts = buildClientOptions("legacy", LEGACY_MODULE, { cliPath: "/pinned/copilot.js", token: "t0ken" });
  assert.deepEqual(opts, {
    connection: { kind: "stdio", path: "/pinned/copilot.js" },
    gitHubToken: "t0ken",
  });
  assert.equal(buildClientOptions("legacy", LEGACY_MODULE, {}).mode, undefined);
});

test("#21106: only a protocol mismatch is retried with the other SDK", () => {
  assert.equal(
    isProtocolMismatchError(new Error("SDK protocol version mismatch: SDK supports versions 3-3, but server reports version 4. Please update your SDK or server to ensure compatibility.")),
    true,
  );
  for (const other of [
    new Error("Not authenticated. Please authenticate first."),
    new Error("sdk helper: exit status 1 (stderr: copilot-models: timed out after 15000ms while listing models)"),
    new Error("unauthorized: not licensed to use Copilot"),
    undefined,
  ]) {
    assert.equal(isProtocolMismatchError(other), false, `must not retry on: ${other?.message}`);
  }
});

// Writes a temp helper + node_modules stub. `stubs` maps a package name to the
// module source node will load for it.
function makeHelperRoot(t, stubs) {
  const root = makeTempRoot(t);
  const helper = path.join(root, "copilot-models.mjs");
  copyFileSync(fileURLToPath(new URL("../../bin/copilot-models.mjs", import.meta.url)), helper);
  for (const [name, source] of Object.entries(stubs)) {
    const [scope, pkg] = name.split("/");
    const dir = path.join(root, "node_modules", scope, pkg);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "index.js"), source);
    writeFileSync(path.join(dir, "package.json"), JSON.stringify({ name, main: "index.js" }));
  }
  return { root, helper };
}

const MISMATCH_STUB = `
  exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
  exports.CopilotClient = class {
    async start() { throw new Error("SDK protocol version mismatch: SDK supports versions 4-4, but server reports version 3. Please update your SDK or server to ensure compatibility."); }
    async listModels() { throw new Error("unreachable"); }
    async stop() {}
  };
`;
const WORKING_V2_STUB = `
  exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
  exports.CopilotClient = class {
    async start() {}
    async listModels() { return [{ id: "v2-model", name: "V2", policy: { state: "enabled" }, supportedReasoningEfforts: ["high"], defaultReasoningEffort: "high" }]; }
    async stop() {}
  };
`;
const WORKING_LEGACY_STUB = `
  exports.RuntimeConnection = { forStdio: () => ({}) };
  exports.CopilotClient = class {
    async start() {}
    async listModels() { return [{ id: "legacy-model", name: "Legacy" }]; }
    async stop() {}
  };
`;
const MISMATCH_LEGACY_STUB = `
  exports.RuntimeConnection = { forStdio: () => ({}) };
  exports.CopilotClient = class {
    async start() { throw new Error("SDK protocol version mismatch: SDK supports versions 3-3, but server reports version 4. Please update your SDK or server to ensure compatibility."); }
    async listModels() { throw new Error("unreachable"); }
    async stop() {}
  };
`;

function runHelper(t, helper, env = {}) {
  return spawnSync(process.execPath, [helper], {
    env: { ...process.env, NODE_OPTIONS: "", COPILOT_CLI_PATH: "/fake/copilot.js", ...env },
    encoding: "utf8",
    timeout: 5000,
  });
}

test("#21106: a protocol-4 CLI with only the legacy SDK fails with the mismatch (the reported defect)", (t) => {
  const { helper } = makeHelperRoot(t, { "@github/copilot-sdk": MISMATCH_LEGACY_STUB });
  const result = runHelper(t, helper);
  assert.equal(result.status, 1, "no compatible SDK → nonzero exit");
  assert.equal(result.stdout, "", "failure must print nothing on stdout");
  assert.match(result.stderr, /SDK protocol version mismatch/);
});

test("#21106: falls back to the other installed SDK when the preferred one cannot negotiate", (t) => {
  // Preferred v2 speaks 4-4 but this CLI is protocol 3; legacy speaks 3-3.
  const { helper } = makeHelperRoot(t, {
    "@microsoft/copilot-sdk": MISMATCH_STUB,
    "@github/copilot-sdk": WORKING_LEGACY_STUB,
  });
  const result = runHelper(t, helper);
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(JSON.parse(result.stdout).models.map((m) => m.id), ["legacy-model"]);
});

test("#21106: prefers the current SDK when it can negotiate, without trying the legacy one", (t) => {
  // The legacy stub would throw if called; a successful run proves v2 won.
  const { helper } = makeHelperRoot(t, {
    "@microsoft/copilot-sdk": WORKING_V2_STUB,
    "@github/copilot-sdk": MISMATCH_LEGACY_STUB,
  });
  const result = runHelper(t, helper);
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(JSON.parse(result.stdout).models, [{
    id: "v2-model", name: "V2", policyState: "enabled", efforts: ["high"], defaultEffort: "high",
  }]);
});

test("#21106: non-protocol failures are reported, not papered over by the other SDK", (t) => {
  const { helper } = makeHelperRoot(t, {
    "@microsoft/copilot-sdk": `
      exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
      exports.CopilotClient = class {
        async start() { throw new Error("Not authenticated. Please authenticate first."); }
        async listModels() { throw new Error("unreachable"); }
        async stop() {}
      };
    `,
    "@github/copilot-sdk": WORKING_LEGACY_STUB,
  });
  const result = runHelper(t, helper);
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Not authenticated/);
});

function runListDeadlineHelper(t, source) {
  const { root, helper } = makeHelperRoot(t, { "@microsoft/copilot-sdk": source });
  const preload = path.join(root, "list-deadline.cjs");
  writeFileSync(preload, `
    const original = global.setTimeout;
    global.setTimeout = (fn, ms, ...args) =>
      original(fn, ms === 5000 ? 50 : ms === 30000 ? 1500 : ms, ...args);
  `);
  return runHelper(t, helper, { NODE_OPTIONS: `--require=${preload}` });
}

test("#23914: retries a stalled model list on a fresh client after force-stopping the old one", (t) => {
  const result = runListDeadlineHelper(t, `
    let clients = 0;
    let retired = false;
    exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
    exports.CopilotClient = class {
      constructor() { this.attempt = ++clients; }
      async start() {
        if (this.attempt > 1 && !retired) throw new Error("old connection not retired");
      }
      listModels() {
        if (this.attempt === 1) return new Promise(() => {});
        return Promise.resolve([{ id: "recovered", supportedReasoningEfforts: ["high"], defaultReasoningEffort: "high" }]);
      }
      async forceStop() { retired = true; }
      stop() {
        if (this.attempt === 1) return new Promise(() => {});
        return Promise.resolve();
      }
    };
  `);
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stderr, "");
  assert.deepEqual(JSON.parse(result.stdout), {
    models: [{ id: "recovered", efforts: ["high"], defaultEffort: "high" }],
  });
});

test("#23914: persistent model-list stalls stop after one retry and emit no partial catalog", (t) => {
  const result = runListDeadlineHelper(t, `
    let clients = 0;
    exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
    exports.CopilotClient = class {
      constructor() {
        if (++clients > 2) throw new Error("too many attempts");
      }
      async start() {}
      listModels() { return new Promise(() => {}); }
      async forceStop() { process.stderr.write("retired\\n"); }
      stop() { return new Promise(() => {}); }
    };
  `);
  assert.equal(result.status, 1, result.stderr);
  assert.equal(result.stdout, "");
  assert.equal(result.stderr, "retired\nretired\ncopilot-models: timed out after 5000ms while listing models\n");
});

test("#23914: failed force-stop prevents launching another CLI", (t) => {
  const result = runListDeadlineHelper(t, `
    let clients = 0;
    exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
    exports.CopilotClient = class {
      constructor() {
        if (++clients > 1) throw new Error("unexpected retry");
      }
      async start() {}
      listModels() { return new Promise(() => {}); }
      async forceStop() { throw new Error("could not retire CLI"); }
      async stop() {}
    };
  `);
  assert.equal(result.status, 1, result.stderr);
  assert.equal(result.stdout, "");
  assert.equal(result.stderr, "copilot-models: could not retire CLI\n");
});

test("#23914: a model-list entitlement rejection is not retried", (t) => {
  const result = runListDeadlineHelper(t, `
    let clients = 0;
    exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
    exports.CopilotClient = class {
      constructor() {
        if (++clients > 1) throw new Error("unexpected retry");
      }
      async start() {}
      async listModels() { throw new Error("Not authenticated. Please authenticate first."); }
      async stop() { process.stderr.write("stopped\\n"); }
      async forceStop() { throw new Error("unexpected force stop"); }
    };
  `);
  assert.equal(result.status, 1, result.stderr);
  assert.equal(result.stdout, "");
  assert.equal(result.stderr, "stopped\ncopilot-models: Not authenticated. Please authenticate first.\n");
});

test("#26854: a CLI cold start slower than the old 15 s budget still yields the catalog", (t) => {
  // Every timer is scaled 1/100, so the stub's 18 s start (180 ms) outruns
  // the old 15 s watchdog (150 ms) but fits the current one.
  const { root, helper } = makeHelperRoot(t, {
    "@microsoft/copilot-sdk": `
      exports.RuntimeConnection = { forSpawnedStdio: () => ({}) };
      exports.CopilotClient = class {
        start() { return new Promise((resolve) => setTimeout(resolve, 18000)); }
        async listModels() { return [{ id: "slow-start" }]; }
        async stop() {}
      };
    `,
  });
  const preload = path.join(root, "scaled-timers.cjs");
  writeFileSync(preload, `
    const original = global.setTimeout;
    global.setTimeout = (fn, ms, ...args) => original(fn, typeof ms === "number" ? ms / 100 : ms, ...args);
  `);
  const result = runHelper(t, helper, { NODE_OPTIONS: `--require=${preload}` });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stderr, "");
  assert.deepEqual(JSON.parse(result.stdout), { models: [{ id: "slow-start" }] });
});
