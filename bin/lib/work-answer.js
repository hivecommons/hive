'use strict';
// What the relay answers when the hive asks about a quiet task
// (work_question_v1). Pure: the caller reads the clock, pane, file and git.
const path = require('path');

const RUN_URL = /https:\/\/github\.com\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/actions\/runs\/[0-9]+/g;
const NOTE_MAX = 300;

// noteFile is where the agent leaves its one-line work note: beside the task
// file, so relays that keep separate task files keep separate notes.
function noteFile(taskFile) {
  return path.join(path.dirname(taskFile), 'contributor-work-note.txt');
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

module.exports = { noteFile, buildWorkAnswer };
