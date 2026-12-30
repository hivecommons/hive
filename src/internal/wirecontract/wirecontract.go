// Package wirecontract owns the cross-package wire literals — header names
// and on-disk file paths two packages in this module must agree on — that
// have no more natural home (hivecommons/hive#28450).
//
// A wire contract is a literal both sides of a seam must spell identically:
// the writer sets a header or writes a file, the reader reads it. When each
// side re-declares the literal privately, a rename on one side is CI-green
// (each side's tests exercise only its own copy) and the miss surfaces at
// runtime as silent data loss or a fail-closed outage. Declaring the literal
// once here, next to the seam it names, makes the sharing structural, the
// way SkinSigHeader (pkg/spoke) already does for skin signatures.
//
// Only root-module packages may import this package; the nested Crux module
// cannot (its contracts live inside crux/, e.g. crux/metricscache). The
// ratchet in internal/testutil (wire_contract_ratchet_test.go) fails when a
// new X-Hive-* header or /data/... path literal is declared in more than one
// package instead of being shared through a constant like these.
package wirecontract

// GatewayOriginalStatusHeader carries the status a handler actually wrote
// when its response is sent as 424 Failed Dependency so the hosted Ingress
// (which intercepts 502/503/504 with a generic "hive unavailable" body)
// passes the JSON error reason through instead. Set by the hub's feedback
// relay (pkg/hub feedback.go) and the spoke dashboard's hosted-gateway error
// path (pkg/dashboard hosted_gateway_status.go), read back by the spoke's
// feedback client (pkg/dashboard feedback.go) and mirrored once more in the
// browser (static-src/js/config-save.js, which cannot import Go). The 424
// carrier status itself is http.StatusFailedDependency on both sides.
const GatewayOriginalStatusHeader = "X-Hive-Status"

// HiveIDFile is the persistent file the hive ID is stored in across
// restarts, on the /data PVC. Written by the hive process at boot
// (cmd/hive loadOrGenerateHiveID) and by the dashboard's rename handler
// (pkg/dashboard api_hive_id.go); read by the OpenBao keystore provider for
// its default transit key name (pkg/keystore/openbao) and by the writers
// themselves.
const HiveIDFile = "/data/hive-id"
