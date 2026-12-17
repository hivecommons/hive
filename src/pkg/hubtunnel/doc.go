// Package hubtunnel carries traffic from the hub to a self-hosted hive that
// cannot be reached directly (tailnet-only, behind NAT). The spoke opens one
// outbound, authenticated WebSocket to the hub; the hub opens multiplexed
// byte streams over it, each of which behaves as a net.Conn. The hub speaks
// ordinary HTTP (including WebSocket upgrades) over those streams, and the
// spoke serves them with its own handler restricted to the path prefixes the
// owner enabled, so the spoke's own auth, task tokens and audit are unchanged.
package hubtunnel
