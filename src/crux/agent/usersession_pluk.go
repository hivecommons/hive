package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"

	"github.com/hivecommons/hive/crux/sharedfile"
)

// Pluk capture for user sessions: the same pipe-pane publisher agent
// sessions get (manager_tmux.go, pluk_dirs.go), attached to a session's own
// tmux server so a hive-side consumer can follow what the session's CLI is
// doing without attaching to its socket. The meeting persona's shared design
// jam reads it to relay the session's turns back into a meeting.
//
// Two differences from the agent path come from per-session isolation
// (usersession_priv.go). The pipe-pane command is spawned by the session's
// tmux SERVER, which runs as the session uid with the sessions-only group —
// so it can neither traverse /var/run/pluk/logs (dev:node 0770) nor append to
// a dev:node log the way an agent's publisher can. The hive therefore creates
// the log itself, hands it to the session uid (owner, write) and its own
// reader group (group, read) through the root helper, and only then pipes the
// pane into `pluk watch ... >> log`. The session uid can append to its own
// log, the hive (in the reader group) can tail it, and no other session can.

// userSessionPlukLogScript (run as root) hands the log file to the session
// uid and the reader group: $1 file, $2 session uid, $3 reader gid. The mode
// gives the session uid (owner) the append and the hive's reader group the
// read. A symlink or anything but a regular file at the path fails closed,
// never chowned.
const userSessionPlukLogScript = `set -e
f=$1; u=$2; g=$3
[ -f "$f" ] && [ ! -L "$f" ]
chown -- "$u:$g" "$f"
chmod 0640 -- "$f"`

// UserSessionPlukLogPath is the pluk JSONL log of a user session id: the
// file AttachPluk appends to, <pluk run dir>/logs/hive-sess-<id>.jsonl. The
// file exists once pluk has attached to a running session; until then the
// path names a file nobody has written yet.
func UserSessionPlukLogPath(id string) string {
	return plukSessionLogPath(plukRunDir, UserSessionTmuxName(id))
}

// AttachPluk pipes the session's pane through `pluk watch` into the
// session's JSONL log and returns the log's path. The session must be
// running (its tmux server answers); vendor is the CLI pluk classifies for
// ("claude", "copilot", ...). pluk missing from PATH is an error, not a
// skip: the caller asked for capture, so a silent empty log would hide the
// loss.
func (r *UserSessionRuntime) AttachPluk(id, vendor string) (string, error) {
	if err := checkUserSessionID(id); err != nil {
		return "", err
	}
	uid, err := r.sessionUID(id)
	if err != nil {
		return "", err
	}
	plukPath, err := r.lookPath("pluk")
	if err != nil {
		return "", fmt.Errorf("pluk is not installed on this hive: %w", err)
	}
	if err := ensurePlukRunDirs(plukRunDir); err != nil {
		return "", err
	}
	logFile := UserSessionPlukLogPath(id)
	if err := r.handSessionPlukLog(uid, logFile); err != nil {
		return "", err
	}
	session := UserSessionTmuxName(id)
	cmd := plukPipePaneCmd(plukPath, session, vendor, logFile)
	if out, err := r.tmuxAs(uid, id, "", "pipe-pane", "-t", session, "-o", cmd); err != nil {
		return "", outputErr("attaching pluk to user session", err, out)
	}
	r.logger.Info("pluk publisher attached to user session", "id", id, "cli", vendor, "log", logFile)
	return logFile, nil
}

// handSessionPlukLog creates the session's pluk log and hands it to the
// session uid and the hive's reader group, so the pipe-pane shell — running
// as the session uid — can append while the hive reads. Like an agent's log
// (ensurePlukLogFile), a symlink or a log left by another uid at the path is
// replaced rather than followed or widened: the shared logs dir is writable
// by every agent uid, so anything found there may be planted. The chown runs
// through the descriptor-checked regular file only, never by path.
func (r *UserSessionRuntime) handSessionPlukLog(uid int, logFile string) error {
	gid, err := userSessionReaderGID()
	if err != nil {
		return err
	}
	f, err := openPlukLogNoFollow(logFile)
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, sharedfile.ErrNotRegular) {
		// Replace, exactly as an agent's log is: leaving it would strand the
		// session's publisher, and following it would chown a planted link's
		// target.
		if rmErr := os.Remove(logFile); rmErr == nil {
			f, err = openPlukLogNoFollow(logFile)
		}
	}
	if err != nil {
		return fmt.Errorf("creating %s: %w", logFile, err)
	}
	_ = f.Close()
	out, err := r.privRun(userSessionRootSpec, nil, "sh", "-c", userSessionPlukLogScript, "sh", logFile, strconv.Itoa(uid), strconv.Itoa(gid))
	if err != nil {
		return outputErr("handing the session pluk log to the session uid", err, out)
	}
	return nil
}
