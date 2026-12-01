package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/prosefilter"
)

// Bot slash commands in agent writes through the egress proxy
// (hivecommons/hive#20584).
//
// An agent that posts with `gh` writes under the hive's own account, so a line
// in its text shaped like a bot slash command (`/lgtm`, `/approve`, `/hold`,
// `/retest`, `/hive decision`, ...) would be obeyed by Prow, or trusted by the
// hive's dashboard-approval parser (ParsePRApprovalCommandComment), as a
// command from the hive. The relays already escape such lines in the text
// they post (#20580); this applies the same rule
// (prosefilter.NeutralizeSlashCommands) to the agent's own writes:
//
//   - REST: the `body` field at any depth of a JSON write (issue, PR, review,
//     review comment, issue comment), never `title` or `message`.
//   - GraphQL: in a mutation document that names a mutation carrying issue,
//     PR, review or comment text (graphQLProseMutations), every string in the
//     variables, whatever the variable is called, and every string literal
//     inlined in the query text.
//
// Unlike the dash and attribution rewrites this is a security boundary, so it
// has no switch and fails closed where those forward unchanged: on an issue or
// PR REST path, or the GraphQL endpoint, it ignores the declared Content-Type
// (GitHub parses a JSON body whatever the header says), and a content-encoded
// or oversized body there is refused rather than forwarded unread. Linear runs
// no command bots and is left alone.

// errSlashCommandUncheckable is matched (errors.Is) by every
// slashCommandUncheckableError: a write the escape must read but cannot, on an
// issue, PR or GraphQL path. The caller answers it with the error's status and
// closes the connection, never forwarding the body.
var errSlashCommandUncheckable = errors.New("agent write body cannot be checked for bot slash commands")

// slashCommandUncheckableError says why a write was refused and which HTTP
// status the agent gets for it.
type slashCommandUncheckableError struct {
	status int
	reason string
}

func (e *slashCommandUncheckableError) Error() string {
	return errSlashCommandUncheckable.Error() + ": " + e.reason
}

func (e *slashCommandUncheckableError) Is(target error) bool {
	return target == errSlashCommandUncheckable
}

// The refusals of an uncheckable issue, PR or GraphQL write.
var (
	errSlashCommandEncoded = &slashCommandUncheckableError{http.StatusUnsupportedMediaType,
		"a content-encoded body is not accepted on issue, PR or GraphQL writes; send it uncompressed"}
	errSlashCommandTooLarge = &slashCommandUncheckableError{http.StatusRequestEntityTooLarge,
		"the body is larger than the proxy reads on issue, PR or GraphQL writes"}
	errSlashCommandNotJSON = &slashCommandUncheckableError{http.StatusBadRequest,
		"the body is not a single JSON document; send plain JSON"}
)

// slashCommandRefusalResponse is what the agent gets for an uncheckable
// write. The connection is closed after it, as the body was not read whole.
func slashCommandRefusalResponse(err error) *http.Response {
	status, reason := http.StatusBadRequest, err.Error()
	var e *slashCommandUncheckableError
	if errors.As(err, &e) {
		status, reason = e.status, e.Error()
	}
	resp := &http.Response{
		StatusCode: status,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("hive proxy: " + reason + "\n")),
		Close:      true,
	}
	resp.Header.Set("Content-Type", "text/plain")
	resp.Header.Set("X-Hive-Proxy-Blocked", "true")
	return resp
}

// mayHoldSlashCommandJSON reports whether a body could hold a slash in a JSON
// string: raw, as `\/`, or as a \u escape.
func mayHoldSlashCommandJSON(body []byte) bool {
	return bytes.Contains(body, []byte("/")) || bytes.Contains(body, []byte(`\u`))
}

// slashCommandRESTKeys are the REST JSON fields a command bot reads: issue, PR,
// review and comment bodies.
var slashCommandRESTKeys = prosefilter.Keys{"body": prosefilter.Prose}

// slashCommandStrictPathRe matches the REST paths whose text Prow and the
// hive's parsers read as commands: issues, pull requests and everything under
// them (comments, reviews, review comments), by owner/name or by repository
// id, with or without a GitHub Enterprise /api/v3 prefix.
var slashCommandStrictPathRe = regexp.MustCompile(`(^|/)(repos/[^/]+/[^/]+|repositories/[0-9]+)/(issues|pulls)(/|$)`)

// slashCommandStrictPath reports whether a write to path must have its
// commands escaped whatever its Content-Type, and refused when unreadable.
func slashCommandStrictPath(path string) bool {
	return IsGraphQLPath(path) || slashCommandStrictPathRe.MatchString(path)
}

// slashCommandEscapeApplies reports whether an agent write to a GitHub host is
// one the escape reads, and whether it is a strict one (see
// slashCommandStrictPath).
func slashCommandEscapeApplies(req *http.Request, jsonContentType bool) (applies, strict bool) {
	strict = slashCommandStrictPath(req.URL.Path)
	return strict || jsonContentType, strict
}

// contentEncoded reports whether the body carries a non-identity
// Content-Encoding the escape cannot read.
func contentEncoded(req *http.Request) bool {
	enc := strings.TrimSpace(req.Header.Get("Content-Encoding"))
	return enc != "" && !strings.EqualFold(enc, "identity")
}

// neutralizeSlashCommandBody returns a GitHub REST or GraphQL body with every
// command-shaped line of its issue, PR, review or comment text escaped, and
// what changed.
func neutralizeSlashCommandBody(path string, body []byte) ([]byte, prosefilter.Stats) {
	if IsGraphQLPath(path) {
		return neutralizeGraphQLSlashCommands(body)
	}
	return prosefilter.NeutralizeSlashCommandsJSON(body, slashCommandRESTKeys)
}

// neutralizeGraphQLSlashCommands escapes commands in a GitHub mutation that
// carries issue, PR, review or comment text: in every string of its variables
// and in every string literal of its query text.
func neutralizeGraphQLSlashCommands(body []byte) ([]byte, prosefilter.Stats) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, prosefilter.Stats{}
	}
	var query string
	if json.Unmarshal(obj["query"], &query) != nil || !isGitHubGraphQLMutation(query) || !selectsProseMutation(query) {
		return body, prosefilter.Stats{}
	}
	var st prosefilter.Stats
	if rawVars, ok := obj["variables"]; ok {
		vars, vst := prosefilter.NeutralizeSlashCommandsJSONAll(rawVars)
		if vst.Fields > 0 {
			obj["variables"] = vars
			st.Fields += vst.Fields
			st.SlashCommands += vst.SlashCommands
		}
	}
	if q, fields, lines := neutralizeGraphQLLiterals(query); fields > 0 {
		raw, err := marshalJSONNoEscape(q)
		if err != nil {
			return body, prosefilter.Stats{}
		}
		obj["query"] = raw
		st.Fields += fields
		st.SlashCommands += lines
	}
	if st.Fields == 0 {
		return body, prosefilter.Stats{}
	}
	out, err := marshalJSONNoEscape(obj)
	if err != nil {
		return body, prosefilter.Stats{}
	}
	return out, st
}

// marshalJSONNoEscape is json.Marshal without HTML escaping.
func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// neutralizeGraphQLLiterals escapes commands inside the string literals of a
// GraphQL document (`addComment(input: {body: "/approve"})`), skipping
// comments. A block string keeps its form, with a literal backslash inserted
// before the slash; a regular string whose value changed is re-encoded as a
// JSON-style string, which GraphQL reads the same way. It returns the
// document, the literals changed and the lines escaped. A literal it cannot
// decode is left as is: GitHub refuses the same document as malformed.
func neutralizeGraphQLLiterals(query string) (string, int, int) {
	var b strings.Builder
	fields, lines := 0, 0
	last := 0
	for i := 0; i < len(query); {
		switch c := query[i]; {
		case c == '#':
			for i < len(query) && query[i] != '\n' && query[i] != '\r' {
				i++
			}
		case c == '"':
			end, ok := skipGraphQLString(query, i)
			if !ok {
				i = len(query)
				continue
			}
			lit := query[i:end]
			if repl, n := neutralizeGraphQLLiteral(lit); n > 0 {
				b.WriteString(query[last:i])
				b.WriteString(repl)
				last = end
				fields++
				lines += n
			}
			i = end
		default:
			i++
		}
	}
	if fields == 0 {
		return query, 0, 0
	}
	b.WriteString(query[last:])
	return b.String(), fields, lines
}

// neutralizeGraphQLLiteral returns one string literal (quotes included) with
// its commands escaped, and how many lines it escaped.
func neutralizeGraphQLLiteral(lit string) (string, int) {
	if strings.HasPrefix(lit, `"""`) && len(lit) >= 6 {
		inner := lit[3 : len(lit)-3]
		clean, n := prosefilter.NeutralizeSlashCommandsCounted(inner)
		if n == 0 {
			return lit, 0
		}
		return `"""` + clean + `"""`, n
	}
	value, ok := decodeGraphQLString(lit)
	if !ok {
		return lit, 0
	}
	clean, n := prosefilter.NeutralizeSlashCommandsCounted(value)
	if n == 0 {
		return lit, 0
	}
	raw, err := marshalJSONNoEscape(clean)
	if err != nil {
		return lit, 0
	}
	return string(raw), n
}

// decodeGraphQLString returns the value of a regular (single-quote) GraphQL
// string literal, quotes included: the escapes \" \\ \/ \b \f \n \r \t,
// \uXXXX (surrogate pairs joined) and \u{X...}.
func decodeGraphQLString(lit string) (string, bool) {
	if len(lit) < 2 || lit[0] != '"' || lit[len(lit)-1] != '"' {
		return "", false
	}
	s := lit[1 : len(lit)-1]
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c != '\\' {
			if c == '\n' || c == '\r' {
				return "", false
			}
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(s) {
			return "", false
		}
		switch s[i+1] {
		case '"', '\\', '/':
			b.WriteByte(s[i+1])
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, width, ok := decodeGraphQLUnicodeEscape(s[i:])
			if !ok {
				return "", false
			}
			if utf16.IsSurrogate(r) {
				r2, width2, ok2 := decodeGraphQLUnicodeEscape(s[i+width:])
				if !ok2 {
					return "", false
				}
				r = utf16.DecodeRune(r, r2)
				width += width2
			}
			b.WriteRune(r)
			i += width
			continue
		default:
			return "", false
		}
		i += 2
	}
	return b.String(), true
}

// graphQLHexEscapeLen is the number of hex digits in a fixed \uXXXX escape.
const graphQLHexEscapeLen = 4

// decodeGraphQLUnicodeEscape reads a \uXXXX or \u{X...} escape at the start of
// s and returns its code point and width in bytes.
func decodeGraphQLUnicodeEscape(s string) (rune, int, bool) {
	if len(s) < 3 || s[0] != '\\' || s[1] != 'u' {
		return 0, 0, false
	}
	if s[2] == '{' {
		end := strings.IndexByte(s, '}')
		if end < 4 {
			return 0, 0, false
		}
		r, ok := hexRune(s[3:end])
		if !ok {
			return 0, 0, false
		}
		return r, end + 1, true
	}
	if len(s) < 2+graphQLHexEscapeLen {
		return 0, 0, false
	}
	r, ok := hexRune(s[2 : 2+graphQLHexEscapeLen])
	if !ok {
		return 0, 0, false
	}
	return r, 2 + graphQLHexEscapeLen, true
}

const (
	// hexLetterValue is the value of hex digit a/A.
	hexLetterValue = 10
	// hexDigitBits is the number of bits one hex digit carries.
	hexDigitBits = 4
)

// hexRune parses a non-empty run of hex digits as a code point no greater
// than utf8.MaxRune, without an integer-width conversion.
func hexRune(digits string) (rune, bool) {
	if digits == "" {
		return 0, false
	}
	var r rune
	for i := 0; i < len(digits); i++ {
		var d rune
		switch c := digits[i]; {
		case c >= '0' && c <= '9':
			d = rune(c - '0')
		case c >= 'a' && c <= 'f':
			d = rune(c-'a') + hexLetterValue
		case c >= 'A' && c <= 'F':
			d = rune(c-'A') + hexLetterValue
		default:
			return 0, false
		}
		r = r<<hexDigitBits | d
		if r > utf8.MaxRune {
			return 0, false
		}
	}
	return r, true
}
