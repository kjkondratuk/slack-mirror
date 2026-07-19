# slack-mirror bot — design

Extend the existing `slack-mirror` Slack app with a natural-language query bot so team members can search prior conversations and files that Slack's free-tier 90-day window has hidden.

## Goals

- Members can ask the bot in plain English, via @mention or DM, about anything ever mirrored.
- Bot returns the **verbatim** text of matching messages and re-attaches any files that were on them. No LLM synthesis of the content itself — Slack's free-tier retention is the reason this exists, so information must be preserved without paraphrase.
- Permalinks are useless (the linked source is what's expiring), so responses do not use them.
- Bot posts must not be re-mirrored — no feedback loop, no bloat.
- Design assumes growth to hundreds of thousands of messages.

## Non-goals (v1)

- Per-requester channel-membership access control. All queries search all bot-monitored channels. `#data-privacy-and-security-compliance` is currently one of those — surface that in rollout comms.
- Slash commands, paginated "more results", cross-channel thread reconstruction, query-quality dashboards.
- Automatic model-version upgrades.

## Architecture

Everything runs inside the existing `slack-mirror serve` process on the existing GCE VM. No new binary, no new container, no new deployment artifact. Three subsystems added to `serve`:

1. **Embedder** — subscribes to storer events (`insert`, `update`, `delete`), batches text, calls Vertex AI `text-embedding-004`, writes vectors to `message_embeddings`. Runs a one-shot backfill sweep at startup for any un-embedded messages. Failures are logged and retried; embedding lag never blocks the mirror's write path.
2. **Query engine** — pure function `(query string) → []Hit`. Does query rewrite → parallel FTS5 + vector retrieval → RRF fusion → hydration. Unit-testable with mocked Vertex/DB deps.
3. **Bot handler** — new Slack event handlers on the same Socket Mode connection: `app_mention`, `message.im`, `block_actions` (interactive components). Intercepts events authored by the bot's own user before they reach the storer.

Shared state: one SQLite handle (already there), one Slack client (already there), one new Vertex AI client. No new DB, no new process, no new port opened.

Failure isolation: query and embedding errors are per-request; the mirror event loop is unaffected. A handler panic kills the process, which systemd restarts in ~10 s (mirror was going to be down for those 10 s regardless).

## Data model

Two new tables. No changes to existing tables.

### `message_embeddings` (vec1 virtual table) + `message_embedding_meta` (sidecar)

`vec1` is an experimental vector-KNN SQLite extension maintained by the SQLite team and bundled by `ncruces/go-sqlite3` at `ext/vec1`. Its virtual-table module has a **fixed schema** (rowid + vector), so we pair it with a sidecar table for the message pointer / model / timestamp metadata:

```sql
CREATE VIRTUAL TABLE message_embeddings USING vec1;
-- vec1 exposes: rowid INTEGER, vector BLOB. No inline columns.

CREATE TABLE message_embedding_meta (
    rowid       INTEGER PRIMARY KEY,
    channel_id  TEXT NOT NULL,
    ts          TEXT NOT NULL,
    model       TEXT NOT NULL,
    embedded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    UNIQUE (channel_id, ts)
);
CREATE INDEX message_embedding_meta_channel_ts_idx ON message_embedding_meta(channel_id, ts);
```

- Indexed KNN via vec1's `WHERE vector MATCH ? AND k = ?` syntax (same shape as sqlite-vec), disk-persisted, no rebuild on restart. Chosen to avoid a scaling wall.
- Virtual tables don't honor SQL foreign keys. The storer's message-delete path deletes from both `message_embeddings` and `message_embedding_meta` by looking up the rowid.
- `model` lets us re-embed selectively when we upgrade the embedding model.

**Why vec1 and not sqlite-vec:** the `asg017/sqlite-vec-go-bindings/ncruces` package (which the design initially planned around) hasn't been updated for the modern ncruces API — it relies on a `sqlite3.Binary` variable removed in ncruces v0.33+. `vec1` is functionally equivalent (indexed vector KNN in pure-Go SQLite) and integrates via the same per-connection `Register(*sqlite3.Conn)` pattern as FTS5.

### SQLite driver migration: `modernc.org/sqlite` → `ncruces/go-sqlite3`

The codebase (before this feature) used `modernc.org/sqlite` (pure-Go, no cgo). We swap to `ncruces/go-sqlite3` (also pure-Go, wasm-based, no cgo) because its `ext/vec1` module provides the vector KNN capability.

- Both drivers implement `database/sql`. The change is the driver import, `sql.Open` driver name, and DSN prefix.
- ncruces has native FTS5 support (`ext/fts5` module), so the existing full-text search continues to work.
- Extensions (fts5, vec1) are wired via `driver.Open(dsn, func(c *sqlite3.Conn) error { … })` — one place, composable.
- Litestream is unaffected — it operates on the raw SQLite file, not through Go.
- Migration is a one-time change touching `internal/sqlitestore/sqlitestore.go` plus test-suite pass to verify parity on migrations, upserts, transactions, and FTS5.
- Estimated effort: half a day for the swap + careful test-suite validation.

### `pending_shares`

```sql
CREATE TABLE pending_shares (
    id           TEXT PRIMARY KEY,
    channel_id   TEXT NOT NULL,
    blocks_json  TEXT NOT NULL,
    file_ids     TEXT NOT NULL,     -- JSON array
    created_at   TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at   TIMESTAMP NOT NULL
);
```

Slack `block_actions.value` caps at ~2000 chars, so full response bodies can't ride inside the button. We stage them here and look up by short UUID on click. 24 h TTL, lazily deleted on each query (`DELETE ... WHERE expires_at < CURRENT_TIMESTAMP`).

### Migration

New file `internal/store/migrations/0003_bot.sql`. Existing goose-driven migrations apply on startup, so no operational step.

### Name resolution at query time

The LLM query rewrite emits `{ author: "Caleb", channel: "technical" }` (names, not IDs). Resolution is a SQL join against existing `users.real_name` / `users.username` / `channels.name` at query time (case-insensitive substring match). No new schema.

## Query pipeline

```
Slack event
  │
  ▼
[1] Ack immediately (< 100 ms)
  │
  ▼
[2] Extract query text (strip "<@BOTID>" prefix if @mention)
  │
  ▼
[3] Gemini Flash rewrite (~500 ms) → JSON:
      { semantic_query, author?, channel?, after?, before? }
  │
  ▼
[4] Two parallel retrievals, both filtered by author/channel/date in SQL:
      • FTS5:    SELECT ... FROM messages_fts   MATCH ? ORDER BY rank LIMIT 30
      • Vector:  embed query via Vertex,
                 SELECT meta.channel_id, meta.ts, distance
                 FROM message_embeddings e
                 JOIN message_embedding_meta meta ON meta.rowid = e.rowid
                 WHERE e.vector MATCH vec1_from_json(?) AND e.k = 100
                 ORDER BY distance
                 → hydrate hits, apply author/channel/date filters, keep top 30
  │
  ▼
[5] Reciprocal Rank Fusion (k=60), dedupe by (channel_id, ts)
  │
  ▼
[6] Take top N (10 for DM, 3 for ephemeral)
  │
  ▼
[7] Hydrate: full text, real names, channel name, files, thread parent for replies
  │
  ▼
[8] Build Slack blocks, post reply
```

RRF: `score(doc) = Σ 1 / (60 + rank_i(doc))` over each list. Standard k=60, no tuning.

Latency budget: ~1 s wall-clock. Slack wants event acks within 3 s; we ack in step 1 and do the rest in a goroutine.

### Failure modes

| Failure | Behavior |
|---|---|
| Gemini rewrite fails or returns invalid JSON | Retry once; on second failure, use raw text as `semantic_query`, no filters. Log warn. |
| Vertex embeddings API fails for query | Skip vector retrieval, FTS5-only. Log warn. |
| Both retrievals return empty | Reply "No matches found for that query. Try different keywords or broaden the search." |
| Message references a deleted file | Skip that file, show "1 attachment (no longer available)". |
| Empty query (bare @mention) | Reply with help snippet: `Ask me in plain English — e.g. @bot what did we decide about DrugBank?` |
| Query rewrite returns filter that resolves to zero rows (unknown author/channel) | Warn once in the reply, drop that filter, retry retrieval. |

## Slack integration surface

### New scopes (bot scopes, added to existing app; requires reinstall)

| Scope | Why |
|---|---|
| `chat:write` | Post DM responses, shared-to-channel messages, file re-uploads |
| `im:history` | Receive `message.im` events |
| `im:write` | Open DM channels with users who haven't DM'd first |

The bot posts only into channels where it is already a member (matching its search scope). No `chat:write.public` needed — "Share to Channel" targets the same channel where the @mention originated, and the bot is by definition a member there.

### New event subscriptions

- `app_mention`
- `message.im`

### Interactive components

Enabled on the app. Socket Mode delivers `block_actions` payloads. One handler: `share_to_channel` button.

### Anti-mirror

At `serve` startup, call `auth.test` to resolve the bot's own user ID. The storer drops any event where `msg.User == botUserID || msg.BotID == botID`.

### App manifest delta

```yaml
oauth_config:
  scopes:
    bot:
      # ... existing scopes ...
      - chat:write
      - im:history
      - im:write
settings:
  interactivity:
    is_enabled: true
  event_subscriptions:
    bot_events:
      # ... existing events ...
      - app_mention
      - message.im
```

## Response formatting

### DM (`chat.postMessage`, private to requester)

Header block:
> _Found 3 matches for "drug interaction database"_

For each hit, in ranked order:

```
[Rukmini Banerjee] in #technical · Jul 14, 2026 · 9:10 PM
> [verbatim message text as a Slack quote block, mentions & links preserved]
[if reply: preceded by:]
   ↳ replying to Caleb Hamilton, Jul 14, 4:31 PM: "Would all of you be able to move..."
[files: uploaded via files.upload with channels=DM_CHANNEL_ID, initial_comment linking to the hit]
```

### Ephemeral (`chat.postEphemeral`, only requester sees it in the mention's channel)

Same structure minus file uploads (Slack's `chat.postEphemeral` doesn't support real file attachments), plus a footer:

```
[N attachment(s) — click Share to Channel to include them]
[ Share to Channel ]   [ Dismiss ]
```

Button `value = "share:{pending_share_id}"`. Dismiss deletes the ephemeral via `response_url`.

### Share-to-channel action

On click:
1. Look up `pending_shares` row by id.
2. `chat.postMessage` to `channel_id` with the full blocks and a "_shared by @requester via @bot_" attribution line.
3. `files.upload` for each file in `file_ids`, streamed from GCS.
4. Delete the `pending_shares` row.

The shared post is authored by the bot user, so the storer's anti-mirror filter drops it.

### Verbatim rendering rules

- Slack mentions `<@U123>` preserved as-is; Slack renders them live at post time.
- Links preserved.
- Split into consecutive section blocks only if a message exceeds 3000 chars (Slack limit); no truncation.
- Header shows original `posted_at`; add `edited_at` only if it differs.

### File re-upload

Stream from `gs://slack-mirror-prod-dcebd9/files/{file_id}` directly into `files.upload`. Filename and mimetype from the `files` table. If `download_state='skipped'` (externally hosted), show `[external file: filename → url]` from the `raw` JSONB instead — those bytes aren't ours to re-serve.

## Configuration

All new env vars are optional with defaults. Bot stays off until explicitly enabled.

| Var | Default | Description |
|---|---|---|
| `BOT_ENABLED` | `false` | Feature flag; when `false`, `serve` behaves exactly as today |
| `VERTEX_PROJECT` | metadata-server default | GCP project for Vertex AI |
| `VERTEX_LOCATION` | `us-central1` | Vertex region |
| `EMBEDDING_MODEL` | `text-embedding-004` | Vertex embedding model |
| `REWRITE_MODEL` | `gemini-2.0-flash` | Vertex generation model |
| `BOT_MAX_HITS_DM` | `10` | Result count for DM responses |
| `BOT_MAX_HITS_EPHEMERAL` | `3` | Result count for ephemeral responses |
| `BOT_EMBED_BATCH_SIZE` | `250` | Vertex batch limit; safe max |

IAM: VM SA `slack-mirror-prod@curonow-project.iam.gserviceaccount.com` needs `roles/aiplatform.user`. Terraform one-liner in the deploy repo.

## Dockerfile changes

None. Both `ncruces/go-sqlite3` and its bundled `ext/vec1` extension are pure Go (wasm-compiled), so nothing new to bundle in the distroless image. The existing `Dockerfile` and `Dockerfile.litestream` are unchanged.

## Scale considerations

- **Embedding pipeline is async.** Storer pushes `(channel_id, ts)` to an in-process buffered channel; a dedicated goroutine drains in Vertex-batch-sized chunks with exponential backoff. If the queue backs up or Vertex is down, mirroring continues; embeddings just lag. Backfill sweeper at startup fills any gaps.
- **Model version tracking.** The `model` column enables selective re-embedding when the embedding model is upgraded — a several-dollar op at 300k messages, not a several-day one.
- **VM sizing.** With `vec1`, vectors live on disk; RAM stays proportional to SQLite page cache, not corpus. `e2-small` (2 GB) is comfortable well past 500k messages. Disk grows ~3.5 KB per message (vector + index overhead); the attached PD has plenty of headroom.
- **`pending_shares` growth.** ~45 rows steady-state (15 users × ~10 queries/day × 30% share × 24h TTL). Non-issue; cleaned lazily.

## Testing

- **Unit:** query-rewrite JSON parser, RRF fusion, filter SQL builders, `pending_shares` TTL cleanup, verbatim-rendering block builder, anti-mirror filter. All pure or in-memory-SQLite. Vertex client mocked via a small interface.
- **Integration:** embedder round-trip against a stubbed Vertex, verify vectors land and dedupe on re-run. Query pipeline against a seeded SQLite DB with known messages, assert top-3 for a set of golden queries. Delete-propagation test: delete a message, verify the explicit `DELETE FROM message_embeddings` (and matching `message_embedding_meta`) executes (no FK cascade on virtual tables, so this must be code-driven).
- **Manual smoke matrix** (before flipping `BOT_ENABLED=true` in prod):
  1. DM query with clear semantic match.
  2. DM query with author filter.
  3. DM query with date filter.
  4. DM query with zero hits.
  5. @mention query in `#social`, verify ephemeral only visible to me.
  6. Share-to-channel button posts the message + files publicly.
  7. Verify shared-to-channel message does NOT appear in `messages` table.
  8. Delete a mirrored message in Slack, wait for delete event, verify `message_embeddings` row gone.

## Rollout

1. Ship image with `BOT_ENABLED=false` on prod. First restart runs backfill embedding (~20-30 min for 1.3k msgs; effectively instant at this size).
2. Wait for embedding backfill to complete (health log line: `embed backfill complete, N messages`).
3. Flip `BOT_ENABLED=true` in the VM systemd unit's env. Run the smoke matrix as yourself.
4. Announce in `#all-curonow`, calling out that queries currently span all bot-monitored channels including `#data-privacy-and-security-compliance`.
