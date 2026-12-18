package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux"
)

// Spek session guidance (#21513). A new Inception (spek) session used to open
// on a bare CLI prompt: nothing told the agent (or the person) that the
// session is for spec and plan work, what happens to a finished spec, or that
// the session cannot publish on its own, and agents went on to implement. A
// session created in the hive's spek workspace therefore gets one fixed Send
// queued ahead of anything else: it is delivered through the ordinary queued
// Send path once the CLI is at its prompt, listed in the session's queue and
// cancellable there like any other Send, and audited as session_input for the
// creator. Unlike a person's Send it never fails open: with no ready prompt
// (idle, or sessionStartupReadyNow) by the deadline it is dropped.
//
// The text describes only what the session can actually do. A session holds
// no hive credential (crux/agent/usersession_workspace.go). With
// dashboard.sessions.publish off, publishing an RFC, pushing or opening a pull
// request needs the person's own login in the terminal, and the guidance says
// so. With it on, the guidance tells the agent to write the handed-over
// request (.hive/outbound/publish-<name>.json, #23442) and names the hive's
// publish action (the hive files the RFC and its child issues with its own
// credential, #21727) instead of `gh auth login`; the session still pushes
// nothing itself. Only the workspace
// repository ("org/repo", validated by config) and the session id (lower-case
// hex) are interpolated: no person-supplied text.

// sessionGuidanceTmpl is the guidance Send. %[1]s is the workspace repo and
// %[2]s the session's branch, %[3]s the publish sentence for the hive's
// dashboard.sessions.publish setting.
const sessionGuidanceTmpl = "Hive session guide (sent by the hive when this session was created): " +
	"this is an Inception (spek) session in a git worktree of %[1]s on branch %[2]s, with the spek skills installed. " +
	"%[4]s" +
	"Walk the person through these steps one at a time and say which step you are on. " +
	"1) Spec: write the spec with the spek-new skill, asking the person questions until they agree it is final. " +
	"2) Plan: when they approve the spec, write the implementation plan with the spek-plan skill. " +
	"3) Handoff: do not implement the plan or change project code in this session unless the person explicitly asks you to. " +
	"Tell them where the spec and plan are (under .spektacular/ in this worktree) and offer to commit them on %[2]s. " +
	"This session holds no hive GitHub credential, so it cannot push, file issues or open pull requests by itself: " +
	"`spektacular publish <name> --dry-run` previews the issue and its child issues without any network call. " +
	"%[3]s" +
	"Start by explaining these steps in a few lines and asking what they want to spec, unless source material is sent to you next, in which case start the spec from it."

// The output sentence (%[4]s of sessionGuidanceTmpl), per the session's chosen
// kind (hivecommons/hive#23574).
const (
	sessionGuidanceOutputRFC     = "This session's output is an RFC: set `kind` to `rfc` (or omit it) and title the issue `RFC: <summary>`; a maintainer decides before the hive files and works the plan. "
	sessionGuidanceOutputFeature = "This session's output is a feature issue: set `kind` to `feature` and give the issue plain work title with no `RFC:` prefix; publishing releases it to the hive at once, and a multi-task plan is filed as ordered children. "
)

// sessionPublishHandoverExample is the hand-off file the guidance shows. The
// Publish spec… dialog shows the same JSON (SESSIONS_PUBLISH_HANDOVER_SCHEMA in
// static-src/js/sessions.js). It must stay a request validateSessionPublish
// accepts as written: one kind, a GitHub umbrella spek:publish marker in
// rfc.body, and depends_on naming a task of the plan (hivecommons/hive#23702).
const sessionPublishHandoverExample = `{"kind":"rfc","rfc":{"title":"RFC: Widget export","body":"The spec.\n\n<!-- spek:publish name=widget-export artifact_id=hive/spec/widget-export target=github -->"},"plan":[{"id":"t1","title":"Add the export API","body":"Return the report as CSV.","acceptance":["the API returns CSV"]},{"id":"t2","title":"Add the export button","body":"Download the CSV from the report page.","depends_on":["t1"],"acceptance":["the button downloads the CSV"]}],"labels":["v6"]}`

// The publish sentence (%[3]s of sessionGuidanceTmpl), per dashboard.sessions.publish.
const (
	sessionGuidancePublishOn  = "To file it: once the spec and plan are ready, write `.hive/outbound/publish-<name>.json` in this worktree. It must be valid JSON, for example `" + sessionPublishHandoverExample + "`. `kind` is one string: `rfc` (the default) files an RFC for discussion, and the hive files its plan's tasks only after a maintainer approves it; `feature` releases the work at once and files a multi-task plan as ordered children. Use `plan` if the work must wait for RFC approval. Publishing an RFC files `children` immediately, without waiting for approval. Each child accepts only `title`, `body` and optional `blocked_by`; `blocked_by` uses 0-based positions in `children`, not IDs. Keep the spec's `spek:publish` umbrella marker (`target=github`, no `task=`) in `rfc.body`, since the hive releases a plan by it, and make every `depends_on` name the `id` of another task in the same plan (`plan`, `labels` and `children` are optional; `plan` and `children` are mutually exclusive; `labels` is spektacular's configured `publish.github.labels` (not its `parent_label`), at most 10 of at most 50 characters, put on the parent and every child when the repository has them; at most 20 tasks, titles one line of at most 200 runes, bodies at most 48 KiB, `rfc.body` plus the plan as embedded (every task's body and acceptance) together at most 60 KiB, the file at most 1 MiB, and no other fields), and tell the person the `<name>`; then tell them to use the hive's session publish action (Publish spec… in the session menu), where the hive files the issue and any immediate children in this session's repository with its own credential, names them on each issue and pushes this session's branch; they do not need to log in to GitHub here, and the session pushes nothing itself. "
	sessionGuidancePublishOff = "Filing them (`spektacular publish <name>`) or pushing the branch needs the person's own login in this terminal (for example `gh auth login`); otherwise they can copy the spec out and file it by hand. "
)

// sessionGuidance is the guidance Send for a session in repo's workspace, or
// "" when the session has no workspace (no spek skills to point at).
// publishEnabled is Config.SessionsPublishEnabled(); output is the session's
// chosen kind (rfc or feature, "" meaning rfc).
func sessionGuidance(repo, id string, publishEnabled bool, output string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	publish := sessionGuidancePublishOff
	if publishEnabled {
		publish = sessionGuidancePublishOn
	}
	kind, err := crux.NormaliseUserSessionPublishKind(output)
	if err != nil {
		kind = crux.UserSessionPublishKindRFC
	}
	outputLine := sessionGuidanceOutputRFC
	if kind == crux.UserSessionPublishKindFeature {
		outputLine = sessionGuidanceOutputFeature
	}
	return fmt.Sprintf(sessionGuidanceTmpl, repo, sessionBranch(id), publish, outputLine)
}

// sessionBranch is the branch a session's worktree starts on; it matches
// userSessionWorktreeBranchPrefix in crux/agent/usersession_workspace.go.
func sessionBranch(id string) string {
	return "hive-session/" + id
}

// queueSessionGuidance queues the guidance Send for a just-created session.
// The queue worker is started once the session runs (startSessionInBackground).
func (s *Server) queueSessionGuidance(id, user, repo, output string) {
	text := sessionGuidance(repo, id, s.sessionPublishEnabled(), output)
	if text == "" {
		return
	}
	if _, _, ok := s.enqueueSessionInput(id, sessionQueueItem{User: user, Text: text, Submit: true, IdleOnly: true}); !ok && s.logger != nil {
		s.logger.Warn("sessions: queueing the session guidance failed", "id", id)
	}
}
