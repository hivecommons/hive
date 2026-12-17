package spoke

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	spokesig "github.com/hivecommons/hive/pkg/spoke"
)

func TestOwnerActionRequiresIndependentApproval(t *testing.T) {
	const hiveID = "byo-alice--demo"
	ownerPub, ownerPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	hubPub, hubPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	hubSeed := hex.EncodeToString(hubPriv.Seed())
	t.Setenv(EnvSSOPublicKey, hex.EncodeToString(hubPub))
	t.Setenv(EnvMirrorHubURL, "")
	t.Setenv(spokesig.EnvVerifyMode, "log-only")
	oldStateDir := spokeVerifierStateDir
	spokeVerifierStateDir = t.TempDir()
	heartbeatVerifierOnce = sync.Once{}
	t.Cleanup(func() {
		spokeVerifierStateDir = oldStateDir
		heartbeatVerifierOnce = sync.Once{}
		heartbeatVerifier = nil
	})

	cfg := config.HubConfig{OwnerActions: []string{"breaker", "restart"}, OwnerActionPublicKey: hex.EncodeToString(ownerPub)}
	dashboard := config.DashboardConfig{AuthorizedUsers: []string{"alice:owner", "bob:read"}}
	now := time.Now().Truncate(time.Second)
	action := OwnerAction{
		ID: "oa-owner-nonce", Kind: "breaker", Args: map[string]string{"state": "engage"}, RequestedBy: "alice",
		Approval: &spokesig.OwnerActionApproval{ExpiresAt: now.Add(time.Minute).Unix()},
	}
	sign := func(a *OwnerAction, forHive string, key ed25519.PrivateKey) {
		t.Helper()
		payload := spokesig.OwnerActionSigningPayload(forHive, a.ID, a.Kind, a.Args, a.RequestedBy, a.Approval.ExpiresAt)
		a.Approval.Signature = spokesig.SignBody(hex.EncodeToString(key.Seed()), payload)
	}
	// Sign the documented wire representation independently of the verifier.
	payload := `{"domain":"hive-owner-action/v1","hive_id":"byo-alice--demo","id":"oa-owner-nonce","kind":"breaker","args":{"state":"engage"},"requested_by":"alice","expires_at":` +
		strconv.FormatInt(action.Approval.ExpiresAt, 10) + `}`
	action.Approval.Signature = spokesig.SignBody(hex.EncodeToString(ownerPriv.Seed()), []byte(payload))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var seq int64
	send := func(a OwnerAction, signReply bool) *HeartbeatResponse {
		t.Helper()
		seq++
		raw, err := json.Marshal(HeartbeatResponse{
			OwnerAction: &a, SigHiveID: hiveID, SigSeq: seq, SigVersion: spokesig.SigVersion,
		})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if signReply {
				w.Header().Set(spokesig.SigHeader, spokesig.SignBody(hubSeed, raw))
			}
			_, _ = w.Write(raw)
		}))
		defer srv.Close()
		resp := postHeartbeatToHub(context.Background(), srv.URL, &HeartbeatPayload{HiveID: hiveID}, logger)
		if resp == nil {
			t.Fatal("heartbeat reply was rejected in log-only mode")
		}
		return resp
	}

	for _, tc := range []struct {
		name        string
		change      func(*OwnerAction, *config.HubConfig)
		unsigned    bool
		wantExecute bool
	}{
		{name: "verified owner approval", wantExecute: true},
		{name: "missing proof", change: func(a *OwnerAction, _ *config.HubConfig) { a.Approval = nil }},
		{name: "hub signed proof", change: func(a *OwnerAction, _ *config.HubConfig) { sign(a, hiveID, hubPriv) }},
		{name: "hub key enrolled", change: func(a *OwnerAction, c *config.HubConfig) {
			c.OwnerActionPublicKey = hex.EncodeToString(hubPub)
			sign(a, hiveID, hubPriv)
		}},
		{name: "unverified heartbeat in log-only mode", unsigned: true},
		{name: "no key enrolled", change: func(_ *OwnerAction, c *config.HubConfig) { c.OwnerActionPublicKey = "" }},
		{name: "not opted in", change: func(_ *OwnerAction, c *config.HubConfig) { c.OwnerActions = nil }},
		{name: "signed by non-owner", change: func(a *OwnerAction, _ *config.HubConfig) {
			a.RequestedBy = "bob"
			sign(a, hiveID, ownerPriv)
		}},
		{name: "owner changed", change: func(a *OwnerAction, _ *config.HubConfig) { a.RequestedBy = "ALICE" }},
		{name: "wrong hive", change: func(a *OwnerAction, _ *config.HubConfig) { sign(a, "byo-alice--other", ownerPriv) }},
		{name: "action changed", change: func(a *OwnerAction, _ *config.HubConfig) { a.Kind = "restart" }},
		{name: "arguments changed", change: func(a *OwnerAction, _ *config.HubConfig) { a.Args["state"] = "release" }},
		{name: "ID changed", change: func(a *OwnerAction, _ *config.HubConfig) { a.ID += "-different" }},
		{name: "expiry changed", change: func(a *OwnerAction, _ *config.HubConfig) { a.Approval.ExpiresAt++ }},
		{name: "expired", change: func(a *OwnerAction, _ *config.HubConfig) {
			a.Approval.ExpiresAt = now.Unix()
			sign(a, hiveID, ownerPriv)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, c, approval := action, cfg, *action.Approval
			a.Args, a.Approval = maps.Clone(action.Args), &approval
			if tc.change != nil {
				tc.change(&a, &c)
			}
			policy := NewOwnerActionPolicy(hiveID, c, dashboard)
			calls := 0
			callback := func(got *OwnerAction) error {
				if got.ID != a.ID || got.Kind != a.Kind || !maps.Equal(got.Args, a.Args) {
					t.Errorf("callback action = %+v, want %+v", got, a)
				}
				calls++
				return nil
			}
			ack := policy.dispatch(send(a, !tc.unsigned), callback, now, logger)
			if tc.wantExecute {
				if calls != 1 || ack != (ownerActionAck{ID: a.ID, Result: OwnerActionResultOK}) {
					t.Fatalf("verified approval: callback calls = %d, ack = %+v", calls, ack)
				}
				rejected := ownerActionAck{ID: a.ID, Result: OwnerActionResultRejected}
				if ack := policy.dispatch(send(a, true), callback, now, logger); calls != 1 || ack != rejected {
					t.Fatalf("redelivery: calls = %d, ack = %+v", calls, ack)
				}
				// A restart (possibly caused by the action) loses in-memory state;
				// the persisted record must still stop a redelivery.
				restarted := NewOwnerActionPolicy(hiveID, c, dashboard)
				if ack := restarted.dispatch(send(a, true), callback, now, logger); calls != 1 || ack != rejected {
					t.Fatalf("redelivery after restart: calls = %d, ack = %+v", calls, ack)
				}
			} else if calls != 0 || ack != (ownerActionAck{ID: a.ID, Result: OwnerActionResultRejected}) {
				t.Fatalf("unapproved action: callback calls = %d, ack = %+v", calls, ack)
			}
		})
	}

	t.Run("failure is reported in the ack", func(t *testing.T) {
		a, approval := action, *action.Approval
		a.ID, a.Approval = "oa-owner-fails", &approval
		sign(&a, hiveID, ownerPriv)
		policy := NewOwnerActionPolicy(hiveID, cfg, dashboard)
		ack := policy.dispatch(send(a, true), func(*OwnerAction) error { return errors.New("bridge\nnot mounted") }, now, logger)
		if ack != (ownerActionAck{ID: a.ID, Result: "failed: bridge not mounted"}) {
			t.Fatalf("ack = %+v", ack)
		}
	})

	t.Run("corrupt replay record is not run", func(t *testing.T) {
		a, approval := action, *action.Approval
		a.ID, a.Approval = "oa-owner-corrupt-record", &approval
		sign(&a, hiveID, ownerPriv)
		stateDir := spokeVerifierStateDir
		spokeVerifierStateDir = t.TempDir()
		defer func() { spokeVerifierStateDir = stateDir }()
		path := filepath.Join(spokeVerifierStateDir, ownerActionConsumedFile)
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		policy := NewOwnerActionPolicy(hiveID, cfg, dashboard)
		calls := 0
		callback := func(*OwnerAction) error { calls++; return nil }
		ack := policy.dispatch(send(a, true), callback, now, logger)
		if calls != 0 || ack.ID != a.ID || !strings.HasPrefix(ack.Result, "failed: replay record unusable") {
			t.Fatalf("calls = %d, ack = %+v", calls, ack)
		}
		if raw, _ := os.ReadFile(path); string(raw) != "{not json" {
			t.Fatalf("corrupt record was overwritten: %q", raw)
		}
		// Once the record is readable again the same policy runs the action.
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if ack := policy.dispatch(send(a, true), callback, now, logger); calls != 1 || ack.Result != OwnerActionResultOK {
			t.Fatalf("after repair: calls = %d, ack = %+v", calls, ack)
		}
	})

	t.Run("unrecordable approval is not run", func(t *testing.T) {
		a, approval := action, *action.Approval
		a.ID, a.Approval = "oa-owner-unrecorded", &approval
		sign(&a, hiveID, ownerPriv)
		stateDir := spokeVerifierStateDir
		spokeVerifierStateDir = filepath.Join(t.TempDir(), "missing")
		defer func() { spokeVerifierStateDir = stateDir }()
		policy := NewOwnerActionPolicy(hiveID, cfg, dashboard)
		calls := 0
		ack := policy.dispatch(send(a, true), func(*OwnerAction) error { calls++; return nil }, now, logger)
		if calls != 0 || ack.ID != a.ID || !strings.HasPrefix(ack.Result, "failed: ") {
			t.Fatalf("calls = %d, ack = %+v", calls, ack)
		}
	})
}
