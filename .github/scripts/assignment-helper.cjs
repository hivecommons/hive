'use strict';
// Reply to an issue comment that asks for assignment (hivecommons/hive#25734).
// On hivecommons/hive an assignment does not reserve an issue: the hive only
// counts one made by someone with write access, and pull requests come through
// the contributor relay. A non-maintainer's `/assign` (Prow still assigns them)
// or plain-words request gets one reply per person per issue saying so.

const MARKER_PREFIX = '<!-- hive:assign-ignored login=';
const MAINTAINER_ASSOCIATIONS = new Set(['OWNER', 'MEMBER', 'COLLABORATOR']);
// A Prow-style command line: `/assign` alone or with logins. Not `/assignee`,
// not `/unassign`.
const ASSIGN_COMMAND = /^[ \t]*\/assign(?:[ \t]+[^\r\n]*)?[ \t]*$/im;
// The plain-words requests the old reusable helper recognised.
// Word boundaries keep `reassign`, `someone` and the like from matching.
const ASSIGNMENT_REQUESTS = [
  /\bcan\s+you\s+assign\b/,
  /\bcould\s+you\s+assign\b/,
  /\bplease\s+assign\b/,
  /\bassign\s+me\b/,
  /\bcan\s+i\s+be\s+assigned\b/,
  /\bcould\s+i\s+be\s+assigned\b/,
  /\bi\s+would\s+like\s+to\s+be\s+assigned\b/,
  /\bassign\s+this\s+to\s+me\b/,
  /\bcan\s+i\s+take\s+this\b/,
  /\bcan\s+i\s+work\s+on\s+this\b/,
  /\bcould\s+i\s+work\s+on\s+this\b/,
  /\bi\s+want\s+to\s+work\s+on\s+this\b/,
  /\bassign\s+.*\s+to\s+me\b/,
  /\bcan\s+.*\s+assign\b.*\bme\b/,
  /\bcould\b.*\bassign\b.*\bme\b/,
];
const RELAY_DOCS_URL = 'https://github.com/hivecommons/hive/blob/v6/src/docs/contributor-relay.md#basic-setup';

function marker(login) {
  return `${MARKER_PREFIX}${String(login).toLowerCase()} -->`;
}

// replyFor returns the comment body to post, or null when no reply is due.
// body: the new comment's text; association: its author_association;
// login: its author; priorBodies: bodies of earlier bot comments on the issue.
function replyFor({ body, association, login, priorBodies }) {
  if (!login) return null;
  if (MAINTAINER_ASSOCIATIONS.has(String(association || '').toUpperCase())) return null;
  const text = String(body || '');
  const command = ASSIGN_COMMAND.test(text);
  const lower = text.toLowerCase();
  const request = !command && ASSIGNMENT_REQUESTS.some((re) => re.test(lower));
  if (!command && !request) return null;
  const mark = marker(login);
  if ((priorBodies || []).some((b) => String(b || '').includes(mark))) return null;
  const opening = command
    ? `Hi @${login}. \`/assign\` does not reserve issues in this repository, so the hive ignores it. You may still show as the assignee, but the issue stays in the queue and can be handed to another contributor.`
    : `Hi @${login}. Issues in this repository are not reserved by assignment, so asking to be assigned (or using \`/assign\`) does not let you take this one.`;
  return [
    mark,
    opening,
    '',
    "Pull requests here are created by a shared pool of contributors, who are handed accepted issues to work on through the project's contributor relay. A pull request that does not come through the relay is closed.",
    '',
    `Want to work on issues like this one? Join the pool: see [contributor relay setup](${RELAY_DOCS_URL}).`,
  ].join('\n');
}

module.exports = { replyFor, marker, RELAY_DOCS_URL };
