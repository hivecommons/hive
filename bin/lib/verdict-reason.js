'use strict';

// A CLI in the agent pane wraps a long HIVE_VERDICT line itself, so the rest
// of the reason is on the pane lines below it. Reading only the first line
// loses the end of the reason, and with it a "#123" that names the blocker.

const MAX_REASON_LINES = 8;
// The relay's pane (TMUX_SESSION_GEOMETRY) is PANE_COLUMNS wide. A CLI wraps a
// little short of that, so a next word that would end by WRAP_WIDTH had room.
// The width is fixed: guessed from the capture, the verdict line sets it itself.
const PANE_COLUMNS = 200;
const WRAP_WIDTH = PANE_COLUMNS - 20;
// Border glyphs and padding a TUI draws after the text (#22046).
const TRAILING_CHROME_RE = /[\s\u2500-\u257F\u258E|]+$/;
// A line that starts a new message, prompt, box, footer or verdict.
const STOP_RE = /^(?:$|\/\s|[•●⏺ⓘ>❯›$✻✽✶✢✳⎿|\u2500-\u257F\u258E]|--\s|tokens used\b|[*_]*HIVE_VERDICT:)/i;

function stripChrome(line) {
  return typeof line === 'string' ? line.replace(TRAILING_CHROME_RE, '') : '';
}

// joinWrappedReason returns `reason` (read from lines[at]) with the wrapped
// lines below it. A line is joined only when its first word did not fit on the
// line above, which is what makes a terminal program wrap. A line wider than the
// pane (headless output) was not wrapped by it.
function joinWrappedReason(lines, at, reason) {
  if (/[*_]{1,3}$/.test(reason)) return reason; // closing Markdown emphasis: complete
  let out = reason;
  for (let i = at + 1; i < lines.length && i < at + MAX_REASON_LINES; i++) {
    const text = stripChrome(lines[i]).trim();
    if (STOP_RE.test(text)) break;
    const above = stripChrome(lines[i - 1]).length;
    if (above > PANE_COLUMNS || above + 1 + text.split(/\s+/)[0].length <= WRAP_WIDTH) break;
    out += ` ${text}`;
  }
  return out;
}

module.exports = { joinWrappedReason };
