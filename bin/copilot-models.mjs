#!/usr/bin/env node
// copilot-models.mjs — list the Copilot models available to this machine's
// Copilot auth, via the official @github/copilot-sdk.
//
// The SDK spawns the installed copilot CLI as a JSON-RPC server over stdio and
// asks it for its model catalog, so the probe rides the CLI's OWN auth
// resolution (stored device-flow OAuth under $HOME/.copilot, or the
// COPILOT_GITHUB_TOKEN env var) and the CLI's own TLS handling
// (NODE_EXTRA_CA_CERTS — required behind the egress proxy). That makes it work
// in auth configurations the dashboard's raw-HTTP /models probe cannot reach.
//
// Contract with the Go caller (src/pkg/dashboard/cli_models.go):
//   - success: exactly ONE line of JSON on stdout —
//       {"models":[{"id":...,"name":...,"policyState":...,"efforts":[...],"defaultEffort":...}]}
//     and exit code 0.
//   - failure: NOTHING on stdout, a short error on stderr, nonzero exit.
//   - never hangs: a hard internal deadline force-exits the process, and the
//     spawned copilot server is stopped in a finally + reaped by process exit.
//   - never prints tokens or environment values.

import { createRequire } from "node:module";
import { existsSync, readFileSync, realpathSync } from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

// ---- Constants ----

// Hard internal deadline for the whole probe (start + listModels + stop).
// The Go caller's exec timeout (copilotSDKProbeTimeout in cli_models.go) sits
// slightly ABOVE this so the helper always gets to report its own error
// instead of being killed mid-flight.
//
// hivecommons/hive#26854: a surge-mode spoke reported
// "timed out after 15000ms while starting Copilot CLI" for over an hour. The
// stalled phase was CLI startup, not the catalog request: on a CPU-starved
// node the pinned CLI's cold start alone outran the old 15 s budget, and
// every probe is a fresh process, so the next probe started just as cold.
// Following the #19921 triage plan for the startup phase, the budget is
// widened rather than retried. Discovery runs in the background (the request
// path serves the last-good catalog), so the longer budget parks no page; the
// per-call model-list deadline below is unchanged.
export const INTERNAL_TIMEOUT_MS = 30_000;

// Leave room for a fresh CLI connection after a stalled models.list request.
// The overall watchdog still bounds both attempts, including startup/cleanup.
const MODEL_LIST_TIMEOUT_MS = 5_000;

// Process exit codes: 0 = model list on stdout, 1 = any failure (no stdout).
const EXIT_OK = 0;
const EXIT_FAIL = 1;

// Install directory of the PINNED copilot CLI (src/Dockerfile Layer 3).
// Pointing the SDK's runtime connection at this package's entry guarantees the
// probe runs the fleet's pinned CLI — never the newer @github/copilot the SDK
// nests as its own dependency, whose native binary does not trust the proxy CA.
const COPILOT_PACKAGE_DIR = "/usr/local/lib/node_modules/@github/copilot";

// Entry filenames to try when the package manifest does not name one. Ordered
// newest-first. THIS LIST IS A FALLBACK, NOT THE PRIMARY MECHANISM — see
// resolveCopilotCliEntry, which reads the package's own "bin" field first.
//
// hivecommons/hive#7365: this file previously hardcoded a single entry,
// "index.js", which @github/copilot has never shipped — not in 1.0.78, not in
// 1.0.59. The package contains exactly four files (npm-loader.js,
// package.json, LICENSE.md, README.md). So the existsSync() guard below was
// always false, cliPath was always undefined, and the SDK fell back to
// resolving a platform package from ITS OWN directory — which cannot see the
// one nested under @github/copilot/node_modules. Every discovery cycle on
// every spoke failed with "Could not find a @github/copilot platform package",
// and the dashboard silently served the legacy chat-completions catalog
// instead of the CLI's real one.
const CLI_ENTRY_BASENAMES = ["npm-loader.js", "index.js"];

// The image's stable CLI symlink, used as a last resort. Resolved through
// realpath because the SDK only spawns `node <entry>` when the path ends in
// ".js"; a bare "copilot" path would be exec'd directly instead.
const CLI_BIN_SYMLINK = "/usr/local/bin/copilot";

// npm global roots to search for @github/copilot-sdk. ESM bare-specifier
// resolution NEVER consults the global node_modules, so a plain
// `import "@github/copilot-sdk"` fails for a globally-installed SDK; instead
// the SDK is loaded with createRequire() anchored inside the global root —
// the package ships a CJS build under its "require" export condition
// (dist/cjs/index.js), so require() works regardless of where this script
// lives. The execPath-derived candidate covers non-default npm prefixes.
const GLOBAL_NODE_MODULES_CANDIDATES = [
  "/usr/local/lib/node_modules",
  path.join(path.dirname(process.execPath), "..", "lib", "node_modules"),
];

// Anchor filename for createRequire inside a node_modules root. The file need
// not exist — createRequire only uses it to derive resolution paths.
const REQUIRE_ANCHOR_BASENAME = "hive-require-anchor.js";

// SDK packages that can drive the Copilot CLI, newest first.
//
// @github/copilot-sdk is the LEGACY package. It speaks CLI protocol versions
// 3-3 and npm marks it deprecated in favour of @microsoft/copilot-sdk. The
// successor speaks protocol 4-4. The Copilot CLI moved to protocol 4 at
// 1.0.100-ish, so a hive image whose CLI pin advances while its SDK pin stays
// on the legacy package gets
//
//   copilot-models: SDK protocol version mismatch: SDK supports versions 3-3,
//   but server reports version 4.
//
// on EVERY discovery cycle: listModels never runs, discovery degrades to the
// raw-HTTP chat-completions catalog, and the fleet self-report files
// model_discovery_degraded (#21106; the v6 CLI bump #21045 moved the CLI
// without moving the SDK). Both packages are therefore supported, and the
// helper picks whichever installed one can talk to the installed CLI rather
// than assuming the image's pins agree.
const SDK_PACKAGES = [
  { name: "@microsoft/copilot-sdk", api: "v2" },
  { name: "@github/copilot-sdk", api: "legacy" },
];

// ---- Failure-mode plumbing ----

function fail(message) {
  process.stderr.write(`copilot-models: ${message}\n`);
  process.exit(EXIT_FAIL);
}

// isDirectRun reports whether this module was executed as the process entry
// (`node copilot-models.mjs`) rather than imported. The watchdog and main() are
// side effects that must NOT fire on import, so the unit tests can exercise
// resolveCopilotCliEntry without spawning a copilot server or arming a timer.
function isDirectRun() {
  const entry = process.argv[1];
  if (!entry) return false;
  try {
    return import.meta.url === pathToFileURL(entry).href;
  } catch {
    return false;
  }
}

// Only fixed phase names are reported; never include credentials or model data.
let phase = "loading SDK";

// Watchdog: force-exit on deadline no matter what the SDK is doing. Not
// unref()ed on purpose — a successful run exits explicitly before it fires.
if (isDirectRun()) {
  setTimeout(() => {
    fail(`timed out after ${INTERNAL_TIMEOUT_MS}ms while ${phase}`);
  }, INTERNAL_TIMEOUT_MS);
}

// ---- SDK loading ----

function loadPackage(name) {
  // Local resolution first (works when a node_modules ancestor has the SDK,
  // e.g. dev checkouts), then the global roots.
  const localRequire = createRequire(import.meta.url);
  const anchors = [null, ...GLOBAL_NODE_MODULES_CANDIDATES];
  const errors = [];
  for (const root of anchors) {
    try {
      const req = root === null
        ? localRequire
        : createRequire(path.join(root, REQUIRE_ANCHOR_BASENAME));
      const mod = req(name);
      if (!mod || typeof mod.CopilotClient !== "function" || !mod.RuntimeConnection) {
        errors.push("module exports no CopilotClient/RuntimeConnection");
        continue;
      }
      return mod;
    } catch (err) {
      errors.push(err?.code || err?.message || String(err));
    }
  }
  throw new Error(`cannot load ${name} (${errors.join("; ")})`);
}

// loadSdkCandidates returns every installed SDK, in preference order. An
// image has exactly one; a dev checkout or a partially-rebuilt image may have
// both, and main() keeps the one that can negotiate with the installed CLI.
export function loadSdkCandidates() {
  const found = [];
  const errors = [];
  for (const pkg of SDK_PACKAGES) {
    try {
      found.push({ ...pkg, mod: loadPackage(pkg.name) });
    } catch (err) {
      errors.push(err?.message || String(err));
    }
  }
  if (found.length === 0) {
    throw new Error(`cannot load a Copilot SDK (${errors.join("; ")})`);
  }
  return found;
}

// isProtocolMismatchError reports the SDK's refusal to talk to a CLI whose
// JSON-RPC protocol version it does not implement. It is the one failure worth
// retrying with a different installed SDK — the CLI is fine, the client half
// of the pair is not.
export function isProtocolMismatchError(err) {
  return /SDK protocol version mismatch/i.test(String(err?.message || err));
}

// ---- CLI entry resolution (hivecommons/hive#7365) ----

// resolveCopilotCliEntry decides which copilot CLI entry the SDK should drive.
//
// Resolution order:
//   1. COPILOT_CLI_PATH — explicit operator override, honored verbatim.
//   2. the package's OWN package.json "bin" field, joined to the package dir.
//      This is the mechanism that survives upstream renaming its entry, which
//      is exactly what #7365 was: a hardcoded filename that silently stopped
//      matching. Reading the manifest means the next rename costs nothing.
//   3. known entry basenames, newest-first.
//   4. realpath of the image's /usr/local/bin/copilot symlink.
//
// Returns undefined when the pinned package is not installed at all — a dev
// checkout, where letting the SDK resolve its own bundled CLI is correct.
//
// Throws when the package IS installed but no entry can be found. That case is
// an image that will never produce a working probe, and #7365 is the argument
// for making it loud: the old code treated it as "no pinned CLI", handed off to
// the SDK, and the resulting failure looked identical to "not in the image".
export function resolveCopilotCliEntry(deps = {}) {
  const {
    env = process.env,
    exists = existsSync,
    readFile = readFileSync,
    realpath = realpathSync,
    packageDir = COPILOT_PACKAGE_DIR,
    binSymlink = CLI_BIN_SYMLINK,
  } = deps;

  if (env.COPILOT_CLI_PATH) return env.COPILOT_CLI_PATH;

  // Not the image (or the CLI layer failed to install): let the SDK resolve.
  if (!exists(packageDir)) return undefined;

  const tried = [];

  // (2) The manifest's own bin field.
  const manifestPath = path.join(packageDir, "package.json");
  try {
    const manifest = JSON.parse(readFile(manifestPath, "utf8"));
    const bin = manifest?.bin;
    const rel = typeof bin === "string" ? bin : bin?.copilot;
    if (rel) {
      const entry = path.resolve(packageDir, rel);
      if (exists(entry)) return entry;
      tried.push(`${entry} (from package.json bin)`);
    }
  } catch (err) {
    tried.push(`${manifestPath} unreadable (${err?.code || err?.message})`);
  }

  // (3) Known basenames.
  for (const base of CLI_ENTRY_BASENAMES) {
    const entry = path.join(packageDir, base);
    if (exists(entry)) return entry;
    tried.push(entry);
  }

  // (4) The image's stable symlink, resolved to its real .js target.
  try {
    if (exists(binSymlink)) {
      const real = realpath(binSymlink);
      if (real.endsWith(".js") && exists(real)) return real;
      tried.push(`${binSymlink} -> ${real} (not a .js entry)`);
    }
  } catch (err) {
    tried.push(`${binSymlink} unresolvable (${err?.code || err?.message})`);
  }

  throw new Error(
    `the pinned copilot CLI is installed at ${packageDir} but no runnable entry was found ` +
      `(tried: ${tried.join("; ")}). Set COPILOT_CLI_PATH to override.`,
  );
}

// ---- Main ----

// buildClientOptions maps one SDK package's API onto the options that spawn
// the installed CLI and (optionally) hand it a token.
//
// The two packages differ in three names: the stdio connection factory
// (forSpawnedStdio vs forStdio), the token option (github.token vs
// gitHubToken) and the required client mode. This function is the only place
// that difference lives.
export function buildClientOptions(api, sdkModule, { cliPath, token } = {}) {
  const options = {};
  const { RuntimeConnection } = sdkModule;
  if (api === "v2") {
    // "coding-agent" is the SDK's full-agent defaulting strategy; "empty"
    // would demand a baseDirectory/sessionFs the model probe does not use.
    options.mode = "coding-agent";
    if (cliPath) {
      options.runtime = RuntimeConnection.forSpawnedStdio({ path: cliPath });
    }
    if (token) {
      options.github = { token };
    }
    return options;
  }
  if (cliPath) {
    options.connection = RuntimeConnection.forStdio({ path: cliPath });
  }
  if (token) {
    options.gitHubToken = token;
  }
  return options;
}

class ModelListTimeoutError extends Error {
  constructor() {
    super(`timed out after ${MODEL_LIST_TIMEOUT_MS}ms while listing models`);
  }
}

async function listModelsAttempt(candidate, cliPath) {
  const { CopilotClient } = candidate.mod;
  // When a token is present, hand it to the SDK explicitly (the documented
  // path for token auth, kubestellar/hive#2519); when absent, the CLI
  // resolves its stored logged-in auth ($HOME/.copilot) on its own.
  const client = new CopilotClient(
    buildClientOptions(candidate.api, candidate.mod, {
      cliPath,
      token: process.env.COPILOT_GITHUB_TOKEN,
    }),
  );
  let listTimer;
  let listTimedOut = false;
  try {
    phase = "starting Copilot CLI";
    await client.start();
    phase = "listing models";
    const models = await Promise.race([
      client.listModels(),
      new Promise((_, reject) => {
        listTimer = setTimeout(() => {
          listTimedOut = true;
          reject(new ModelListTimeoutError());
        }, MODEL_LIST_TIMEOUT_MS);
      }),
    ]);
    return {
      models: (models || []).map((m) => ({
        id: m.id,
        name: m.name,
        policyState: m.policy?.state,
        efforts: m.supportedReasoningEfforts,
        defaultEffort: m.defaultReasoningEffort,
      })),
    };
  } finally {
    clearTimeout(listTimer);
    phase = "stopping Copilot CLI";
    if (listTimedOut) {
      // listModels holds the SDK's cache lock until the RPC settles.
      // Retire that connection before starting a fresh client.
      await client.forceStop();
    } else {
      // Best-effort graceful shutdown, still bounded by the overall watchdog.
      try {
        await client.stop();
      } catch {
        // The helper exits explicitly below.
      }
    }
  }
}

async function listModelsWith(candidate, cliPath) {
  try {
    return await listModelsAttempt(candidate, cliPath);
  } catch (err) {
    if (!(err instanceof ModelListTimeoutError)) throw err;
    return listModelsAttempt(candidate, cliPath);
  }
}

async function main() {
  const candidates = loadSdkCandidates();

  // Resolve the CLI entry the SDK should drive (#7365). Throws when the pinned
  // package is present but unusable — main()'s catch reports it on stderr and
  // exits nonzero, so the Go caller logs a precise cause instead of the SDK's
  // misleading "platform package not found".
  const cliPath = resolveCopilotCliEntry();

  // Try each installed SDK. A protocol-version mismatch means THIS SDK cannot
  // talk to the installed CLI, not that model discovery is broken — another
  // installed SDK may speak that version (#21106). Other failures are reported
  // after listModelsWith's single timeout retry, without switching SDKs.
  let lastErr;
  for (let i = 0; i < candidates.length; i++) {
    const candidate = candidates[i];
    try {
      const out = await listModelsWith(candidate, cliPath);
      process.stdout.write(JSON.stringify(out) + "\n");
      return;
    } catch (err) {
      lastErr = err;
      phase = "loading SDK";
      if (!isProtocolMismatchError(err) || i === candidates.length - 1) {
        throw err;
      }
    }
  }
  throw lastErr;
}

if (isDirectRun()) {
  main().then(
    () => process.exit(EXIT_OK),
    (err) => fail(err?.message || String(err)),
  );
}
