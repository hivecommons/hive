package hivectl

import (
	"errors"
	"reflect"
	"testing"
)

func intakeSnap() relayStatusSnapshot {
	var snap relayStatusSnapshot
	snap.Subscriptions = append(snap.Subscriptions, struct {
		Hive      string `json:"hive"`
		Readiness string `json:"readiness"`
	}{Hive: "https://a.example"}, struct {
		Hive      string `json:"hive"`
		Readiness string `json:"readiness"`
	}{Hive: "https://b.example"})
	return snap
}

func TestNextRelayIntake(t *testing.T) {
	snap := intakeSnap()
	got, err := nextRelayIntake(snap, RelayIntakeV1{}, true, []string{"b.example", "https://a.example/"})
	if err != nil || got.All || !reflect.DeepEqual(got.Hives, []string{"https://a.example", "https://b.example"}) {
		t.Fatalf("stop two hives = %+v, %v", got, err)
	}
	got, err = nextRelayIntake(snap, got, false, []string{"a.example"})
	if err != nil || !reflect.DeepEqual(got.Hives, []string{"https://b.example"}) {
		t.Fatalf("resume one hive = %+v, %v", got, err)
	}
	if got, err = nextRelayIntake(snap, got, true, nil); err != nil || !got.All {
		t.Fatalf("stop relay-wide = %+v, %v", got, err)
	}
	if _, err = nextRelayIntake(snap, got, false, []string{"a.example"}); !errors.Is(err, ErrRelayIntakeAllStopped) {
		t.Fatalf("resume one hive of a stopped relay = %v, want ErrRelayIntakeAllStopped", err)
	}
	if got, err = nextRelayIntake(snap, got, false, nil); err != nil || got.All || len(got.Hives) != 0 {
		t.Fatalf("resume all = %+v, %v", got, err)
	}
	if _, err = nextRelayIntake(snap, RelayIntakeV1{}, true, []string{"nope.example"}); !errors.Is(err, ErrRelayUnknownHive) {
		t.Fatalf("unknown hive = %v, want ErrRelayUnknownHive", err)
	}
}
