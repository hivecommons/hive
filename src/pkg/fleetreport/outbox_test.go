package fleetreport

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOutboxQueuesDedupesAndDrains(t *testing.T) {
	o := NewOutbox(filepath.Join(t.TempDir(), "outbox.json"))
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	report := Report{Fingerprint: "fp1", Class: ClassSandboxVerifyFailed, Title: "[selfreport] x", Body: "body"}

	if err := o.Add(report, errors.New("POST https://api.github.com/repos/hivecommons/hive/issues: 403 Resource not accessible"), now); err != nil {
		t.Fatal(err)
	}
	if err := o.Add(report, errors.New("hub 500"), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := o.List()
	if err != nil || len(got) != 1 {
		t.Fatalf("List = %v, %v; want one entry for one fingerprint", got, err)
	}
	if got[0].Attempts != 2 || got[0].LastError != "hub 500" || !got[0].QueuedAt.Equal(now) {
		t.Fatalf("entry = %+v", got[0])
	}
	if err := o.Remove("fp1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.List(); len(got) != 0 {
		t.Fatalf("after Remove: %v", got)
	}
}

func TestOutboxScrubsErrorsAndBoundsQueue(t *testing.T) {
	o := NewOutbox(filepath.Join(t.TempDir(), "outbox.json"))
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	secret := "ghp_" + strings.Repeat("a", 36)
	if err := o.Add(Report{Fingerprint: "leak", Body: "b"}, errors.New("Authorization: token "+secret), now); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.List(); len(got) != 1 || strings.Contains(got[0].LastError, secret) {
		t.Fatalf("outbox stored a credential: %+v", got)
	}
	for i := 0; i < OutboxMaxEntries+5; i++ {
		if err := o.Add(Report{Fingerprint: fmt.Sprintf("fp%d", i), Body: "b"}, nil, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := o.List()
	if len(got) != OutboxMaxEntries {
		t.Fatalf("len = %d, want the cap %d", len(got), OutboxMaxEntries)
	}
	if err := o.Add(Report{Fingerprint: "fresh", Body: "b"}, nil, now.Add(OutboxMaxAge+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.List(); len(got) != 1 {
		t.Fatalf("entries older than %s must age out; len = %d", OutboxMaxAge, len(got))
	}
}
