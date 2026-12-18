package escalate

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/prnotice"
)

const defaultSMTPPort = 587
const maxDigestEvents = 500

type EmailConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	To       []string
	DigestTo []string
	DigestAt string
	HiveName string
	Spoke    string
	Version  string
	Now      func() time.Time
	// Logger and Audit report a digest mail the background sender could not
	// deliver. Both may be nil.
	Logger *slog.Logger
	Audit  AuditFunc
	// PRDigest supplies the PR notices waiting for the next digest (#25214).
	// Nil keeps the digest to escalation events only.
	PRDigest  PRDigest
	tlsConfig *tls.Config
}

// PRDigest is the operator PR notice digest the email sink folds into its
// mail (#25214). The prnotice store is the implementation the hive wires in;
// keeping it an interface lets a test supply one without a store.
type PRDigest interface {
	// DigestOperators returns the operators whose email digest is on.
	DigestOperators() []string
	// DigestItems returns one operator's waiting items, oldest first.
	DigestItems(operator string) []prnotice.DigestItem
	// ClearDigest drops an operator's items after a successful send.
	ClearDigest(operator string) error
}

// prDigestBatch is one operator's PR notices waiting for the digest.
type prDigestBatch struct {
	User  string
	Items []prnotice.DigestItem
}

type EmailSink struct {
	cfg EmailConfig
	buf *digestBuffer
}

// digestBuffer holds the info/decision events waiting for the next digest
// mail. It lives behind a pointer so a reconfigured sink can adopt its
// predecessor's buffer (InheritDigest) instead of starting empty.
type digestBuffer struct {
	mu      sync.Mutex
	day     string
	dig     []Event
	dropped int
}

func NewEmailSink(cfg EmailConfig) *EmailSink {
	if cfg.Port == 0 {
		cfg.Port = defaultSMTPPort
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &EmailSink{cfg: cfg, buf: &digestBuffer{}}
}

// InheritDigest makes s share prev's pending digest, so replacing the sink on
// a config reload does not discard the events collected since the last
// digest mail. Call it before s is registered or started; events prev is
// still recording, or restores after a failed send, land in the shared
// buffer.
func (s *EmailSink) InheritDigest(prev *EmailSink) {
	if prev == nil || prev == s {
		return
	}
	s.buf = prev.buf
}

func (s *EmailSink) Name() string { return SinkEmail }

func (s *EmailSink) Deliver(ctx context.Context, ev Event) error {
	// Scrub here as well as in Dispatch: the sink is exported and can be
	// delivered to directly, so the guarantee must not depend on which door
	// the event came through. Scrubbing *before* recordDigest also matters on
	// its own — the digest buffer holds event text for up to a day, so an
	// unscrubbed secret parked there outlives the delivery that carried it.
	ev = scrubEvent(ev)
	if ev.Severity == SeverityInfo || ev.Severity == SeverityDecision {
		s.recordDigest(ev)
	}
	if ev.Severity == SeverityDecision || ev.Severity == SeverityPage {
		return s.send(ctx, s.cfg.To, ev.Title, eventBody(ev, s.footer()))
	}
	return nil
}

func (s *EmailSink) StartDigest(ctx context.Context) {
	if len(s.cfg.DigestTo) == 0 {
		return
	}
	go func() {
		for {
			next := nextLocalTime(s.cfg.Now(), s.cfg.DigestAt)
			t := time.NewTimer(time.Until(next))
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
				if err := s.SendDigest(ctx); err != nil {
					s.reportDigestFailure(err)
				}
			}
		}
	}()
}

// SendDigest mails the pending digest. On a send failure the events are put
// back in the buffer, ahead of anything recorded meanwhile, so the next
// digest still carries them.
//
// PR notices waiting for the digest are read from the PRDigest provider at
// send time, not when they were queued, so items survive a restart; they are
// cleared only after the mail went out (#25214).
func (s *EmailSink) SendDigest(ctx context.Context) error {
	b := s.buf
	b.mu.Lock()
	events := b.dig
	dropped := b.dropped
	b.dig = nil
	b.dropped = 0
	day := s.cfg.Now().Format("2006-01-02")
	b.day = day
	b.mu.Unlock()

	prDigest := s.pendingPRDigest()
	if len(s.cfg.DigestTo) == 0 || (len(events) == 0 && len(prDigest) == 0) {
		return nil
	}
	var body strings.Builder
	fmt.Fprintf(&body, "Hive escalation digest for %s\n\n", day)
	if dropped > 0 {
		fmt.Fprintf(&body, "Dropped %d older digest event(s) because the digest buffer was full.\n\n", dropped)
	}
	for _, ev := range events {
		fmt.Fprintf(&body, "- [%s] %s", ev.Severity, ev.Title)
		if ev.Link != "" {
			fmt.Fprintf(&body, " (%s)", ev.Link)
		}
		if ev.Body != "" {
			fmt.Fprintf(&body, "\n  %s", oneLine(ev.Body))
		}
		body.WriteString("\n")
	}
	if len(prDigest) > 0 {
		body.WriteString("\nPR notices:\n")
		for _, batch := range prDigest {
			for _, item := range batch.Items {
				fmt.Fprintf(&body, "- %s: %s", batch.User, item.Title)
				if link := prNoticeLink(item); link != "" {
					fmt.Fprintf(&body, " (%s)", link)
				}
				if item.Body != "" {
					fmt.Fprintf(&body, "\n  %s", oneLine(item.Body))
				}
				body.WriteString("\n")
			}
		}
	}
	body.WriteString("\n" + s.footer())
	if err := s.send(ctx, s.cfg.DigestTo, "Hive escalation digest", body.String()); err != nil {
		b.restore(events, dropped)
		return fmt.Errorf("send digest of %d event(s) and %d PR notice item(s): %w", len(events), countPRDigest(prDigest), err)
	}
	// Only now are the items safe to drop: a failed send keeps them for the
	// next digest, and a restart before the send never loses them.
	s.clearPRDigest(prDigest)
	return nil
}

// pendingPRDigest reads the PR notices waiting for the next digest from the
// durable provider, asking only operators whose digest is still on.
func (s *EmailSink) pendingPRDigest() []prDigestBatch {
	if s.cfg.PRDigest == nil {
		return nil
	}
	var batches []prDigestBatch
	for _, user := range s.cfg.PRDigest.DigestOperators() {
		items := s.cfg.PRDigest.DigestItems(user)
		if len(items) == 0 {
			continue
		}
		batches = append(batches, prDigestBatch{User: user, Items: items})
	}
	return batches
}

// clearPRDigest drops the items that went out, per operator. A failure here
// repeats those items in the next digest, which is better than losing them.
func (s *EmailSink) clearPRDigest(batches []prDigestBatch) {
	for _, batch := range batches {
		if err := s.cfg.PRDigest.ClearDigest(batch.User); err != nil && s.cfg.Logger != nil {
			s.cfg.Logger.Warn("pr notice digest clear failed; items will repeat next digest", "operator", batch.User, "error", err)
		}
	}
}

func countPRDigest(batches []prDigestBatch) int {
	n := 0
	for _, batch := range batches {
		n += len(batch.Items)
	}
	return n
}

// prNoticeLink is the PR URL for a digest item, empty when the item does not
// name a PR.
func prNoticeLink(item prnotice.DigestItem) string {
	if item.Repo == "" || item.Number <= 0 {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", item.Repo, item.Number)
}

// restore puts a digest that failed to send back in front of the events
// recorded since, keeping the newest maxDigestEvents and counting the rest as
// dropped.
func (b *digestBuffer) restore(events []Event, dropped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	merged := append(events, b.dig...)
	if over := len(merged) - maxDigestEvents; over > 0 {
		merged = append([]Event(nil), merged[over:]...)
		dropped += over
	}
	b.dig = merged
	b.dropped += dropped
}

func (s *EmailSink) reportDigestFailure(err error) {
	b := s.buf
	b.mu.Lock()
	pending := len(b.dig)
	b.mu.Unlock()
	detail := fmt.Sprintf("error=%v pending=%d", err, pending)
	if s.cfg.Logger != nil {
		s.cfg.Logger.Warn("escalation digest mail failed; events kept for the next digest", "sink", s.Name(), "pending", pending, "error", err)
	}
	if s.cfg.Audit != nil {
		s.cfg.Audit("escalation_digest_failed", detail, s.Name())
	}
}

func (s *EmailSink) recordDigest(ev Event) {
	b := s.buf
	b.mu.Lock()
	defer b.mu.Unlock()
	day := s.cfg.Now().Format("2006-01-02")
	if b.day == "" {
		b.day = day
	}
	if len(b.dig) >= maxDigestEvents {
		copy(b.dig, b.dig[1:])
		b.dig[len(b.dig)-1] = Event{}
		b.dig = b.dig[:len(b.dig)-1]
		b.dropped++
	}
	b.dig = append(b.dig, ev)
}

func (s *EmailSink) send(ctx context.Context, to []string, subject, body string) error {
	if len(to) == 0 {
		return nil
	}
	// The last door out of the process. Deliver scrubs the Event and
	// SendDigest assembles from already-scrubbed events, but every outbound
	// mail — immediate and digest — is composed here, so scrubbing here is
	// what makes "nothing unscrubbed reaches SMTP" a property of the surface
	// rather than of its two callers. ScrubString is idempotent.
	//
	// From/To are configuration, not event text: they are the addressing the
	// operator chose, and they stay intact (the same rule that keeps a push
	// sink's bearer token alive).
	subject, body = logscrub.ScrubString(subject), logscrub.ScrubString(body)
	msg := buildMessage(s.cfg.From, to, subject, body)
	addr := net.JoinHostPort(s.cfg.Host, fmt.Sprint(s.cfg.Port))
	var conn net.Conn
	var err error
	dialer := &net.Dialer{}
	if s.cfg.Port == 465 || s.cfg.tlsConfig != nil {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: s.tlsConfig()}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	if s.cfg.Port != 465 && s.cfg.tlsConfig == nil {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("smtp server %s does not advertise STARTTLS", s.cfg.Host)
		}
		if err := c.StartTLS(s.tlsConfig()); err != nil {
			return err
		}
	}
	if s.cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(s.cfg.From); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, msg); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

func (s *EmailSink) tlsConfig() *tls.Config {
	if s.cfg.tlsConfig != nil {
		return s.cfg.tlsConfig.Clone()
	}
	return &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}
}

func buildMessage(from string, to []string, subject, body string) string {
	subject = strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)
	return fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", from, strings.Join(to, ", "), subject, time.Now().Format(time.RFC1123Z), body)
}

func eventBody(ev Event, footer string) string {
	var b strings.Builder
	if ev.Body != "" {
		b.WriteString(ev.Body)
		b.WriteString("\n")
	}
	if ev.Link != "" {
		b.WriteString(ev.Link)
		b.WriteString("\n")
	}
	b.WriteString("\n" + footer)
	return b.String()
}

func (s *EmailSink) footer() string {
	parts := []string{"hive"}
	if s.cfg.HiveName != "" {
		parts = append(parts, "name="+s.cfg.HiveName)
	}
	if s.cfg.Spoke != "" {
		parts = append(parts, "spoke="+s.cfg.Spoke)
	}
	if s.cfg.Version != "" {
		parts = append(parts, "version="+s.cfg.Version)
	}
	return "--\n" + strings.Join(parts, " ")
}

func nextLocalTime(now time.Time, hhmm string) time.Time {
	h, m := 8, 0
	if t, err := time.Parse("15:04", strings.TrimSpace(hhmm)); err == nil {
		h, m = t.Hour(), t.Minute()
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

func oneLine(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }), " ")
	if len([]rune(s)) > 160 {
		s = string([]rune(s)[:160])
	}
	return s
}
