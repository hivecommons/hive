package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// errSink fails the write it is told to fail, so the filer's release paths run.
type errSink struct {
	fakeSink
	createErr  error
	commentErr error
}

func (e *errSink) Create(ctx context.Context, p Payload) (ExistingIssue, error) {
	if e.createErr != nil {
		return ExistingIssue{}, e.createErr
	}
	return e.fakeSink.Create(ctx, p)
}

func (e *errSink) Comment(ctx context.Context, issue ExistingIssue, p Payload) error {
	if e.commentErr != nil {
		return e.commentErr
	}
	return e.fakeSink.Comment(ctx, issue, p)
}

func newErrSink() *errSink {
	return &errSink{fakeSink: fakeSink{found: map[string]ExistingIssue{}, next: 100}}
}

// failingLedger returns err from Reserve and relErr from Release.
type failingLedger struct {
	reserveErr error
	relErr     error
}

func (f failingLedger) Current(string, string) (int, error) { return 0, nil }
func (f failingLedger) Reserve(string, string, int) (int, error) {
	if f.reserveErr != nil {
		return 0, f.reserveErr
	}
	return 1, nil
}
func (f failingLedger) Release(string, string) error { return f.relErr }

func TestFilerWithoutSinkRefuses(t *testing.T) {
	var nilFiler *Filer
	outcome, err := nilFiler.File(context.Background(), validPayload("status"))
	if err != nil || outcome.Kind != OutcomeRefused {
		t.Fatalf("nil filer: (%q, %v), want refused without error", outcome.Kind, err)
	}
	outcome, err = NewFiler(nil).File(context.Background(), validPayload("status"))
	if err != nil || outcome.Kind != OutcomeRefused || !strings.Contains(outcome.Reason, "no issue sink") {
		t.Fatalf("no sink: (%q, %q, %v), want the no-sink refusal", outcome.Kind, outcome.Reason, err)
	}
}

func TestFilerFailsClosedWhenTheLedgerCannotBeRead(t *testing.T) {
	sink := newFakeSink()
	filer := NewFilerWithLedger(sink, nil, failingLedger{reserveErr: errors.New("disk gone")})
	filer.BeginRun()
	outcome, err := filer.File(context.Background(), validPayload("status"))
	if err == nil || outcome.Kind != OutcomeRefused {
		t.Fatalf("(%q, %v), want refused with the ledger error", outcome.Kind, err)
	}
	if !strings.Contains(outcome.Reason, "daily filing ledger") {
		t.Errorf("reason = %q, want the ledger refusal", outcome.Reason)
	}
	if len(sink.created) != 0 {
		t.Error("a ledger failure must not reach the sink")
	}
}

func TestFilerReleaseFailureIsReported(t *testing.T) {
	sink := newErrSink()
	sink.createErr = errors.New("create failed")
	filer := NewFilerWithLedger(sink, nil, failingLedger{relErr: errors.New("release failed")})
	filer.BeginRun()
	_, err := filer.File(context.Background(), validPayload("status"))
	if err == nil || !strings.Contains(err.Error(), "create failed") || !strings.Contains(err.Error(), "release failed") {
		t.Fatalf("err = %v, want both the write and the release failure", err)
	}
}

func TestFilerReleasesInProcessBudgetOnFailedWrites(t *testing.T) {
	sink := newErrSink()
	sink.createErr = errors.New("create failed")
	filer := NewFiler(sink)
	filer.BeginRun()
	outcome, err := filer.File(context.Background(), validPayload("status"))
	if err == nil || outcome.Kind != OutcomeRefused || !strings.Contains(outcome.Reason, "could not file") {
		t.Fatalf("create failure: (%q, %q, %v)", outcome.Kind, outcome.Reason, err)
	}
	if filer.WritesToday() != 0 || filer.WritesThisRun() != 0 {
		t.Errorf("failed create consumed budget: today=%d run=%d", filer.WritesToday(), filer.WritesThisRun())
	}

	sink.createErr = nil
	sink.commentErr = errors.New("comment failed")
	sink.found[validPayload("relay-state").SignalKey()] = ExistingIssue{Number: 7}
	outcome, err = filer.File(context.Background(), validPayload("relay-state"))
	if err == nil || !strings.Contains(outcome.Reason, "could not comment on #7") {
		t.Fatalf("comment failure: (%q, %v)", outcome.Reason, err)
	}
	if filer.WritesToday() != 0 {
		t.Errorf("failed comment consumed the day budget: %d", filer.WritesToday())
	}
}

func TestMarkerForSignalKeyMatchesPayloadMarker(t *testing.T) {
	p := validPayload("relay-state")
	if got := MarkerForSignalKey(p.SignalKey()); got != p.Marker() {
		t.Fatalf("MarkerForSignalKey = %q, Marker = %q; they must agree", got, p.Marker())
	}
}

func TestBodyRendersUnknownForMissingValues(t *testing.T) {
	p := validPayload("status")
	p.CapturedAt = time.Time{}
	p.HiveSlug = "   "
	body := p.Body()
	if !strings.Contains(body, "| "+CapturedAtField+" | "+unknownValue+" |") {
		t.Errorf("zero capture time must render as %q:\n%s", unknownValue, body)
	}
	if !strings.Contains(body, "| "+HiveSlugField+" | "+unknownValue+" |") {
		t.Errorf("blank slug must render as %q:\n%s", unknownValue, body)
	}
}

func TestSafeHiveName(t *testing.T) {
	cases := map[string]string{
		"hive-1":        "hive-1",
		" a/b c ":       "a-b-c",
		"../../etc":     "etc",
		"":              "hive",
		"///":           "hive",
		"Night.Shift_2": "Night.Shift_2",
	}
	for in, want := range cases {
		if got := safeHiveName(in); got != want {
			t.Errorf("safeHiveName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFileLedgerDefaultPathIsUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got := FileLedger{HiveID: "a/b"}.path()
	want := filepath.Join(home, ".hive-doctor", "ledger-a-b.json")
	if got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
	t.Setenv("HOME", "")
	if got := (FileLedger{HiveID: "x"}).path(); !strings.HasSuffix(got, filepath.Join(".hive-doctor", "ledger-x.json")) {
		t.Fatalf("fallback path = %q", got)
	}
}

func TestFileLedgerRefusesMissingOrMismatchedHive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.json")
	if _, err := (FileLedger{Path: path}).Current("d", "hive-1"); err == nil {
		t.Error("a ledger without a hive id must refuse")
	}
	l := FileLedger{HiveID: "hive-1", Path: path}
	if _, err := l.Current("d", " "); err == nil {
		t.Error("a request without a hive id must refuse")
	}
	if err := l.Release("d", "hive-2"); err == nil {
		t.Error("Release for another hive must refuse")
	}
}

func TestFileLedgerRefusesAnotherHivesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.json")
	if _, err := (FileLedger{HiveID: "hive-2", Path: path}).Reserve("d", "hive-2", 5); err != nil {
		t.Fatal(err)
	}
	l := FileLedger{HiveID: "hive-1", Path: path}
	if _, err := l.Current("d", "hive-1"); err == nil || !strings.Contains(err.Error(), "belongs to hive") {
		t.Fatalf("Current = %v, want the wrong-hive refusal", err)
	}
	if _, err := l.Reserve("d", "hive-1", 5); err == nil {
		t.Fatal("Reserve on another hive's file must fail")
	}
	if err := l.Release("d", "hive-1"); err == nil {
		t.Fatal("Release on another hive's file must fail")
	}
}

func TestFileLedgerMalformedFileFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := FileLedger{HiveID: "hive-1", Path: path}
	if _, err := l.Current("d", "hive-1"); err == nil {
		t.Fatal("a malformed ledger must be an error, not zero writes")
	}
}

func TestFileLedgerUnreadableFileFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	l := FileLedger{HiveID: "hive-1", Path: path}
	if _, err := l.Current("d", "hive-1"); err == nil {
		t.Fatal("an unreadable ledger must be an error")
	}
}

func TestFileLedgerCapAndRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.json")
	l := FileLedger{HiveID: "hive-1", Path: path}
	for i := 0; i < 2; i++ {
		if _, err := l.Reserve("d1", "hive-1", 2); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := l.Reserve("d1", "hive-1", 2); !errors.Is(err, ErrDailyCapExceeded) || n != 2 {
		t.Fatalf("Reserve past cap = (%d, %v), want (2, ErrDailyCapExceeded)", n, err)
	}
	if n, err := l.Reserve("d2", "hive-1", 2); err != nil || n != 1 {
		t.Fatalf("new day Reserve = (%d, %v), want (1, nil)", n, err)
	}
	// Releasing a different day, or an empty count, is a no-op.
	if err := l.Release("d1", "hive-1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := l.Current("d2", "hive-1"); n != 1 {
		t.Fatalf("release of another day changed today's count to %d", n)
	}
	_ = l.Release("d2", "hive-1")
	if err := l.Release("d2", "hive-1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := l.Current("d2", "hive-1"); n != 0 {
		t.Fatalf("count = %d, want 0", n)
	}
}

func TestFileLedgerLockDirFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := FileLedger{HiveID: "hive-1", Path: filepath.Join(blocker, "sub", "l.json")}
	if _, err := l.Reserve("d", "hive-1", 2); err == nil {
		t.Fatal("a ledger under a file path must fail")
	}
}

func TestFileLedgerWriteFailureInReadOnlyDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l := FileLedger{HiveID: "hive-1", Path: filepath.Join(dir, "l.json")}
	// Create the lock file first so withLock can open it after chmod.
	if _, err := l.Current("d", "hive-1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := l.Reserve("d", "hive-1", 2); err == nil {
		t.Fatal("Reserve in a read-only directory must fail")
	}
}
