## Fixed

### Inbox folder rail
- The folder rail now renders even when the user has zero folders, showing the "New folder" control so the first folder can be created. Previously the rail was absent entirely for fresh users because the API omitted the `folders` field (nil with `omitempty`).
- Duplicate folder names are rejected with a clear error (409 Conflict) both client-side and server-side, on create and rename.
- The "New folder" button meets the 44px minimum touch target.
- Role gating for folder write actions (create, rename, delete, move) now matches the server's `requireInboxAccess`: owner, merger, and read-write are admitted; read-only and view-only get 403 with no data in the body.

### Plaud timestamps
- A Plaud note whose title is a timestamp (e.g. `2026-12-02 12:02:14`) but whose MCP payload carries no time fields now uses that name timestamp as its `RecordedAt`. The fallback chain is: `start_at` → `created_at` → `modified_at` → name timestamp. A note with no real timestamp anywhere remains undated (`NO DATE`).
- The fact's `UpdatedAt` follows the same real time so the fact's synthesized time is never the sync time.

### Cross-source date sort
- All Inbox sources (Plaud, uploads, facts, email, meetings) now form one total order by `RecordedAt` in both Newest and Oldest directions. Undated items are pinned last in both directions — "No date" never opens the list.
- The server-side `ReverseOldest` reverses only the dated prefix; the undated tail stays pinned. The client's date groups derive from the same `RecordedAt` that drove the sort, so a row never appears in a date group that contradicts its position.
- Tests assert the exact Newest and Oldest sequences for a mixed-source fixture, and that each item's position is consistent with its own timestamp.