'use strict';

// A CLI in the agent pane wraps a long HIVE_VERDICT line itself, so the rest
// of the reason is on the pane lines below it. Reading only the first line
// loses the end of the reason, and with it a "#123" that names the blocker.

const MAX_REASON_LINES = 8;
const MIN_WRAP_WIDTH = 80;
const CHROME_RE = /[\u2500-\u257F\u258E|]/;
// A line that starts a new message, prompt, box, footer or verdict.
const STOP_RE = /^(?:$|\/\s|[•●⏺ⓘ>❯›$✻✽✶✢✳⎿|\u2500-\u257F\u258E]|--\s|tokens used\b|[*_]*HIVE_VERDICT:)/i;

function lineLength(line) {
  return typeof line === 'string' ? line.trimEnd().length : 0;
}

// joinWrappedReason returns `reason` (read from lines[at]) with the wrapped
// lines below it. A line is joined only when its first word did not fit on the
// line above, which is what makes a terminal program wrap.
function joinWrappedReason(lines, at, reason) {
  if (/[*_]{1,3}$/.test(reason)) return reason; // closing Markdown emphasis: complete
  const width = lines.reduce(
    (w, l) => (CHROME_RE.test(l) ? w : Math.max(w, lineLength(l))), MIN_WRAP_WIDTH);
  let out = reason;
  for (let i = at + 1; i < lines.length && i < at + MAX_REASON_LINES; i++) {
    const text = typeof lines[i] === 'string' ? lines[i].trim() : '';
    if (STOP_RE.test(text)) break;
    if (lineLength(lines[i - 1]) + 1 + text.split(/\s+/)[0].length <= width) break;
    out += ` ${text}`;
  }
  return out;
}

module.exports = { joinWrappedReason };
