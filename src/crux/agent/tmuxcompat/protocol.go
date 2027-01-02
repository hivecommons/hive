// Package tmuxcompat is a tmux-compatible server and client whose sessions
// run on a sessionbackend.Pane instead of tmux's own terminal emulator.
//
// The Manager, ttyd-tmux.sh and pluk's pipe all drive tmux through its
// command line, across uids. cmd/crux-tmux accepts the commands they use,
// with tmux's sockets, output, exit codes and error texts, so selecting the
// libghostty backend means running another program rather than another
// session manager. docs/crux-tmux.md lists what is supported.
//
// One server serves one socket and keeps its sessions until they end, as
// tmux does. A session has exactly one window with one pane.
package tmuxcompat

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// request is the line a client opens its connection with.
type request struct {
	Argv  []string  `json:"argv"`
	Cwd   string    `json:"cwd"`
	Stdin []byte    `json:"stdin,omitempty"`
	TTY   *terminal `json:"tty,omitempty"`
}

// terminal is the client's own terminal, sent when it could attach.
type terminal struct {
	Path string `json:"path"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	PID  int    `json:"pid"`
	Term string `json:"term"`
}

// reply is a server message. The first answers the request; if Attach is
// set, screen updates follow until one with End set.
type reply struct {
	Stdout string `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
	Code   int    `json:"code,omitempty"`
	Attach bool   `json:"attach,omitempty"`
	Out    []byte `json:"out,omitempty"`
	End    string `json:"end,omitempty"`
}

// input is a message from an attached client.
type input struct {
	In   []byte `json:"in,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

const (
	// maxMessage bounds one line of the protocol.
	maxMessage = 32 << 20
	ioTimeout  = 10 * time.Second
)

func writeJSON(conn net.Conn, v any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
	return json.NewEncoder(conn).Encode(v)
}

// socketPath finds the server socket the way tmux does: -S names it, -L
// names a file in $TMUX_TMPDIR/tmux-<uid>.
func socketPath(file, label string) (string, error) {
	if file != "" {
		return file, nil
	}
	if label == "" {
		label = "default"
	}
	if strings.ContainsRune(label, '/') {
		return "", fmt.Errorf("bad socket name %q", label)
	}
	root := os.Getenv("TMUX_TMPDIR")
	if root == "" {
		root = "/tmp"
	}
	dir := filepath.Join(root, "tmux-"+strconv.Itoa(os.Geteuid()))
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("couldn't create directory %s (%v)", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("couldn't read directory %s (%v)", dir, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0o007 != 0 {
		return "", fmt.Errorf("directory %s has unsafe permissions", dir)
	}
	return filepath.Join(dir, label), nil
}
