package escalate

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/prnotice"
)

func prTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// digestPrefs is one operator's preference set with the digest on or off.
func digestPrefs(user string, digest bool) prnotice.UserPrefs {
	return prnotice.UserPrefs{
		User: user,
		Events: map[string]*prnotice.EventPref{
			prnotice.EventMerged: {Enabled: true, Digest: digest},
		},
	}
}

// prDigestSMTP starts the fake SMTP peer and returns a sink configured
// against it, along with the channel its messages arrive on.
func prDigestSMTP(t *testing.T, prDigest PRDigest) (*EmailSink, chan string) {
	t.Helper()
	serverTLS, clientTLS := testTLSConfig(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	messages := make(chan string, 2)
	go func() { _ = ServeSMTPFake(context.Background(), ln, messages) }()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg := EmailConfig{
		Host:      "127.0.0.1",
		From:      "hive@example.com",
		DigestTo:  []string{"team@example.com"},
		Now:       func() time.Time { return time.Date(2026, 12, 18, 8, 0, 0, 0, time.Local) },
		Logger:    prTestLogger(),
		PRDigest:  prDigest,
		tlsConfig: clientTLS,
	}
	if _, err := fmtSscanf(port, &cfg.Port); err != nil {
		t.Fatal(err)
	}
	return NewEmailSink(cfg), messages
}

// Items queued before a restart are still in the digest, and an operator who
// turned the digest off is not mailed theirs (#25214).
func TestEmailDigestIncludesPRNoticesAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	st := prnotice.OpenStore(path, prTestLogger())
	if err := st.SetPrefs(digestPrefs("alice", true)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPrefs(digestPrefs("bob", true)); err != nil {
		t.Fatal(err)
	}
	item := func(title string) prnotice.DigestItem {
		return prnotice.DigestItem{Occurrence: title, Repo: "acme/hive", Number: 7, Title: title, Body: "body"}
	}
	if err := st.AddDigest("alice", item("Alice sees this PR")); err != nil {
		t.Fatal(err)
	}
	if err := st.AddDigest("bob", item("Bob should not see this PR")); err != nil {
		t.Fatal(err)
	}

	// The hive restarts: the email sink reads a freshly opened store.
	reloaded := prnotice.OpenStore(path, prTestLogger())
	if got := reloaded.DigestItems("alice"); len(got) != 1 {
		t.Fatalf("alice digest items after reload = %d, want 1", len(got))
	}
	// Bob turns the digest off before it goes out.
	if err := reloaded.SetPrefs(digestPrefs("bob", false)); err != nil {
		t.Fatal(err)
	}

	sink, messages := prDigestSMTP(t, reloaded)
	if err := sink.SendDigest(context.Background()); err != nil {
		t.Fatal(err)
	}
	digest := <-messages
	if !strings.Contains(digest, "Alice sees this PR") {
		t.Fatalf("digest missing a reloaded PR notice:\n%s", digest)
	}
	if !strings.Contains(digest, "https://github.com/acme/hive/pull/7") {
		t.Fatalf("digest missing the PR link:\n%s", digest)
	}
	if strings.Contains(digest, "Bob should not see this PR") {
		t.Fatalf("digest carried items for an operator who turned the digest off:\n%s", digest)
	}
	if got := reloaded.DigestItems("alice"); len(got) != 0 {
		t.Fatalf("alice digest items after a successful send = %d, want 0", len(got))
	}
	if got := reloaded.DigestItems("bob"); len(got) != 1 {
		t.Fatalf("bob digest items = %d, want 1 kept (he was not sent them)", len(got))
	}
}

// A failed digest send must not clear the PR notices, so the next digest
// still carries them.
func TestEmailDigestFailedSendKeepsPRNotices(t *testing.T) {
	st := prnotice.OpenStore("", prTestLogger())
	if err := st.SetPrefs(digestPrefs("alice", true)); err != nil {
		t.Fatal(err)
	}
	if err := st.AddDigest("alice", prnotice.DigestItem{Occurrence: "acme/hive#7", Title: "Keep me"}); err != nil {
		t.Fatal(err)
	}
	sink := NewEmailSink(EmailConfig{
		Host:     "127.0.0.1",
		Port:     1,
		From:     "hive@example.com",
		DigestTo: []string{"team@example.com"},
		PRDigest: st,
		Logger:   prTestLogger(),
	})
	if err := sink.SendDigest(context.Background()); err == nil {
		t.Fatal("want a dial error from port 1")
	}
	if got := st.DigestItems("alice"); len(got) != 1 {
		t.Fatalf("digest items after a failed send = %d, want 1", len(got))
	}
}
