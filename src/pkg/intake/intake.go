// Package intake turns an operator's chat message into a GitHub issue filed
// by the hive (hivecommons/hive#25186). The core is transport-agnostic: a
// transport (Discord first; Slack or a plain webhook later) hands Handle one
// Message carrying its own channel and message ids, and gets back what to say
// in reply. Nothing here knows how Discord threads work, and nothing here
// names a repository, channel or user: every binding comes from the caller's
// configuration.
//
// Handle fails closed at every gate. A sender outside the operator set is
// refused and logged, never filed and never answered (the channel must not
// become an oracle for who is allowed). A channel with no binding, an empty
// message or one whose first line cannot be a title is rejected without
// filing. A redelivered message id is a no-op that reports the issue filed the
// first time.
package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Message is one inbound message from a transport.
type Message struct {
	// Transport names the surface ("discord"); it keys idempotency with ID
	// and is written to the issue's provenance.
	Transport string
	// ChannelID selects the Binding. ID is the transport's message id and
	// must be stable across redeliveries.
	ChannelID string
	ID        string
	// SenderID is the transport identity the operator gate checks;
	// SenderName is only for provenance and may be empty.
	SenderID   string
	SenderName string
	Timestamp  time.Time
	Text       string
}

// Binding maps a channel to the repository its messages file into. Labels is
// what the issue carries in addition to the hive's provenance label; the
// caller resolves defaults (the project's admit labels) before building it.
type Binding struct {
	Repo   string
	Labels []string
}

// Draft is the issue the service asks the Filer to create.
type Draft struct {
	Repo   string
	Title  string
	Body   string
	Labels []string
}

// Filed is what the Filer reports back.
type Filed struct {
	Number int
	URL    string
	// AlreadyExisted is set when the filer reused an open issue with the
	// same title instead of creating one.
	AlreadyExisted bool
}

// Filer is the seam to the hive's one issue-create path. The production
// implementation is GitHubFiler.
type Filer interface {
	FileIssue(ctx context.Context, d Draft) (Filed, error)
}

// SeenStore records which transport message ids have already filed an issue.
// Implementations must be safe for concurrent use.
type SeenStore interface {
	// Lookup returns the issue a message id filed, if any.
	Lookup(key string) (Filed, bool)
	// Record remembers that key filed issue.
	Record(key string, issue Filed)
}

// MemorySeen is an in-process SeenStore.
type MemorySeen struct {
	mu   sync.Mutex
	seen map[string]Filed
}

// NewMemorySeen returns an empty MemorySeen.
func NewMemorySeen() *MemorySeen { return &MemorySeen{seen: map[string]Filed{}} }

func (m *MemorySeen) Lookup(key string) (Filed, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.seen[key]
	return f, ok
}

func (m *MemorySeen) Record(key string, issue Filed) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen[key] = issue
}

// Outcome classifies what Handle did with a message.
type Outcome int

const (
	// OutcomeFiled: a new issue was created.
	OutcomeFiled Outcome = iota
	// OutcomeReplayed: this message id already filed an issue; nothing was
	// created and Result.Issue is the earlier one.
	OutcomeReplayed
	// OutcomeRefused: the sender is not an operator. Nothing is filed and
	// Result.Reply is empty on purpose.
	OutcomeRefused
	// OutcomeRejected: the message cannot become an issue (no binding for
	// the channel, empty text, unusable title). Result.Reply tells the
	// operator why.
	OutcomeRejected
	// OutcomeFailed: the filer returned an error; the message id is not
	// recorded so a redelivery retries.
	OutcomeFailed
)

func (o Outcome) String() string {
	switch o {
	case OutcomeFiled:
		return "filed"
	case OutcomeReplayed:
		return "replayed"
	case OutcomeRefused:
		return "refused"
	case OutcomeRejected:
		return "rejected"
	case OutcomeFailed:
		return "failed"
	}
	return fmt.Sprintf("outcome(%d)", int(o))
}

// Result is Handle's verdict. Reply is the text the transport should post
// back to the operator (empty means post nothing).
type Result struct {
	Outcome Outcome
	Issue   Filed
	Reply   string
	Err     error
}

// Config wires a Service.
type Config struct {
	// Bindings maps a channel id to its target. A channel absent from the
	// map is not an intake channel and its messages are rejected.
	Bindings map[string]Binding
	// Authorize reports whether a sender id is one of the hive's operators.
	// nil authorizes nobody (fail closed).
	Authorize func(senderID string) bool
	Filer     Filer
	// Seen is the idempotency store; nil uses an in-process MemorySeen.
	Seen   SeenStore
	Logger *slog.Logger
	// Now is for tests; nil uses time.Now.
	Now func() time.Time
}

// Service is the transport-agnostic intake core.
type Service struct {
	bindings  map[string]Binding
	authorize func(string) bool
	filer     Filer
	seen      SeenStore
	logger    *slog.Logger
	now       func() time.Time

	mu       sync.Mutex
	inflight map[string]struct{}
}

// ErrNoFiler is returned by NewService when Config.Filer is nil.
var ErrNoFiler = errors.New("intake: a Filer is required")

// NewService builds a Service. Bindings may be empty, in which case every
// message is rejected; the caller decides whether that is worth starting.
func NewService(cfg Config) (*Service, error) {
	if cfg.Filer == nil {
		return nil, ErrNoFiler
	}
	s := &Service{
		bindings:  make(map[string]Binding, len(cfg.Bindings)),
		authorize: cfg.Authorize,
		filer:     cfg.Filer,
		seen:      cfg.Seen,
		logger:    cfg.Logger,
		now:       cfg.Now,
		inflight:  map[string]struct{}{},
	}
	for ch, b := range cfg.Bindings {
		ch = strings.TrimSpace(ch)
		if ch == "" {
			continue
		}
		s.bindings[ch] = Binding{Repo: strings.TrimSpace(b.Repo), Labels: append([]string(nil), b.Labels...)}
	}
	if s.seen == nil {
		s.seen = NewMemorySeen()
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Channels returns the bound channel ids, so a transport knows what to poll.
func (s *Service) Channels() []string {
	out := make([]string, 0, len(s.bindings))
	for ch := range s.bindings {
		out = append(out, ch)
	}
	return out
}

// Handle runs one message through the gates and files it. It never panics on
// a zero Message and never returns an empty Result.
func (s *Service) Handle(ctx context.Context, msg Message) Result {
	transport := strings.ToLower(strings.TrimSpace(msg.Transport))
	if transport == "" {
		transport = "unknown"
	}
	binding, bound := s.bindings[strings.TrimSpace(msg.ChannelID)]
	if !bound {
		s.logger.Debug("issue intake: message on an unbound channel ignored", "transport", transport, "channel", msg.ChannelID, "message", msg.ID)
		return Result{Outcome: OutcomeRejected}
	}
	// The operator gate runs before the body is even parsed: a stranger's
	// text is never interpreted, and the refusal is logged, not answered.
	if s.authorize == nil || !s.authorize(msg.SenderID) {
		s.logger.Warn("issue intake: sender is not a configured operator; not filed", "transport", transport, "channel", msg.ChannelID, "message", msg.ID, "sender", msg.SenderID)
		return Result{Outcome: OutcomeRefused}
	}
	if strings.TrimSpace(msg.ID) == "" {
		// Without a stable id there is nothing to key idempotency on; refuse
		// rather than risk filing a retried delivery twice.
		return Result{Outcome: OutcomeRejected, Reply: "Not filed: this message carries no id, so a retry could not be told from a new request."}
	}
	key := transport + ":" + strings.TrimSpace(msg.ID)
	if prior, ok := s.seen.Lookup(key); ok {
		s.logger.Info("issue intake: redelivered message; already filed", "transport", transport, "message", msg.ID, "issue", prior.Number)
		return Result{Outcome: OutcomeReplayed, Issue: prior, Reply: replyFor(prior, true)}
	}
	if !s.claim(key) {
		return Result{Outcome: OutcomeReplayed}
	}
	defer s.release(key)
	// A concurrent redelivery may have filed while we waited for the claim.
	if prior, ok := s.seen.Lookup(key); ok {
		return Result{Outcome: OutcomeReplayed, Issue: prior, Reply: replyFor(prior, true)}
	}

	title, body, err := ParseMessage(msg.Text)
	if err != nil {
		s.logger.Info("issue intake: message rejected", "transport", transport, "message", msg.ID, "reason", err)
		return Result{Outcome: OutcomeRejected, Err: err, Reply: "Not filed: " + err.Error() + ". Put the title on the first line and the details below it."}
	}
	draft := Draft{
		Repo:   binding.Repo,
		Title:  title,
		Body:   body + provenance(transport, msg, s.now()),
		Labels: append([]string(nil), binding.Labels...),
	}
	filed, err := s.filer.FileIssue(ctx, draft)
	if err != nil {
		s.logger.Warn("issue intake: filing failed", "transport", transport, "message", msg.ID, "repo", binding.Repo, "error", err)
		return Result{Outcome: OutcomeFailed, Err: err, Reply: "Not filed: " + oneLine(err) + " Edit and resend, or try again later."}
	}
	s.seen.Record(key, filed)
	s.logger.Info("issue intake: filed", "transport", transport, "message", msg.ID, "repo", binding.Repo, "issue", filed.Number, "reused", filed.AlreadyExisted)
	return Result{Outcome: OutcomeFiled, Issue: filed, Reply: replyFor(filed, filed.AlreadyExisted)}
}

func (s *Service) claim(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.inflight[key]; busy {
		return false
	}
	s.inflight[key] = struct{}{}
	return true
}

func (s *Service) release(key string) {
	s.mu.Lock()
	delete(s.inflight, key)
	s.mu.Unlock()
}

func replyFor(f Filed, existed bool) string {
	ref := f.URL
	if ref == "" {
		ref = fmt.Sprintf("#%d", f.Number)
	}
	if existed {
		return "Already filed as " + ref
	}
	return "Filed " + ref
}

// oneLine keeps a filer error to its first line so a reply never dumps a
// stack of wrapped context into the channel.
func oneLine(err error) string {
	msg := strings.TrimSpace(err.Error())
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return msg
}

// ProvenanceMarkerPrefix opens the hidden provenance marker every intake
// issue body ends with; a later dedupe phase can find the filing message by
// it.
const ProvenanceMarkerPrefix = "<!-- hive:intake "

func provenance(transport string, msg Message, received time.Time) string {
	at := msg.Timestamp
	if at.IsZero() {
		at = received
	}
	sender := strings.TrimSpace(msg.SenderID)
	if name := strings.TrimSpace(msg.SenderName); name != "" {
		sender = name + " (" + sender + ")"
	}
	channel, id := strings.TrimSpace(msg.ChannelID), strings.TrimSpace(msg.ID)
	var b strings.Builder
	b.WriteString("\n\n---\n")
	fmt.Fprintf(&b, "Filed from %s by %s at %s (channel %s, message %s).\n", transport, sender, at.UTC().Format(time.RFC3339), channel, id)
	fmt.Fprintf(&b, "%stransport=%s channel=%s message=%s -->\n", ProvenanceMarkerPrefix, transport, channel, id)
	return b.String()
}

// TitleMaxRunes bounds the title line; GitHub rejects titles past 256 and a
// phone-typed first line longer than this is a body, not a title.
const TitleMaxRunes = 200

// typeIndicators maps a Conventional Commits type to the emoji the hive's
// issue and PR titles carry. Anything unlisted keeps the default feature mark.
var typeIndicators = map[string]string{
	"feat": "✨", "feature": "✨",
	"fix": "🐛", "bug": "🐛",
	"docs": "📖", "doc": "📖",
	"chore": "🌱", "refactor": "🌱", "test": "🌱", "ci": "🌱", "build": "🌱", "perf": "🌱", "style": "🌱",
	"security": "🔒", "sec": "🔒",
}

// DefaultTypeIndicator is used when the first line carries no type prefix.
const DefaultTypeIndicator = "✨"

// BreakingTypeIndicator replaces the type's own mark when the prefix carries
// the Conventional Commits `!`.
const BreakingTypeIndicator = "⚠️"

var knownIndicators = []string{"✨", "🐛", "📖", "🌱", "🔒", "⚠️", "📝"}

var conventionalPrefixRE = regexp.MustCompile(`^([A-Za-z]+)(\([^)]*\))?(!)?:\s*(.*)$`)

// ParseMessage splits a message into an issue title and body. The first
// non-blank line is the title; a Conventional Commits prefix (`fix: ...`,
// `feat(scope)!: ...`) is turned into the hive's emoji type indicator, and a
// title with neither gets the default one. The remaining lines are the body,
// trimmed. An empty message, or a first line that is only a prefix, is an
// error.
func ParseMessage(text string) (title, body string, err error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i == len(lines) {
		return "", "", errors.New("the message is empty")
	}
	title = strings.TrimSpace(lines[i])
	body = strings.TrimSpace(strings.Join(lines[i+1:], "\n"))

	indicator := ""
	for _, mark := range knownIndicators {
		if strings.HasPrefix(title, mark) {
			indicator = mark
			title = strings.TrimSpace(strings.TrimPrefix(title, mark))
			break
		}
	}
	if m := conventionalPrefixRE.FindStringSubmatch(title); m != nil {
		if mark, ok := typeIndicators[strings.ToLower(m[1])]; ok {
			if indicator == "" {
				indicator = mark
			}
			if m[3] == "!" {
				indicator = BreakingTypeIndicator
			}
			title = strings.TrimSpace(m[4])
		}
	}
	if indicator == "" {
		indicator = DefaultTypeIndicator
	}
	if title == "" {
		return "", "", errors.New("the first line has no title text")
	}
	if n := utf8.RuneCountInString(title); n > TitleMaxRunes {
		return "", "", fmt.Errorf("the first line is %d characters; a title is at most %d", n, TitleMaxRunes)
	}
	return indicator + " " + title, body, nil
}
