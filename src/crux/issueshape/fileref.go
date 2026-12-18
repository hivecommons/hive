package issueshape

import "strings"

// FileReferenceMessage is the refusal every comment path gives for a body
// that FileReferenceBody flags. bin/gh-wrapper.sh carries the same text.
const FileReferenceMessage = "body looks like a file reference; `-f` posts it literally, use `-F` or `--body-file`."

// FileReferenceBody reports whether body is nothing but one `@token` that
// names a file rather than a person (hivecommons/hive#20789).
//
// `gh api -f body=@reply.md` posts the literal string "@reply.md"; only `-F`
// reads the file. An agent that wrote its reply to a file and passed the name
// that way posted the filename as its whole comment. A lone `@username` (or
// any body with whitespace inside it) is ordinary text and passes; a single
// `@token` containing `.` or `/` does not. Leading and trailing whitespace is
// ignored. The filesystem half of the check (a token naming an existing file)
// lives only in bin/gh-wrapper.sh, which runs where the agent's files are.
func FileReferenceBody(body string) bool {
	t := strings.TrimSpace(body)
	if len(t) < 2 || t[0] != '@' {
		return false
	}
	if strings.ContainsAny(t, " \t\r\n\v\f") {
		return false
	}
	return strings.ContainsAny(t[1:], "./")
}
