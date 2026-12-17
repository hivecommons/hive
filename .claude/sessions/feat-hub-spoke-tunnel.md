# feat/hub-spoke-tunnel (#24407)
Added pkg/hubtunnel (mux over one WebSocket, hub Registry + proxy, spoke dialer), hub routes /api/tunnel and /h/, hub.tunnel config.
Not done: hub-routed contribute URL in the relay offer and the listing, heartbeat reporting of tunnel state, per-hive bandwidth limits, Ask Hive over the tunnel.
Tests were not run locally (AGENTS.md: CI is the verdict).
