package cmdguard

import (
	"errors"
	"strings"
)

// parsed is a shell command split into the simple commands it would run and
// the nested command strings it embeds (`$(...)`, backticks, process
// substitution, and heredoc bodies fed to a shell).
type parsed struct {
	cmds [][]string
	subs []string
	// words is every word after quote removal, redirect targets included.
	words []string
}

type heredoc struct {
	delim     string
	stripTabs bool
	toShell   bool
}

type parser struct {
	s     string
	i     int
	out   parsed
	words []string
	cur   strings.Builder
	has   bool

	redirNext   bool
	heredocNext bool
	hereStrNext bool
	stripNext   bool
	pending     []heredoc
}

var (
	errUnterminated = errors.New("unterminated quote, substitution or expansion")
)

func parse(s string) (parsed, error) {
	p := &parser{s: s}
	if err := p.run(); err != nil {
		return parsed{}, err
	}
	return p.out, nil
}

func (p *parser) flushWord() {
	if !p.has {
		return
	}
	w := p.cur.String()
	p.cur.Reset()
	p.has = false
	p.out.words = append(p.out.words, w)
	switch {
	case p.heredocNext:
		p.pending = append(p.pending, heredoc{delim: w, stripTabs: p.stripNext, toShell: p.firstIsShell()})
		p.heredocNext, p.redirNext, p.stripNext = false, false, false
	case p.redirNext:
		if p.hereStrNext && p.firstIsShell() {
			p.out.subs = append(p.out.subs, w)
		}
		p.redirNext, p.hereStrNext = false, false
	default:
		p.words = append(p.words, w)
	}
}

func (p *parser) firstIsShell() bool {
	w := skipPrefix(p.words)
	if len(w) == 0 {
		return false
	}
	return shells[baseName(w[0])]
}

func baseName(w string) string {
	if i := strings.LastIndexByte(w, '/'); i >= 0 {
		return w[i+1:]
	}
	return w
}

func (p *parser) endCmd() {
	p.flushWord()
	if len(p.words) > 0 {
		p.out.cmds = append(p.out.cmds, p.words)
	}
	p.words = nil
}

func (p *parser) put(s string) {
	p.cur.WriteString(s)
	p.has = true
}

func (p *parser) run() error {
	s := p.s
	for p.i < len(s) {
		c := s[p.i]
		switch {
		case c == '\\':
			if p.i+1 < len(s) {
				if s[p.i+1] != '\n' {
					p.put(string(s[p.i+1]))
				}
				p.i += 2
			} else {
				p.i++
			}
		case c == '\'':
			j := strings.IndexByte(s[p.i+1:], '\'')
			if j < 0 {
				return errUnterminated
			}
			p.put(s[p.i+1 : p.i+1+j])
			p.i += j + 2
		case c == '"':
			if err := p.double(); err != nil {
				return err
			}
		case c == '$':
			if err := p.dollar(); err != nil {
				return err
			}
		case c == '`':
			if err := p.backtick(); err != nil {
				return err
			}
		case c == '#' && !p.has:
			for p.i < len(s) && s[p.i] != '\n' {
				p.i++
			}
		case c == ' ' || c == '\t' || c == '\r':
			p.flushWord()
			p.i++
		case c == '\n':
			p.endCmd()
			p.i++
			p.readHeredocs()
		case (c == '<' || c == '>') && p.i+1 < len(s) && s[p.i+1] == '(':
			end, err := p.matchParen(p.i + 1)
			if err != nil {
				return err
			}
			p.out.subs = append(p.out.subs, s[p.i+2:end])
			p.put("/dev/fd/0")
			p.i = end + 1
		case c == '<' || c == '>':
			p.redirect(c)
		case c == '&' && p.i+1 < len(s) && s[p.i+1] == '>':
			p.flushWord()
			p.i++
		case c == ';' || c == '&' || c == '|' || c == '(' || c == ')':
			p.endCmd()
			p.i++
		default:
			p.cur.WriteByte(c)
			p.has = true
			p.i++
		}
	}
	p.endCmd()
	return nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// redirect consumes a redirection operator; its target word is dropped from
// the command (a heredoc target becomes the delimiter instead).
func (p *parser) redirect(c byte) {
	if p.has && allDigits(p.cur.String()) {
		p.cur.Reset()
		p.has = false
	} else {
		p.flushWord()
	}
	op := p.s[p.i:]
	n := 1
	heredocOp, hereStr := false, false
	if n < len(op) && op[n] == c {
		n++
		if c == '<' {
			switch {
			case n < len(op) && op[n] == '<':
				n++
				hereStr = true
			case n < len(op) && op[n] == '-':
				n++
				heredocOp = true
				p.stripNext = true
			default:
				heredocOp = true
			}
		}
	}
	if n < len(op) && (op[n] == '&' || op[n] == '|') {
		n++
	}
	p.i += n
	p.redirNext = true
	p.heredocNext = heredocOp
	p.hereStrNext = hereStr
}

// readHeredocs consumes the bodies of heredocs started on the previous line.
// A body is only inspected when it is fed to a shell.
func (p *parser) readHeredocs() {
	for _, h := range p.pending {
		var body []string
		for p.i < len(p.s) {
			end := strings.IndexByte(p.s[p.i:], '\n')
			var line string
			if end < 0 {
				line, p.i = p.s[p.i:], len(p.s)
			} else {
				line, p.i = p.s[p.i:p.i+end], p.i+end+1
			}
			cmp := line
			if h.stripTabs {
				cmp = strings.TrimLeft(line, "\t")
			}
			if cmp == h.delim {
				break
			}
			body = append(body, line)
		}
		if h.toShell {
			p.out.subs = append(p.out.subs, strings.Join(body, "\n"))
		}
	}
	p.pending = nil
}

func (p *parser) double() error {
	s := p.s
	p.has = true
	p.i++
	for p.i < len(s) {
		switch c := s[p.i]; c {
		case '"':
			p.i++
			return nil
		case '\\':
			if p.i+1 >= len(s) {
				return errUnterminated
			}
			switch n := s[p.i+1]; n {
			case '"', '\\', '$', '`':
				p.cur.WriteByte(n)
			case '\n':
			default:
				p.cur.WriteByte('\\')
				p.cur.WriteByte(n)
			}
			p.i += 2
		case '$':
			if err := p.dollar(); err != nil {
				return err
			}
		case '`':
			if err := p.backtick(); err != nil {
				return err
			}
		default:
			p.cur.WriteByte(c)
			p.i++
		}
	}
	return errUnterminated
}

func (p *parser) dollar() error {
	s := p.s
	if p.i+1 >= len(s) {
		p.put("$")
		p.i++
		return nil
	}
	switch s[p.i+1] {
	case '(':
		end, err := p.matchParen(p.i + 1)
		if err != nil {
			return err
		}
		p.out.subs = append(p.out.subs, s[p.i+2:end])
		p.put("$()")
		p.i = end + 1
	case '\'':
		j := p.i + 2
		for j < len(s) && s[j] != '\'' {
			if s[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(s) {
			return errUnterminated
		}
		p.put("$" + s[p.i+2:j])
		p.i = j + 1
	case '{':
		j := strings.IndexByte(s[p.i:], '}')
		if j < 0 {
			return errUnterminated
		}
		p.put(s[p.i : p.i+j+1])
		p.i += j + 1
	default:
		p.put("$")
		p.i++
	}
	return nil
}

func (p *parser) backtick() error {
	s := p.s
	j := p.i + 1
	for j < len(s) && s[j] != '`' {
		if s[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(s) {
		return errUnterminated
	}
	p.out.subs = append(p.out.subs, strings.ReplaceAll(s[p.i+1:j], "\\`", "`"))
	p.put("`")
	p.i = j + 1
	return nil
}

// matchParen returns the index of the ')' that closes the '(' at open.
func (p *parser) matchParen(open int) (int, error) {
	s := p.s
	depth := 0
	for j := open; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '\'':
			k := strings.IndexByte(s[j+1:], '\'')
			if k < 0 {
				return 0, errUnterminated
			}
			j += k + 1
		case '"':
			j++
			for j < len(s) && s[j] != '"' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(s) {
				return 0, errUnterminated
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j, nil
			}
		}
	}
	return 0, errUnterminated
}
