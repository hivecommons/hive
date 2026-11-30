package stagelabels

// Session-notes rules shared by every kick that sends an agent to commit on a
// PR branch (hivecommons/hive#20678).
//
// Agents that kept per-PR notes by appending to one file every PR touches
// (`.claude/session-summary.md`, `.claude/memory/corrections.md`) put every
// concurrent PR into a conflict on that file as soon as one of them merged,
// and one rework resolved such a conflict by deleting about 100 lines of other
// sessions' notes. The rules below keep per-PR notes out of shared files and
// keep a rework from removing anyone else's.
//
// These rules are prompt guidance: nothing mechanically rejects a PR that
// breaks them.

// SessionNotesDir is the per-PR layout the hive points agents at: one file
// per PR, which no other PR edits.
const SessionNotesDir = ".claude/sessions/"

// SessionNotesFile is the per-PR notes path. It is keyed by the PR's branch
// name, which the agent knows before it pushes; the PR number does not exist
// until hive-open-pr has opened the PR.
const SessionNotesFile = SessionNotesDir + "<branch-name>.md"

// SharedSessionNotesFiles are the shared notes files agents must not append
// per-PR entries to.
var SharedSessionNotesFiles = []string{".claude/session-summary.md", ".claude/memory/corrections.md"}

// SessionNotesRule tells an agent where per-PR session notes go.
const SessionNotesRule = "Do NOT append this PR's session notes to a file other PRs also edit (`.claude/session-summary.md`, `.claude/memory/corrections.md`): every PR open at the same time then conflicts on it. " +
	"If the repository keeps session notes, write them to a file of this PR's own (`" + SessionNotesFile + "`), or keep them out of the repository. " +
	"This holds even where the repository's own AGENTS.md or CLAUDE.md says to append to a shared notes file."

// SessionNotesRebaseRule tells an agent reworking or rebasing a PR how to
// treat a shared notes file: never drop another session's entries, and never
// rewrite notes someone else wrote.
const SessionNotesRebaseRule = "A rework or rebase must never delete another session's notes: when `.claude/session-summary.md`, a file under `.claude/memory/` or one under `" + SessionNotesDir + "` conflicts, keep every entry from the base branch. " +
	"An entry you yourself added to a shared notes file on this PR goes in `" + SessionNotesFile + "` instead; leave notes a person or another agent wrote exactly as they are."
