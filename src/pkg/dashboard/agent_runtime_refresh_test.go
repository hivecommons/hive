package dashboard

import (
	"reflect"
	"strings"
	"testing"
)

// A runtime refresh says what each listed agent does now. It lists no other
// agent and changes no setting (hivecommons/hive#27873).
func TestBroadcastAgentRuntimeChangesOnlyWhatRuns(t *testing.T) {
	s := newTestServer()
	s.BroadcastAgentRuntime(&AgentStatusPayload{Agents: []FrontendAgent{{Name: "scanner"}}}, false)
	if s.status != nil {
		t.Fatal("a runtime refresh made up a status")
	}
	base := minimalPayload()
	base.Agents = []FrontendAgent{
		{Name: "reviewer", State: "stopped", Starting: true, Emoji: "new"},
		{Name: "added", State: "stopped"},
	}
	s.UpdateStatus(base)
	held := s.status
	payload := &AgentStatusPayload{Agents: []FrontendAgent{
		{Name: "reviewer", State: "running", Busy: "working", Emoji: "old"},
		{Name: "removed", State: "running"},
	}}
	for _, immediate := range []bool{false, true} {
		s.BroadcastAgentRuntime(payload, immediate)
	}
	got := s.status.Agents
	if len(got) != 2 || got[0].Name != "reviewer" || got[1].Name != "added" {
		t.Fatalf("agents = %+v, want the two the status listed", got)
	}
	if got[0].State != "running" || got[0].Starting || got[0].Busy != "working" || got[0].Emoji != "new" {
		t.Fatalf("reviewer = %+v, want it running with its published settings", got[0])
	}
	if held.Agents[0].State != "stopped" {
		t.Fatal("a status already handed to a reader was changed in place")
	}
}

// agentRuntimeKeptFields and agentRuntimeMergedFields name the two sides of the
// line copyAgentRuntime draws; see TestCopyAgentRuntimeBoundary.
var (
	agentRuntimeKeptFields = map[string]bool{
		// Identity of the served row; the rows are paired by name.
		"Name": true, "ID": true, "Session": true,
		// How the agent is configured: the card's own fields, then the
		// cadence and mode scheduling, the backend and model (with the
		// governor's echo of them), and the sandbox settings.
		"DisplayName": true, "Description": true, "Role": true, "SortOrder": true,
		"Emoji": true, "Color": true, "BeadRole": true, "Effect": true,
		"Managed": true, "ReplicaBase": true, "ReplicaIndex": true, "ReplicaCount": true,
		"Enabled": true, "OnDemand": true, "OffByCadence": true, "NoCadence": true,
		"UnscheduledInMode": true, "CadenceModes": true,
		"CLI": true, "Model": true, "ModelOwner": true, "BackendOwner": true,
		"ReasoningEffort": true, "Cadence": true,
		"PinnedCli": true, "PinnedModel": true, "PinnedBoth": true, "Pinned": true,
		"Mode": true, "ModeEmoji": true, "DefaultMode": true, "IsCustomMode": true,
		"NeedsRestart": true, "StatsConfig": true,
		"Sandboxed": true, "SandboxRuntime": true, "SandboxWarnings": true,
		"PauseSource": true, "PauseUntil": true,
		"GovBackend": true, "GovModel": true, "GovCostWeight": true,
	}
	agentRuntimeMergedFields = map[string]bool{
		// What the agent manager reports about the process, and what the
		// governor reports about its kicks, nudges and conditions.
		"State": true, "Starting": true, "Busy": true, "AwaitingCI": true,
		"CodeWork": true, "Paused": true, "PausedAt": true, "PausedReason": true,
		"PausedTrigger": true, "PausedBy": true, "OperatorStopped": true,
		"NeedsLogin": true, "LoginURL": true, "CredentialBridgeBroken": true,
		"AuthAvailable": true, "AuthKnown": true, "LastKick": true, "LastKickAt": true,
		"StyleSource": true, "NextKick": true, "NextKickAt": true, "NextKickIn": true,
		"Continuous": true, "ContinuousBackoff": true, "FrontendAgentContinuous": true,
		"SubAgentModels": true, "KicksUndeliverable": true, "BusySince": true,
		"LastTranscriptActivity": true, "Condition": true, "ConditionMessage": true,
		"Restarts": true, "LiveSummary": true, "DetailSummary": true,
		"StructuredStatus": true, "StatusEvidence": true, "SummaryUpdated": true,
		"GovReason": true, "ProxyViolations": true, "SandboxRun": true,
		"LastError": true, "StallNudges": true, "StallRecoveries": true,
		"ActionNudges": true, "TransientNudges": true, "SessionRssMb": true,
		"SessionAge": true, "SessionRecycles": true, "CIPollNudges": true,
		"LastAction": true, "Doing": true,
		"KickOutcome": true, "KickOutcomeReason": true, "KickOutcomeAt": true,
		"RepeatFailureCheck": true, "RepeatFailureCheckMessage": true, "RepeatFailureNote": true,
		"Run": true, "BackendAuthStatus": true, "BackendAuthSince": true,
		"BackendAuthLastError": true, "BackendAuthRefreshable": true,
		"QuotaExhausted": true, "InferenceLastError": true, "InferenceLastErrorAt": true,
		"Conditions": true, "WatchdogMode": true, "BlockedReason": true, "BlockedSince": true,
	}
)

// TestCopyAgentRuntimeBoundary holds the line copyAgentRuntime draws: the
// fields the agent manager and the governor report are merged from the fresh
// row, the ones read from the config stay as last served. Every field of
// FrontendAgent must be named on one side or the other, so a field added to
// the struct fails here until it is classified — the merged side is the
// default the copy gives it, but the choice must be made consciously, because
// a config field that slips over freezes a setting saved mid-cycle and a
// runtime field that slips under freezes a fact for the cycle's whole length
// (review of hivecommons/hive#27883).
func TestCopyAgentRuntimeBoundary(t *testing.T) {
	typ := reflect.TypeOf(FrontendAgent{})
	for _, side := range []struct {
		name   string
		fields map[string]bool
	}{
		{"kept", agentRuntimeKeptFields},
		{"merged", agentRuntimeMergedFields},
	} {
		for name := range side.fields {
			if _, ok := typ.FieldByName(name); !ok {
				t.Errorf("%s field %q is not a FrontendAgent field", side.name, name)
			}
			other := agentRuntimeMergedFields
			if side.name == "merged" {
				other = agentRuntimeKeptFields
			}
			if other[name] {
				t.Errorf("field %q is named on both sides of the runtime boundary", name)
			}
		}
	}

	var from, to FrontendAgent
	fillAgentRuntimeSentinels(t, reflect.ValueOf(&from).Elem(), "fresh")
	fillAgentRuntimeSentinels(t, reflect.ValueOf(&to).Elem(), "served")
	served := to
	copyAgentRuntime(&to, &from)

	for i := range typ.NumField() {
		field := typ.Field(i)
		name := field.Name
		fresh := reflect.ValueOf(from).Field(i)
		before := reflect.ValueOf(served).Field(i)
		got := reflect.ValueOf(to).Field(i)
		if sameAgentRuntimeValue(fresh, before) {
			t.Errorf("field %s: the fresh and served sentinels are equal, so the boundary is not exercised", name)
		}
		want := fresh
		if agentRuntimeKeptFields[name] {
			want = before
		} else if !agentRuntimeMergedFields[name] {
			t.Errorf("field %s is on neither side of the runtime boundary; classify it", name)
			continue
		}
		if !sameAgentRuntimeValue(got, want) {
			t.Errorf("field %s = %v, want the %s value %v", name, got, map[bool]string{true: "served", false: "fresh"}[agentRuntimeKeptFields[name]], want)
		}
	}
}

// fillAgentRuntimeSentinels sets every settable field of v to a sentinel
// derived from tag, so two fills with different tags differ in every field:
// scalars by value, pointers and slices by identity.
func fillAgentRuntimeSentinels(t *testing.T, v reflect.Value, tag string) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString(tag)
	case reflect.Bool:
		v.SetBool(tag == "fresh")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if tag == "fresh" {
			v.SetInt(1)
		} else {
			v.SetInt(2)
		}
	case reflect.Slice:
		if tag == "fresh" {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				fillAgentRuntimeSentinels(t, v.Field(i), tag)
			}
		}
	}
}

// sameAgentRuntimeValue compares two sentinel-filled values: pointers by
// identity (the sentinels cannot reach into every pointee, and the copy moves
// the pointer itself), everything else deeply.
func sameAgentRuntimeValue(a, b reflect.Value) bool {
	if a.Kind() == reflect.Pointer {
		return a.Pointer() == b.Pointer()
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// The digest is built after the status is published, so it joins the status
// that is served and the open pages are sent it.
func TestSetAdvisoryDigestReachesTheServedStatus(t *testing.T) {
	s := newTestServer()
	s.UpdateStatus(minimalPayload())
	before := s.status
	client := make(chan []byte, 1)
	s.sseMu.Lock()
	s.sseClients[client] = struct{}{}
	s.sseMu.Unlock()
	s.SetAdvisoryDigest("digest")
	select {
	case frame := <-client:
		if !strings.Contains(string(frame), `"advisoryDigest":"digest"`) {
			t.Fatalf("frame without the digest: %s", frame)
		}
	default:
		t.Fatal("an open page is not told about the new digest")
	}
	if s.status.AdvisoryDigest != "digest" {
		t.Fatalf("served digest = %v", s.status.AdvisoryDigest)
	}
	if before.AdvisoryDigest != nil {
		t.Fatal("a status already handed to a reader was changed in place")
	}
}
