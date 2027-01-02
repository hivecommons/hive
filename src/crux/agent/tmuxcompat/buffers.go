package tmuxcompat

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
)

func (s *Server) storeBuffer(name, text string) {
	if name == "" {
		name = "buffer" + strconv.Itoa(s.bufSeq)
		s.bufSeq++
	}
	s.dropBuffer(name)
	s.buffers[name] = text
	s.bufOrder = append(s.bufOrder, name)
	if len(s.bufOrder) > 50 {
		s.dropBuffer(s.bufOrder[0])
	}
}

func (s *Server) dropBuffer(name string) {
	delete(s.buffers, name)
	for i, n := range s.bufOrder {
		if n == name {
			s.bufOrder = append(s.bufOrder[:i:i], s.bufOrder[i+1:]...)
			return
		}
	}
}

func (c *call) buffer(f flags) (name, text string, err error) {
	s := c.srv
	if name = f.set['b']; name == "" {
		if len(s.bufOrder) == 0 {
			return "", "", errors.New("no buffers")
		}
		name = s.bufOrder[len(s.bufOrder)-1]
	}
	text, ok := s.buffers[name]
	if !ok {
		return "", "", fmt.Errorf("no buffer %s", name)
	}
	return name, text, nil
}

func (c *call) loadBuffer(f flags) error {
	if len(f.args) != 1 {
		return errors.New("command load-buffer: needs a path")
	}
	data := c.req.Stdin
	if path := f.args[0]; path != "-" {
		var err error
		if !strings.HasPrefix(path, "/") {
			path = c.req.Cwd + "/" + path
		}
		if data, err = os.ReadFile(path); err != nil { // #nosec G304 -- load-buffer runs as the session's own user, the same trust real tmux gives its own load-buffer; the path is the client's own cwd-relative argument
			return err
		}
	}
	if len(data) > 0 {
		c.srv.storeBuffer(f.set['b'], string(data))
	}
	return nil
}

func (c *call) setBuffer(f flags) error {
	if len(f.args) != 1 {
		return errors.New("no data specified")
	}
	text := f.args[0]
	if f.has('a') {
		text = c.srv.buffers[f.set['b']] + text
	}
	c.srv.storeBuffer(f.set['b'], text)
	return nil
}

func (c *call) showBuffer(f flags) error {
	_, text, err := c.buffer(f)
	c.out.WriteString(text)
	return err
}

func (c *call) deleteBuffer(f flags) error {
	name, _, err := c.buffer(f)
	if err == nil {
		c.srv.dropBuffer(name)
	}
	return err
}

func (c *call) pasteBuffer(f flags) error {
	sess, err := c.paneOf(f)
	if err != nil {
		return err
	}
	if sess.dead {
		return errors.New("target pane has exited")
	}
	name, text, err := c.buffer(f)
	if err != nil {
		return err
	}
	if sep, ok := f.set['s']; ok {
		text = strings.ReplaceAll(text, "\n", sep)
	} else if !f.has('r') {
		text = strings.ReplaceAll(text, "\n", "\r")
	}
	if f.has('p') {
		if st, err := sess.pane.State(); err == nil && st.BracketedPaste {
			text = sessionbackend.BracketPaste(text)
		}
	}
	if f.has('d') {
		c.srv.dropBuffer(name)
	}
	pane := sess.pane
	c.unlocked(func() { err = pane.Type(text) })
	return err
}
