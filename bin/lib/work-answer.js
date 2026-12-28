'use strict';
// What the relay answers when the hive asks about a quiet task
// (work_question_v1). The caller reads the clock, pane and git.
const crypto = require('crypto');
const fs = require('fs');
const path = require('path');

const RUN_URL = /https:\/\/github\.com\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/actions\/runs\/[0-9]+/g;
const NOTE_MAX = 300;
const NOTE_READ_MAX = 2000;

// noteFile is where the agent leaves its one-line work note: in the task's
// workspace, which a sandboxed agent can write. Relays on one machine may share
// a workspace, so the name carries a digest of the relay's own task file.
function noteFile(workspace, taskFile) {
  const id = crypto.createHash('sha256').update(path.resolve(taskFile)).digest('hex').slice(0, 12);
  return path.join(workspace, `.hive-work-note-${id}.txt`);
}

// readNote reads the start of the note, or nothing. The agent can write the
// workspace and the relay is not sandboxed, so a link is never followed and
// only a regular file is read; O_NONBLOCK keeps a FIFO from hanging the open.
function readNote(file) {
  let fd;
  try {
    fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
    const stat = fs.fstatSync(fd);
    if (!stat.isFile()) return { note: '', noteMtimeMs: 0 };
    const buf = Buffer.alloc(NOTE_READ_MAX);
    const n = fs.readSync(fd, buf, 0, buf.length, 0);
    return { note: buf.toString('utf8', 0, n), noteMtimeMs: stat.mtimeMs };
  } catch (_) {
    return { note: '', noteMtimeMs: 0 };
  } finally {
    if (fd !== undefined) fs.closeSync(fd);
  }
}

function lastRunURL(text) {
  const found = String(text || '').match(RUN_URL);
  return found ? found[found.length - 1] : '';
}

// buildWorkAnswer turns the facts into the work_answer body. A fact the relay
// does not have is left out. A note older than the task is another task's.
function buildWorkAnswer(facts) {
  const out = {};
  if (facts.lastChangeMs > 0) out.idle_s = Math.max(0, Math.round((facts.nowMs - facts.lastChangeMs) / 1000));
  if (/^[0-9a-f]{40}$/.test(facts.commit || '')) out.commit = facts.commit;
  const fresh = facts.taskStartedMs > 0 && facts.noteMtimeMs >= facts.taskStartedMs;
  const note = fresh ? String(facts.note || '').replace(/\s+/g, ' ').trim() : '';
  if (note) out.note = note.slice(0, NOTE_MAX);
  const run = lastRunURL(note) || lastRunURL((facts.paneLines || []).join('\n'));
  if (run) out.run_url = run;
  return out;
}

module.exports = { noteFile, readNote, buildWorkAnswer };
