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

// SessionNotesDir is the per-PR layout the hive points agents at: one file
// per PR, `.claude/sessions/<pr>.md`, which no other PR edits.
const SessionNotesDir = ".claude/sessions/"

// SharedSessionNotesFiles are the shared notes files agents must not append
// per-PR entries to.
var SharedSessionNotesFiles = []string{".claude/session-summary.md", ".claude/memory/corrections.md"}

// SessionNotesRule tells an agent where per-PR session notes go.
const SessionNotesRule = "Do NOT append this PR's session notes to a file other PRs also edit (`.claude/session-summary.md`, `.claude/memory/corrections.md`): every PR open at the same time then conflicts on it. " +
	"If the repository keeps session notes, write them to a file of this PR's own (`" + SessionNotesDir + "<pr-number>.md`), or keep them out of the repository."

// SessionNotesRebaseRule tells an agent reworking or rebasing a PR how to
// treat a shared notes file: never drop another session's entries.
const SessionNotesRebaseRule = "A rework or rebase must never delete another session's notes: when `.claude/session-summary.md`, `.claude/memory/` or `" + SessionNotesDir + "` conflicts, keep every entry from the base branch and drop only this PR's own entry if it does not belong there. " +
	"If this PR appended its notes to a shared notes file, move them to `" + SessionNotesDir + "<pr-number>.md` instead of resolving the conflict line by line."
