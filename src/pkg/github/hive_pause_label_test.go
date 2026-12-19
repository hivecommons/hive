package github

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// A pause label stamped with a hive id that is not this hive's must never gate
// the item, and must be reported once, not on every cycle: its hive is gone,
// so nothing will ever lift it and honouring it freezes the item forever.
func TestForeignHivePauseLabel_DoesNotHoldAndReportsOnce(t *testing.T) {
	resetStaleHivePauseReports()
	const hiveID = "hosted-available-oke-11-placeholder-r05x"
	own := CanonicalHiveHoldLabel(hiveID)

	// A different hosted id with the same visible 30-character prefix: GitHub's
	// 50-character cap truncates both to "hive-pause/hosted-available-oke-11-placeh-",
	// and the appended digest is what tells them apart.
	foreignTruncated := CanonicalHiveHoldLabel("hosted-available-oke-11-placeholder-9z9z")
	// A plain (under-the-cap) foreign spelling. "placeholder" contains the
	// literal "hold", so before the fix the generic substring rule read this
	// label as a hold on every hive.
	foreignPlain := "hive-pause/hosted-available-oke-11-placeholder-other"
	for _, label := range []string{foreignTruncated, foreignPlain} {
		if strings.EqualFold(label, own) {
			t.Fatalf("test premise broken: %q equals this hive's own pause label %q", label, own)
		}
		if !strings.HasPrefix(strings.ToLower(label), HiveHoldLabelPrefix) {
			t.Fatalf("test premise broken: %q is not a pause label", label)
		}
		if HasHoldLabelWith([]string{label}, []string{own}) {
			t.Fatalf("foreign pause label %q must not hold its item", label)
		}
	}
	if !strings.Contains(foreignPlain, "hold") {
		t.Fatalf("test premise broken: %q must contain %q to exercise the substring rule", foreignPlain, "hold")
	}

	c := &Client{}
	c.SetHoldLabels([]string{own})
	for _, label := range []string{foreignTruncated, foreignPlain} {
		if c.IsHeldLabels([]string{"kind/feature", label}) {
			t.Fatalf("client must not hold on foreign pause label %q", label)
		}
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	labels := []string{"kind/feature", foreignPlain}
	if got := c.ReportStaleHivePauseHolds(logger, "hivecommons/hive", 18524, labels); len(got) != 1 || got[0].Label != foreignPlain {
		t.Fatalf("first report = %+v, want exactly the foreign label", got)
	}
	if n := strings.Count(buf.String(), foreignPlain); n != 1 {
		t.Fatalf("foreign hold logged %d times, want once: %s", n, buf.String())
	}
	buf.Reset()
	if got := c.ReportStaleHivePauseHolds(logger, "hivecommons/hive", 18524, labels); len(got) != 0 {
		t.Fatalf("second report = %+v, want none: a stale hold is reported once, not per cycle", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("second cycle logged the stale hold again: %s", buf.String())
	}
	// A different item is its own report.
	if got := c.ReportStaleHivePauseHolds(logger, "hivecommons/hive", 20809, labels); len(got) != 1 {
		t.Fatalf("report for a second item = %+v, want one", got)
	}
}

// A pause label stamped with the CURRENT hive id still holds, exactly, and is
// not a stale report.
func TestCurrentHivePauseLabel_StillHolds(t *testing.T) {
	resetStaleHivePauseReports()
	const hiveID = "hosted-available-oke-11-placeholder-r05x"
	own := CanonicalHiveHoldLabel(hiveID)
	if !HasHoldLabelWith([]string{own}, []string{own}) {
		t.Fatalf("current hive pause label %q must hold its item", own)
	}
	c := &Client{}
	c.SetHoldLabels([]string{own})
	if !c.IsHeldLabels([]string{"kind/feature", own}) {
		t.Fatalf("client must hold on its own pause label %q", own)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	if got := c.ReportStaleHivePauseHolds(logger, "hivecommons/hive", 18524, []string{own}); len(got) != 0 {
		t.Fatalf("current hive pause label reported as stale: %+v", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("current hive pause label logged as stale: %s", buf.String())
	}
}

// ForeignHivePauseLabels is the pure classifier behind the report: pause
// labels not spelled as one of the configured hold labels, in order.
func TestForeignHivePauseLabels(t *testing.T) {
	own := CanonicalHiveHoldLabel("h1")
	got := ForeignHivePauseLabels(
		[]string{"kind/bug", own, "hive-pause/other", "hold", "hive-pause/third"},
		[]string{own, "sentinel"},
	)
	want := []string{"hive-pause/other", "hive-pause/third"}
	if len(got) != len(want) {
		t.Fatalf("foreign pause labels = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("foreign pause labels = %v, want %v", got, want)
		}
	}
	// No configured pause label at all: every pause label is foreign.
	if len(ForeignHivePauseLabels([]string{"hive-pause/x"}, nil)) != 1 {
		t.Fatal("a client with no pause label configured must report every pause label as foreign")
	}
}
