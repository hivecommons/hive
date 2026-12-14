'use strict';

// agy (Antigravity CLI) contributor auth adapter (hivecommons/hive#23818).
//
// Container mode gives agy an ephemeral state directory (the container's
// .gemini): a per-run staging
// copy that cleanup_container destroys on exit. The contributor's real
// ~/.gemini is never read or written by this recipe. That keeps H6/CWE-668 (a
// compromised agent cannot reach the host's Google sign-in or OS keyring), but
// it also meant every bounded container run needed a fresh interactive Google
// OAuth login.
//
// This module carries a sign-in minted INSIDE a container across bounded runs
// through an opt-in, container-only store (default
// ${XDG_DATA_HOME:-~/.local/share}/hive/agy-auth, or
// .../hive/instances/<name>/agy-auth for a named instance, outside the config
// directory that is mounted into the container):
//
//   --stage <store> <staged-.gemini>      copy the stored credential into a
//                                        fresh staging home before launch
//   --sync-back <store> <staged-.gemini>  copy the credential agy wrote in
//                                        the container back into the store
//
// Why the store is never seeded from the host: agy's OAuth refresh token is
// single-use. Copying the host's token into the container would make the host
// and the container two holders of one grant, so whichever refreshed first
// would silently log the other out - the failure #7922 and #22403 closed for
// omp and claude. The store therefore only ever holds a credential agy
// created in a container, which is a separate grant, and the host's own
// sign-in stays the host's alone.
//
// What is verified (the in-container experiment recorded on #23818): an
// interactive agy 1.5.x login with no desktop keyring writes
// .gemini/antigravity-cli/antigravity-oauth-token (0600, about 584 bytes);
// staging only that file into a clean home skips the Google login and lets
// `agy models` and `agy -p` run unattended. oauth_creds.json and
// google_accounts.json were NOT written by agy 1.5.x, so they are not in the
// allowlist.
//
// Security rules for the sync-back (the staged directory IS writable from
// inside the container):
//   - an exact allowlist of relative paths, nothing else
//   - regular files only: every existing component of the allowlisted path
//     must be a real directory, and the final file is opened with O_NOFOLLOW,
//     so a symlink planted by a compromised agent is refused rather than
//     followed to an arbitrary host file. O_NOFOLLOW only covers the last
//     component, so after opening we also confirm the realpath of the file is
//     still under the real root: a container that swaps a parent directory for
//     a symlink between the lstat walk and the open is refused too.
//   - a size bound, so a huge file cannot fill the store or the disk
//   - an atomic install: a 0600 temporary file in the host-owned store
//     directory (never the container-writable staging directory), fsync,
//     then rename over the target
//   - the store records, on the host clock, when it installed the credential
//     it holds (see AGY_AUTH_STAMP_FILE); a staged copy whose container-set
//     mtime is not after that host-recorded time is treated as stale and not
//     written, so a second concurrent run that staged the same token cannot
//     roll the store back
//   - no file contents in stdout, stderr, argv or environment; status lines
//     name paths and outcomes only
//
// The launcher runs --sync-back once, after the container has exited cleanly
// (exit code 0), from cleanup_container. It is not run on a timer while the
// container is live and not from a failed run: a live pass would repeatedly
// read a directory a compromised container can rewrite between checks, and the
// exit pass already saves the credential before the throwaway staging copy is
// deleted.
//
// Concurrent bounded runs that share one store still race each other's
// refreshes, the same limitation omp documents for one host store. Run one
// agy container at a time, or give each run its own store directory.

const fs = require('fs');
const path = require('path');

// The one credential file an in-container agy login creates that is needed to
// re-authenticate later (see the experiment cited above). Widening this list
// is a security decision: each entry is a file a compromised container can
// ask the host to store.
const AGY_AUTH_ALLOWLIST = Object.freeze(['antigravity-cli/antigravity-oauth-token']);

// The observed token is about 584 bytes. Stay generous but bounded, so a
// container cannot turn the store into a large-file drop.
const AGY_AUTH_MAX_BYTES = 64 * 1024;
const AGY_AUTH_DIR_MODE = 0o700;
const AGY_AUTH_FILE_MODE = 0o600;

// The store records, on the host clock, when it installed each allowlisted
// credential. The file lives in the host-owned store root (never mounted into
// the container), so it is the trustworthy side of a "is this newer?"
// comparison: the staged file's mtime is set by the container and can be
// forged, but the install time here cannot. JSON maps the relative path to
// epoch milliseconds.
const AGY_AUTH_STAMP_FILE = '.agy-auth-installed.json';

// authPath returns the absolute path for an allowlisted relative path while
// refusing traversal. Every call goes through here so no other code path can
// smuggle "../" into a store or staging path.
function authPath(root, rel) {
  const parts = String(rel).split('/').filter(Boolean);
  if (!parts.length || parts.some((part) => part === '.' || part === '..')) {
    throw new Error(`invalid allowlisted path ${JSON.stringify(rel)}`);
  }
  return path.join(root, ...parts);
}

function dirName(rel) {
  return String(rel).split('/').slice(0, -1).join('/');
}

// assertNoSymlinkComponents refuses a symlink anywhere on the directory path
// already present under root. A missing component is fine: the caller may be
// reading a store that does not exist yet.
function assertNoSymlinkComponents(root, relDir) {
  const parts = String(relDir || '').split('/').filter(Boolean);
  let cur = root;
  const check = (p) => {
    let st;
    try {
      st = fs.lstatSync(p);
    } catch (err) {
      if (err.code === 'ENOENT' || err.code === 'ENOTDIR') return false;
      throw err;
    }
    if (st.isSymbolicLink()) throw new Error(`${p}: refusing a symbolic link`);
    if (!st.isDirectory()) throw new Error(`${p}: not a directory`);
    return true;
  };
  if (!check(cur)) return;
  for (const part of parts) {
    cur = path.join(cur, part);
    if (!check(cur)) return;
  }
}

// ensureRootPrivate creates root (and any missing host-side parent, such as
// ~/.local/share/hive) with 0700 if it is missing, and refuses a symlink or
// non-directory in its place. Missing parents are host-controlled, so the
// recursive create is safe; the final component is re-checked with lstat, and
// everything below it is walked one component at a time in ensurePrivateDir.
function ensureRootPrivate(root) {
  let st;
  try {
    st = fs.lstatSync(root);
  } catch (err) {
    if (err.code !== 'ENOENT') throw err;
    fs.mkdirSync(root, { recursive: true, mode: AGY_AUTH_DIR_MODE });
    st = fs.lstatSync(root);
  }
  if (st.isSymbolicLink()) throw new Error(`${root}: refusing a symbolic link`);
  if (!st.isDirectory()) throw new Error(`${root}: not a directory`);
  fs.chmodSync(root, AGY_AUTH_DIR_MODE);
}

// ensurePrivateDir creates root/relDir with 0700, one component at a time, so
// a symlinked component is refused instead of followed.
function ensurePrivateDir(root, relDir) {
  ensureRootPrivate(root);
  const parts = String(relDir || '').split('/').filter(Boolean);
  let cur = root;
  for (const part of parts) {
    cur = path.join(cur, part);
    let st;
    try {
      st = fs.lstatSync(cur);
    } catch (err) {
      if (err.code !== 'ENOENT') throw err;
      fs.mkdirSync(cur, { mode: AGY_AUTH_DIR_MODE });
      st = fs.lstatSync(cur);
    }
    if (st.isSymbolicLink()) throw new Error(`${cur}: refusing a symbolic link`);
    if (!st.isDirectory()) throw new Error(`${cur}: not a directory`);
    fs.chmodSync(cur, AGY_AUTH_DIR_MODE);
  }
}

// readPrivateFile reads one allowlisted regular file, or returns null when it
// does not exist. O_NOFOLLOW closes the window between a lstat check and the
// read, which matters for the container-writable staging directory: an agent
// that replaces the file with a symlink after the check must not be able to
// make this host process read the link's target.
function readPrivateFile(root, rel) {
  assertNoSymlinkComponents(root, dirName(rel));
  const abs = authPath(root, rel);
  let fd;
  try {
    fd = fs.openSync(abs, fs.constants.O_RDONLY | (fs.constants.O_NOFOLLOW || 0));
  } catch (err) {
    if (err.code === 'ENOENT' || err.code === 'ENOTDIR') return null;
    if (err.code === 'ELOOP') throw new Error('refusing a symbolic link');
    if (err.code === 'EACCES' || err.code === 'EPERM') {
      throw new Error('permission denied reading the credential (rootless Docker remapping can leave the container-written file unreadable by the host)');
    }
    throw new Error(err.code || err.message);
  }
  try {
    // O_NOFOLLOW protects only the final component, and the lstat walk above
    // is a separate step from this open. Re-resolve both ends now that the
    // descriptor is held: a container that swapped a parent directory for a
    // symlink between the two must not make this host read an arbitrary file.
    let realAbs;
    let realRoot;
    try {
      realAbs = fs.realpathSync(abs);
      realRoot = fs.realpathSync(root);
    } catch (err) {
      throw new Error(`refusing a path that no longer resolves (${err.code || err.message})`);
    }
    const expected = path.join(realRoot, ...String(rel).split('/').filter(Boolean));
    if (realAbs !== expected) {
      throw new Error('refusing a path that resolves outside the root');
    }
    const st = fs.fstatSync(fd);
    if (!st.isFile()) throw new Error('not a regular file');
    if (st.size > AGY_AUTH_MAX_BYTES) {
      throw new Error(`larger than ${AGY_AUTH_MAX_BYTES} bytes`);
    }
    const chunks = [];
    let total = 0;
    const buf = Buffer.alloc(8192);
    for (;;) {
      const n = fs.readSync(fd, buf, 0, buf.length, null);
      if (n === 0) break;
      total += n;
      if (total > AGY_AUTH_MAX_BYTES) {
        throw new Error(`larger than ${AGY_AUTH_MAX_BYTES} bytes`);
      }
      chunks.push(Buffer.from(buf.subarray(0, n)));
    }
    if (total === 0) throw new Error('empty file');
    return { data: Buffer.concat(chunks, total), mtimeMs: st.mtimeMs };
  } finally {
    try {
      fs.closeSync(fd);
    } catch (_) {
      // Best effort: the descriptor is gone with the process anyway.
    }
  }
}

// writePrivateFileAtomic installs an allowlisted credential in the store. The
// temporary file lives in the host-owned store root, which is not mounted into
// the container, so the container cannot swap it for a symlink between the
// write and the rename. The rename is atomic, so a reader never sees a partial
// credential.
function writePrivateFileAtomic(root, rel, data) {
  ensurePrivateDir(root, dirName(rel));
  const abs = authPath(root, rel);
  let st;
  try {
    st = fs.lstatSync(abs);
  } catch (err) {
    if (err.code !== 'ENOENT') throw err;
  }
  if (st && (st.isSymbolicLink() || !st.isFile())) {
    throw new Error(`${rel}: refusing to replace a non-regular file`);
  }
  const tmp = path.join(root, `.agy-auth.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2)}.tmp`);
  let fd;
  try {
    fd = fs.openSync(tmp, fs.constants.O_WRONLY | fs.constants.O_CREAT | fs.constants.O_EXCL, AGY_AUTH_FILE_MODE);
    const written = fs.writeSync(fd, data, 0, data.length);
    // A short write would install a truncated credential; refuse it rather
    // than fsync and rename a partial token over the store.
    if (written !== data.length) {
      throw new Error(`short write (${written} of ${data.length} bytes)`);
    }
    fs.fsyncSync(fd);
    fs.closeSync(fd);
    fd = undefined;
    fs.chmodSync(tmp, AGY_AUTH_FILE_MODE);
    fs.renameSync(tmp, abs);
    try {
      // fsync the directory the rename landed in, not the store root: for an
      // allowlisted path the target has a parent directory below root.
      const dfd = fs.openSync(path.dirname(abs), fs.constants.O_RDONLY);
      fs.fsyncSync(dfd);
      fs.closeSync(dfd);
    } catch (_) {
      // A directory fsync is a durability nicety, not a correctness rule.
    }
  } catch (err) {
    if (fd !== undefined) {
      try {
        fs.closeSync(fd);
      } catch (_) {}
    }
    try {
      fs.unlinkSync(tmp);
    } catch (_) {}
    throw err;
  }
}

// readInstallStamps returns the host-recorded install times from the store.
// A missing or unreadable stamp file is not an error: it just means no
// credential has been installed through this code path yet, so callers fall
// back to the stored file's own (host-set) mtime.
function readInstallStamps(root) {
  try {
    const raw = fs.readFileSync(path.join(root, AGY_AUTH_STAMP_FILE), 'utf8');
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : {};
  } catch (_) {
    return {};
  }
}

// writeInstallStamp records the host-clock time the store installed a
// credential. It is best effort: the credential itself is already installed,
// and a missing stamp only weakens the rollback guard to the stored file's
// mtime, so a failure here must not fail the save.
function writeInstallStamp(root, rel, atMs) {
  try {
    ensureRootPrivate(root);
    const stamps = readInstallStamps(root);
    stamps[rel] = atMs;
    const abs = path.join(root, AGY_AUTH_STAMP_FILE);
    const tmp = path.join(root, `.agy-auth-stamp.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2)}.tmp`);
    let fd;
    try {
      fd = fs.openSync(tmp, fs.constants.O_WRONLY | fs.constants.O_CREAT | fs.constants.O_EXCL, AGY_AUTH_FILE_MODE);
      fs.writeSync(fd, JSON.stringify(stamps));
      fs.fsyncSync(fd);
      fs.closeSync(fd);
      fd = undefined;
      fs.chmodSync(tmp, AGY_AUTH_FILE_MODE);
      fs.renameSync(tmp, abs);
    } catch (err) {
      if (fd !== undefined) {
        try {
          fs.closeSync(fd);
        } catch (_) {}
      }
      try {
        fs.unlinkSync(tmp);
      } catch (_) {}
      throw err;
    }
  } catch (_) {
    // Best effort; see the comment above.
  }
}

// stageAgyAuth copies a stored container-only credential into a fresh staging
// home before the container starts. It never opens the host's ~/.gemini: the
// store path is the only source, and the caller passes it explicitly.
function stageAgyAuth(storeDir, stageDir) {
  const report = { storeDir, stageDir, staged: [], missing: [], rejected: [] };
  for (const rel of AGY_AUTH_ALLOWLIST) {
    let src;
    try {
      src = readPrivateFile(storeDir, rel);
    } catch (err) {
      report.rejected.push(`${rel}: ${err.message}`);
      continue;
    }
    if (!src) {
      report.missing.push(rel);
      continue;
    }
    try {
      ensurePrivateDir(stageDir, dirName(rel));
      const dst = authPath(stageDir, rel);
      // The staging home is fresh and not yet mounted, so O_EXCL also refuses
      // anything already planted at the destination.
      let fd;
      try {
        fd = fs.openSync(dst, fs.constants.O_WRONLY | fs.constants.O_CREAT | fs.constants.O_EXCL, AGY_AUTH_FILE_MODE);
        const written = fs.writeSync(fd, src.data, 0, src.data.length);
        // A short write would stage a truncated token and the container would
        // start signed out; fail loudly instead.
        if (written !== src.data.length) {
          throw new Error(`short write staging ${rel} (${written} of ${src.data.length} bytes)`);
        }
        fs.fsyncSync(fd);
        fs.closeSync(fd);
        fd = undefined;
      } catch (err) {
        if (fd !== undefined) {
          try {
            fs.closeSync(fd);
          } catch (_) {}
        }
        throw err;
      }
      fs.chmodSync(dst, AGY_AUTH_FILE_MODE);
      // Preserve the store's mtime so --sync-back does not mistake an
      // unrefreshed copy for a newer credential.
      fs.utimesSync(dst, new Date(), new Date(src.mtimeMs));
      report.staged.push(rel);
    } catch (err) {
      report.rejected.push(`${rel}: ${err.message}`);
    }
  }
  return report;
}

// syncBackAgyAuth copies a credential agy wrote in the container back into the
// store. It writes only a credential newer than the one the store installed, so
// a second run that staged the same token and never refreshed it cannot
// overwrite the newer one the first run saved. "Newer" is judged against the
// host-recorded install stamp when there is one; the staged file's own mtime is
// container-controlled, so it is only used to decide staleness, never to
// override a later host-recorded install.
function syncBackAgyAuth(storeDir, stageDir) {
  const report = { storeDir, stageDir, synced: [], unchanged: [], rejected: [], invalidExisting: [] };
  const stamps = readInstallStamps(storeDir);
  for (const rel of AGY_AUTH_ALLOWLIST) {
    let src;
    try {
      src = readPrivateFile(stageDir, rel);
    } catch (err) {
      report.rejected.push(`${rel}: ${err.message}`);
      continue;
    }
    if (!src) {
      report.unchanged.push(`${rel}: the container wrote no credential`);
      continue;
    }
    let existing = null;
    try {
      existing = readPrivateFile(storeDir, rel);
    } catch (err) {
      // A boundary refusal (a symlink, a non-directory parent, a path that
      // resolves outside the root, or a non-regular final file) stays a
      // refusal: the store must never follow or replace it.
      if (/^refusing|not a directory|not a regular file/.test(err.message)) {
        report.rejected.push(`${rel}: ${err.message}`);
        continue;
      }
      // Any other unreadable or invalid entry (empty, oversize, EACCES) is
      // treated as absent and replaced by the atomic install. Treating it as
      // fatal here would make every later run report "not saved" for a store
      // one bad write poisoned.
      report.invalidExisting.push(`${rel}: ${err.message}`);
      existing = null;
    }
    if (existing) {
      if (existing.data.equals(src.data)) {
        report.unchanged.push(`${rel}: the store already holds it`);
        continue;
      }
      // Prefer the host-recorded install time. Fall back to the stored file's
      // mtime, which writePrivateFileAtomic sets from the host clock.
      const installedAt = typeof stamps[rel] === 'number' && stamps[rel] > 0 ? stamps[rel] : existing.mtimeMs;
      if (src.mtimeMs <= installedAt) {
        report.unchanged.push(`${rel}: the store holds a credential installed at least as recently`);
        continue;
      }
    }
    try {
      writePrivateFileAtomic(storeDir, rel, src.data);
      // Record the host-clock install time so the next rollback check does not
      // depend on the stored file's mtime, which a container may influence.
      writeInstallStamp(storeDir, rel, Date.now());
      report.synced.push(rel);
    } catch (err) {
      report.rejected.push(`${rel}: ${err.message}`);
    }
  }
  return report;
}

function stageLines(report) {
  const lines = [];
  if (report.staged.length) {
    lines.push(`agy sign-in: staged the container-only credential from ${report.storeDir} (${report.staged.join(', ')})`);
  } else if (report.rejected.length === 0) {
    lines.push(`agy sign-in: no container-only credential at ${report.storeDir} yet; sign in inside the container once and it is saved for later bounded runs (HIVE_AGY_PERSIST_AUTH=1)`);
  }
  for (const rejection of report.rejected) lines.push(`agy sign-in: not staged - ${rejection}`);
  return lines;
}

function syncBackLines(report) {
  const lines = [];
  if (report.synced.length) {
    lines.push(`agy sign-in saved to ${report.storeDir} for later bounded runs (${report.synced.join(', ')})`);
  } else if (report.rejected.length === 0) {
    lines.push(`agy sign-in: nothing newer in the container to save to ${report.storeDir}`);
  }
  for (const note of report.invalidExisting || []) {
    lines.push(`agy sign-in: replacing an unreadable store entry - ${note}`);
  }
  for (const rejection of report.rejected) lines.push(`agy sign-in: not saved - ${rejection}`);
  return lines;
}

module.exports = {
  AGY_AUTH_ALLOWLIST,
  AGY_AUTH_MAX_BYTES,
  stageAgyAuth,
  syncBackAgyAuth,
  stageLines,
  syncBackLines,
};

if (require.main === module) {
  const [command, ...rest] = process.argv.slice(2);
  if (command !== '--stage' && command !== '--sync-back') {
    process.stderr.write('usage: agy-backend.js --stage|--sync-back <store-dir> <staged-gemini-dir>\n');
    process.exit(2);
  }
  const [storeDir, stageDir] = rest;
  if (!storeDir || !stageDir) {
    process.stderr.write(`usage: agy-backend.js ${command} <store-dir> <staged-gemini-dir>\n`);
    process.exit(2);
  }
  let report;
  try {
    report = command === '--stage' ? stageAgyAuth(storeDir, stageDir) : syncBackAgyAuth(storeDir, stageDir);
  } catch (err) {
    process.stderr.write(`ERROR: ${err.message}\n`);
    process.exit(1);
  }
  const lines = command === '--stage' ? stageLines(report) : syncBackLines(report);
  process.stdout.write(`${lines.join('\n')}\n`);
  process.exit(report.rejected.length ? 1 : 0);
}
