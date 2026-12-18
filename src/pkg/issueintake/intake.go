// Package issueintake is the transport-agnostic core of the hive's inbound
// issue intake (hivecommons/hive#25186): an operator sends a message from a
// chat transport and the hive files it as a GitHub issue through the one
// CreateIssue path every hive filer uses (provenance label, label ensure,
// exact-title dedupe). The core knows messages, channels, operators and
// repos; it knows no Discord, Slack or webhook concepts, so a second
// transport reuses it whole. The Discord transport lives in
// pkg/intakediscord.
package issueintake

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	// titleMaxRunes keeps the title under GitHub's issue-title cap with
	// room to spare.
	titleMaxRunes = 200
	// transportDiscord names the Discord transport in provenance.
	transportDiscord = "discord"
)

// Outcome codes, for logs and tests.
const (
	OutcomeFiled        = "filed"
	OutcomeReplay       = "replay"
	OutcomeNotOperator  = "not_operator"
	OutcomeNoBinding    = "no_binding"
	OutcomeEmpty        = "empty"
	OutcomeSecretShaped = "secret_shaped"
	OutcomeFileError    = "file_error"
)

// Plain-language replies sent back through the transport. None echoes the
// message text.
const (
	MsgEmpty        = "That message had no issue text in it. Send the first line as the issue title and the rest as the body."
	MsgSecretShaped = "That message looks like it contains a password, token or key, so it was not filed. Send it again without the secret."
	MsgNoBinding    = "This channel is not bound to a repository (the intake channel bindings), so I did not file it."
	MsgFileError    = "Filing failed. It was logged; try again or file by hand."
)

// Message is one inbound item from a transport, already stripped of any
// transport trigger (a mention, a command word).
type Message struct {
	// Transport names the origin in provenance ("discord").
	Transport string
	// SenderID is the transport-side identity of the sender.
	SenderID string
	// ChannelID is the transport-side channel the message arrived in.
	ChannelID string
	// MessageID is the transport-side message identity: the idempotency
	// key. A retried delivery carries the same id and files nothing.
	MessageID string
	// Text is the message body: first line the issue title, the rest the
	// issue body.
	Text string
	// At is when the message was sent.
	At time.Time
	// Link is the transport-side permalink for provenance; empty omits it.
	Link string
}

// Binding is where the messages of one channel file.
type Binding struct {
	// Repo is "owner/name" or a bare name (the hive org is the default
	// owner), exactly what CreateIssueRequest.Repo takes.
	Repo string
	// ProjectName is the hive project the channel is bound to, when it is
	// bound to a project rather than a repo; empty otherwise. It is
	// recorded in the issue body so the provenance is complete.
	ProjectName string
	// Labels is the label set a filed issue carries; the caller's default
	// when nil.
	Labels []string
	// AllMessages is the transport's own mode flag (file every operator
	// message, not only triggered ones); the core only passes it through.
	AllMessages bool
}

// Result is what File reports back to the transport.
type Result struct {
	// Outcome is one of the Outcome codes.
	Outcome string
	// Repo, Number and URL identify the filed issue (or the one a replay
	// found in the ledger).
	Repo   string
	Number int
	URL    string
	// Replay is true when the message id was already filed, so nothing
	// was created this time.
	Replay bool
	// Reply is the operator-facing text to send back; empty when the
	// transport should stay quiet (a non-operator sender).
	Reply string
}

// Filer is the GitHub slice the core files through. *github.Client
// implements it.
type Filer interface {
	CreateIssue(ctx context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error)
}

// Options configure a Service.
type Options struct {
	// Filer returns the live GitHub writer, nil while none exists.
	Filer func() Filer
	// Operators is the allowlist of sender ids; empty disables filing
	// (fail closed) and the caller should not have built the service.
	Operators []string
	// Bindings maps each watched channel id to its filing target.
	Bindings map[string]Binding
	// DefaultLabels is the label set a binding without its own carries.
	DefaultLabels []string
	// TitlePrefix is the type indicator a title without one gets.
	TitlePrefix string
	// Ledger is the filed-message idempotency ledger; nil keeps it in
	// memory for this process only.
	Ledger *Ledger
	Logger *slog.Logger
}

// Service files inbound operator messages as GitHub issues.
type Service struct {
	opts      Options
	operators map[string]bool
	logger    *slog.Logger
}

// NewService builds a Service.
func NewService(o Options) *Service {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.TitlePrefix == "" {
		o.TitlePrefix = config.DefaultIntakeTitlePrefix
	}
	ops := make(map[string]bool, len(o.Operators))
	for _, id := range o.Operators {
		ops[id] = true
	}
	return &Service{opts: o, operators: ops, logger: o.Logger}
}

// File turns one message into one issue, or refuses it. It is
// transport-agnostic: the Discord handler and any later transport call the
// same path.
func (s *Service) File(ctx context.Context, m Message) Result {
	key := ledgerKey(m)
	if m.SenderID == "" || !s.operators[m.SenderID] {
		// Fail closed, and quietly: the refusal is logged, never echoed
		// back, so a non-operator learns nothing about the intake.
		s.logger.Warn("audit: intake refused", "outcome", OutcomeNotOperator,
			"transport", m.Transport, "channel", m.ChannelID, "message", m.MessageID, "sender", m.SenderID)
		return Result{Outcome: OutcomeNotOperator}
	}
	if e, ok := s.opts.Ledger.lookup(key); ok {
		return Result{Outcome: OutcomeReplay, Replay: true, Repo: e.Repo, Number: e.Number, URL: e.URL,
			Reply: fmt.Sprintf("Already filed as %s#%d: %s", e.Repo, e.Number, e.URL)}
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		return Result{Outcome: OutcomeEmpty, Reply: MsgEmpty}
	}
	if logscrub.ScrubString(text) != text {
		// Refused before anything leaves the hive: an issue body is public
		// in an open repo, so a credential shape never files.
		s.logger.Warn("audit: intake refused", "outcome", OutcomeSecretShaped,
			"transport", m.Transport, "channel", m.ChannelID, "message", m.MessageID)
		return Result{Outcome: OutcomeSecretShaped, Reply: MsgSecretShaped}
	}
	binding, ok := s.opts.Bindings[m.ChannelID]
	if !ok {
		// Reached only when the transport watched a channel the config no
		// longer binds: logged, and the operator is told why.
		s.logger.Warn("audit: intake refused", "outcome", OutcomeNoBinding,
			"transport", m.Transport, "channel", m.ChannelID, "message", m.MessageID)
		return Result{Outcome: OutcomeNoBinding, Reply: MsgNoBinding}
	}
	repo, text := repoOverride(text, binding.Repo)
	title, body := BuildIssue(text, m, binding, s.opts.TitlePrefix)
	labels := binding.Labels
	if labels == nil {
		labels = s.opts.DefaultLabels
	}
	filer := s.opts.Filer()
	if filer == nil {
		s.logger.Error("intake: no GitHub writer available", "message", m.MessageID)
		return Result{Outcome: OutcomeFileError, Reply: MsgFileError}
	}
	res, err := filer.CreateIssue(ctx, github.CreateIssueRequest{ // writeback:solicited the operator's own intake message asked for this issue
		Repo:   repo,
		Title:  title,
		Body:   body,
		Labels: labels,
		Origin: config.OriginSourceIntake,
		// An operator idea names no files, so the file-set and component
		// folds must not fold a later agent finding into it (or it into
		// one): the exact-title reuse is the only dedupe here.
		SkipSharedPathFold: true,
	})
	if err != nil {
		s.logger.Error("intake: CreateIssue failed", "repo", repo, "error", err, "message", m.MessageID)
		return Result{Outcome: OutcomeFileError, Reply: MsgFileError}
	}
	// The ledger stamps when the hive filed it (not the message's own
	// timestamp, which the issue body already records), so an old message
	// redelivered is not dropped by retention before it can be deduped.
	if lerr := s.opts.Ledger.record(LedgerEntry{Key: key, Repo: repo, Number: res.Number, URL: res.URL, FiledAt: time.Now()}); lerr != nil {
		// The issue exists and the in-memory entry still dedupes an
		// in-process replay; a failed write-through only loses durability
		// across a restart, where the exact-title dedupe takes over. So
		// this is logged, not fatal.
		s.logger.Error("intake: ledger write failed", "error", lerr, "message", m.MessageID)
	}
	s.logger.Info("audit: intake filed", "outcome", OutcomeFiled,
		"transport", m.Transport, "channel", m.ChannelID, "message", m.MessageID,
		"repo", repo, "issue", res.Number, "reused", res.AlreadyExisted)
	reply := fmt.Sprintf("Filed as %s#%d: %s", repo, res.Number, res.URL)
	if res.AlreadyExisted {
		reply = fmt.Sprintf("An open issue with this title already existed, so it was reused: %s", res.URL)
	}
	if len(res.LabelsMissing) > 0 {
		reply += fmt.Sprintf("\nThese labels are not in the repository and were skipped: %s.", strings.Join(res.LabelsMissing, ", "))
	}
	return Result{Outcome: OutcomeFiled, Repo: repo, Number: res.Number, URL: res.URL, Reply: reply}
}

// repoOverridePattern is the per-message repo override: a first line of
// "repo: owner/name" (or a bare name) files somewhere other than the
// channel's binding. It is consumed; the next line becomes the title.
var repoOverridePattern = regexp.MustCompile(`(?i)^repo:\s*([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)?)\s*$`)

// repoOverride returns the filing repo and the text with the override line
// removed; a malformed or absent override keeps the binding's repo.
func repoOverride(text, bindingRepo string) (repo, rest string) {
	first, remainder, _ := strings.Cut(text, "\n")
	if m := repoOverridePattern.FindStringSubmatch(strings.TrimSpace(first)); m != nil {
		return m[1], strings.TrimSpace(remainder)
	}
	return bindingRepo, text
}

// conventionalPattern is a Conventional Commits header on the title line:
// "fix: ...", "docs(scope): ...", "feat!:". Its type maps to the change-kind
// emoji the repo's title convention uses.
var conventionalPattern = regexp.MustCompile(`^(feat|feature|fix|bugfix|hotfix|docs|doc|proposal|rfc|adr|chore|refactor|test|tests|ci|build|perf|style|revert)(\([^)]*\))?(!)?:\s*(.+)$`)

// BuildIssue splits the text into the issue title and body.
//
// The title is the first line. A Conventional Commits prefix is replaced by
// its change-kind emoji; a line that already begins with an emoji keeps it;
// anything else gets the configured default prefix. The body is the rest of
// the text plus the provenance block.
func BuildIssue(text string, m Message, b Binding, defaultPrefix string) (title, body string) {
	first, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	title = BuildTitle(first, defaultPrefix)
	var sb strings.Builder
	if r := strings.TrimSpace(rest); r != "" {
		sb.WriteString(r)
		sb.WriteString("\n\n")
	}
	sb.WriteString("---\n\n")
	sb.WriteString("Filed by the hive's inbound issue intake.\n\n")
	fmt.Fprintf(&sb, "- Transport: %s\n", m.Transport)
	fmt.Fprintf(&sb, "- Channel: %s\n", m.ChannelID)
	fmt.Fprintf(&sb, "- Message: %s\n", m.MessageID)
	if !m.At.IsZero() {
		fmt.Fprintf(&sb, "- Sent: %s\n", m.At.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&sb, "- Sender: %s user %s (operator)\n", m.Transport, m.SenderID)
	if m.Link != "" {
		fmt.Fprintf(&sb, "- Link: %s\n", m.Link)
	}
	if b.ProjectName != "" {
		fmt.Fprintf(&sb, "- Project: %s\n", b.ProjectName)
	}
	return title, sb.String()
}

// BuildTitle applies the type indicator to the title line: a Conventional
// Commits prefix becomes its emoji, a line that already starts with an emoji
// stays as it is, and anything else gets defaultPrefix.
func BuildTitle(first, defaultPrefix string) string {
	first = strings.TrimSpace(first)
	if first == "" {
		return first
	}
	if r, _ := utf8.DecodeRuneInString(first); unicode.Is(unicode.So, r) {
		return truncateRunes(first, titleMaxRunes)
	}
	if m := conventionalPattern.FindStringSubmatch(first); m != nil {
		if emoji := github.PRTitleEmojiFor(m[1], m[3] == "!"); emoji != "" {
			return truncateRunes(emoji+" "+m[4], titleMaxRunes)
		}
	}
	return truncateRunes(strings.TrimSpace(defaultPrefix+" "+first), titleMaxRunes)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

// DiscordTransport is the provenance transport name for the Discord
// front-end (pkg/intakediscord).
const DiscordTransport = transportDiscord
