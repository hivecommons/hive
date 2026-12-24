package serve

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/api"
	"github.com/hivecommons/hive/crux/internal/testutil"
	"github.com/hivecommons/hive/crux/lanes"
)

// publishLaneUntilItLands publishes a lane setup record whose only obligation
// is to exist exactly once. The broker fail-closes a publish whose reservation
// aged past the fixture's 2s retention while the call itself was slow — a
// loaded CI runner can stall the broker's file-store round trips that long
// (seen on hivecommons/hive#26006) — and the refused attempt leaves its
// reservation in the dedup bucket, so the identical publish keeps answering
// 409 until the reservation itself lapses. Retrying the same record is safe:
// when an attempt's message did land despite the refusal, the retry takes the
// broker's duplicate path and returns the original sequence, so a second copy
// is never published.
func publishLaneUntilItLands(t *testing.T, c *api.Client, ctx context.Context, lane string, in api.LanePublish) api.LanePublished {
	t.Helper()
	return testutil.EventuallyValue(t, 15*time.Second, func() (api.LanePublished, bool) {
		pub, err := c.PublishLane(ctx, lane, in)
		if err == nil {
			return pub, true
		}
		var se *api.StatusError
		// The cursor and stale codes are the aged reservation itself. The
		// unavailable code covers the window in which the lapsing reservation
		// disappears between the retry's create and its read; the broker is
		// in-process and healthy, so any other failure is real and fails the
		// test at once below.
		if errors.As(err, &se) && (se.Body.Code == api.CodeLaneCursor || se.Body.Code == api.CodeLaneStale || se.Body.Code == api.CodeLaneUnavailable) {
			return api.LanePublished{}, false
		}
		t.Fatalf("publish %s: %v", in.ID, err)
		return api.LanePublished{}, false
	}, "publish %s never landed: still refused on its aged reservation", in.ID)
}

func TestLaneRecoveryAPIAuthFencingAndSameNamespaceRestart(t *testing.T) {
	s, clients, _ := laneAPIFixtureConfig(t, func(c *lanes.Config) {
		c.Retention, c.Lease, c.AckRetention = 2*time.Second, 2*time.Second, 2*time.Second
		c.Dedup = lanes.MinDedup
	})
	ctx := context.Background()
	publishLaneUntilItLands(t, clients["atlas"], ctx, "exchange", api.LanePublish{ID: "old", Kind: api.LaneWork, Schema: "v1", Payload: []byte("old")})
	old, err := clients["atlas"].ClaimLane(ctx, "exchange", "workers")
	if err != nil || old == nil {
		t.Fatal("old claim", err)
	}
	gap := publishLaneUntilItLands(t, clients["atlas"], ctx, "exchange", api.LanePublish{ID: "gap", Kind: api.LaneEvent, Schema: "v1", Payload: []byte("gap")})
	var status api.LaneGroupState
	ticker := time.NewTicker(lanes.MinRetryDelay)
	defer ticker.Stop()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		status, err = clients["atlas"].InspectLaneGroup(ctx, "exchange", "workers")
		if err != nil {
			t.Fatal(err)
		}
		if status.FirstRetained > gap.Sequence && !old.Expires.After(time.Now()) {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("expired group prefix never became observable")
		}
	}
	in := api.LaneRecover{ID: "recover-gap", Revision: status.Revision,
		CursorThrough: status.FirstRetained - 1, Expired: status.Recoverable}
	if len(in.Expired) != 1 {
		t.Fatalf("own recoverable receipts not reported: %+v", status)
	}
	foreign, err := clients["beacon"].InspectLaneGroup(ctx, "exchange", "workers")
	if err != nil || len(foreign.Recoverable) != 0 {
		t.Fatal("other project's recovery receipt exposed", err)
	}
	_, err = clients["beacon"].RecoverLaneGroup(ctx, "exchange", "workers", in)
	requireLaneStatus(t, err, http.StatusForbidden)
	_, err = clients["atlas"].RecoverLaneGroup(ctx, "exchange", "beacon-only", in)
	requireLaneStatus(t, err, http.StatusForbidden)
	_, err = clients["admin"].RecoverLaneGroup(ctx, "exchange", "workers", in)
	requireLaneStatus(t, err, http.StatusUnauthorized)
	stale := in
	stale.Revision++
	_, err = clients["atlas"].RecoverLaneGroup(ctx, "exchange", "workers", stale)
	requireLaneStatus(t, err, http.StatusConflict)
	fresh := publishLaneUntilItLands(t, clients["atlas"], ctx, "exchange", api.LanePublish{ID: "fresh", Kind: api.LaneWork, Schema: "v1", Payload: []byte("fresh")})
	skip := in
	skip.CursorThrough = fresh.Sequence
	_, err = clients["atlas"].RecoverLaneGroup(ctx, "exchange", "workers", skip)
	requireLaneStatus(t, err, http.StatusConflict)
	requireLaneStatus(t, clients["atlas"].Do(ctx, http.MethodPost, api.PathLanes+"/exchange/groups/workers/recover", map[string]any{"id": in.ID, "revision": in.Revision, "project": "beacon"}, nil), http.StatusBadRequest)
	recovered, err := clients["atlas"].RecoverLaneGroup(ctx, "exchange", "workers", in)
	if err != nil || recovered.GapThrough != gap.Sequence {
		t.Fatalf("group recovery: %+v %v", recovered, err)
	}
	cfg := s.Lanes.Config()
	s.Lanes.Close()
	s.Lanes, err = lanes.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Lanes.Close)
	replayed, err := clients["atlas"].RecoverLaneGroup(ctx, "exchange", "workers", in)
	if err != nil || !reflect.DeepEqual(recovered, replayed) {
		t.Fatal("response loss/restart recovery was not idempotent", err)
	}
	resumed, err := clients["beacon"].ClaimLane(ctx, "exchange", "workers")
	if err != nil || resumed == nil || resumed.Sequence != fresh.Sequence {
		t.Fatal("same-namespace work stranded after recovery", err)
	}
	requireLaneStatus(t, clients["atlas"].AckLane(ctx, "exchange", "workers", api.LaneReceipt{Sequence: old.Sequence, Receipt: old.Receipt}), http.StatusConflict)
}
