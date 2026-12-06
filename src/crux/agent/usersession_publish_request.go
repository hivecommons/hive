package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux"
)

// Session publish request (part of #21733, session-side half). A credential-
// free helper (for example `hive publish NAME`) hands the output of
// `spektacular publish NAME --dry-run` to the hive by writing it as
// <cwd>/.hive/outbound/publish-NAME.json, where cwd is the session's worktree
// (or its own work dir). It mirrors usersession_inbox.go: the file is written
// and read AS THE SESSION'S UID through the su-exec helper, never as the
// hive's uid in a directory the session controls, and a symlink at .hive,
// .hive/outbound or the file is refused. The file is data only: it carries
// issue titles and bodies and nothing else. Strict decoding refuses any other
// field, so a request can never choose the repository, the branch or the
// requester; the hive takes those from the session record when it acts on the
// request. No token, and nothing from sessionEnvForbidden, is involved.
const (
	userSessionOutboundDir = ".hive/outbound"
	// userSessionOutboundSymlinkExit is the scripts' exit status for a
	// symlink at .hive, .hive/outbound or the file, or a directory at the
	// target name; userSessionOutboundMissingExit for an absent request.
	userSessionOutboundSymlinkExit = 76
	userSessionOutboundMissingExit = 77

	userSessionOutboundSymlinkExitText = "76"
	userSessionOutboundMissingExitText = "77"

	userSessionPublishRequestPrefix = "publish-"
	userSessionPublishRequestSuffix = ".json"
	// userSessionPublishNameMax bounds NAME.
	userSessionPublishNameMax = 100

	// The caps mirror the publish route (pkg/dashboard/api_sessions_publish.go);
	// the hive enforces its own copies again when it files anything.
	userSessionPublishMaxChildren   = 20
	userSessionPublishMaxTitleRunes = 200
	userSessionPublishMaxBodyBytes  = 48 << 10
	userSessionPublishMaxFileBytes  = 1 << 20
)

// UserSessionPublishIssue is one issue of a publish request.
type UserSessionPublishIssue struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// UserSessionPublishRequest is the whole content of an outbound publish
// request file. It deliberately has no repo, branch or requester field.
type UserSessionPublishRequest struct {
	RFC      UserSessionPublishIssue   `json:"rfc"`
	Children []UserSessionPublishIssue `json:"children"`
}

// userSessionOutboundWriteScript (run as the session uid): $1 the session
// cwd, $2 the file name; the content arrives on stdin. Same shape as
// userSessionInboxScript: group-writable directories (umask 007), an
// exclusive create under umask 027 renamed over any earlier request, and a
// refusal at a symlink or a directory at the name. Nothing is chmod-ed by path.
const userSessionOutboundWriteScript = `set -e
ws=$1; name=$2
d="$ws/` + userSessionOutboundDir + `"
umask 007
for p in "$ws/.hive" "$d"; do
  if [ -L "$p" ]; then exit ` + userSessionOutboundSymlinkExitText + `; fi
done
mkdir -p -- "$d"
for p in "$ws/.hive" "$d"; do
  if [ -L "$p" ]; then exit ` + userSessionOutboundSymlinkExitText + `; fi
done
set -C
if [ ! -e "$d/.gitignore" ] && [ ! -L "$d/.gitignore" ]; then printf '*\n' > "$d/.gitignore" 2>/dev/null || true; fi
umask 027
t="$d/.$name.$$.tmp"
cat > "$t"
if [ -d "$d/$name" ] || [ -L "$d/$name" ]; then rm -f -- "$t"; exit ` + userSessionOutboundSymlinkExitText + `; fi
mv -f -- "$t" "$d/$name"`

// userSessionOutboundReadScript (run as the session uid): $1 the session cwd,
// $2 the file name. It prints the file, refusing a symlink anywhere on the
// path and a non-regular file.
const userSessionOutboundReadScript = `set -e
ws=$1; name=$2
d="$ws/` + userSessionOutboundDir + `"
for p in "$ws/.hive" "$d" "$d/$name"; do
  if [ -L "$p" ]; then exit ` + userSessionOutboundSymlinkExitText + `; fi
done
if [ ! -e "$d/$name" ]; then exit ` + userSessionOutboundMissingExitText + `; fi
if [ ! -f "$d/$name" ]; then exit ` + userSessionOutboundSymlinkExitText + `; fi
cat -- "$d/$name"`

// userSessionPublishRequestFile is the file name for a publish NAME.
func userSessionPublishRequestFile(name string) (string, error) {
	if len(name) > userSessionPublishNameMax || !userSessionUploadNamePattern.MatchString(name) {
		return "", fmt.Errorf("invalid publish name")
	}
	return userSessionPublishRequestPrefix + name + userSessionPublishRequestSuffix, nil
}

// ParseUserSessionPublishRequest decodes and validates an outbound request.
// Unknown fields (repo, branch, requester, ...) and trailing data are errors.
func ParseUserSessionPublishRequest(data []byte) (*UserSessionPublishRequest, error) {
	if len(data) > userSessionPublishMaxFileBytes {
		return nil, fmt.Errorf("publish request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var req UserSessionPublishRequest
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("invalid publish request: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("invalid publish request: trailing data")
	}
	if len(req.Children) > userSessionPublishMaxChildren {
		return nil, fmt.Errorf("publish request has too many child issues (max %d)", userSessionPublishMaxChildren)
	}
	for i, is := range append([]UserSessionPublishIssue{req.RFC}, req.Children...) {
		if strings.TrimSpace(is.Title) == "" {
			return nil, fmt.Errorf("publish request issue %d has no title", i)
		}
		if utf8.RuneCountInString(is.Title) > userSessionPublishMaxTitleRunes || len(is.Body) > userSessionPublishMaxBodyBytes {
			return nil, fmt.Errorf("publish request issue %d is too large", i)
		}
	}
	return &req, nil
}

// StorePublishRequest validates data and writes it as
// <cwd>/.hive/outbound/publish-<name>.json as the session uid, returning the
// absolute path. publishEnabled is Config.SessionsPublishEnabled(); when off
// nothing is written and crux.ErrUserSessionPublishDisabled (which names the
// manual path) is returned. workspace is the session's worktree ("" for a
// session without one).
func (r *UserSessionRuntime) StorePublishRequest(id, workspace, name string, data []byte, publishEnabled bool) (string, error) {
	if !publishEnabled {
		return "", crux.ErrUserSessionPublishDisabled
	}
	if err := checkUserSessionID(id); err != nil {
		return "", err
	}
	file, err := userSessionPublishRequestFile(name)
	if err != nil {
		return "", err
	}
	req, err := ParseUserSessionPublishRequest(data)
	if err != nil {
		return "", err
	}
	// Write the canonical re-encoding, not the caller's bytes.
	canon, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	cwd, err := userSessionInboxCwd(id, workspace)
	if err != nil {
		return "", err
	}
	uid, err := r.sessionUID(id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), userSessionUploadTimeout)
	defer cancel()
	out, err := r.priv(ctx, userSessionSpec(uid), bytes.NewReader(canon), "sh", "-c", userSessionOutboundWriteScript, "sh", cwd, file)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == userSessionOutboundSymlinkExit {
			return "", crux.ErrUserSessionOutboundSymlink
		}
		return "", outputErr("storing publish request", err, out)
	}
	return filepath.Join(cwd, userSessionOutboundDir, file), nil
}

// ReadPublishRequest reads and validates the session's outbound request for
// name, as the session uid. The result is data only: the repository, branch
// and requester are never part of it.
func (r *UserSessionRuntime) ReadPublishRequest(id, workspace, name string) (*UserSessionPublishRequest, error) {
	if err := checkUserSessionID(id); err != nil {
		return nil, err
	}
	file, err := userSessionPublishRequestFile(name)
	if err != nil {
		return nil, err
	}
	cwd, err := userSessionInboxCwd(id, workspace)
	if err != nil {
		return nil, err
	}
	uid, err := r.sessionUID(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), userSessionUploadTimeout)
	defer cancel()
	out, err := r.priv(ctx, userSessionSpec(uid), nil, "sh", "-c", userSessionOutboundReadScript, "sh", cwd, file)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			switch ee.ExitCode() {
			case userSessionOutboundSymlinkExit:
				return nil, crux.ErrUserSessionOutboundSymlink
			case userSessionOutboundMissingExit:
				return nil, fmt.Errorf("no publish request %q in this session", name)
			}
		}
		return nil, outputErr("reading publish request", err, out)
	}
	return ParseUserSessionPublishRequest(out)
}
