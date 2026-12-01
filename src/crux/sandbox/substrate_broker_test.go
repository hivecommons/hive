package sandbox

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/hivecommons/hive/crux/sandbox/substratebridge"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

type nopBrokerWriter struct{}

func (nopBrokerWriter) Push(context.Context, io.Reader) (substratebroker.PushResult, error) {
	return substratebroker.PushResult{}, nil
}

func (nopBrokerWriter) OpenPR(context.Context, substratebroker.PRRequest) (substratebroker.PRResult, error) {
	return substratebroker.PRResult{}, nil
}

const brokerTestUID = "4f9c3a1e-8d2b-4c77-9e0a-6b5f1d2c3e4a"

func brokerSpec(reg *substratebroker.Registry) LaunchSpec {
	spec := substrateTestSpec()
	spec.Broker = &BrokerLaunch{Registry: reg, Repo: "hivecommons/widgets", Branch: "hive/deps/1", Writer: nopBrokerWriter{}}
	return spec
}

// The actor is live for the broker exactly while the kick's command runs:
// registered under the UID Substrate gave it, and released before the
// workspace is pulled back.
func TestSubstrateRunRegistersTheActorWhileTheKickRuns(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{actorUID: brokerTestUID, runResp: substratebridge.RunResponse{ExitCode: 0}}
	liveDuringRun, liveDuringPull := -1, -1
	fake.onRun = func() { liveDuringRun = reg.Live() }
	fake.onPull = func() { liveDuringPull = reg.Live() }
	if _, err := newTestSubstrate(fake).Run(context.Background(), brokerSpec(&reg)); err != nil {
		t.Fatal(err)
	}
	if liveDuringRun != 1 {
		t.Errorf("live kicks during the run = %d, want 1", liveDuringRun)
	}
	if liveDuringPull != 0 {
		t.Errorf("live kicks while pulling the workspace back = %d, want 0", liveDuringPull)
	}
	if reg.Live() != 0 {
		t.Errorf("live kicks after the run = %d", reg.Live())
	}
}

// Without a UID the broker cannot bind to the incarnation: the kick fails
// before the actor runs, and the actor is cleaned up.
func TestSubstrateRunRefusesBrokerWithoutActorUID(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{}
	_, err := newTestSubstrate(fake).Run(context.Background(), brokerSpec(&reg))
	if !errors.Is(err, ErrBrokerActorUID) {
		t.Fatalf("err = %v, want ErrBrokerActorUID", err)
	}
	if fake.saw("ResumeActor") || fake.saw("Run") {
		t.Error("the actor ran without a broker binding")
	}
	if !fake.saw("DeleteActor") {
		t.Error("the actor was not cleaned up")
	}
}

// A failure after registration releases the actor too.
func TestSubstrateRunReleasesBrokerOnFailure(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{actorUID: brokerTestUID, resumeErr: errors.New("boom")}
	if _, err := newTestSubstrate(fake).Run(context.Background(), brokerSpec(&reg)); err == nil {
		t.Fatal("resume failure did not fail the kick")
	}
	if reg.Live() != 0 {
		t.Errorf("live kicks after a failed kick = %d", reg.Live())
	}
}

// No broker launch is phase 2: nothing registered, and a kick without a UID
// still runs.
func TestSubstrateRunWithoutBrokerIsPhase2(t *testing.T) {
	fake := &fakeSubstrate{runResp: substratebridge.RunResponse{ExitCode: 0}}
	if _, err := newTestSubstrate(fake).Run(context.Background(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterBrokerValidates(t *testing.T) {
	if _, err := registerBroker(&BrokerLaunch{}, "hive", "a", brokerTestUID); err == nil {
		t.Error("a launch without a registry registered")
	}
	var reg substratebroker.Registry
	if _, err := registerBroker(&BrokerLaunch{Registry: &reg, Repo: "o/r", Branch: "b"}, "hive", "a", brokerTestUID); err == nil {
		t.Error("a launch without a writer registered")
	}
	release, err := registerBroker(nil, "hive", "a", "")
	if err != nil || release == nil {
		t.Errorf("nil launch: %v", err)
	}
	release()
}
