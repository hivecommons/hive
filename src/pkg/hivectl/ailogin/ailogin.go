// Package ailogin drives AI-tool sign-in flows for `hivectl ai-login`
// (hivecommons/hive#24542). A client that cannot present a terminal — a
// desktop app such as Forager — still needs to sign a tool in through a
// browser link; hivectl runs the tool's own login flow with pipes instead of
// a TTY, reports the link as JSON lines, and forwards the pasted sign-in code
// without ever printing it.
//
// The Claude Code driver wraps `claude auth login`, which works without a
// terminal: it prints the OAuth URL on stdout (wrapped in an OSC-8 hyperlink)
// and reads the pasted code from stdin. Credentials land in
// ~/.claude/.credentials.json — exactly the file the contributor relay
// launcher stages from (access token only, bin/claude-login-restage.sh), so
// no credential plumbing of our own is involved and the container keeps
// never seeing a refresh token.
package ailogin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Schema identifies the JSONL event stream `hivectl ai-login` emits. It rides
// on the first event so a client can version the stream before acting on it.
const Schema = "hive.ai_login/v1"

// Event names of the stream.
const (
	EventOpenURL  = "open_url"  // open the URL in a browser
	EventNeedCode = "need_code" // the flow wants the pasted code; send it on stdin
	EventDone     = "done"      // final event: ok carries the outcome
)

// Sign-in states reported by Status.
const (
	StateSignedIn  = "signed_in"
	StateExpiring  = "expiring"
	StateExpired   = "expired"
	StateSignedOut = "signed_out"
)

const (
	// claudeExpiringWindow matches the launcher's re-stage warning lead
	// (HIVE_CLAUDE_RESTAGE_WARN_SECONDS, default 600s): a token strictly
	// inside this window of its expiry is "expiring" so a client can warn
	// before the relay hits the login wall; a token with exactly the window
	// left is still "signed_in".
	claudeExpiringWindow = 10 * time.Minute

	// scanBufferKeep is the initial capacity of the child-output scan buffer;
	// the login flow's preamble (URL and code prompt) fits well inside it.
	scanBufferKeep = 8 * 1024

	// stderrTailLen bounds how much of the child's stderr is kept for error
	// details; login failures are identified by their fixed summaries.
	stderrTailLen = 512
)

// claudeCodePrompt is the marker `claude auth login` prints (no trailing
// newline) when it waits for the pasted sign-in code.
const claudeCodePrompt = "Paste code here"

// claudeAuthorizeURL matches the OAuth URL in `claude auth login` output.
// The URL appears twice — once as the parameter of the OSC-8 hyperlink
// escape (terminated by BEL, 0x07) and once as its visible text (terminated
// by the closing ESC) — so the character class excludes all C0 controls and
// DEL and both occurrences yield the same string. Every match is therefore
// followed by a control byte; Run requires that terminator before emitting,
// because a match ending at the read buffer's edge may be cut mid-URL. Only
// the URL is captured; it is the browser link the contract asks for, not a
// credential.
var claudeAuthorizeURL = regexp.MustCompile(`https://claude\.ai/oauth/authorize\?[^\x00-\x1f\x7f\s]+`)

// Event is one JSON line of the ai-login stream. The schema field rides on
// the first event only, matching the documented contract; zero fields are
// omitted so each line says only what its event needs.
type Event struct {
	Schema    string `json:"schema,omitempty"`
	Event     string `json:"event"`
	URL       string `json:"url,omitempty"`        // open_url
	OK        *bool  `json:"ok,omitempty"`         // done
	Account   string `json:"account,omitempty"`    // done
	ExpiresAt string `json:"expires_at,omitempty"` // done, RFC 3339
	Error     string `json:"error,omitempty"`      // done on failure
}

// ClaudeStatus is the machine-readable answer to "can a relay run with this
// login yet" (hivecommons/hive#24542): it describes the host-side Claude Code
// login the launcher stages from, not whatever a Keychain might hold.
type ClaudeStatus struct {
	Tool        string `json:"tool"`
	SignedIn    bool   `json:"signed_in"`
	State       string `json:"state"` // signed_in, expiring, expired, signed_out
	Account     string `json:"account,omitempty"`
	ExpiresAt   string `json:"expires_at,omitempty"` // RFC 3339; empty when not recorded
	Refreshable bool   `json:"refreshable,omitempty"`
}

// ClaudeLoginResult is the outcome of a completed login run.
type ClaudeLoginResult struct {
	OK        bool
	Account   string
	ExpiresAt string // RFC 3339; empty when the credential records no expiry
}

// LoginError reports a failed login run. Summary is safe for the JSON stream
// (fixed wording, never child output); Detail carries the child's stderr tail
// for the operator's terminal only, scrubbed of the pasted sign-in code (see
// scrubCode).
type LoginError struct {
	Summary string
	Detail  string
}

// redactedCode replaces the pasted sign-in code in any detail Run returns.
const redactedCode = "[REDACTED]"

// scrubCode removes the pasted sign-in code from child-output detail. The
// child may echo a rejected code on its stderr, and the caller's
// RedactTokens matches token shapes, not OAuth codes, so Run scrubs the value
// it forwarded before any Detail leaves this package. The contract — the
// pasted code is never printed — holds for stderr as well as the stream.
//
// Exact matching alone is not enough, so three forms are scrubbed:
//   - the exact value, wherever it appears;
//   - a percent-encoded echo (the child may print the code URL-escaped);
//   - a code cut by the stderr tail's bounded window: tailBuffer keeps only
//     the last stderrTailLen bytes, so a code straddling the cut survives as
//     a suffix of itself at the very start of the detail.
//
// Detail reaches only the operator's terminal, so over-scrubbing a partial
// prefix is safe; leaving one is not.
func scrubCode(detail, code string) string {
	if code == "" {
		return detail
	}
	detail = strings.ReplaceAll(detail, code, redactedCode)
	if escaped := url.QueryEscape(code); escaped != code {
		detail = strings.ReplaceAll(detail, escaped, redactedCode)
	}
	// The tail window can only cut at the detail's start: try the code's
	// proper suffixes as prefixes of the detail, longest first.
	for i := 1; i < len(code); i++ {
		if strings.HasPrefix(detail, code[i:]) {
			return redactedCode + detail[len(code)-i:]
		}
	}
	return detail
}

func (e *LoginError) Error() string {
	if e.Detail == "" {
		return e.Summary
	}
	return e.Summary + ": " + e.Detail
}

// ClaudeLogin drives Claude Code's sign-in on the host and reads its
// credential state. The zero value is not usable; build it with
// DefaultClaudeLogin or fill every field (tests do).
type ClaudeLogin struct {
	// Binary is the claude CLI to run. Empty means resolve "claude" on PATH.
	Binary string
	// CredentialsPath is the login file the relay launcher stages from:
	// the host's ~/.claude/.credentials.json.
	CredentialsPath string
	// AccountPath is Claude Code's config holding the signed-in account:
	// the host's ~/.claude.json.
	AccountPath string
	// Now reports the current time; nil means time.Now.
	Now func() time.Time
}

// DefaultClaudeLogin points at the host's real Claude Code: the claude CLI
// on PATH and the credential/config files under the user's home directory —
// the same locations the contributor relay launcher stages from, so a login
// made here is the login a relay runs with.
func DefaultClaudeLogin() (*ClaudeLogin, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("locate the home directory for Claude Code credentials: %w", err)
	}
	return &ClaudeLogin{
		CredentialsPath: filepath.Join(home, ".claude", ".credentials.json"),
		AccountPath:     filepath.Join(home, ".claude.json"),
		Now:             time.Now,
	}, nil
}

func (c *ClaudeLogin) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// claudeCredentialsFile is the on-disk shape of ~/.claude/.credentials.json.
// Token values are read for presence and expiry only and are never returned
// or logged.
type claudeCredentialsFile struct {
	ClaudeAiOauth struct {
		AccessToken           string `json:"accessToken"`
		ExpiresAt             int64  `json:"expiresAt"` // ms epoch; 0 = not recorded
		RefreshToken          string `json:"refreshToken"`
		RefreshTokenExpiresAt int64  `json:"refreshTokenExpiresAt"`
	} `json:"claudeAiOauth"`
}

// claudeAccountFile is the on-disk shape of ~/.claude.json, trimmed to the
// signed-in account identity.
type claudeAccountFile struct {
	OAuthAccount struct {
		EmailAddress string `json:"emailAddress"`
	} `json:"oauthAccount"`
}

// Run executes `claude auth login` with pipes instead of a terminal, emitting
// open_url when the flow prints its browser link and need_code when it waits
// for the pasted code. The code itself is read from codeIn and forwarded to
// the child's stdin; it is never echoed, logged or put on a command line. A
// child that ends before a code was sent ends the run too, with the child's
// own outcome.
//
// Run emits only open_url and need_code. The CALLER emits the final done
// event from the returned result, so the stream's last line is produced in
// one place. Run returns a non-nil error whenever the login did not succeed.
func (c *ClaudeLogin) Run(ctx context.Context, codeIn io.Reader, emit func(Event) error) (ClaudeLoginResult, error) {
	binary := c.Binary
	if binary == "" {
		var err error
		binary, err = exec.LookPath("claude")
		if err != nil {
			return ClaudeLoginResult{}, &LoginError{
				Summary: "the claude CLI was not found on PATH; install Claude Code (npm i -g @anthropic-ai/claude-code) and retry",
			}
		}
	}

	// The child's argv carries no secret — only "auth login". The sign-in
	// code travels on the child's stdin pipe, never on a command line.
	command := exec.CommandContext(ctx, binary, "auth", "login")
	// claude opens a sign-in page of its own beside the link it prints. The
	// client opens that link, so a second page is only a wrong turn: claude
	// runs $BROWSER to open one, and `true` opens nothing.
	command.Env = append(os.Environ(), "BROWSER=true")
	childStdin, err := command.StdinPipe()
	if err != nil {
		return ClaudeLoginResult{}, &LoginError{Summary: "could not open the login flow's stdin", Detail: err.Error()}
	}
	childStdout, err := command.StdoutPipe()
	if err != nil {
		return ClaudeLoginResult{}, &LoginError{Summary: "could not open the login flow's stdout", Detail: err.Error()}
	}
	var stderrTail tailBuffer
	command.Stderr = &stderrTail
	if err := command.Start(); err != nil {
		return ClaudeLoginResult{}, &LoginError{Summary: "could not start the claude CLI", Detail: err.Error()}
	}

	// waited guards the single command.Wait(): every return path below either
	// lets the final Wait run or reaps an early exit, so the child never
	// lingers as a zombie whatever happens to the flow.
	waited := false
	wait := func() error {
		if waited {
			return nil
		}
		waited = true
		return command.Wait()
	}
	// forwardedCode holds the pasted sign-in code after it is handed to the
	// child, so every failure detail built below can scrub it.
	var forwardedCode string
	fail := func(summary, detail string) (ClaudeLoginResult, error) {
		if command.Process != nil && command.ProcessState == nil {
			_ = command.Process.Kill()
		}
		_ = wait()
		return ClaudeLoginResult{}, &LoginError{Summary: summary, Detail: scrubCode(detail, forwardedCode)}
	}

	urlFound := ""
	sentURL := false
	sentNeedCode := false
	scan := make([]byte, 0, scanBufferKeep)
	buffer := make([]byte, 4096)
	for {
		n, readErr := childStdout.Read(buffer)
		// Once both markers are seen the buffer has no further use and
		// stops growing: the rest of the flow is drained unread, so a chatty
		// child cannot grow it without bound. Before that, nothing is
		// trimmed — a cut through a marker would lose it, and
		// `claude auth login` prints both within its first bytes.
		if n > 0 && !(sentURL && sentNeedCode) {
			scan = append(scan, buffer[:n]...)
			if !sentURL {
				// The URL is emitted only once its terminator has arrived.
				// The regex's character class stops at controls and
				// whitespace, so a match ending before the end of the buffer
				// is followed by its terminator (the OSC-8 pair's BEL or
				// closing ESC); a match running to the buffer's end may be
				// cut mid-URL by the read boundary, so it waits for more
				// output — except on the stream's final read, where what is
				// buffered is all there will ever be.
				if loc := claudeAuthorizeURL.FindIndex(scan); loc != nil && (loc[1] < len(scan) || readErr != nil) {
					urlFound = string(scan[loc[0]:loc[1]])
					sentURL = true
					if err := emit(Event{Event: EventOpenURL, URL: urlFound}); err != nil {
						return fail("could not write the sign-in event stream", err.Error())
					}
				}
			}
			if !sentNeedCode && strings.Contains(string(scan), claudeCodePrompt) {
				sentNeedCode = true
				if err := emit(Event{Event: EventNeedCode}); err != nil {
					return fail("could not write the sign-in event stream", err.Error())
				}
				// Read one line from the client and hand it to the child,
				// while the human is away at the browser: the read runs in
				// its own goroutine so an interrupt (ctx done) kills the
				// child instead of blocking on stdin. The code is forwarded
				// and dropped; it never reaches an event, a log line or a
				// command line.
				type codeLine struct {
					code string
					err  error
				}
				codeCh := make(chan codeLine, 1)
				go func() {
					code, err := readCodeLine(codeIn)
					codeCh <- codeLine{code: code, err: err}
				}()
				// The child can end without a code: `claude auth login` also
				// answers on localhost, and a page approved there signs in
				// and exits. Its output is read to the end from here on (the
				// link is always printed before this prompt), so the end of
				// the output is the end of the child.
				ended := make(chan struct{})
				go func() {
					_, _ = io.Copy(io.Discard, childStdout)
					close(ended)
				}()
				select {
				case line := <-codeCh:
					if line.err != nil || line.code == "" {
						return fail("the sign-in code was not provided on stdin after need_code", "")
					}
					forwardedCode = line.code
					// A failed write is not a failed login: claude may have
					// signed in through its own page and exited just before.
					// Its exit status and the credentials check below decide.
					_, _ = io.WriteString(childStdin, line.code+"\n")
				case <-ended:
				case <-ctx.Done():
					if command.Process != nil && command.ProcessState == nil {
						_ = command.Process.Kill()
					}
					_ = wait()
					return ClaudeLoginResult{}, ctx.Err()
				}
				_ = childStdin.Close()
				<-ended
				readErr = io.EOF
			}
		}
		if readErr != nil {
			break
		}
	}

	waitErr := wait()
	if ctx.Err() != nil {
		return ClaudeLoginResult{}, ctx.Err()
	}
	// The tail is scrubbed on its own, before joining: the 512-byte window
	// can cut into a code echo, and the cut suffix must be scrubbed at the
	// tail's start, not wherever the join happens to place it.
	scrubbedTail := scrubCode(stderrTail.suffix(), forwardedCode)
	if waitErr != nil {
		return ClaudeLoginResult{}, &LoginError{
			Summary: "claude auth login did not complete",
			Detail:  joinDetail(waitErr.Error(), scrubbedTail),
		}
	}
	if !sentURL {
		return ClaudeLoginResult{}, &LoginError{
			Summary: "the login flow finished without printing a sign-in URL",
			Detail:  scrubbedTail,
		}
	}
	// A green exit from the child is not yet a login the relay can stage:
	// confirm the host-side credential exists — the same check --status
	// makes — so done ok:true is never emitted without it. Otherwise a
	// Keychain-only host would read signed_out right after a run that
	// claimed success.
	if st := c.Status(); !st.SignedIn {
		return ClaudeLoginResult{}, &LoginError{
			Summary: "claude auth login completed but left no host credentials file the relay launcher can stage",
			Detail:  scrubbedTail,
		}
	}

	result := ClaudeLoginResult{OK: true}
	if credentials, err := c.readCredentials(); err == nil {
		result.ExpiresAt = formatExpiry(credentials.ClaudeAiOauth.ExpiresAt)
	}
	result.Account = c.readAccount()
	return result, nil
}

// Status classifies the host's Claude Code login for first-run checks and the
// login hold: signed_in, expiring (inside the launcher's warning window),
// expired, or signed_out when there is no login the launcher could stage.
// A missing or unreadable credential file is signed_out, not an error — for
// the relay the two mean the same thing: nothing to stage.
func (c *ClaudeLogin) Status() ClaudeStatus {
	status := ClaudeStatus{Tool: "claude", State: StateSignedOut}
	credentials, err := c.readCredentials()
	if err != nil || credentials.ClaudeAiOauth.AccessToken == "" {
		return status
	}
	status.Account = c.readAccount()
	status.Refreshable = credentials.ClaudeAiOauth.RefreshToken != ""
	expiresAt := credentials.ClaudeAiOauth.ExpiresAt
	if expiresAt > 0 {
		status.ExpiresAt = formatExpiry(expiresAt)
	}
	now := c.now()
	switch {
	case expiresAt == 0:
		status.SignedIn = true
		status.State = StateSignedIn
	case expiresAt <= now.UnixMilli():
		status.State = StateExpired
	case expiresAt < now.Add(claudeExpiringWindow).UnixMilli():
		status.SignedIn = true
		status.State = StateExpiring
	default:
		status.SignedIn = true
		status.State = StateSignedIn
	}
	return status
}

func (c *ClaudeLogin) readCredentials() (claudeCredentialsFile, error) {
	var credentials claudeCredentialsFile
	data, err := os.ReadFile(c.CredentialsPath)
	if err != nil {
		return credentials, err
	}
	if err := json.Unmarshal(data, &credentials); err != nil {
		return credentials, err
	}
	return credentials, nil
}

func (c *ClaudeLogin) readAccount() string {
	data, err := os.ReadFile(c.AccountPath)
	if err != nil {
		return ""
	}
	var account claudeAccountFile
	if err := json.Unmarshal(data, &account); err != nil {
		return ""
	}
	return account.OAuthAccount.EmailAddress
}

// formatExpiry renders a millisecond epoch as RFC 3339, or "" when the value
// does not record an expiry (0).
func formatExpiry(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// readCodeLine reads one trimmed line from the client's stdin. The value is
// used only as the child's next stdin line.
func readCodeLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	code := strings.TrimSpace(line)
	if err != nil && code == "" {
		return "", err
	}
	return code, nil
}

// joinDetail composes an error detail from a wait error and a stderr tail.
func joinDetail(parts ...string) string {
	joined := ""
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if joined == "" {
			joined = part
		} else {
			joined += "; " + part
		}
	}
	return joined
}

// tailBuffer keeps the last stderrTailLen bytes written to it, for error
// details. It never holds a full transcript, and its contents reach only the
// operator's terminal — never the JSON stream.
type tailBuffer struct {
	buf [stderrTailLen]byte
	n   int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	if len(p) >= stderrTailLen {
		copy(t.buf[:], p[len(p)-stderrTailLen:])
		t.n = stderrTailLen
		return len(p), nil
	}
	keep := stderrTailLen - len(p)
	if t.n > keep {
		copy(t.buf[:], t.buf[t.n-keep:t.n])
		t.n = keep
	}
	copy(t.buf[t.n:], p)
	t.n += len(p)
	return len(p), nil
}

func (t *tailBuffer) suffix() string {
	if t.n == 0 {
		return ""
	}
	return string(t.buf[:t.n])
}
