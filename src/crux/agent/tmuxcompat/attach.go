package tmuxcompat

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
)

// client is an attached terminal.
type client struct {
	name       string // its tty
	pid        int
	term       string
	cols, rows int
	readOnly   bool
	created    time.Time
	activity   time.Time
	sess       *session
	view       view
	end        string        // why it was detached; set before gone closes
	gone       chan struct{} // closed when detached
	wake       chan struct{}
	clipboard  []string // pending copies for its terminal

	held     []byte // incomplete mouse event from the last read
	prefix   bool   // C-b was typed
	ownMouse bool   // mouse events are for us, not the command
	mouseOn  bool   // the terminal reports mouse events
}

// view is a scrolled-back look at a session (tmux's copy mode). Unlike in
// tmux each client has its own.
type view struct {
	active   bool
	autoExit bool // leave on reaching the bottom
	bare     bool // do not show the position on the screen itself
	back     int  // rows above the live screen
	history  int  // history size back is relative to
	sel      *sessionbackend.Span
	selFrom  [2]int
}

func (v *view) enter(autoExit bool, history int) {
	if !v.active {
		*v = view{active: true, autoExit: autoExit, history: history}
	}
}

func (v *view) scroll(rows int) {
	v.back = max(0, min(v.back+rows, v.history))
	if v.back == 0 && rows < 0 && v.autoExit {
		*v = view{}
	}
}

// follow keeps the same rows in view while output is added below them.
func (v *view) follow(history int) {
	if v.active {
		if history > v.history {
			v.back += history - v.history
		}
		v.back = min(v.back, history)
	}
	v.history = history
}

const (
	wheelRows     = 5
	frameInterval = 30 * time.Millisecond
)

func (cl *client) poke() {
	select {
	case cl.wake <- struct{}{}:
	default:
	}
}

func (sess *session) wakeClients() {
	for _, cl := range sess.clients {
		cl.poke()
	}
}

// attachClient adds a client to sess. mu is held.
func (s *Server) attachClient(sess *session, tty *terminal, readOnly bool) *client {
	now := s.now()
	cl := &client{
		name: tty.Path, pid: tty.PID, term: tty.Term, cols: max(1, tty.Cols), rows: max(1, tty.Rows),
		readOnly: readOnly, created: now, activity: now, sess: sess, view: sess.view,
		gone: make(chan struct{}), wake: make(chan struct{}, 1),
	}
	if cl.name == "" {
		cl.name = "client-" + strconv.Itoa(tty.PID)
	}
	sess.clients = append(sess.clients, cl)
	sess.activity = now
	if !readOnly {
		sess.latest = cl
	}
	s.fit(sess)
	return cl
}

// remove detaches cl; message is what its terminal shows. mu is held.
func (s *Server) remove(cl *client, message string) {
	i := slices.Index(cl.sess.clients, cl)
	if i < 0 {
		return
	}
	cl.sess.clients = slices.Delete(cl.sess.clients, i, i+1)
	cl.end = message
	close(cl.gone)
	if cl.sess.latest == cl {
		cl.sess.latest = nil
		for _, other := range cl.sess.clients {
			if !other.readOnly && (cl.sess.latest == nil || other.activity.After(cl.sess.latest.activity)) {
				cl.sess.latest = other
			}
		}
		s.fit(cl.sess)
	}
}

func (s *Server) detach(cl *client, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(cl, message)
}

// fit sizes the pane for the client used last. Read-only clients never
// resize it, and it keeps its size when the last client leaves. mu is held.
func (s *Server) fit(sess *session) {
	cl := sess.latest
	if cl == nil || s.sessions[sess.name] != sess {
		return
	}
	cols, rows := cl.cols, cl.rows-s.statusRows(cl)
	if st, err := sess.pane.State(); err == nil && (st.Cols != cols || st.Rows != rows) {
		_ = sess.pane.Resize(cols, rows)
	}
}

func (s *Server) statusRows(cl *client) int {
	if cl.rows > 1 && s.enabled(cl.sess, "status") {
		return 1
	}
	return 0
}

// copied hands text the command copied with OSC 52 to the session's
// terminals, if set-clipboard allows commands to do that.
func (s *Server) copied(sess *session, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled(sess, "set-clipboard") {
		return
	}
	s.storeBuffer("", text)
	for _, cl := range sess.clients {
		cl.clipboard = append(cl.clipboard, text)
		cl.poke()
	}
}

// runClient paints cl's terminal and takes its input until it detaches.
func (s *Server) runClient(cl *client, conn net.Conn, lines *bufio.Scanner) {
	go func() {
		for lines.Scan() {
			var in input
			if json.Unmarshal(lines.Bytes(), &in) != nil {
				break
			}
			s.clientInput(cl, in)
		}
		s.detach(cl, "")
	}()
	var painter sessionbackend.Painter
	var watched sessionbackend.Pane
	var changed <-chan struct{}
	stop := func() {}
	defer func() { stop() }()
	for {
		s.mu.Lock()
		sess := cl.sess
		pane := sess.pane
		if pane != watched {
			stop()
			watched = pane
			changed, stop = pane.Watch()
		}
		out, err := s.paint(cl, &painter)
		tick := s.statusTick(sess)
		s.mu.Unlock()
		select {
		case <-cl.gone:
			_ = writeJSON(conn, reply{Out: []byte(out)})
			_ = writeJSON(conn, reply{End: cl.end})
			return
		default:
		}
		if err == nil && out != "" {
			if err := writeJSON(conn, reply{Out: []byte(out)}); err != nil {
				s.detach(cl, "")
				return
			}
		}
		select {
		case <-cl.gone:
		case <-time.After(frameInterval):
		}
		timer := time.NewTimer(tick)
		select {
		case <-cl.gone:
		case <-changed:
		case <-cl.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// paint returns the bytes that update cl's terminal. mu is held.
func (s *Server) paint(cl *client, painter *sessionbackend.Painter) (string, error) {
	pane := cl.sess.pane
	st, err := pane.State()
	if err != nil {
		return "", err
	}
	cl.view.follow(st.History)
	rows := cl.rows - s.statusRows(cl)
	f, err := pane.Frame(sessionbackend.FrameRequest{Cols: cl.cols, Rows: rows, Back: cl.view.back, Select: cl.view.sel})
	if err != nil {
		return "", err
	}
	if v := cl.view; v.active {
		f.Cursor = false
		if marker := fmt.Sprintf("[%d/%d]", v.back, v.history); !v.bare && v.back > 0 && len(marker) < cl.cols {
			f.Lines[0] += fmt.Sprintf("\x1b[%dG\x1b[30;43m%s", cl.cols-len(marker)+1, marker)
		}
	}
	appMouse := f.Modes[1000] || f.Modes[1002] || f.Modes[1003]
	cl.ownMouse = s.enabled(cl.sess, "mouse") && (!appMouse || cl.view.active)
	if cl.ownMouse {
		f.Modes[1000], f.Modes[1002], f.Modes[1003], f.Modes[1006] = false, true, false, true
	}
	cl.mouseOn = cl.ownMouse || appMouse && f.Modes[1006]
	if rows < cl.rows {
		f.Lines = append(f.Lines, s.statusLine(cl))
	}
	out := painter.Paint(f)
	for _, text := range cl.clipboard {
		out += "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	}
	cl.clipboard = nil
	return out, nil
}

// statusLine renders the bottom row. mu is held.
func (s *Server) statusLine(cl *client) string {
	part := func(name string) string {
		format, _ := s.option(cl.sess, name)
		limit, _ := s.option(cl.sess, name+"-length")
		text := []rune(stripStyles(expandTime(format, s.vars(cl.sess, cl), s.now())))
		if n, err := strconv.Atoi(limit); err == nil && len(text) > n {
			text = text[:n]
		}
		return printable(string(text))
	}
	left, right := part("status-left"), part("status-right")
	left += "0:" + printable(cl.sess.title()) + "*"
	width := cl.cols
	r := []rune(right)
	if len(r) > width {
		r = r[:width]
	}
	l := []rune(left)
	if room := max(0, width-len(r)-1); len(l) > room {
		l = l[:room]
	}
	return "\x1b[30;42m" + string(l) + strings.Repeat(" ", width-len(l)-len(r)) + string(r)
}

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}

// clientInput handles a message from cl's terminal.
func (s *Server) clientInput(cl *client, in input) {
	s.mu.Lock()
	select {
	case <-cl.gone:
		s.mu.Unlock()
		return
	default:
	}
	if in.Cols > 0 && in.Rows > 0 {
		cl.cols, cl.rows = in.Cols, in.Rows
		s.fit(cl.sess)
		cl.poke()
	}
	var typed []byte
	if len(in.In) > 0 {
		cl.activity = s.now()
		cl.sess.activity = cl.activity
		if !cl.readOnly && cl.sess.latest != cl {
			cl.sess.latest = cl
			s.fit(cl.sess)
		}
		typed = s.keys(cl, in.In)
	}
	pane, deliver := cl.sess.pane, len(typed) > 0 && !cl.readOnly && !cl.sess.dead
	s.mu.Unlock()
	if deliver {
		_ = pane.Type(string(typed))
	}
}

const prefixKey = 0x02 // C-b

// keys takes what is meant for the server out of cl's input and returns the
// rest. mu is held.
func (s *Server) keys(cl *client, b []byte) []byte {
	b = append(cl.held, b...)
	cl.held = nil
	var typed []byte
	for len(b) > 0 {
		select {
		case <-cl.gone:
			return typed
		default:
		}
		if cl.mouseOn && b[0] == 0x1b {
			ev, n, partial := parseMouse(b)
			if partial {
				cl.held = slices.Clone(b)
				return typed
			}
			if n > 0 {
				if cl.ownMouse {
					s.mouse(cl, ev)
				} else if ev.y < cl.rows-s.statusRows(cl) {
					typed = append(typed, b[:n]...)
				}
				b = b[n:]
				continue
			}
		}
		n := keyLen(b)
		key := string(b[:n])
		b = b[n:]
		switch {
		case cl.prefix:
			cl.prefix = false
			switch key {
			case "d":
				s.remove(cl, detached(cl.sess))
			case "[":
				s.enterView(cl, false)
			case "\x1b[5~":
				s.enterView(cl, false)
				cl.view.scroll(cl.rows / 2)
			case string(rune(prefixKey)):
				typed = append(typed, prefixKey)
			}
			cl.poke()
		case key == string(rune(prefixKey)):
			cl.prefix = true
		case cl.view.active:
			cl.view.key(key, cl.rows)
			cl.poke()
		default:
			typed = append(typed, key...)
		}
	}
	return typed
}

func (s *Server) enterView(cl *client, autoExit bool) {
	if st, err := cl.sess.pane.State(); err == nil {
		cl.view.enter(autoExit, st.History)
	}
}

// keyLen is the length of the key press b starts with.
func keyLen(b []byte) int {
	if b[0] != 0x1b || len(b) == 1 {
		_, n := utf8.DecodeRune(b)
		return n
	}
	if b[1] == '[' || b[1] == 'O' {
		for i := 2; i < len(b); i++ {
			if b[i] >= 0x40 && b[i] <= 0x7e {
				return i + 1
			}
		}
		return len(b)
	}
	return 1
}

// key moves a scrolled view; keys it does not know are ignored, as in tmux.
func (v *view) key(key string, rows int) {
	switch key {
	case "q", "\x1b", "\x03", "\r":
		*v = view{}
	case "\x1b[A", "\x1bOA", "k", "\x10":
		v.scroll(1)
	case "\x1b[B", "\x1bOB", "j", "\x0e":
		v.scroll(-1)
	case "\x1b[5~", "\x15":
		v.scroll(max(1, rows-2))
	case "\x1b[6~", " ", "\x04", "\x16":
		v.scroll(-max(1, rows-2))
	case "g", "\x1b[H", "\x1bOH", "\x1b[1~":
		v.scroll(math.MaxInt32)
	case "G", "\x1b[F", "\x1bOF", "\x1b[4~":
		v.scroll(-math.MaxInt32)
	}
}

type mouseEvent struct {
	button  int
	x, y    int // from 0
	release bool
}

// parseMouse reads an SGR mouse event from the start of b. partial means
// more input is needed to tell.
func parseMouse(b []byte) (ev mouseEvent, n int, partial bool) {
	const intro = "\x1b[<"
	if len(b) < len(intro) {
		// A lone escape is far more likely to be the Escape key.
		return ev, 0, len(b) > 1 && strings.HasPrefix(intro, string(b))
	}
	if string(b[:len(intro)]) != intro {
		return ev, 0, false
	}
	end := bytes.IndexAny(b, "Mm")
	if end < 0 {
		return ev, 0, len(b) < 32
	}
	if _, err := fmt.Sscanf(string(b[len(intro):end]), "%d;%d;%d", &ev.button, &ev.x, &ev.y); err != nil {
		return ev, 0, false
	}
	ev.x, ev.y, ev.release = max(0, ev.x-1), max(0, ev.y-1), b[end] == 'm'
	return ev, end + 1, false
}

const (
	mouseWheelUp   = 64
	mouseWheelDown = 65
	mouseMotion    = 32
	mouseMods      = 4 | 8 | 16 // shift, meta, ctrl
)

// mouse scrolls and selects. Dragging copies the selected text when the
// button is released, as tmux does with its mouse option on. mu is held.
func (s *Server) mouse(cl *client, ev mouseEvent) {
	defer cl.poke()
	v := &cl.view
	switch ev.button &^ mouseMods {
	case mouseWheelUp:
		s.enterView(cl, true)
		v.bare = true // the status line has the position
		v.scroll(wheelRows)
	case mouseWheelDown:
		if v.active {
			v.scroll(-wheelRows)
		}
	case mouseMotion:
		if !v.active {
			s.enterView(cl, true) // hold the screen still while selecting
			v.selFrom = [2]int{ev.x, ev.y}
		} else if v.sel == nil && v.selFrom == [2]int{-1, -1} {
			v.selFrom = [2]int{ev.x, ev.y}
		}
		from, to := v.selFrom, [2]int{ev.x, ev.y}
		if to[1] < from[1] || to[1] == from[1] && to[0] < from[0] {
			from, to = to, from
		}
		v.sel = &sessionbackend.Span{X0: from[0], Y0: from[1], X1: to[0], Y1: to[1]}
	case 0:
		if !ev.release {
			v.sel, v.selFrom = nil, [2]int{ev.x, ev.y}
			if !v.active {
				v.selFrom = [2]int{-1, -1}
			}
			return
		}
		if v.sel == nil {
			return
		}
		f, err := cl.sess.pane.Frame(sessionbackend.FrameRequest{
			Cols: cl.cols, Rows: cl.rows - s.statusRows(cl), Back: v.back, Select: v.sel,
		})
		*v = view{}
		if err != nil || f.Selected == "" {
			return
		}
		s.storeBuffer("", f.Selected)
		if mode, _ := s.option(cl.sess, "set-clipboard"); mode != "off" {
			cl.clipboard = append(cl.clipboard, f.Selected)
		}
	}
}

// views are the scroll positions a command without a client acts on.
func (sess *session) views() []*view {
	all := []*view{&sess.view}
	for _, cl := range sess.clients {
		all = append(all, &cl.view)
	}
	return all
}

func (c *call) copyMode(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	st, err := sess.pane.State()
	if err != nil {
		return err
	}
	for _, v := range sess.views() {
		if f.has('q') {
			*v = view{}
			continue
		}
		v.enter(f.has('e'), st.History)
		v.bare = f.has('H')
		if f.has('u') {
			v.scroll(st.Rows)
		}
	}
	sess.wakeClients()
	return nil
}

// copyModeCommand is send-keys -X.
func (c *call) copyModeCommand(sess *session, f flags) error {
	if len(f.args) == 0 {
		return nil
	}
	st, err := sess.pane.State()
	if err != nil {
		return err
	}
	rows, exit := 0, false
	switch name := f.args[0]; name {
	case "cancel":
		exit = true
	case "scroll-up", "cursor-up":
		rows = 1
	case "scroll-down", "cursor-down":
		rows = -1
	case "page-up":
		rows = st.Rows - 2
	case "page-down":
		rows = 2 - st.Rows
	case "halfpage-up":
		rows = st.Rows / 2
	case "halfpage-down":
		rows = -st.Rows / 2
	case "history-top":
		rows = math.MaxInt32
	case "history-bottom":
		rows = -math.MaxInt32
	default:
		return fmt.Errorf("copy mode command %s is not supported by crux-tmux", name)
	}
	if n, err := strconv.Atoi(f.set['N']); err == nil && n > 0 && rows > -1000 && rows < 1000 {
		rows *= min(n, 1000000)
	}
	any := false
	for _, v := range sess.views() {
		if !v.active {
			continue
		}
		any = true
		if exit {
			*v = view{}
			continue
		}
		v.follow(st.History)
		v.scroll(rows)
	}
	if !any {
		return errors.New("not in a mode")
	}
	sess.wakeClients()
	return nil
}
