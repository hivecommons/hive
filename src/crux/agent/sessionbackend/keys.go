package sessionbackend

import (
	"strings"
	"unicode/utf8"
)

// keySpec is a parsed tmux key name: a named key or one character, with
// modifiers.
type keySpec struct {
	name             string // canonical tmux name, "" for a character
	char             rune
	ctrl, alt, shift bool
}

// keyAliases maps tmux's key names, lower-cased, to one canonical name.
var keyAliases = map[string]string{
	"enter": "Enter", "escape": "Escape", "tab": "Tab", "btab": "BTab",
	"bspace": "BSpace", "space": "Space",
	"up": "Up", "down": "Down", "left": "Left", "right": "Right",
	"home": "Home", "end": "End",
	"ppage": "PPage", "pageup": "PPage", "pgup": "PPage",
	"npage": "NPage", "pagedown": "NPage", "pgdn": "NPage",
	"dc": "DC", "delete": "DC", "ic": "IC", "insert": "IC",
	"f1": "F1", "f2": "F2", "f3": "F3", "f4": "F4", "f5": "F5", "f6": "F6",
	"f7": "F7", "f8": "F8", "f9": "F9", "f10": "F10", "f11": "F11", "f12": "F12",
}

// parseKey reads a tmux key name such as Enter, C-c, ^C, M-Left or S-F5.
// ok is false when s names no key, in which case tmux types s as text.
func parseKey(s string) (k keySpec, ok bool) {
	if len(s) == 2 && s[0] == '^' {
		return keySpec{char: rune(strings.ToLower(s[1:])[0]), ctrl: true}, true
	}
	for len(s) > 2 && s[1] == '-' {
		switch s[0] {
		case 'C', 'c':
			k.ctrl = true
		case 'M', 'm':
			k.alt = true
		case 'S', 's':
			k.shift = true
		default:
			return keySpec{}, false
		}
		s = s[2:]
	}
	if name, named := keyAliases[strings.ToLower(s)]; named {
		k.name = name
		return k, true
	}
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 || size != len(s) || r == utf8.RuneError {
		return keySpec{}, false
	}
	k.char = r
	return k, true
}
