'use strict';

// Reads the Claude login a contributor container was given by its launcher
// (hivecommons/hive#22403: the access token only, never the refresh token) and
// answers one question for the relay's login hold: is there a usable login on
// disk that the CLI has not been restarted on yet? (hivecommons/hive#26604)
//
// Nothing here returns, logs or keeps the token. A login is named by its
// "version": the file's modification time and the token's expiry.

const fs = require('fs');

// stagedClaudeLoginVersion returns "<mtime-ms>:<expiresAt>" for a credentials
// file that holds a usable Claude access token, and '' for anything else: a
// missing or unreadable file, a file that is not JSON, no claudeAiOauth
// block, an empty access token, or an access token past its expiresAt.
// expiresAt 0 (or absent) means no recorded expiry and counts as usable, the
// same rule as claude_restage_state in bin/claude-login-restage.sh.
function stagedClaudeLoginVersion(file, nowMs) {
  let stat;
  let parsed;
  try {
    stat = fs.statSync(file);
    parsed = JSON.parse(fs.readFileSync(file, 'utf8'));
  } catch (_) {
    return '';
  }
  const oauth = parsed && typeof parsed === 'object' ? parsed.claudeAiOauth : null;
  if (!oauth || typeof oauth !== 'object') return '';
  if (typeof oauth.accessToken !== 'string' || oauth.accessToken === '') return '';
  const expiresAt = typeof oauth.expiresAt === 'number' ? oauth.expiresAt : 0;
  if (expiresAt !== 0 && expiresAt < nowMs) return '';
  return `${Math.floor(stat.mtimeMs)}:${expiresAt}`;
}

// restagedLoginToTry returns the version of the login in `file` when it is
// usable and is not `tried` (the version the CLI was last restarted on), and
// '' otherwise. Each version is therefore tried once.
function restagedLoginToTry(file, nowMs, tried) {
  const version = stagedClaudeLoginVersion(file, nowMs);
  return version !== '' && version !== tried ? version : '';
}

module.exports = { stagedClaudeLoginVersion, restagedLoginToTry };
