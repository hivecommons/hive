package main

import (
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// hivecommons/hive#26253: a fix kick reserves its PR at the send. One a worker
// took since the plan is not sent, is not a failure of the agent, and leaves
// the agent's lane free for its next message.
func TestDispatchAgentKicksYieldsFixTakenSincePlan(t *testing.T) {
	fix := scheduler.KickMessage{Agent: "scanner", Message: "fix 7"}
	next := scheduler.KickMessage{Agent: "scanner", Message: "routine"}
	kicks := map[string]review.DispatchKick{reviewKickKey(fix): {Kind: "fix", Repo: "o/r", Number: 7, HeadSHA: "abc", Agent: "scanner"}}
	reserve := func(repo string, number int, head, agent string) (func(bool), string, bool) {
		if repo != "o/r" || number != 7 || head != "abc" || agent != "scanner" {
			t.Errorf("reserve(%s, %d, %s, %s)", repo, number, head, agent)
		}
		return func(bool) {}, "alice#w1", false
	}
	r := newKickDispatchRecorder()
	deps := r.deps()
	deps.sendKick = fixKickReservingSender(kicks, reserve, deps.sendKick, slog.Default())
	deps.onFailed = func(msg scheduler.KickMessage, err error) {
		t.Errorf("onFailed(%q, %v): a yield is not a failure", msg.Message, err)
	}
	delivered := dispatchAgentKicks([]scheduler.KickMessage{fix, next}, false, deps, slog.Default())
	if len(delivered) != 1 || len(r.sent) != 1 {
		t.Fatalf("delivered %v, sent %v; want only the routine kick", delivered, r.sent)
	}
}

// The hold's done call carries the send's result, and only a fix reserves.
// The kick id passes through untouched on both the reserving and the
// pass-through paths (#28931): the wrapper never mints or rewrites one.
func TestFixKickReservingSenderReportsTheSend(t *testing.T) {
	boom := errors.New("boom")
	kicks := map[string]review.DispatchKick{
		"scanner\x00fix":     {Kind: "fix", Repo: "o/r", Number: 7},
		"reviewer\x00review": {Kind: "review", Repo: "o/r", Number: 7},
	}
	var results []bool
	reserve := func(string, int, string, string) (func(bool), string, bool) {
		return func(sent bool) { results = append(results, sent) }, "", true
	}
	var sendErr error
	var gotIDs []string
	send := fixKickReservingSender(kicks, reserve, func(_, _, kickID string) error {
		gotIDs = append(gotIDs, kickID)
		return sendErr
	}, slog.Default())
	if err := send("scanner", "fix", "k-one"); err != nil {
		t.Fatal(err)
	}
	sendErr = boom
	if err := send("scanner", "fix", "k-two"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send's own", err)
	}
	_ = send("reviewer", "review", "k-three")
	_ = send("scanner", "routine", "k-four")
	if len(results) != 2 || !results[0] || results[1] {
		t.Fatalf("done calls = %v, want [true false] and none for other messages", results)
	}
	if want := []string{"k-one", "k-two", "k-three", "k-four"}; !reflect.DeepEqual(gotIDs, want) {
		t.Fatalf("kick ids = %v, want %v passed through every path", gotIDs, want)
	}
}
