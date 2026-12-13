package dashboard

import (
	"fmt"
	"strings"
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
	"Walk the person through these steps one at a time and say which step you are on. " +
	"1) Spec: write the spec with the spek-new skill, asking the person questions until they agree it is final. " +
	"2) Plan: when they approve the spec, write the implementation plan with the spek-plan skill. " +
	"3) Handoff: do not implement the plan or change project code in this session unless the person explicitly asks you to. " +
	"Tell them where the spec and plan are (under .spektacular/ in this worktree) and offer to commit them on %[2]s. " +
	"This session holds no hive GitHub credential, so it cannot push, file issues or open pull requests by itself: " +
	"`spektacular publish <name> --dry-run` previews the RFC issue and its child issues without any network call. " +
	"%[3]s" +
	"Start by explaining these steps in a few lines and asking what they want to spec, unless source material is sent to you next, in which case start the spec from it."

// The publish sentence (%[3]s of sessionGuidanceTmpl), per dashboard.sessions.publish.
const (
	sessionGuidancePublishOn  = "To file the RFC: once the spec is ready, write `.hive/outbound/publish-<name>.json` in this worktree with exactly `{\"rfc\":{\"title\":\"...\",\"body\":\"...\"},\"children\":[{\"title\":\"...\",\"body\":\"...\",\"blocked_by\":[0]}],\"labels\":[\"...\"]}` (`blocked_by` is optional per child: an array of at most 20 0-based indexes into `children` — no self-references or cycles — translated from spektacular's task dependencies so the hive links native GitHub blocked-by dependencies; `labels` is optional: spektacular's configured `publish.github.labels` (not its `parent_label`), at most 10 of at most 50 characters, put on the RFC and every child when the repository has them; at most 20 children, titles one line of at most 200 runes, bodies at most 48 KiB, the file at most 1 MiB, and no other fields), and tell the person the `<name>`; then tell them to use the hive's session publish action (Publish spec… in the session menu), where the hive files the RFC issue and its child issues in this session's repository with its own credential, names them on each issue and pushes this session's branch; they do not need to log in to GitHub here, and the session pushes nothing itself. "
	sessionGuidancePublishOff = "Filing them (`spektacular publish <name>`) or pushing the branch needs the person's own login in this terminal (for example `gh auth login`); otherwise they can copy the spec out and file it by hand. "
)

// sessionGuidance is the guidance Send for a session in repo's workspace, or
// "" when the session has no workspace (no spek skills to point at).
// publishEnabled is Config.SessionsPublishEnabled().
func sessionGuidance(repo, id string, publishEnabled bool) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	publish := sessionGuidancePublishOff
	if publishEnabled {
		publish = sessionGuidancePublishOn
	}
	return fmt.Sprintf(sessionGuidanceTmpl, repo, sessionBranch(id), publish)
}

// sessionBranch is the branch a session's worktree starts on; it matches
// userSessionWorktreeBranchPrefix in crux/agent/usersession_workspace.go.
func sessionBranch(id string) string {
	return "hive-session/" + id
}

// queueSessionGuidance queues the guidance Send for a just-created session.
// The queue worker is started once the session runs (startSessionInBackground).
func (s *Server) queueSessionGuidance(id, user, repo string) {
	text := sessionGuidance(repo, id, s.sessionPublishEnabled())
	if text == "" {
		return
	}
	if _, _, ok := s.enqueueSessionInput(id, sessionQueueItem{User: user, Text: text, Submit: true, IdleOnly: true}); !ok && s.logger != nil {
		s.logger.Warn("sessions: queueing the session guidance failed", "id", id)
	}
}
