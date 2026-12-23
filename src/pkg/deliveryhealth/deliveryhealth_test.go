package deliveryhealth

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func find(t *testing.T, path, backend string) Backend {
	t.Helper()
	for _, b := range Snapshot() {
		if b.Path == path && b.Backend == backend {
			return b
		}
	}
	t.Fatalf("no entry for %s/%s in %+v", path, backend, Snapshot())
	return Backend{}
}

func TestRecordSend_StreakResetsOnSuccess(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	RecordSend(PathChat, "discord", OutcomeDropped, "boom")
	RecordSend(PathChat, "discord", OutcomeQueueFull, "outbound queue full")
	RecordSend(PathChat, "discord", OutcomeRateLimited, "")
	b := find(t, PathChat, "discord")
	if b.SendFailureStreak != 2 {
		t.Fatalf("streak = %d, want 2 (rate_limited does not count)", b.SendFailureStreak)
	}
	if b.Counts[OutcomeDropped] != 1 || b.Counts[OutcomeQueueFull] != 1 || b.Counts[OutcomeRateLimited] != 1 {
		t.Fatalf("counts = %v", b.Counts)
	}
	RecordSend(PathChat, "discord", OutcomeSent, "")
	b = find(t, PathChat, "discord")
	if b.SendFailureStreak != 0 || b.LastSent.IsZero() || b.Counts[OutcomeSent] != 1 {
		t.Fatalf("after success: %+v", b)
	}
}

func TestRecordSend_IgnoresEmptyBackend(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	RecordSend(PathChat, "", OutcomeDropped, "x")
	RecordPoll(PathChat, "", errors.New("x"), true)
	if got := Snapshot(); len(got) != 0 {
		t.Fatalf("snapshot = %+v, want empty", got)
	}
}

func TestRecordPoll_AuthRejectedPersistsUntilSuccess(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	RecordPoll(PathChat, "discord", errors.New("401"), true)
	first := find(t, PathChat, "discord").AuthRejectedSince
	if first.IsZero() {
		t.Fatal("auth rejection not recorded")
	}
	RecordPoll(PathChat, "discord", errors.New("401"), true)
	b := find(t, PathChat, "discord")
	if !b.AuthRejectedSince.Equal(first) {
		t.Fatalf("AuthRejectedSince moved: %v -> %v", first, b.AuthRejectedSince)
	}
	if b.Counts[OutcomePollAuthRejected] != 2 || b.PollFailureStreak != 2 {
		t.Fatalf("counts=%v streak=%d", b.Counts, b.PollFailureStreak)
	}
	if st, _ := Grade(b); st != "fail" {
		t.Fatalf("grade = %s, want fail", st)
	}
	RecordPoll(PathChat, "discord", nil, false)
	b = find(t, PathChat, "discord")
	if !b.AuthRejectedSince.IsZero() || b.PollFailureStreak != 0 || b.LastPollOK.IsZero() {
		t.Fatalf("after success: %+v", b)
	}
	if st, _ := Grade(b); st != "pass" {
		t.Fatalf("grade = %s, want pass", st)
	}
}

func TestGrade(t *testing.T) {
	cases := []struct {
		name string
		b    Backend
		want string
	}{
		{"healthy", Backend{Path: PathChat, Backend: "slack"}, "pass"},
		{"auth", Backend{Path: PathChat, Backend: "discord", AuthRejectedSince: time.Unix(1, 0)}, "fail"},
		{"send streak", Backend{Path: PathNotify, Backend: "ntfy", SendFailureStreak: SendFailureStreakWarn}, "warn"},
		{"short send streak", Backend{Path: PathNotify, Backend: "ntfy", SendFailureStreak: SendFailureStreakWarn - 1}, "pass"},
		{"poll streak", Backend{Path: PathChat, Backend: "discord", PollFailureStreak: PollFailureStreakWarn}, "warn"},
	}
	for _, tc := range cases {
		if got, _ := Grade(tc.b); got != tc.want {
			t.Errorf("%s: grade = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestCheck_WorstWinsAndNamesProblems(t *testing.T) {
	if _, _, ok := Check(nil); ok {
		t.Fatal("empty snapshot should omit the check")
	}
	st, detail, ok := Check([]Backend{
		{Path: PathChat, Backend: "slack"},
		{Path: PathNotify, Backend: "ntfy", SendFailureStreak: 5, LastError: "send failed"},
		{Path: PathChat, Backend: "discord", AuthRejectedSince: time.Unix(1, 0)},
	})
	if !ok || st != "fail" {
		t.Fatalf("status = %s ok=%v, want fail", st, ok)
	}
	if !strings.Contains(detail, "chat/discord") || !strings.Contains(detail, "notify/ntfy") || strings.Contains(detail, "slack") {
		t.Fatalf("detail = %q", detail)
	}
	st, detail, _ = Check([]Backend{{Path: PathChat, Backend: "slack"}})
	if st != "pass" || !strings.Contains(detail, "1 channel(s) delivering") {
		t.Fatalf("status=%s detail=%q", st, detail)
	}
}

func TestRecordSend_EmptyReasonKeepsLastError(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	RecordSend(PathNotify, "ntfy", OutcomeDropped, "")
	if got := find(t, PathNotify, "ntfy").LastError; got != "" {
		t.Fatalf("LastError = %q after a reasonless drop, want empty", got)
	}
	RecordSend(PathNotify, "ntfy", OutcomeDropped, "send failed")
	RecordSend(PathNotify, "ntfy", OutcomeQueueFull, "")
	if got := find(t, PathNotify, "ntfy").LastError; got != "send failed" {
		t.Fatalf("LastError = %q, want the last non-empty reason kept", got)
	}
}

func TestRecordPoll_TransientFailureClearsAuthRejection(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	RecordPoll(PathChat, "discord", errors.New("401"), true)
	RecordPoll(PathChat, "discord", errors.New("connection reset"), false)
	b := find(t, PathChat, "discord")
	if b.Counts[OutcomePollFailed] != 1 || b.Counts[OutcomePollAuthRejected] != 1 {
		t.Fatalf("counts = %v, want one of each", b.Counts)
	}
	if !b.AuthRejectedSince.IsZero() {
		t.Fatalf("AuthRejectedSince = %v, want cleared by a transient failure", b.AuthRejectedSince)
	}
	if b.PollFailureStreak != 2 || b.LastError != "connection reset" {
		t.Fatalf("streak=%d lastError=%q", b.PollFailureStreak, b.LastError)
	}
}

func TestSnapshot_SortedByPathThenBackend(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	RecordSend(PathNotify, "slack", OutcomeSent, "")
	RecordSend(PathChat, "slack", OutcomeSent, "")
	RecordSend(PathNotify, "discord", OutcomeSent, "")
	RecordSend(PathChat, "discord", OutcomeSent, "")
	var got []string
	for _, b := range Snapshot() {
		got = append(got, b.Path+"/"+b.Backend)
	}
	want := "chat/discord,chat/slack,notify/discord,notify/slack"
	if strings.Join(got, ",") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

func TestGrade_BoundariesAndDetail(t *testing.T) {
	if st, _ := Grade(Backend{Path: PathChat, Backend: "discord", PollFailureStreak: PollFailureStreakWarn - 1}); st != "pass" {
		t.Fatalf("short poll streak grade = %s, want pass", st)
	}
	st, d := Grade(Backend{Path: PathNotify, Backend: "ntfy", SendFailureStreak: SendFailureStreakWarn})
	if st != "warn" || !strings.Contains(d, "notify/ntfy") || !strings.Contains(d, "unknown error") {
		t.Fatalf("send streak with no reason: %s %q", st, d)
	}
	st, d = Grade(Backend{Path: PathChat, Backend: "discord", PollFailureStreak: PollFailureStreakWarn, LastError: "timeout"})
	if st != "warn" || !strings.Contains(d, "inbound polls failed (timeout)") || strings.Contains(d, "unknown error") {
		t.Fatalf("poll streak with reason: %s %q", st, d)
	}
}

func TestCheck_WarnAfterFailStaysFail(t *testing.T) {
	st, detail, ok := Check([]Backend{
		{Path: PathChat, Backend: "discord", AuthRejectedSince: time.Unix(1, 0)},
		{Path: PathNotify, Backend: "ntfy", SendFailureStreak: SendFailureStreakWarn},
	})
	if !ok || st != "fail" {
		t.Fatalf("status = %s ok=%v, want fail (a later warn must not downgrade it)", st, ok)
	}
	if !strings.Contains(detail, "chat/discord") || !strings.Contains(detail, "notify/ntfy") {
		t.Fatalf("detail = %q", detail)
	}
}
