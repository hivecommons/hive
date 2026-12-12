package crux

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SanitizeUserSessionInput validates text for typing into a user session: it
// must be valid UTF-8 and contain no control characters other than tab and
// newline (CRLF is folded to LF), because an ESC could close tmux's bracketed
// paste early and turn data into keystrokes. It returns the text to paste.
// The dashboard validates with it when a Send is queued; the runtime again
// when it is delivered.
func SanitizeUserSessionInput(text string) (string, error) {
	if !utf8.ValidString(text) {
		return "", errors.New("input is not valid UTF-8")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var b strings.Builder
	for _, r := range text {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if unicode.IsControl(r) {
			return "", errors.New("input contains a control character")
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// UserSessionVendor is one CLI a user session may run, as offered to the
// dashboard's new-session picker.
type UserSessionVendor struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Available is true when the vendor's binary is on PATH.
	Available bool `json:"available"`
}

// UserSessionSpec is what the runtime needs to start (or resume) one user
// session. ID is the dashboard-issued session id (lower-case hex).
type UserSessionSpec struct {
	ID     string
	Vendor string
	// UIDSlot is the session's allocated slot (1-based) in the reserved
	// per-session uid range. The runtime runs the session's tmux server and
	// CLI as the uid derived from it, never as the hive's own uid. The
	// dashboard allocates it, persists it in the session record and passes the
	// same value on every (re)start.
	UIDSlot int
	// ResumeCommand, when set, is a backend resume command captured from the
	// vendor's own transcript store (for example "claude --resume <id>"). The
	// runtime re-validates it and runs it instead of the bare CLI.
	ResumeCommand string
	// WorkspaceRepo, when set ("org/repo"), makes the session open in the
	// hive's persistent per-repo workspace: a clone of that repository, shared
	// by every session of the hive, that `spektacular init <vendor>` has been
	// run in. Empty keeps the session's own empty work directory as cwd.
	WorkspaceRepo string
	// SeedOnboarding makes the runtime pre-seed the session HOME so the CLI
	// skips its first-run onboarding and the trust question for the session's
	// own working directory (only where no state exists yet). The dashboard
	// sets it when the startup auto-answer is on.
	SeedOnboarding bool
	// SpektacularBinary is the spektacular executable to run `init` with
	// (runs.spektacular.binary); empty means the default name on PATH.
	SpektacularBinary string
}

// UserSessionProbe is one live read of a session's tmux state.
type UserSessionProbe struct {
	// Exists is false when tmux has no such session.
	Exists bool
	// Dead is true when the session exists but its CLI has exited (the pane is
	// kept so the scrollback stays readable).
	Dead bool
	// Unknown is true when the probe failed for a reason other than tmux
	// reporting the session gone (a timeout, a failed su-exec, an unresolved
	// uid). Exists is false then, but the session must not be treated as ended.
	Unknown bool
	// Attached is the number of tmux clients currently attached.
	Attached int
	// Activity is tmux's last-activity time for the session.
	Activity time.Time
}

// UserSessionStartupKind classifies what a freshly started session's CLI is
// showing, as far as the startup auto-answer is concerned.
type UserSessionStartupKind string

const (
	// UserSessionStartupLoading: nothing recognised yet (the CLI is still
	// drawing, or it shows a screen the hive does not know).
	UserSessionStartupLoading UserSessionStartupKind = "loading"
	// UserSessionStartupScreen: a known STARTUP screen (first-run notice,
	// folder trust, onboarding, update menu) the hive may answer.
	UserSessionStartupScreen UserSessionStartupKind = "screen"
	// UserSessionStartupReady: the CLI reached its input prompt, or is already
	// working on something.
	UserSessionStartupReady UserSessionStartupKind = "ready"
	// UserSessionStartupSignIn: the CLI is asking for a login. Never answered.
	UserSessionStartupSignIn UserSessionStartupKind = "signin"
	// UserSessionStartupRefused: a prompt the hive must not answer in a
	// session (a tool or command permission prompt, a question from the CLI).
	UserSessionStartupRefused UserSessionStartupKind = "refused"
	// UserSessionStartupGone: the session is not running any more.
	UserSessionStartupGone UserSessionStartupKind = "gone"
)

// UserSessionStartupStep is one read of a session's visible screen by the
// startup auto-answer.
type UserSessionStartupStep struct {
	Kind UserSessionStartupKind
	// Screen names the screen for Screen and Refused ("claude workspace
	// trust"); empty otherwise.
	Screen string
	// Typed is true when a person has typed into the session through an
	// attached terminal. Nothing is ever answered once it is.
	Typed bool
	// Answered is true when this step sent the screen's answer.
	Answered bool
}

// UserSessionResume names a vendor-native conversation a session can resume.
type UserSessionResume struct {
	SessionID string
	Command   string
}

var (
	// ErrUserSessionUploadTooLarge is returned by StoreUpload when the file
	// exceeds the byte cap; nothing is left behind.
	ErrUserSessionUploadTooLarge = errors.New("upload is too large")
	// ErrUserSessionUploadLimit is returned by StoreUpload when the session
	// already holds the maximum number of uploaded files.
	ErrUserSessionUploadLimit = errors.New("too many uploaded files")
	// ErrUserSessionInboxSymlink is returned by StoreInboxFile when .hive or
	// .hive/inbox in the session's working directory is a symlink; nothing is
	// written.
	ErrUserSessionInboxSymlink = errors.New("refusing to write through a symlinked .hive/inbox directory")
	// ErrUserSessionOutboundSymlink is returned by the session publish
	// request helper when .hive, .hive/outbound or the request file is a
	// symlink (or the target name is a directory); nothing is written or read.
	ErrUserSessionOutboundSymlink = errors.New("refusing to use a symlinked .hive/outbound path")
	// ErrUserSessionPublishDisabled is returned by the session publish
	// request helper when dashboard.sessions.publish is off. The message
	// names the manual path.
	ErrUserSessionPublishDisabled = errors.New("publishing from this session is disabled on this hive (dashboard.sessions.publish is off); publish by hand instead: run `spektacular publish NAME` with your own `gh auth login`, or copy the text out of the session")
	// ErrUserSessionHoldsLogin is wrapped by Remove when the session's HOME
	// holds a Claude, Codex or OpenCode login strictly newer than the shared
	// one and adopting it into the shared login failed. Nothing of the session
	// is removed: deleting it would delete the hive's only valid sign-in.
	ErrUserSessionHoldsLogin = errors.New("this session holds the hive's current sign-in")
)
