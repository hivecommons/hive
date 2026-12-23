package lanes

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Lane operation instruments (hivecommons/hive#26096). Like the serve and
// callback request instruments they sit on the global providers, which are
// OTel's delegating no-ops until a host registers an SDK provider, so
// recording costs nothing by default.
//
// Attributes are bounded: the lane id and the operation. Operations are only
// recorded after authorize has accepted the lane, so the lane attribute is
// always one of the fixed registry lanes — never a client-supplied free-form
// id. Never a group name, project, receipt or payload.
const (
	lanesInstrumentationName = "github.com/hivecommons/hive/crux/lanes"

	laneOpsMetric = "crux.lanes.operations"
)

// Operation labels for the lanes counter; a closed enum, so the counter's
// cardinality is lanes x operations, both fixed by configuration.
const (
	opClaim      = "claim"
	opClaimRetry = "claim_retry"
	opAck        = "ack"
	opNack       = "nack"
	opRenew      = "renew"
	opRecover    = "recover"
	opCapacity   = "capacity_rejected"
	opConflict   = "conflict"
)

var (
	attrLane   = attribute.Key("lane")
	attrLaneOp = attribute.Key("operation")
)

// laneMetrics holds the lane operation counter.
type laneMetrics struct {
	operations metric.Int64Counter
}

func newLaneMetrics(meter metric.Meter) laneMetrics {
	// Instrument constructors only fail on an invalid name or unit; both are
	// constants here, and the returned instrument is a usable no-op either way.
	operations, _ := meter.Int64Counter(laneOpsMetric,
		metric.WithDescription("Crux lane broker operations, by lane and operation."))
	return laneMetrics{operations: operations}
}

var globalLaneMetrics = sync.OnceValue(func() laneMetrics {
	return newLaneMetrics(otel.Meter(lanesInstrumentationName))
})

// recordLaneOp counts one operation on a lane. Callers must have passed
// authorize for the same lane, so the lane attribute stays within the
// configured registry.
func recordLaneOp(ctx context.Context, lane, operation string) {
	globalLaneMetrics().operations.Add(ctx, 1,
		metric.WithAttributes(attrLane.String(lane), attrLaneOp.String(operation)))
}
