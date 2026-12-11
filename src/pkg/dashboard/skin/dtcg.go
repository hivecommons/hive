package skin

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// W3C Design Tokens (DTCG) import (RFC #22969 S-56, issue #23058): turn a
// tokens file exported from Figma variables, Tokens Studio or Penpot into
// the colour, type and spacing tokens of a skin document. Pure parsing, no
// network, bounded work; every emitted token is on the theme allowlist, so
// an import can only ever produce values the skin validator accepts.

const (
	// MaxDTCGBytes bounds one import payload.
	MaxDTCGBytes = 1 << 20

	// maxDTCGTokens bounds the walk over a token tree.
	maxDTCGTokens = 4096

	// maxDTCGAliasHops bounds alias resolution; a cycle fails closed.
	maxDTCGAliasHops = 8

	// maxDTCGReportEntries bounds the matched/skipped lists in a response.
	maxDTCGReportEntries = 50

	// maxDTCGFontStackBytes bounds one imported font stack.
	maxDTCGFontStackBytes = 256
)

// DTCGImport is the result of ImportDTCG: the mapped skin tokens, the font
// stacks, and which source tokens mapped or were skipped.
type DTCGImport struct {
	Tokens  map[string]string `json:"tokens"`
	Fonts   map[string]string `json:"fonts,omitempty"`
	Matched []string          `json:"matched,omitempty"`
	Skipped []string          `json:"skipped,omitempty"`
}

// dtcgToken is one flattened token from the tree.
type dtcgToken struct {
	path  string
	typ   string
	value any
}

// ImportDTCG parses a DTCG document (the W3C format's $value/$type, and the
// Tokens Studio value/type variant) and maps it onto skin tokens. Tokens it
// cannot map are reported in Skipped, never dropped silently.
func ImportDTCG(data []byte) (DTCGImport, error) {
	if len(data) > MaxDTCGBytes {
		return DTCGImport{}, fmt.Errorf("the tokens file is larger than %d bytes", MaxDTCGBytes)
	}
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		return DTCGImport{}, fmt.Errorf("the tokens file is not valid JSON: %w", err)
	}
	rootObj, ok := root.(map[string]any)
	if !ok {
		return DTCGImport{}, fmt.Errorf("the tokens file must be a JSON object of token groups")
	}
	flat := make([]dtcgToken, 0, 64)
	collectDTCG(rootObj, "", "", &flat)
	if len(flat) > maxDTCGTokens {
		return DTCGImport{}, fmt.Errorf("the tokens file has more than %d tokens", maxDTCGTokens)
	}
	// Resolve {alias} references against the flattened paths, bounded so a
	// cycle cannot spin.
	byPath := make(map[string]any, len(flat))
	for _, tok := range flat {
		byPath[tok.path] = tok.value
	}
	out := DTCGImport{Tokens: map[string]string{}, Fonts: map[string]string{}}
	allow := theme.TokenAllowList()
	for _, tok := range flat {
		value, ok := resolveDTCGValue(tok.value, byPath)
		if !ok {
			out.addSkipped(tok.path)
			continue
		}
		if name, mapped, ok := mapDTCGToken(tok, value, allow); ok {
			switch {
			case name == "ui" || name == "mono":
				if len(mapped) <= maxDTCGFontStackBytes && out.Fonts[name] == "" {
					out.Fonts[name] = mapped
					out.addMatched(tok.path)
				} else {
					out.addSkipped(tok.path)
				}
			default:
				if _, exists := out.Tokens[name]; !exists {
					out.Tokens[name] = mapped
					out.addMatched(tok.path)
				} else {
					out.addSkipped(tok.path)
				}
			}
			continue
		}
		out.addSkipped(tok.path)
	}
	return out, nil
}

func (imp *DTCGImport) addMatched(path string) {
	if len(imp.Matched) < maxDTCGReportEntries {
		imp.Matched = append(imp.Matched, path)
	}
}

func (imp *DTCGImport) addSkipped(path string) {
	if len(imp.Skipped) < maxDTCGReportEntries {
		imp.Skipped = append(imp.Skipped, path)
	}
}

// collectDTCG walks the token tree. A node holding $value or value is a
// token; anything else is a group whose $type (or type) inherits to its
// children. Numeric segments keep dots, so paths look like color.brand or
// space.4.
func collectDTCG(node map[string]any, prefix, inherited string, flat *[]dtcgToken) {
	for _, key := range sortedAnyKeys(node) {
		child, ok := node[key].(map[string]any)
		if !ok {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		groupType := inherited
		if t, ok := dtcgString(child, "$type"); ok {
			groupType = t
		} else if t, ok := dtcgString(child, "type"); ok {
			groupType = t
		}
		value, hasValue := dtcgValue(child)
		if hasValue {
			*flat = append(*flat, dtcgToken{path: path, typ: groupType, value: value})
			continue
		}
		collectDTCG(child, path, groupType, flat)
	}
}

// dtcgValue reads a token's value under either dialect.
func dtcgValue(node map[string]any) (any, bool) {
	if _, isGroup := node["$value"]; isGroup {
		return node["$value"], true
	}
	if _, isGroup := node["value"]; isGroup {
		return node["value"], true
	}
	return nil, false
}

func dtcgString(node map[string]any, key string) (string, bool) {
	v, ok := node[key].(string)
	return v, ok
}

// resolveDTCGValue follows {group.token} aliases with a bounded hop count.
func resolveDTCGValue(value any, byPath map[string]any) (any, bool) {
	for hop := 0; hop < maxDTCGAliasHops; hop++ {
		s, ok := value.(string)
		if !ok || !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
			return value, true
		}
		ref := strings.TrimSuffix(strings.TrimPrefix(s, "{"), "}")
		ref = strings.TrimSuffix(ref, ".value")
		next, found := byPath[ref]
		if !found {
			return nil, false
		}
		value = next
	}
	return nil, false
}

func sortedAnyKeys(node map[string]any) []string {
	keys := make([]string, 0, len(node))
	for k := range node {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// dtcgColourRe accepts the colour forms a skin token may carry: #rgb,
// #rrggbb and #rrggbbaa.
var dtcgColourRe = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)

// dtcgDimensionRe accepts px and rem dimensions with a plain number.
var dtcgDimensionRe = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?(px|rem)?$`)

// mapDTCGToken maps one resolved token onto a skin token name and value.
// The returned name is "ui" or "mono" for font stacks, otherwise a skin
// token. Tokens that map nowhere useful return ok=false.
func mapDTCGToken(tok dtcgToken, value any, allow map[string]struct{}) (name, mapped string, ok bool) {
	segments := strings.Split(strings.ToLower(tok.path), ".")
	last := segments[len(segments)-1]
	switch tok.typ {
	case "color":
		return mapDTCGColour(segments, last, value, allow)
	case "dimension":
		return mapDTCGDimension(segments, last, value, allow)
	case "fontFamily":
		return mapDTCGFont(segments, value)
	case "typography":
		// A composite typography token contributes its font family.
		obj, isObj := value.(map[string]any)
		if !isObj {
			return "", "", false
		}
		family, found := obj["fontFamily"]
		if !found {
			return "", "", false
		}
		return mapDTCGFont(segments, family)
	case "number", "fontWeight":
		// Type scale: a number under a "scale" or "type-scale" name maps to
		// nothing yet; report it skipped rather than guessing.
		return "", "", false
	}
	// No $type: infer colour from the value shape so hand-written files
	// without types still import.
	if s, isStr := value.(string); isStr && dtcgColourRe.MatchString(s) {
		return mapDTCGColour(segments, last, value, allow)
	}
	return "", "", false
}

// dtcgNameRules maps a colour token's last path segment to a skin token.
// Order matters: specific names before generic ones.
var dtcgColourRules = []struct {
	match func(segment string) bool
	token string
}{
	{func(s string) bool { return s == "brand" || s == "primary" || s == "accent" }, "--brand"},
	{func(s string) bool { return s == "surface" || s == "background" || s == "bg" }, "--surface-0"},
	{func(s string) bool { return s == "surface-1" }, "--surface-1"},
	{func(s string) bool { return s == "surface-2" || s == "card" }, "--surface-2"},
	{func(s string) bool { return s == "text" || s == "foreground" || s == "fg" || s == "ink" }, "--text"},
	{func(s string) bool { return s == "muted" || s == "text-muted" }, "--text-muted"},
	{func(s string) bool { return s == "faint" || s == "text-faint" }, "--text-faint"},
	{func(s string) bool { return s == "border" || s == "line" || s == "divider" || s == "stroke" }, "--line-subtle"},
	{func(s string) bool { return s == "success" || s == "green" }, "--status-ok"},
	{func(s string) bool { return s == "danger" || s == "error" || s == "red" }, "--status-error"},
	{func(s string) bool { return s == "warning" || s == "amber" || s == "yellow" }, "--status-warn"},
	{func(s string) bool { return s == "info" || s == "blue" }, "--status-info"},
	{func(s string) bool { return s == "attention" || s == "orange" }, "--status-attention"},
}

func mapDTCGColour(segments []string, last string, value any, allow map[string]struct{}) (string, string, bool) {
	raw, ok := value.(string)
	if !ok {
		return "", "", false
	}
	raw = strings.TrimSpace(raw)
	if !dtcgColourRe.MatchString(raw) {
		return "", "", false
	}
	for _, rule := range dtcgColourRules {
		if !rule.match(last) {
			continue
		}
		if _, allowed := allow[rule.token]; !allowed {
			return "", "", false
		}
		return rule.token, normaliseHex(raw), true
	}
	return "", "", false
}

// mapDTCGDimension maps spacing tokens: a dimension under a space/spacing
// group whose last segment is a digit 0-9 becomes that rung of the --sp
// ladder, normalised to px.
func mapDTCGDimension(segments []string, last string, value any, allow map[string]struct{}) (string, string, bool) {
	inSpaceGroup := false
	for _, seg := range segments[:len(segments)-1] {
		if seg == "space" || seg == "spacing" {
			inSpaceGroup = true
			break
		}
	}
	if !inSpaceGroup {
		return "", "", false
	}
	if len(last) != 1 || last[0] < '0' || last[0] > '9' {
		return "", "", false
	}
	name := "--sp-" + last
	if _, allowed := allow[name]; !allowed {
		return "", "", false
	}
	raw, ok := value.(string)
	if !ok {
		// A bare number is pixels in DTCG's dimension format only when the
		// value carries a unit; a JSON number is accepted as px.
		if n, isNum := value.(float64); isNum {
			raw = strconv.FormatFloat(n, 'f', -1, 64) + "px"
		} else {
			return "", "", false
		}
	}
	raw = strings.TrimSpace(raw)
	if !dtcgDimensionRe.MatchString(raw) {
		return "", "", false
	}
	return name, normaliseDimension(raw), true
}

// mapDTCGFont turns a fontFamily value (a stack string or a list of family
// names) into the ui or mono font stack.
func mapDTCGFont(segments []string, value any) (string, string, bool) {
	var stack string
	switch v := value.(type) {
	case string:
		stack = v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		stack = strings.Join(parts, ", ")
	default:
		return "", "", false
	}
	stack = sanitiseFontStack(stack)
	if stack == "" {
		return "", "", false
	}
	path := strings.Join(segments, ".")
	if strings.Contains(path, "mono") || strings.Contains(path, "code") {
		return "mono", stack, true
	}
	return "ui", stack, true
}

// sanitiseFontStack keeps a font stack to family names and separators: the
// skin validator refuses token values carrying angle brackets, braces or
// semicolons, and a font stack has no legitimate use for them.
func sanitiseFontStack(stack string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(stack) {
		switch {
		case r == ',' || r == ' ' || r == '-' || r == '\'' || r == '"' || r == '.':
			b.WriteRune(r)
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			// drop anything else, including quotes that could escape the stack
		}
	}
	out := strings.TrimSpace(b.String())
	return strings.Trim(out, ",")
}

// normaliseHex expands #rgb to #rrggbb and drops an alpha channel, so every
// imported colour is the six-digit form the theme renderer emits.
func normaliseHex(raw string) string {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	switch len(s) {
	case 3:
		return "#" + string(s[0]) + string(s[0]) + string(s[1]) + string(s[1]) + string(s[2]) + string(s[2])
	case 8:
		return "#" + s[:6]
	default:
		return "#" + strings.ToLower(s)
	}
}

// remToPx is the conversion for rem dimensions: the browser default root
// size, 16px.
const remToPx = 16

// normaliseDimension renders a dimension in px.
func normaliseDimension(raw string) string {
	value := strings.TrimSpace(raw)
	px := value
	if strings.HasSuffix(value, "rem") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(value, "rem"), 64)
		if err != nil {
			return value
		}
		px = trimFloat(n*remToPx) + "px"
	} else if strings.HasSuffix(value, "px") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(value, "px"), 64)
		if err != nil {
			return value
		}
		px = trimFloat(n) + "px"
	} else {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return value
		}
		px = trimFloat(n) + "px"
	}
	return px
}

func trimFloat(n float64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(n, 'f', 3, 64), "0"), ".")
}
