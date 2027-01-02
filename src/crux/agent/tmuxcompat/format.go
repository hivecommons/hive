package tmuxcompat

import (
	"path"
	"strconv"
	"strings"
	"time"
)

// lookup resolves a format variable.
type lookup func(name string) (string, bool)

// maxDepth stops formats that expand to themselves.
const maxDepth = 20

// expandTime expands strftime conversions and then the format, as
// display-message and the status line do.
func expandTime(s string, vars lookup, now time.Time) string {
	return expand(strftime(s, now), vars, now, 0)
}

func expand(s string, vars lookup, now time.Time, depth int) string {
	if depth > maxDepth {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '#' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch c := s[i]; c {
		case '{':
			end := closeBrace(s[i+1:])
			if end < 0 {
				return b.String()
			}
			b.WriteString(evaluate(s[i+1:i+1+end], vars, now, depth+1))
			i += end + 1
		case '#', ',', '}':
			b.WriteByte(c)
		default:
			if name, ok := shortNames[c]; ok {
				v, _ := vars(name)
				b.WriteString(v)
			} else {
				b.WriteByte('#')
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}

var shortNames = map[byte]string{
	'S': "session_name", 'I': "window_index", 'W': "window_name", 'P': "pane_index",
	'D': "pane_id", 'F': "window_flags", 'T': "pane_title", 'H': "host", 'h': "host_short",
}

// closeBrace finds the } that ends a #{ whose contents s starts with.
func closeBrace(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '#':
			if i+1 < len(s) {
				i++
				if s[i] == '{' {
					depth++
				}
			}
		case '}':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// splitCommas splits at commas that are neither escaped nor nested.
func splitCommas(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '#':
			if i+1 < len(s) {
				i++
				if s[i] == '{' {
					depth++
				}
			}
		case '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

func truthy(s string) bool { return s != "" && s != "0" }

func boolean(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// evaluate computes the contents of one #{...}.
func evaluate(s string, vars lookup, now time.Time, depth int) string {
	if depth > maxDepth {
		return ""
	}
	sub := func(s string) string { return expand(s, vars, now, depth+1) }
	if rest, ok := strings.CutPrefix(s, "?"); ok {
		parts := splitCommas(rest)
		if len(parts) == 1 {
			return ""
		}
		for len(parts) >= 2 {
			cond, known := vars(parts[0])
			if !known {
				if cond = sub(parts[0]); cond == parts[0] {
					cond = "" // an unknown name, not a format
				}
			}
			if truthy(cond) {
				return sub(parts[1])
			}
			parts = parts[2:]
		}
		if len(parts) == 1 {
			return sub(parts[0])
		}
		return ""
	}
	mod, rest, ok := strings.Cut(s, ":")
	if !ok || strings.Contains(mod, "#") {
		v, _ := vars(s)
		return v
	}
	if two := splitCommas(rest); len(two) == 2 {
		a, b := sub(two[0]), sub(two[1])
		switch mod {
		case "==":
			return boolean(a == b)
		case "!=":
			return boolean(a != b)
		case "<":
			return boolean(a < b)
		case ">":
			return boolean(a > b)
		case "<=":
			return boolean(a <= b)
		case ">=":
			return boolean(a >= b)
		case "||":
			return boolean(truthy(a) || truthy(b))
		case "&&":
			return boolean(truthy(a) && truthy(b))
		}
		if op, ok := strings.CutPrefix(mod, "e|"); ok {
			return arithmetic(op, a, b)
		}
	}
	value := func() string {
		if strings.Contains(rest, "#{") {
			return sub(rest)
		}
		if v, ok := vars(rest); ok {
			return v
		}
		return evaluate(rest, vars, now, depth+1)
	}
	switch {
	case mod == "l":
		return rest
	case mod == "E":
		return sub(value())
	case mod == "T":
		return expand(strftime(value(), now), vars, now, depth+1)
	case mod == "b":
		return path.Base(value())
	case mod == "d":
		return path.Dir(value())
	case mod == "t":
		secs, err := strconv.ParseInt(value(), 10, 64)
		if err != nil {
			return ""
		}
		return time.Unix(secs, 0).Format(time.ANSIC)
	case strings.HasPrefix(mod, "="):
		n, err := strconv.Atoi(mod[1:])
		v := []rune(value())
		if err == nil && n >= 0 && len(v) > n {
			v = v[:n]
		} else if err == nil && n < 0 && len(v) > -n {
			v = v[len(v)+n:]
		}
		return string(v)
	}
	return ""
}

func arithmetic(op, a, b string) string {
	x, _ := strconv.Atoi(a) // tmux counts a missing number as 0
	y, _ := strconv.Atoi(b)
	switch op {
	case "+":
		return strconv.Itoa(x + y)
	case "-":
		return strconv.Itoa(x - y)
	case "*":
		return strconv.Itoa(x * y)
	case "/", "m":
		if y == 0 {
			return ""
		}
		if op == "m" {
			return strconv.Itoa(x % y)
		}
		return strconv.Itoa(x / y)
	case "==":
		return boolean(x == y)
	case "!=":
		return boolean(x != y)
	case "<":
		return boolean(x < y)
	case ">":
		return boolean(x > y)
	case "<=":
		return boolean(x <= y)
	case ">=":
		return boolean(x >= y)
	}
	return ""
}

var timeLayouts = map[byte]string{
	'H': "15", 'I': "03", 'M': "04", 'S': "05", 'p': "PM",
	'd': "02", 'e': "_2", 'm': "01", 'b': "Jan", 'B': "January", 'y': "06", 'Y': "2006",
	'a': "Mon", 'A': "Monday", 'Z': "MST", 'z': "-0700", 'j': "002",
	'T': "15:04:05", 'R': "15:04", 'F': "2006-01-02", 'D': "01/02/06",
}

func strftime(s string, now time.Time) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		if layout, ok := timeLayouts[s[i]]; ok {
			b.WriteString(now.Format(layout))
		} else if s[i] == '%' {
			b.WriteByte('%')
		} else if s[i] == 's' {
			b.WriteString(strconv.FormatInt(now.Unix(), 10))
		} else {
			b.WriteString(s[i-1 : i+1])
		}
	}
	return b.String()
}

// stripStyles removes #[...] from an expanded status string.
func stripStyles(s string) string {
	for {
		i := strings.Index(s, "#[")
		if i < 0 {
			return s
		}
		n := strings.IndexByte(s[i:], ']')
		if n < 0 {
			return s[:i]
		}
		s = s[:i] + s[i+n+1:]
	}
}
