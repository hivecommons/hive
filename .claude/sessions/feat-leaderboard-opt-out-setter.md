# feat/leaderboard-opt-out-setter (#25179)
Added the setter for the `leaderboard_opt_out` profile field: hub endpoint `PUT /api/v1/contributor/me/leaderboard-opt-out` (registration-token auth, required `opt_out` boolean, echoes the stored state, drops the caller's cached stats document) and `hivectl hives optout <name> [--opt-in]` (prints fresh stats to confirm `leaderboard: null`). Registered the `hives.leaderboard_opt_out` capability, added the openapi.json path entry and docs rows.
Not done: no web-UI control on the Me card (issue scopes the setter to hub endpoint + hivectl verb).
Tests were not run locally (AGENTS.md: CI is the verdict); gofmt clean, citation fixer re-run for the api_contribute.go line shift.
