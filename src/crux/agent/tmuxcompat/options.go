package tmuxcompat

import (
	"fmt"
	"os"
	"strings"
)

// defaultOptions are the tmux options this server knows. Those that affect
// it are read where they apply; the others are kept so that scripts written
// for tmux can set and read them back.
var defaultOptions = map[string]string{
	// Used by the server.
	"alternate-screen": "on", "default-command": "", "default-shell": "", "default-size": "80x24",
	"default-terminal": "xterm-256color", "history-limit": "2000", "mouse": "off", "prefix": "C-b",
	"remain-on-exit": "off", "set-clipboard": "external", "status": "on", "status-interval": "15",
	"status-left": "[#{session_name}] ", "status-left-length": "10",
	"status-right": "%H:%M %d-%b-%y", "status-right-length": "40",
	// Kept only.
	"aggressive-resize": "off", "allow-passthrough": "off", "allow-rename": "off",
	"automatic-rename": "on", "base-index": "0", "bell-action": "any", "buffer-limit": "50",
	"destroy-unattached": "off", "detach-on-destroy": "on", "display-time": "750",
	"escape-time": "500", "exit-empty": "on", "extended-keys": "off", "focus-events": "off",
	"mode-keys": "emacs", "monitor-activity": "off", "monitor-bell": "on",
	"monitor-silence": "0", "pane-base-index": "0", "prefix2": "None", "renumber-windows": "off",
	"scroll-on-clear": "on", "set-titles": "off", "status-justify": "left", "status-keys": "emacs",
	"status-position": "bottom", "status-style": "bg=green,fg=black", "terminal-features": "",
	"terminal-overrides": "", "update-environment": "", "visual-activity": "off",
	"visual-bell": "off", "window-size": "latest", "window-status-format": "",
	"window-status-current-format": "", "word-separators": "",
}

// isFlag reports whether an option is on or off.
func isFlag(name string) bool {
	d := defaultOptions[name]
	return d == "on" || d == "off"
}

func flagValue(v string) (string, error) {
	switch strings.ToLower(v) {
	case "on", "yes", "1":
		return "on", nil
	case "off", "no", "0", "":
		return "off", nil
	case "failed", "key", "2", "3", "4", "5", "all", "always", "keep-last", "keep-group":
		return "on", nil // finer settings of options that are plain flags here
	}
	return "", fmt.Errorf("bad value: %s", v)
}

// option returns an option's value for sess, which may be nil.
func (s *Server) option(sess *session, name string) (string, bool) {
	if sess != nil {
		if v, ok := sess.options[name]; ok {
			return v, true
		}
	}
	if v, ok := s.options[name]; ok {
		return v, true
	}
	v, ok := defaultOptions[name]
	return v, ok
}

func (s *Server) enabled(sess *session, name string) bool {
	v, _ := s.option(sess, name)
	return v == "on"
}

func (s *Server) setOption(c *call, f flags) error {
	if len(f.args) == 0 || len(f.args) > 2 {
		return fmt.Errorf("command set-option: needs an option and at most one value")
	}
	name := f.args[0]
	_, known := defaultOptions[name]
	if !known && !strings.HasPrefix(name, "@") {
		if f.has('q') {
			return nil
		}
		return fmt.Errorf("invalid option: %s", name)
	}
	global := f.has('g') || f.has('s')
	var sess *session
	if t, ok := f.set['t']; ok || !global {
		var err error
		if sess, err = s.find(c, t); err != nil {
			if f.has('w') || c.name == "set-window-option" {
				return fmt.Errorf("no such window: %s", t)
			}
			return fmt.Errorf("no such session: %s", t)
		}
	}
	scope := s.options
	if !global {
		scope = sess.options
	}
	defer s.optionsChanged()
	if f.has('u') {
		delete(scope, name)
		return nil
	}
	old, _ := s.option(sess, name)
	if f.has('o') {
		if _, set := scope[name]; set {
			if f.has('q') {
				return nil
			}
			return fmt.Errorf("already set: %s", name)
		}
	}
	value := ""
	if len(f.args) == 2 {
		value = f.args[1]
	} else if isFlag(name) {
		value = map[bool]string{true: "off", false: "on"}[old == "on"]
	} else if known {
		return fmt.Errorf("empty value")
	}
	if f.has('F') {
		from := sess
		if from == nil {
			from, _ = s.find(c, "")
		}
		value = expandTime(value, s.vars(from, nil), s.now())
	}
	if known && isFlag(name) {
		var err error
		if value, err = flagValue(value); err != nil {
			return err
		}
	}
	if f.has('a') {
		value = old + value
	}
	scope[name] = value
	return nil
}

// optionsChanged applies the options that act on running sessions.
func (s *Server) optionsChanged() {
	for _, sess := range s.sessions {
		sess.pane.SetAlternateScreen(s.enabled(sess, "alternate-screen"))
		s.fit(sess)
		sess.wakeClients()
	}
}

func (s *Server) showOptions(c *call, f flags) error {
	var sess *session
	if !f.has('g') && !f.has('s') {
		var err error
		if sess, err = s.find(c, f.set['t']); err != nil {
			return fmt.Errorf("no such session: %s", f.set['t'])
		}
	}
	line := func(name, value string) {
		if f.has('v') {
			c.printf("%s\n", value)
		} else if value == "" || strings.ContainsAny(value, " '\"#$;") {
			c.printf("%s %s\n", name, quoteValue(value))
		} else {
			c.printf("%s %s\n", name, value)
		}
	}
	if len(f.args) > 0 {
		name := f.args[0]
		var value string
		var ok bool
		if sess != nil {
			value, ok = sess.options[name]
		} else if value, ok = s.option(nil, name); !ok && !strings.HasPrefix(name, "@") {
			if f.has('q') {
				return nil
			}
			return fmt.Errorf("invalid option: %s", name)
		}
		if sess != nil && !ok && f.has('A') {
			value, ok = s.option(nil, name)
		}
		if ok {
			line(name, value)
		}
		return nil
	}
	values := map[string]string{}
	if sess != nil {
		values = sess.options
	} else {
		for name := range defaultOptions {
			values[name], _ = s.option(nil, name)
		}
		for name, v := range s.options {
			values[name] = v
		}
	}
	for _, name := range sortedKeys(values) {
		line(name, values[name])
	}
	return nil
}

func quoteValue(v string) string {
	if strings.Contains(v, "'") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(v) + `"`
	}
	return "'" + v + "'"
}

// shell is the program sessions run when they are given no command.
func (s *Server) shell(sess *session) string {
	configured, _ := s.option(sess, "default-shell")
	for _, sh := range []string{configured, s.env["SHELL"]} {
		if info, err := os.Stat(sh); err == nil && strings.HasPrefix(sh, "/") && info.Mode()&0o111 != 0 && !info.IsDir() {
			return sh
		}
	}
	return "/bin/sh"
}
