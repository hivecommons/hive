package tmuxcompat

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
)

// command is one supported tmux command.
type command struct {
	name, alias string
	flags       string // getopt spec
	usage       string // shown by list-commands
	starts      bool   // starts a server if there is none
	run         func(*call, flags) error
}

// commands is filled by init: list-commands refers to it.
var commands []command

func init() {
	accept := func(*call, flags) error { return nil }
	commands = []command{
		{name: "attach-session", alias: "attach", flags: "dErxc:f:t:", usage: "[-dr] [-t target-session]", run: (*call).attachSession},
		{name: "bind-key", alias: "bind", flags: "nrT:N:", usage: "[-n] [-T key-table] key [command [arguments]]", run: (*call).bindKey},
		{name: "capture-pane", alias: "capturep", flags: "ab:CeE:JNpPqS:Tt:", usage: "[-eJNp] [-b buffer-name] [-E end-line] [-S start-line] [-t target-pane]", run: (*call).capture},
		{name: "clear-history", alias: "clearhist", flags: "Ht:", usage: "[-t target-pane]", run: (*call).clearHistory},
		{name: "copy-mode", flags: "eHMs:t:uq", usage: "[-eHqu] [-t target-pane]", run: (*call).copyMode},
		{name: "delete-buffer", alias: "deleteb", flags: "b:", usage: "[-b buffer-name]", run: (*call).deleteBuffer},
		{name: "detach-client", alias: "detach", flags: "aE:s:t:P", usage: "[-a] [-s target-session] [-t target-client]", run: (*call).detachClient},
		{name: "display-message", alias: "display", flags: "ac:d:lINpt:v", usage: "[-p] [-t target-pane] [message]", run: (*call).displayMessage},
		{name: "has-session", alias: "has", flags: "t:", usage: "[-t target-session]", run: (*call).hasSession},
		{name: "if-shell", alias: "if", flags: "bFt:", usage: "-F [-t target-pane] condition command [command]", run: (*call).ifShell},
		{name: "kill-pane", alias: "killp", flags: "at:", usage: "[-t target-pane]", run: (*call).killSession},
		{name: "kill-server", usage: "", run: (*call).killServer},
		{name: "kill-session", flags: "aCt:", usage: "[-a] [-t target-session]", run: (*call).killSession},
		{name: "list-clients", alias: "lsc", flags: "F:f:t:", usage: "[-F format] [-t target-session]", run: (*call).listClients},
		{name: "list-commands", alias: "lscm", flags: "F:", usage: "[command]", run: (*call).listCommands},
		{name: "list-keys", alias: "lsk", flags: "1aNP:T:", usage: "[-T key-table] [key]", run: (*call).listKeys},
		{name: "list-panes", alias: "lsp", flags: "asF:f:t:", usage: "[-as] [-F format] [-t target-window]", run: (*call).listPanes},
		{name: "list-sessions", alias: "ls", flags: "F:f:", usage: "[-F format]", run: (*call).listSessions},
		{name: "list-windows", alias: "lsw", flags: "aF:f:t:", usage: "[-a] [-F format] [-t target-session]", run: (*call).listPanes},
		{name: "load-buffer", alias: "loadb", flags: "b:t:w", usage: "[-b buffer-name] path", run: (*call).loadBuffer},
		{name: "new-session", alias: "new", flags: "Ac:dDe:EF:f:n:Ps:t:x:Xy:", usage: "[-AdP] [-c start-directory] [-e environment] [-F format] [-s session-name] [-x width] [-y height] [shell-command]", starts: true, run: (*call).newSession},
		{name: "paste-buffer", alias: "pasteb", flags: "db:prs:t:", usage: "[-dpr] [-b buffer-name] [-s separator] [-t target-pane]", run: (*call).pasteBuffer},
		{name: "pipe-pane", alias: "pipep", flags: "IOot:", usage: "[-o] [-t target-pane] [shell-command]", run: (*call).pipePane},
		{name: "refresh-client", alias: "refresh", flags: "A:B:cC:Df:r:F:l:LRSt:U", usage: "", run: (*call).refreshClient},
		{name: "resize-window", alias: "resizew", flags: "aADLRt:Ux:y:", usage: "[-t target-window] [-x width] [-y height]", run: (*call).resizeWindow},
		{name: "respawn-pane", alias: "respawnp", flags: "c:e:kt:", usage: "[-k] [-c start-directory] [-e environment] [-t target-pane] [shell-command]", run: (*call).respawn},
		{name: "send-keys", alias: "send", flags: "FHKlMN:Rt:X", usage: "[-HlRX] [-N repeat-count] [-t target-pane] key ...", run: (*call).sendKeys},
		{name: "set-buffer", alias: "setb", flags: "ab:t:n:w", usage: "[-a] [-b buffer-name] data", run: (*call).setBuffer},
		{name: "set-environment", alias: "setenv", flags: "Fhgrt:u", usage: "[-Fgru] [-t target-session] name [value]", run: (*call).setEnvironment},
		{name: "set-option", alias: "set", flags: "aFgopqst:uUw", usage: "[-aFgoqsuw] [-t target-pane] option [value]", run: func(c *call, f flags) error { return c.srv.setOption(c, f) }},
		{name: "set-window-option", alias: "setw", flags: "aFgoqt:u", usage: "[-aFgoqu] [-t target-window] option [value]", run: func(c *call, f flags) error { return c.srv.setOption(c, f) }},
		{name: "show-buffer", alias: "showb", flags: "b:", usage: "[-b buffer-name]", run: (*call).showBuffer},
		{name: "show-environment", alias: "showenv", flags: "hgst:", usage: "[-g] [-t target-session] [name]", run: (*call).showEnvironment},
		{name: "show-options", alias: "show", flags: "AgHpqst:vw", usage: "[-Agqsvw] [-t target-pane] [option]", run: func(c *call, f flags) error { return c.srv.showOptions(c, f) }},
		{name: "show-window-options", alias: "showw", flags: "gvt:", usage: "[-gv] [-t target-window] [option]", run: func(c *call, f flags) error { return c.srv.showOptions(c, f) }},
		{name: "start-server", alias: "start", starts: true, run: accept},
		{name: "unbind-key", alias: "unbind", flags: "anqT:", usage: "[-an] [-T key-table] key", run: (*call).bindKey},
	}
}

// findCommand resolves a name, an alias or an unambiguous prefix.
func findCommand(name string) (*command, error) {
	for i := range commands {
		if c := &commands[i]; c.name == name || c.alias == name && name != "" {
			return c, nil
		}
	}
	var found *command
	for i := range commands {
		c := &commands[i]
		if strings.HasPrefix(c.name, name) {
			if found != nil {
				return nil, fmt.Errorf("ambiguous command: %s", name)
			}
			found = c
		}
	}
	if found == nil {
		return nil, fmt.Errorf("unknown command: %s", name)
	}
	return found, nil
}

func (c *call) session(f flags) (*session, error) {
	sess, err := c.srv.find(c, f.set['t'])
	if err != nil {
		return nil, fmt.Errorf("can't find session: %s", f.set['t'])
	}
	return sess, nil
}

func (c *call) paneOf(f flags) (*session, error) {
	sess, err := c.srv.find(c, f.set['t'])
	if err != nil {
		return nil, fmt.Errorf("can't find pane: %s", f.set['t'])
	}
	return sess, nil
}

func (c *call) format(f flags, def string, sess *session, cl *client) {
	if format, ok := f.set['F']; ok {
		def = format
	}
	c.printf("%s\n", expand(def, c.srv.vars(sess, cl), c.srv.now(), 0))
}

func dimension(v string, def int) (int, error) {
	if v == "" || v == "-" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 10000 {
		return 0, fmt.Errorf("size %s is out of range", v)
	}
	return n, nil
}

func setEnv(sess *session, kv string) error {
	k, v, ok := strings.Cut(kv, "=")
	if !ok || k == "" {
		return fmt.Errorf("invalid environment: %s", kv)
	}
	sess.env[k] = &v
	return nil
}

func (c *call) newSession(f flags) error {
	s := c.srv
	if f.has('t') {
		return errors.New("session groups are not supported by crux-tmux")
	}
	if !f.has('d') && c.req.TTY == nil {
		return errors.New("open terminal failed: not a terminal")
	}
	name := strings.NewReplacer(".", "_", ":", "_").Replace(f.set['s'])
	if f.has('s') && name == "" {
		return errors.New("invalid session: ")
	}
	if name == "" {
		for n := s.nextID; ; n++ {
			if name = strconv.Itoa(n); s.sessions[name] == nil {
				break
			}
		}
	}
	if old := s.sessions[name]; old != nil {
		if !f.has('A') {
			return fmt.Errorf("duplicate session: %s", name)
		}
		c.attachTo(old, f)
		return nil
	}
	size, _ := s.option(nil, "default-size")
	w, h, _ := strings.Cut(size, "x")
	defCols, _ := strconv.Atoi(w)
	defRows, _ := strconv.Atoi(h)
	if !f.has('d') && c.req.TTY.Cols > 0 {
		defCols, defRows = c.req.TTY.Cols, max(1, c.req.TTY.Rows-1)
	}
	cols, err := dimension(f.set['x'], defCols)
	if err != nil {
		return err
	}
	rows, err := dimension(f.set['y'], defRows)
	if err != nil {
		return err
	}
	now := s.now()
	sess := &session{
		name: name, id: s.nextID, created: now, activity: now, dir: c.req.Cwd,
		command: f.args, options: map[string]string{}, env: map[string]*string{},
	}
	if dir := f.set['c']; dir != "" {
		sess.dir = expand(dir, s.vars(nil, nil), now, 0)
	}
	if f.has('e') {
		if err := setEnv(sess, f.set['e']); err != nil {
			return err
		}
	}
	if err := s.spawn(sess, cols, rows); err != nil {
		return fmt.Errorf("create session failed: %w", err)
	}
	s.nextID++
	s.sessions[name] = sess
	// The session's birth is the server's own record to keep (crux#469):
	// until now nothing on the server side noted it.
	s.logInfo("session server: session created", "session", name, "backend", s.backend.Kind())
	recordTmuxSessionCreated(s.ctx, string(s.backend.Kind()))
	if f.has('P') {
		c.format(f, "#{session_name}:", sess, nil)
	}
	c.attachTo(sess, f)
	return nil
}

func (c *call) attachTo(sess *session, f flags) {
	if !f.has('d') || c.name == "attach-session" {
		c.attach, c.readOnly = sess, f.has('r')
	}
}

func (c *call) attachSession(f flags) error {
	sess, err := c.session(f)
	if err != nil {
		if !f.has('t') {
			return errors.New("no sessions")
		}
		return err
	}
	if c.req.TTY == nil {
		return errors.New("open terminal failed: not a terminal")
	}
	if f.has('d') {
		for len(sess.clients) > 0 {
			c.srv.remove(sess.clients[0], detached(sess))
		}
	}
	c.attachTo(sess, f)
	return nil
}

func detached(sess *session) string {
	return fmt.Sprintf("[detached (from session %s)]", sess.name)
}

func (c *call) hasSession(f flags) error {
	_, err := c.session(f)
	return err
}

func (c *call) killSession(f flags) error {
	sess, err := c.session(f)
	if err != nil {
		return err
	}
	if !f.has('a') {
		c.srv.destroy(sess, "[exited]")
		return nil
	}
	if c.name == "kill-session" {
		for _, other := range c.srv.list() {
			if other != sess {
				c.srv.destroy(other, "[exited]")
			}
		}
	}
	return nil
}

func (c *call) killServer(flags) error {
	for _, sess := range c.srv.list() {
		c.srv.destroy(sess, "[server exited]")
	}
	return nil
}

func (c *call) listSessions(f flags) error {
	for _, sess := range c.srv.list() {
		c.format(f, "#{session_name}: #{session_windows} windows (created #{t:session_created})#{?session_attached, (attached),}", sess, nil)
	}
	return nil
}

func (c *call) listClients(f flags) error {
	sessions := c.srv.list()
	if f.has('t') {
		sess, err := c.session(f)
		if err != nil {
			return err
		}
		sessions = []*session{sess}
	}
	for _, sess := range sessions {
		for _, cl := range sess.clients {
			c.format(f, "#{client_name}: #{session_name} [#{client_width}x#{client_height} #{client_termname}]#{?client_readonly, (read-only),}", sess, cl)
		}
	}
	return nil
}

// listPanes is list-panes and list-windows: there is one of each.
func (c *call) listPanes(f flags) error {
	def := "0: [#{pane_width}x#{pane_height}] [history #{history_size}/#{history_limit}] #{pane_id} (active)#{?pane_dead, (dead),}"
	if c.name == "list-windows" {
		def = "0: #{window_name}* (1 panes) [#{window_width}x#{window_height}] #{window_id} (active)"
	} else if f.has('s') {
		def = "0." + def
	}
	if f.has('a') {
		for _, sess := range c.srv.list() {
			c.format(f, "#{session_name}:"+def, sess, nil)
		}
		return nil
	}
	sess, err := c.srv.find(c, f.set['t'])
	if err != nil {
		return fmt.Errorf("can't find window: %s", f.set['t'])
	}
	c.format(f, def, sess, nil)
	return nil
}

func (c *call) listCommands(f flags) error {
	list := commands
	if len(f.args) > 0 {
		cmd, err := findCommand(f.args[0])
		if err != nil {
			return err
		}
		list = []command{*cmd}
	}
	for _, cmd := range list {
		name := cmd.name
		if cmd.alias != "" {
			name += " (" + cmd.alias + ")"
		}
		c.printf("%s\n", strings.TrimSpace(name+" "+cmd.usage))
	}
	return nil
}

func (c *call) displayMessage(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		// tmux prints an empty line and succeeds; callers then cannot tell
		// a missing session from a broken one.
		return fmt.Errorf("can't find session: %s", f.set['t'])
	}
	if !f.has('p') {
		return nil // a message in the status line would be gone at the next tick
	}
	msg := "[#{session_name}] #{window_index}:#{window_name}, current pane #{pane_index}"
	if len(f.args) > 0 {
		msg = f.args[0]
	}
	c.printf("%s\n", expandTime(msg, c.srv.vars(sess, nil), c.srv.now()))
	return nil
}

func (c *call) setEnvironment(f flags) error {
	if len(f.args) == 0 || len(f.args) > 2 {
		return errors.New("command set-environment: needs a name and at most one value")
	}
	name := f.args[0]
	if name == "" || strings.Contains(name, "=") {
		return errors.New("variable name contains =")
	}
	var sess *session
	if !f.has('g') {
		var err error
		if sess, err = c.srv.find(c, f.set['t']); err != nil {
			return fmt.Errorf("no such session: %s", f.set['t'])
		}
	}
	switch {
	case f.has('u') || f.has('r'):
		if sess == nil {
			delete(c.srv.env, name)
		} else if f.has('u') {
			delete(sess.env, name)
		} else {
			sess.env[name] = nil
		}
		return nil
	case len(f.args) < 2:
		return errors.New("no value specified")
	}
	value := f.args[1]
	if f.has('F') {
		value = expand(value, c.srv.vars(sess, nil), c.srv.now(), 0)
	}
	if sess == nil {
		c.srv.env[name] = value
	} else {
		sess.env[name] = &value
	}
	return nil
}

func (c *call) showEnvironment(f flags) error {
	env := map[string]*string{}
	if f.has('g') {
		for k, v := range c.srv.env {
			env[k] = &v
		}
	} else {
		sess, err := c.srv.find(c, f.set['t'])
		if err != nil {
			return fmt.Errorf("no such session: %s", f.set['t'])
		}
		env = sess.env
	}
	show := func(k string) {
		if v := env[k]; v == nil {
			c.printf("-%s\n", k)
		} else {
			c.printf("%s=%s\n", k, *v)
		}
	}
	if len(f.args) > 0 {
		if _, ok := env[f.args[0]]; !ok {
			return fmt.Errorf("unknown variable: %s", f.args[0])
		}
		show(f.args[0])
		return nil
	}
	for _, k := range sortedKeys(env) {
		show(k)
	}
	return nil
}

func (c *call) sendKeys(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	if f.has('X') {
		return c.copyModeCommand(sess, f)
	}
	if f.has('M') || sess.dead {
		return nil
	}
	repeat := 1
	if n, ok := f.set['N']; ok {
		if repeat, err = strconv.Atoi(n); err != nil || repeat < 1 {
			return fmt.Errorf("repeat count invalid: %s", n)
		}
	}
	pane := sess.pane
	var raw []byte
	if f.has('H') {
		for _, a := range f.args {
			b, err := hex.DecodeString(fmt.Sprintf("%02s", a))
			if err != nil {
				return fmt.Errorf("invalid hexadecimal: %s", a)
			}
			raw = append(raw, b...)
		}
	}
	c.unlocked(func() {
		for ; repeat > 0 && err == nil; repeat-- {
			switch {
			case f.has('H'):
				err = pane.Type(string(raw))
			case f.has('l'):
				err = pane.Type(strings.Join(f.args, ""))
			default:
				err = pane.SendKeys(f.args...)
			}
		}
	})
	return err
}

func (c *call) capture(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	if f.has('a') {
		if f.has('q') {
			return nil
		}
		return errors.New("no alternate screen")
	}
	o := sessionbackend.CaptureOptions{End: math.MaxInt32, Join: f.has('J') || f.has('N'), Escapes: f.has('e')}
	// As in tmux, a value that is no number is ignored.
	if v := f.set['S']; v == "-" {
		o.Start = math.MinInt32
	} else if n, err := strconv.ParseInt(v, 10, 32); err == nil {
		o.Start = int(n)
	}
	if v := f.set['E']; v != "-" {
		if n, err := strconv.ParseInt(v, 10, 32); err == nil {
			o.End = int(n)
		}
	}
	var text string
	c.unlocked(func() { text, err = sess.pane.CaptureRange(o) })
	if err != nil {
		return err
	}
	if f.has('p') {
		c.out.WriteString(text)
		return nil
	}
	c.srv.storeBuffer(f.set['b'], strings.TrimSuffix(text, "\n"))
	return nil
}

func (c *call) clearHistory(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	return sess.pane.ClearHistory()
}

func (c *call) pipePane(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	if f.has('I') {
		return errors.New("pipe-pane -I is not supported by crux-tmux")
	}
	if sess.dead {
		return errors.New("target pane has exited")
	}
	command := ""
	if len(f.args) > 0 {
		command = f.args[0]
	}
	// -o toggles, as in tmux: with a pipe already open the command only
	// closes it and starts nothing. (tmux 3.3a-3.5a close the old pipe
	// before the -o check, so "only open a new pipe if none is already
	// open" never keeps an old one running.)
	if f.has('o') && sess.pane.Piped() {
		command = ""
	}
	return sess.pane.Pipe(expandTime(command, c.srv.vars(sess, nil), c.srv.now()))
}

func (c *call) respawn(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	if !sess.dead && !f.has('k') {
		return fmt.Errorf("respawn pane failed: pane %s:0.0 still active", sess.name)
	}
	if f.has('e') {
		if err := setEnv(sess, f.set['e']); err != nil {
			return err
		}
	}
	if dir := f.set['c']; dir != "" {
		sess.dir = dir
	}
	if len(f.args) > 0 {
		sess.command = f.args
	}
	st, err := sess.pane.State()
	if err != nil {
		if !sess.dead {
			return fmt.Errorf("respawn pane failed: %w", err)
		}
		// The pane is gone — an earlier respawn dropped it and its spawn
		// failed — but its size was kept.
		st = sessionbackend.PaneState{Cols: sess.cols, Rows: sess.rows}
	}
	// The old pane ends first: its control socket has the name, and two
	// commands must never run side by side.
	sess.drop()
	if err := c.srv.spawn(sess, st.Cols, st.Rows); err != nil {
		// A command that cannot start is a pane that died, not a reason
		// to end the session beyond that: with remain-on-exit the dead
		// pane is kept for a later respawn, without it the session ends —
		// the two cases tmux keeps a session through.
		if c.srv.enabled(sess, "remain-on-exit") {
			sess.dead = true
			sess.wakeClients()
		} else {
			c.srv.destroy(sess, "[exited]")
		}
		return fmt.Errorf("respawn pane failed: %w", err)
	}
	return nil
}

func (c *call) resizeWindow(f flags) error {
	sess, err := c.srv.find(c, f.set['t'])
	if err != nil {
		return fmt.Errorf("can't find window: %s", f.set['t'])
	}
	st, err := sess.pane.State()
	if err != nil {
		return err
	}
	cols, err := dimension(f.set['x'], st.Cols)
	if err != nil {
		return err
	}
	rows, err := dimension(f.set['y'], st.Rows)
	if err != nil {
		return err
	}
	return sess.pane.Resize(cols, rows)
}

func (c *call) ifShell(f flags) error {
	if !f.has('F') {
		return errors.New("if-shell needs -F with crux-tmux")
	}
	if len(f.args) < 2 {
		return errors.New("command if-shell: needs a condition and a command")
	}
	// Like tmux, run without a session if the target is missing.
	sess, _ := c.srv.find(c, f.set['t'])
	branch := ""
	if truthy(expand(f.args[0], c.srv.vars(sess, nil), c.srv.now(), 0)) {
		branch = f.args[1]
	} else if len(f.args) > 2 {
		branch = f.args[2]
	}
	cmds, err := parseCommands(branch)
	if err != nil || len(cmds) == 0 {
		return err
	}
	outer := c.target
	c.target = sess
	defer func() { c.target = outer }()
	return c.run(cmds)
}

// bindKey only keeps the binding for list-keys. The keys of attached
// clients are fixed; they do what hive's own bindings ask for.
func (c *call) bindKey(f flags) error {
	table, ok := f.set['T']
	if !ok {
		table = map[bool]string{true: "root", false: "prefix"}[f.has('n')]
	}
	if len(f.args) == 0 {
		if f.has('a') {
			clear(c.srv.bindings)
			return nil
		}
		return fmt.Errorf("command %s: needs a key", c.name)
	}
	name := table + " " + f.args[0]
	if c.name == "unbind-key" {
		delete(c.srv.bindings, name)
		return nil
	}
	words := make([]string, 0, len(f.args)-1)
	for _, w := range f.args[1:] {
		if w == "" || strings.ContainsAny(w, " '\"#$;") {
			w = quoteValue(w)
		}
		words = append(words, w)
	}
	c.srv.bindings[name] = strings.Join(words, " ")
	return nil
}

func (c *call) listKeys(f flags) error {
	for _, name := range sortedKeys(c.srv.bindings) {
		table, key, _ := strings.Cut(name, " ")
		if want, ok := f.set['T']; ok && want != table || len(f.args) > 0 && f.args[0] != key {
			continue
		}
		c.printf("bind-key -T %s %s %s\n", table, key, c.srv.bindings[name])
	}
	return nil
}

func (c *call) refreshClient(flags) error {
	for _, sess := range c.srv.sessions {
		sess.wakeClients()
	}
	return nil
}

func (c *call) detachClient(f flags) error {
	s := c.srv
	if f.has('s') {
		sess, err := s.find(c, f.set['s'])
		if err != nil {
			return fmt.Errorf("can't find session: %s", f.set['s'])
		}
		for len(sess.clients) > 0 {
			s.remove(sess.clients[0], detached(sess))
		}
		return nil
	}
	var target *client
	for _, sess := range s.sessions {
		for _, cl := range sess.clients {
			if cl.name == f.set['t'] || !f.has('t') && (target == nil || cl.activity.After(target.activity)) {
				target = cl
			}
		}
	}
	if target == nil {
		if !f.has('t') {
			return errors.New("no current client")
		}
		return fmt.Errorf("can't find client: %s", f.set['t'])
	}
	if !f.has('a') {
		s.remove(target, detached(target.sess))
		return nil
	}
	for _, sess := range s.sessions {
		for i := len(sess.clients) - 1; i >= 0; i-- {
			if cl := sess.clients[i]; cl != target {
				s.remove(cl, detached(sess))
			}
		}
	}
	return nil
}

// serverStart reports whether argv may start a server.
func serverStart(argv []string) bool {
	cmds := splitArgv(argv)
	if len(cmds) == 0 {
		return true
	}
	for _, args := range cmds {
		if cmd, err := findCommand(args[0]); err == nil && cmd.starts {
			return true
		}
	}
	return false
}

// readsStdin reports whether argv contains load-buffer -.
func readsStdin(argv []string) bool {
	for _, args := range splitArgv(argv) {
		if cmd, err := findCommand(args[0]); err == nil && cmd.name == "load-buffer" && args[len(args)-1] == "-" {
			return true
		}
	}
	return false
}

// statusTick is how often a client's status line is redrawn.
func (s *Server) statusTick(sess *session) time.Duration {
	v, _ := s.option(sess, "status-interval")
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return time.Hour
	}
	return time.Duration(n) * time.Second
}
