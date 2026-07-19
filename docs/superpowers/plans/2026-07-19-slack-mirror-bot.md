# slack-mirror bot Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Extend `slack-mirror serve` so team members can query mirrored Slack history in plain English via @mention or DM, receiving verbatim messages with re-attached files.

**Architecture:** Everything runs in the existing `serve` process. Adds an embedder (Vertex embeddings → vec1 virtual table + sidecar meta), a query engine (Gemini query rewrite → parallel FTS5 + vector retrieval → RRF fusion → hydration), and a bot handler (app_mention / message.im / block_actions on the same Socket Mode connection). Bot's own posts filtered from mirroring. Behind a `BOT_ENABLED` feature flag.

**Tech Stack:** Go 1.22+, `ncruces/go-sqlite3` (replaces `modernc.org/sqlite`) with its bundled `ext/vec1` extension for vector KNN, `google.golang.org/genai` (Vertex AI backend) for Gemini query rewrite and text-embedding-004, existing `slack-go/slack` + `socketmode`, `pressly/goose/v3` migrations.

**Note (post-implementation):** Two of the sub-task code sketches below (Task 2 `sqlite-vec` and Task 8 `cloud.google.com/go/vertexai/genai`) turned out to be incompatible with the pinned versions of their upstream deps. Both were replaced in-flight with the alternatives listed in Tech Stack above; sub-task headers document each pivot and the actual shipped code lives in commits `5877cbd` (vec1 pivot) and `c053cbe` (SDK swap). The narrower Task 2 header/spec has been updated to match; Task 8's original sketch is preserved for historical context.

**Design spec:** `docs/superpowers/specs/2026-07-19-slack-mirror-bot-design.md`

**Conventions used in this plan:**
- All file paths are relative to repo root `/Users/kkondratuk/GolandProjects/slack-mirror`.
- All Go tests use standard `testing`. `-race` and `-count=1` on every run.
- Every task ends with a commit. Commit subjects follow the existing `<type>(<scope>): <subject>` pattern visible in `git log`.
- SQLite migrations live in `internal/sqlitestore/migrations/` and are goose-numbered. Postgres backend (`internal/store/migrations/`) is NOT touched — the bot only runs on the SQLite backend (the prod deploy).

---

## Task 1: Migrate SQLite driver to `ncruces/go-sqlite3`

**Files:**
- Modify: `go.mod`, `go.sum` (via `go get`)
- Modify: `internal/sqlitestore/sqlitestore.go:14` (driver import + DSN)
- Modify: `internal/dbconn/dbconn.go` if it references `modernc.org/sqlite` (grep first)
- Modify: `internal/sqlitestore/migrate.go:16` (goose dialect name — may need to change)
- Test: existing `internal/sqlitestore/*_test.go` files (must all still pass)

Rationale: prerequisite for the `vec1` vector KNN extension (see Task 2 for why not `sqlite-vec`). Both drivers implement `database/sql`, so only the import + DSN prefix + goose dialect change.

- [ ] **Step 1: Baseline the current test suite**

Run: `cd /Users/kkondratuk/GolandProjects/slack-mirror && go test -race -count=1 ./... 2>&1 | tail -30`

Expected: all tests pass. Record which tests exist for the sqlite backend (`internal/sqlitestore/*_test.go`) — we will re-run this exact command after the swap and it must show the same result.

- [ ] **Step 2: Add the new driver and drop the old one**

```bash
cd /Users/kkondratuk/GolandProjects/slack-mirror
go get github.com/ncruces/go-sqlite3
go get github.com/ncruces/go-sqlite3/driver
go get github.com/ncruces/go-sqlite3/embed
go mod tidy
```

Expected: `go.mod` shows `github.com/ncruces/go-sqlite3` at latest tag (>= v0.18). `modernc.org/sqlite` may still be an indirect dep from goose — that's fine, we're only changing which driver we register.

- [ ] **Step 3: Swap driver imports and DSN in `internal/sqlitestore/sqlitestore.go`**

Change line 14 from:
```go
_ "modernc.org/sqlite"
```
to:
```go
_ "github.com/ncruces/go-sqlite3/driver"
_ "github.com/ncruces/go-sqlite3/embed"
```

Change the `sql.Open` driver name in `Open`:
```go
// before: sql.Open("sqlite", dsn)
dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
db, err := sql.Open("sqlite3", dsn)
```

(ncruces registers under `"sqlite3"`.)

- [ ] **Step 4: Confirm goose dialect is compatible**

Read `internal/sqlitestore/migrate.go` lines 14-22. It calls `goose.SetDialect("sqlite3")`. This is the goose-side name (unrelated to the driver) and is unchanged. Confirm no change needed.

- [ ] **Step 5: Grep for any other references to modernc**

Run: `grep -rn "modernc.org/sqlite" --include="*.go" .`

Expected: only `go.sum` and possibly transitive indirect deps in `go.mod`. If any `.go` file references it directly, swap that import too.

- [ ] **Step 6: Run the full test suite**

Run: `go test -race -count=1 ./... 2>&1 | tail -30`

Expected: same pass rate as Step 1. If FTS5 tests fail, the ncruces build lacks the fts5 tag — add `_ "github.com/ncruces/go-sqlite3/ext/fts5"` blank import in `sqlitestore.go`.

- [ ] **Step 7: Commit**

```bash
git add go.mod go.sum internal/sqlitestore/sqlitestore.go
git commit -m "$(cat <<'EOF'
chore(sqlite): migrate driver modernc.org/sqlite -> ncruces/go-sqlite3

Prerequisite for sqlite-vec integration. Both are pure-Go, wasm-based,
no cgo. database/sql interface unchanged; only the driver import,
sql.Open name, and FTS5 blank import change.
EOF
)"
```

---

## Task 2: Wire `vec1` extension into the SQLite backend

**Files:**
- Modify: `internal/sqlitestore/sqlitestore.go` (register vec1 extension alongside fts5)
- Test: `internal/sqlitestore/vec_test.go` (new)

**Note:** originally planned around `sqlite-vec` (asg017). Its Go bindings pin to ncruces v0.32.x via a removed `sqlite3.Binary` hook, so incompatible with the v0.35.2 we swapped to in Task 1. `ncruces/go-sqlite3/ext/vec1` is functionally equivalent (indexed vector KNN, maintained by the SQLite team, bundled by ncruces) and registers through the same per-connection callback pattern as FTS5. See `docs/superpowers/specs/2026-07-19-slack-mirror-bot-design.md` "Data model" for the schema shape.

- [ ] **Step 1: Verify vec1 is available in the pinned ncruces version**

Run: `go doc github.com/ncruces/go-sqlite3/ext/vec1`
Expected: shows `Register(db *sqlite3.Conn) error`. No `go get` needed — ncruces already bundles this.

- [ ] **Step 2: Write a failing test for vec1 availability**

Create `internal/sqlitestore/vec_test.go`:

```go
package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestVec1ExtensionLoaded(t *testing.T) {
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "vec.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	// Create a throwaway vec1 table; only succeeds if extension is registered.
	if _, err := st.db.ExecContext(ctx, `
		CREATE VIRTUAL TABLE t USING vec1;
		INSERT INTO t(cmd, vector) VALUES('rebuild', '{index:"flat"}');
	`); err != nil {
		t.Fatalf("CREATE/rebuild vec1 failed (extension not loaded?): %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO t (rowid, vector) VALUES (1, vec1_from_json('[1,2,3,4]'))`,
	); err != nil {
		t.Fatalf("insert vec row: %v", err)
	}
	var rowid int
	var distance float64
	err = st.db.QueryRowContext(ctx,
		`SELECT rowid, distance FROM t
		 WHERE vector MATCH vec1_from_json('[1,2,3,4]') AND k=1`,
	).Scan(&rowid, &distance)
	if err != nil {
		t.Fatalf("KNN query: %v", err)
	}
	if rowid != 1 {
		t.Fatalf("expected rowid 1, got %d", rowid)
	}
}
```

If vec1's KNN syntax turns out to differ (e.g. requires a different `k` predicate or a different function name), adjust based on `go doc github.com/ncruces/go-sqlite3/ext/vec1` and the upstream test in `ncruces/go-sqlite3/ext/vec1/vec1_test.go`.

- [ ] **Step 3: Run test to verify it fails**

Run: `go test -run TestVec1ExtensionLoaded ./internal/sqlitestore/ -v`
Expected: FAIL with `no such module: vec1` or similar (extension not yet registered).

- [ ] **Step 4: Register vec1 in the driver's per-connection callback**

Current `sqlitestore.go` (post-Task 1) has:

```go
db, err := driver.Open(dsn, func(c *sqlite3.Conn) error {
    return fts5.Register(c)
})
```

Extend it to also register vec1:

```go
import (
    // ... existing ...
    "github.com/ncruces/go-sqlite3/ext/vec1"
)

db, err := driver.Open(dsn, func(c *sqlite3.Conn) error {
    if err := fts5.Register(c); err != nil {
        return err
    }
    return vec1.Register(c)
})
```

- [ ] **Step 5: Run test to verify it passes**

Run: `go test -run TestVec1ExtensionLoaded ./internal/sqlitestore/ -v`
Expected: PASS.

- [ ] **Step 6: Rerun full suite**

Run: `go test -race -count=1 ./... 2>&1 | tail -20`
Expected: all pass.

- [ ] **Step 7: Commit**

```bash
git add internal/sqlitestore/sqlitestore.go internal/sqlitestore/vec_test.go
git commit -m "feat(sqlite): register vec1 extension for indexed vector KNN"
```

---

## Task 3: Add migration for `message_embeddings` and `pending_shares`

**Files:**
- Create: `internal/sqlitestore/migrations/0002_bot.sql`
- Test: `internal/sqlitestore/migrate_test.go` (add case)

- [ ] **Step 1: Write the migration**

Create `internal/sqlitestore/migrations/0002_bot.sql`:

```sql
-- +goose Up
-- vec1 has a fixed schema (rowid + vector). Metadata lives in a sidecar.
CREATE VIRTUAL TABLE message_embeddings USING vec1;

-- +goose StatementBegin
-- Configure vec1 to use the flat index (deterministic, no training needed).
-- Idempotent: safe to run at startup even if the config already exists.
INSERT INTO message_embeddings(cmd, vector) VALUES('rebuild', '{index:"flat"}');
-- +goose StatementEnd

CREATE TABLE message_embedding_meta (
    rowid       INTEGER PRIMARY KEY,
    channel_id  TEXT NOT NULL,
    ts          TEXT NOT NULL,
    model       TEXT NOT NULL,
    embedded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    UNIQUE (channel_id, ts)
);
CREATE INDEX message_embedding_meta_channel_ts_idx
    ON message_embedding_meta(channel_id, ts);

CREATE TABLE pending_shares (
    id           TEXT PRIMARY KEY,
    channel_id   TEXT NOT NULL,
    blocks_json  TEXT NOT NULL,
    file_ids     TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    expires_at   TEXT NOT NULL
);
CREATE INDEX pending_shares_expires_idx ON pending_shares(expires_at);

-- +goose Down
DROP INDEX pending_shares_expires_idx;
DROP TABLE pending_shares;
DROP INDEX message_embedding_meta_channel_ts_idx;
DROP TABLE message_embedding_meta;
DROP TABLE message_embeddings;
```

- [ ] **Step 2: Write a failing test for the new tables**

Add to `internal/sqlitestore/migrate_test.go` (create if it doesn't exist; check the current test file layout first with `ls internal/sqlitestore/*_test.go`):

```go
func TestMigrationsCreateBotTables(t *testing.T) {
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	// All three tables must exist after migrations run.
	for _, tbl := range []string{"message_embeddings", "message_embedding_meta", "pending_shares"} {
		var name string
		err = st.db.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE name=?`, tbl).Scan(&name)
		if err != nil {
			t.Fatalf("%s not created: %v", tbl, err)
		}
	}
}
```

Note: vec1 vector inserts are exercised in the embeddings tests (Task 9). This test just verifies migrations run.

- [ ] **Step 3: Run test to verify it passes**

Run: `go test -run TestMigrationsCreateBotTables ./internal/sqlitestore/ -v`
Expected: PASS (goose picked up the new `0002_bot.sql` and created both tables).

If it FAILS with `no such table: message_embeddings` even though the file exists, check that the file is in the `//go:embed migrations/*.sql` glob (see `migrate.go:11`) and that goose is finding it (add a temporary `log` in `Migrate` if needed).

- [ ] **Step 4: Commit**

```bash
git add internal/sqlitestore/migrations/0002_bot.sql internal/sqlitestore/migrate_test.go
git commit -m "feat(sqlite): 0002_bot migration for message_embeddings and pending_shares"
```

---

## Task 4: Extend `Config` with bot / Vertex env vars

**Files:**
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`

- [ ] **Step 1: Write failing tests for the new fields**

Add to `internal/config/config_test.go`:

```go
func TestLoadBotConfigDefaults(t *testing.T) {
	t.Setenv("SLACK_APP_TOKEN", "xapp-x")
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-x")
	t.Setenv("STORE_BACKEND", "sqlite")
	// deliberately leave all BOT_* / VERTEX_* unset
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.BotEnabled {
		t.Errorf("BotEnabled default should be false")
	}
	if c.VertexLocation != "us-central1" {
		t.Errorf("VertexLocation default: got %q", c.VertexLocation)
	}
	if c.EmbeddingModel != "text-embedding-004" {
		t.Errorf("EmbeddingModel default: got %q", c.EmbeddingModel)
	}
	if c.RewriteModel != "gemini-2.0-flash" {
		t.Errorf("RewriteModel default: got %q", c.RewriteModel)
	}
	if c.BotMaxHitsDM != 10 {
		t.Errorf("BotMaxHitsDM default: got %d", c.BotMaxHitsDM)
	}
	if c.BotMaxHitsEphemeral != 3 {
		t.Errorf("BotMaxHitsEphemeral default: got %d", c.BotMaxHitsEphemeral)
	}
	if c.BotEmbedBatchSize != 250 {
		t.Errorf("BotEmbedBatchSize default: got %d", c.BotEmbedBatchSize)
	}
}

func TestLoadBotConfigOverrides(t *testing.T) {
	t.Setenv("SLACK_APP_TOKEN", "xapp-x")
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-x")
	t.Setenv("STORE_BACKEND", "sqlite")
	t.Setenv("BOT_ENABLED", "true")
	t.Setenv("VERTEX_PROJECT", "my-proj")
	t.Setenv("VERTEX_LOCATION", "us-east4")
	t.Setenv("EMBEDDING_MODEL", "text-embedding-005")
	t.Setenv("REWRITE_MODEL", "gemini-1.5-flash")
	t.Setenv("BOT_MAX_HITS_DM", "5")
	t.Setenv("BOT_MAX_HITS_EPHEMERAL", "1")
	t.Setenv("BOT_EMBED_BATCH_SIZE", "50")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.BotEnabled ||
		c.VertexProject != "my-proj" ||
		c.VertexLocation != "us-east4" ||
		c.EmbeddingModel != "text-embedding-005" ||
		c.RewriteModel != "gemini-1.5-flash" ||
		c.BotMaxHitsDM != 5 ||
		c.BotMaxHitsEphemeral != 1 ||
		c.BotEmbedBatchSize != 50 {
		t.Fatalf("overrides not honored: %+v", c)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -run TestLoadBotConfig ./internal/config/ -v`
Expected: FAIL (fields don't exist yet).

- [ ] **Step 3: Add fields to `Config` struct**

In `internal/config/config.go`, add to the `Config` struct (append to the existing block):

```go
	BotEnabled          bool
	VertexProject       string
	VertexLocation      string
	EmbeddingModel      string
	RewriteModel        string
	BotMaxHitsDM        int
	BotMaxHitsEphemeral int
	BotEmbedBatchSize   int
```

- [ ] **Step 4: Populate fields in `Load()`**

Append inside `Load()` before the `return c, nil`:

```go
	c.BotEnabled = parseBool(os.Getenv("BOT_ENABLED"))
	c.VertexProject = os.Getenv("VERTEX_PROJECT")
	c.VertexLocation = orDefault(os.Getenv("VERTEX_LOCATION"), "us-central1")
	c.EmbeddingModel = orDefault(os.Getenv("EMBEDDING_MODEL"), "text-embedding-004")
	c.RewriteModel = orDefault(os.Getenv("REWRITE_MODEL"), "gemini-2.0-flash")
	c.BotMaxHitsDM = parseIntOrDefault(os.Getenv("BOT_MAX_HITS_DM"), 10)
	c.BotMaxHitsEphemeral = parseIntOrDefault(os.Getenv("BOT_MAX_HITS_EPHEMERAL"), 3)
	c.BotEmbedBatchSize = parseIntOrDefault(os.Getenv("BOT_EMBED_BATCH_SIZE"), 250)
```

Add helper (place near the other helpers at bottom of file):

```go
func parseIntOrDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}
```

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/config/ -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/config/config.go internal/config/config_test.go
git commit -m "feat(config): add BOT_/VERTEX_ env vars"
```

---

## Task 5: Model types for embeddings, hits, and pending shares

**Files:**
- Modify: `internal/model/model.go`

Rationale: define the data types once, before the code that uses them.

- [ ] **Step 1: Add types to model package**

Append to `internal/model/model.go`:

```go
// Embedding is a persisted vector for one message.
type Embedding struct {
	ChannelID  string
	TS         string
	Model      string
	EmbeddedAt time.Time
	Vector     []float32 // 768 elements for text-embedding-004
}

// PendingEmbed is a message row awaiting an embedding.
type PendingEmbed struct {
	ChannelID string
	TS        string
	Text      string
}

// MessageKey is a stable pointer to one mirrored message.
type MessageKey struct {
	ChannelID string
	TS        string
}

// RankedHit is one retrieval result before hydration.
type RankedHit struct {
	ChannelID string
	TS        string
	Score     float64 // higher = better after RRF fusion
	Source    string  // "fts" or "vec"; kept for debug/logging
}

// Hit is a hydrated result ready to be rendered into a Slack response.
type Hit struct {
	MessageRow                // embedded — text, user_id, thread_ts, posted_at, etc.
	ChannelName  string
	AuthorName   string       // resolved from users table; falls back to user_id
	ThreadParent *MessageRow  // non-nil when the hit is a threaded reply
	Files        []FileRow
}

// QueryPlan is the result of LLM query rewrite.
type QueryPlan struct {
	SemanticQuery string    // required
	Author        string    // optional, matches users.real_name/username (case-insensitive substring)
	Channel       string    // optional, matches channels.name (case-insensitive substring)
	After         time.Time // zero if not set
	Before        time.Time // zero if not set
}

// PendingShare is a staged response body waiting for a Share-to-Channel click.
type PendingShare struct {
	ID         string
	ChannelID  string
	BlocksJSON []byte
	FileIDs    []string
	ExpiresAt  time.Time
}
```

- [ ] **Step 2: Verify it compiles**

Run: `go build ./...`
Expected: no errors.

- [ ] **Step 3: Commit**

```bash
git add internal/model/model.go
git commit -m "feat(model): add Embedding, RankedHit, Hit, QueryPlan types"
```

---

## Task 6: Resolve the bot's own user ID at startup (for anti-mirror)

**Files:**
- Create: `internal/bot/identity.go`
- Create: `internal/bot/identity_test.go`

- [ ] **Step 1: Write the failing test**

Create `internal/bot/identity_test.go`:

```go
package bot

import (
	"context"
	"errors"
	"testing"
)

type stubAuthTest struct {
	userID string
	botID  string
	err    error
}

func (s stubAuthTest) AuthTestContext(ctx context.Context) (*authTestResp, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &authTestResp{UserID: s.userID, BotID: s.botID}, nil
}

func TestResolveIdentity(t *testing.T) {
	id, err := ResolveIdentity(context.Background(), stubAuthTest{userID: "UBOT", botID: "B1"})
	if err != nil {
		t.Fatal(err)
	}
	if id.UserID != "UBOT" || id.BotID != "B1" {
		t.Fatalf("got %+v", id)
	}
}

func TestResolveIdentityErrorPropagates(t *testing.T) {
	_, err := ResolveIdentity(context.Background(), stubAuthTest{err: errors.New("boom")})
	if err == nil {
		t.Fatal("expected error")
	}
}
```

- [ ] **Step 2: Write the implementation**

Create `internal/bot/identity.go`:

```go
// Package bot implements the query-answering Slack bot layered on top of the
// mirror store. This file resolves the bot's own identity so the mirror can
// skip re-storing our own outbound messages.
package bot

import (
	"context"
	"fmt"

	"github.com/slack-go/slack"
)

type authTestResp struct {
	UserID string
	BotID  string
}

// authAPI is a narrow interface over slack.Client used only for AuthTest.
// Kept minimal so the resolver is unit-testable.
type authAPI interface {
	AuthTestContext(ctx context.Context) (*authTestResp, error)
}

// Identity is the bot's own Slack IDs. Used by the anti-mirror filter.
type Identity struct {
	UserID string // e.g. "U0BOTABCDEF" — appears in msg.User
	BotID  string // e.g. "B0XYZ"        — appears in msg.BotID
}

func ResolveIdentity(ctx context.Context, api authAPI) (Identity, error) {
	resp, err := api.AuthTestContext(ctx)
	if err != nil {
		return Identity{}, fmt.Errorf("auth.test: %w", err)
	}
	return Identity{UserID: resp.UserID, BotID: resp.BotID}, nil
}

// SlackAuthAdapter wraps a real *slack.Client into our narrow authAPI.
type SlackAuthAdapter struct{ Client *slack.Client }

func (a SlackAuthAdapter) AuthTestContext(ctx context.Context) (*authTestResp, error) {
	r, err := a.Client.AuthTestContext(ctx)
	if err != nil {
		return nil, err
	}
	return &authTestResp{UserID: r.UserID, BotID: r.BotID}, nil
}
```

- [ ] **Step 3: Run tests**

Run: `go test ./internal/bot/ -v`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/bot/identity.go internal/bot/identity_test.go
git commit -m "feat(bot): resolve bot's own Slack user/bot IDs at startup"
```

---

## Task 7: Filter bot's own messages out of the mirror

**Files:**
- Modify: `internal/dispatch/dispatch.go` (accept a bot-identity filter)
- Modify: `internal/dispatch/dispatch_test.go` (new test)

- [ ] **Step 1: Read the current dispatch to understand its shape**

Run: `cat internal/dispatch/dispatch.go`

Locate the `Dispatch` function and `Filter` struct. Note: the existing `Filter` already has Allow/Deny/Persist/Skip fields.

- [ ] **Step 2: Add `SelfUserID` and `SelfBotID` to Filter**

In `internal/dispatch/dispatch.go`, add fields to the `Filter` struct:

```go
type Filter struct {
	Allow   map[string]bool
	Deny    map[string]bool
	Persist map[string]bool
	Skip    map[string]bool
	// SelfUserID / SelfBotID drop messages authored by the bot itself so
	// bot replies (e.g. shared-to-channel answers) don't feed back into the
	// mirror. Zero-value strings disable the filter.
	SelfUserID string
	SelfBotID  string
}
```

- [ ] **Step 3: Write the failing test**

Add to `internal/dispatch/dispatch_test.go`:

```go
func TestDispatchDropsSelfAuthoredMessages(t *testing.T) {
	f := Filter{SelfUserID: "UBOT", SelfBotID: "B1"}
	ev := &slackevents.MessageEvent{
		Channel: "C1", TimeStamp: "1.0", User: "UBOT", Text: "hi",
	}
	act, err := Dispatch("C1", ev, f)
	if err != nil {
		t.Fatal(err)
	}
	if act.Kind != model.ActionSkip {
		t.Errorf("expected Skip, got %v", act.Kind)
	}

	// also skip when only BotID matches
	ev2 := &slackevents.MessageEvent{
		Channel: "C1", TimeStamp: "2.0", BotID: "B1", Text: "hi",
	}
	act2, err := Dispatch("C1", ev2, f)
	if err != nil {
		t.Fatal(err)
	}
	if act2.Kind != model.ActionSkip {
		t.Errorf("expected Skip for BotID match, got %v", act2.Kind)
	}
}
```

- [ ] **Step 4: Run to verify fail**

Run: `go test -run TestDispatchDropsSelfAuthoredMessages ./internal/dispatch/ -v`
Expected: FAIL (filter check not implemented).

- [ ] **Step 5: Add the filter check in `Dispatch`**

At the top of `Dispatch`, after any existing allow/deny logic and BEFORE the subtype logic, add:

```go
	// Anti-mirror: drop our own outbound messages so they don't feed back.
	if f.SelfUserID != "" && ev.User == f.SelfUserID {
		return model.Action{Kind: model.ActionSkip, ChannelID: channelID, TS: ev.TimeStamp}, nil
	}
	if f.SelfBotID != "" && ev.BotID == f.SelfBotID {
		return model.Action{Kind: model.ActionSkip, ChannelID: channelID, TS: ev.TimeStamp}, nil
	}
```

Place these checks alongside the existing channel allow/deny — before subtype filtering so we don't waste work.

- [ ] **Step 6: Run tests to verify pass + no regressions**

Run: `go test -race ./internal/dispatch/ -v`
Expected: all pass.

- [ ] **Step 7: Commit**

```bash
git add internal/dispatch/dispatch.go internal/dispatch/dispatch_test.go
git commit -m "feat(dispatch): skip bot's own messages (anti-mirror filter)"
```

---

## Task 8: Vertex AI client interface + implementation

**Files:**
- Modify: `go.mod` (via `go get`)
- Create: `internal/vertex/client.go`
- Create: `internal/vertex/client_test.go`

Rationale: wrap the Vertex GenAI SDK behind a narrow interface so embedder and query engine can be unit-tested without hitting the real API.

**Note (post-implementation):** the code sketches below use `cloud.google.com/go/vertexai/genai`. That package is now deprecated and has no embeddings API. The shipped implementation switched to `google.golang.org/genai` (Vertex AI backend) — same narrow `Client` interface, different method paths (`client.Models.EmbedContent`, `client.Models.GenerateContent`, `genai.NewContentFromText`, `resp.Text()`). See commit `c053cbe` for the actual code. Downstream tasks are unaffected because the interface shape is preserved.

- [ ] **Step 1: Add the Vertex Go SDK**

```bash
go get cloud.google.com/go/vertexai/genai
go mod tidy
```

- [ ] **Step 2: Write the interface and stub (failing test first)**

Create `internal/vertex/client_test.go`:

```go
package vertex

import (
	"context"
	"testing"
)

// FakeClient satisfies the Client interface for consumers to test against.
func TestFakeClientRoundtrip(t *testing.T) {
	ctx := context.Background()
	fc := &FakeClient{
		EmbedFn: func(ctx context.Context, texts []string) ([][]float32, error) {
			out := make([][]float32, len(texts))
			for i := range out {
				out[i] = []float32{float32(i), 0, 0}
			}
			return out, nil
		},
		RewriteFn: func(ctx context.Context, q string) (string, error) {
			return `{"semantic_query":"` + q + `"}`, nil
		},
	}
	vecs, err := fc.Embed(ctx, []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[1][0] != 1 {
		t.Fatalf("embed: %v %v", err, vecs)
	}
	out, err := fc.Rewrite(ctx, "hello")
	if err != nil || out != `{"semantic_query":"hello"}` {
		t.Fatalf("rewrite: %v %q", err, out)
	}
}
```

- [ ] **Step 3: Write the interface, real client, and fake**

Create `internal/vertex/client.go`:

```go
// Package vertex wraps the Vertex AI Go SDK behind a narrow interface. The
// embedder and query engine consume Client; tests use FakeClient.
package vertex

import (
	"context"
	"errors"
	"fmt"

	"cloud.google.com/go/vertexai/genai"
)

type Client interface {
	// Embed returns one 768-dim vector per input text, in input order.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	// Rewrite calls the generative model with a fixed system prompt and returns
	// the raw JSON response (caller parses into model.QueryPlan).
	Rewrite(ctx context.Context, userQuery string) (string, error)
	Close() error
}

type gcpClient struct {
	gen        *genai.Client
	embedModel string
	genModel   string
}

func New(ctx context.Context, project, location, embedModel, genModel string) (Client, error) {
	if project == "" {
		return nil, errors.New("vertex: project is required")
	}
	c, err := genai.NewClient(ctx, project, location)
	if err != nil {
		return nil, fmt.Errorf("vertex client: %w", err)
	}
	return &gcpClient{gen: c, embedModel: embedModel, genModel: genModel}, nil
}

func (c *gcpClient) Close() error { return c.gen.Close() }

func (c *gcpClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	em := c.gen.EmbeddingModel(c.embedModel)
	// Vertex batch embed: build a single request with all texts.
	parts := make([]*genai.EmbedContentRequest, len(texts))
	for i, t := range texts {
		parts[i] = &genai.EmbedContentRequest{
			Content: genai.NewUserContent(genai.Text(t)),
		}
	}
	resp, err := em.BatchEmbedContents(ctx, parts)
	if err != nil {
		return nil, fmt.Errorf("vertex embed: %w", err)
	}
	out := make([][]float32, len(resp.Embeddings))
	for i, e := range resp.Embeddings {
		out[i] = append(out[i], e.Values...)
	}
	return out, nil
}

const rewriteSystemPrompt = `You translate a Slack user's natural-language query into a JSON search plan.
Return ONLY the JSON, no prose. Fields:
- semantic_query (string, required): the topical query, stripped of filter words.
- author (string, optional): a person's name if the user filtered by author.
- channel (string, optional): a channel name if the user filtered by channel.
- after (string, YYYY-MM-DD, optional): messages after this date inclusive.
- before (string, YYYY-MM-DD, optional): messages before this date inclusive.
Do not invent filters — leave a field out if the user didn't say it.`

func (c *gcpClient) Rewrite(ctx context.Context, userQuery string) (string, error) {
	gm := c.gen.GenerativeModel(c.genModel)
	gm.SystemInstruction = genai.NewUserContent(genai.Text(rewriteSystemPrompt))
	gm.ResponseMIMEType = "application/json"
	resp, err := gm.GenerateContent(ctx, genai.Text(userQuery))
	if err != nil {
		return "", fmt.Errorf("vertex rewrite: %w", err)
	}
	if len(resp.Candidates) == 0 || len(resp.Candidates[0].Content.Parts) == 0 {
		return "", errors.New("vertex rewrite: empty response")
	}
	if t, ok := resp.Candidates[0].Content.Parts[0].(genai.Text); ok {
		return string(t), nil
	}
	return "", errors.New("vertex rewrite: non-text part")
}

// FakeClient satisfies Client for tests. Only the fields set are exercised.
type FakeClient struct {
	EmbedFn   func(ctx context.Context, texts []string) ([][]float32, error)
	RewriteFn func(ctx context.Context, q string) (string, error)
}

func (f *FakeClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return f.EmbedFn(ctx, texts)
}
func (f *FakeClient) Rewrite(ctx context.Context, q string) (string, error) {
	return f.RewriteFn(ctx, q)
}
func (f *FakeClient) Close() error { return nil }
```

Note: the exact `genai` API surface for `BatchEmbedContents` may differ between SDK versions. If the version returned by `go get` uses a different method name (`Model.EmbedContent` per-text, or a different response struct), adjust the loop accordingly. Verify by running `go doc cloud.google.com/go/vertexai/genai.EmbeddingModel`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/vertex/ -v`
Expected: `TestFakeClientRoundtrip` PASSES.

- [ ] **Step 5: Verify the real client compiles (don't hit the network)**

Run: `go build ./internal/vertex/`
Expected: no compile errors. If any, reconcile against the actual `genai` SDK signatures.

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum internal/vertex/
git commit -m "feat(vertex): typed client wrapper + FakeClient for embed and rewrite"
```

---

## Task 9: Store methods for embeddings (upsert, delete, backfill scan)

**Files:**
- Create: `internal/sqlitestore/embeddings.go`
- Create: `internal/sqlitestore/embeddings_test.go`
- Modify: `internal/sqlitestore/sqlitestore.go` (add `DeleteMessage` line to also delete embedding)

- [ ] **Step 1: Write failing tests**

Create `internal/sqlitestore/embeddings_test.go`:

```go
package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func mkVec(n int, seed float32) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = seed + float32(i)*0.001
	}
	return v
}

func TestUpsertAndFetchEmbedding(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "e.db"))
	defer st.Close()
	ctx := context.Background()

	// Preconditions: message row must exist for FK-like joining.
	if err := st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "1.0", Text: "hello", Raw: []byte(`{}`),
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.UpsertEmbedding(ctx, model.Embedding{
		ChannelID: "C1", TS: "1.0", Model: "text-embedding-004",
		Vector: mkVec(768, 0.1),
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// A second upsert with a different vector should replace, not duplicate.
	if err := st.UpsertEmbedding(ctx, model.Embedding{
		ChannelID: "C1", TS: "1.0", Model: "text-embedding-004",
		Vector: mkVec(768, 0.2),
	}); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx,
		`SELECT count(*) FROM message_embedding_meta WHERE channel_id='C1' AND ts='1.0'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("expected 1 meta row after re-upsert, got %d", n)
	}
	// vec1 table should have exactly one vector at that rowid.
	if err := st.db.QueryRowContext(ctx, `SELECT count(*) FROM message_embeddings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("expected 1 vec1 row after re-upsert, got %d", n)
	}
}

func TestUnembeddedMessages(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "u.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "t"})
	for i, ts := range []string{"1.0", "2.0", "3.0"} {
		_ = st.UpsertMessage(ctx, model.MessageRow{
			ChannelID: "C1", TS: ts, Text: "m" + ts, Raw: []byte(`{}`),
		})
		if i == 0 {
			_ = st.UpsertEmbedding(ctx, model.Embedding{
				ChannelID: "C1", TS: ts, Model: "text-embedding-004", Vector: mkVec(768, 0.1),
			})
		}
	}
	rows, err := st.UnembeddedMessages(ctx, "text-embedding-004", 100)
	if err != nil {
		t.Fatal(err)
	}
	// Expect the two un-embedded messages.
	if len(rows) != 2 {
		t.Errorf("expected 2 unembedded, got %d", len(rows))
	}
}

func TestDeleteMessageAlsoDeletesEmbedding(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "d.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "t"})
	_ = st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "1.0", Text: "hi", Raw: []byte(`{}`),
	})
	_ = st.UpsertEmbedding(ctx, model.Embedding{
		ChannelID: "C1", TS: "1.0", Model: "text-embedding-004", Vector: mkVec(768, 0.1),
	})
	if err := st.DeleteMessage(ctx, "C1", "1.0"); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = st.db.QueryRowContext(ctx, `SELECT count(*) FROM message_embedding_meta WHERE channel_id='C1' AND ts='1.0'`).Scan(&n)
	if n != 0 {
		t.Errorf("embedding meta not deleted: %d rows", n)
	}
	_ = st.db.QueryRowContext(ctx, `SELECT count(*) FROM message_embeddings`).Scan(&n)
	if n != 0 {
		t.Errorf("vec1 row not deleted: %d rows", n)
	}
}
```

- [ ] **Step 2: Implement the store methods**

Create `internal/sqlitestore/embeddings.go`:

```go
package sqlitestore

import (
	"context"
	"fmt"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// vecJSON serializes a float32 vector into vec1's expected JSON-array literal.
// Used as the argument to vec1_from_json(?).
func vecJSON(v []float32) string {
	var b []byte
	b = append(b, '[')
	for i, x := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, "%g", x)
	}
	b = append(b, ']')
	return string(b)
}

// UpsertEmbedding inserts or replaces the embedding for one message. vec1's
// virtual table has a fixed (rowid, vector) schema and doesn't support
// ON CONFLICT, so we (a) upsert the metadata row and get its rowid, then
// (b) delete + insert the vector at that rowid. Both in one transaction.
func (s *Store) UpsertEmbedding(ctx context.Context, e model.Embedding) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Upsert metadata (channel_id, ts is UNIQUE) and read back the rowid.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO message_embedding_meta (channel_id, ts, model)
		VALUES (?, ?, ?)
		ON CONFLICT (channel_id, ts) DO UPDATE SET
			model=excluded.model,
			embedded_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		e.ChannelID, e.TS, e.Model,
	); err != nil {
		return fmt.Errorf("upsert meta: %w", err)
	}
	var rowid int64
	if err := tx.QueryRowContext(ctx,
		`SELECT rowid FROM message_embedding_meta WHERE channel_id=? AND ts=?`,
		e.ChannelID, e.TS,
	).Scan(&rowid); err != nil {
		return fmt.Errorf("read meta rowid: %w", err)
	}
	// vec1: delete any existing vector for this rowid, then insert.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM message_embeddings WHERE rowid=?`, rowid,
	); err != nil {
		return fmt.Errorf("delete existing vector: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO message_embeddings (rowid, vector) VALUES (?, vec1_from_json(?))`,
		rowid, vecJSON(e.Vector),
	); err != nil {
		return fmt.Errorf("insert vector: %w", err)
	}
	return tx.Commit()
}

// UnembeddedMessages returns up to limit messages that don't yet have an
// embedding for the given model. Used by the startup backfill sweeper.
// Sidecar meta table is the source of truth for "has an embedding".
func (s *Store) UnembeddedMessages(ctx context.Context, model_ string, limit int) ([]model.PendingEmbed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.channel_id, m.ts, coalesce(m.text,'')
		FROM messages m
		LEFT JOIN message_embedding_meta e
		  ON e.channel_id = m.channel_id AND e.ts = m.ts AND e.model = ?
		WHERE e.ts IS NULL AND coalesce(m.text,'') != ''
		LIMIT ?`, model_, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PendingEmbed
	for rows.Next() {
		var p model.PendingEmbed
		if err := rows.Scan(&p.ChannelID, &p.TS, &p.Text); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// deleteEmbedding is called from DeleteMessage. Deletes both the vector (by
// rowid looked up via meta) and the meta row itself. Idempotent no-op if
// no row exists.
func deleteEmbedding(ctx context.Context, tx querier, channelID, ts string) error {
	// vec1 has no FK, and virtual tables can't be joined-deleted, so we
	// look up the rowid and delete from both tables explicitly.
	var rowid int64
	row := tx.QueryRowContext(ctx,
		`SELECT rowid FROM message_embedding_meta WHERE channel_id=? AND ts=?`,
		channelID, ts)
	if err := row.Scan(&rowid); err != nil {
		// sql.ErrNoRows is fine — nothing to delete.
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM message_embeddings WHERE rowid=?`, rowid,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`DELETE FROM message_embedding_meta WHERE rowid=?`, rowid)
	return err
}
```

Add a small interface `querier` in `helpers.go` if not present so `deleteEmbedding` can be called from `*sql.Tx`:

```go
// (in helpers.go)
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
```

- [ ] **Step 3: Wire embedding deletion into `DeleteMessage`**

In `internal/sqlitestore/sqlitestore.go`, inside `DeleteMessage`, add ONE line right after the `DELETE FROM messages` line and before `gcOrphans`:

```go
if err := deleteEmbedding(ctx, tx, channelID, ts); err != nil {
    return fmt.Errorf("delete embedding for %s/%s: %w", channelID, ts, err)
}
```

- [ ] **Step 4: Run tests**

Run: `go test -race -count=1 ./internal/sqlitestore/ -v`
Expected: all three new tests pass; existing tests still pass.

- [ ] **Step 5: Commit**

```bash
git add internal/sqlitestore/embeddings.go internal/sqlitestore/embeddings_test.go internal/sqlitestore/sqlitestore.go internal/sqlitestore/helpers.go
git commit -m "feat(store): embedding upsert/delete/scan; propagate delete on message removal"
```

---

## Task 10: Embedder subsystem — enqueue, batch worker, backfill sweep

**Files:**
- Create: `internal/embedder/embedder.go`
- Create: `internal/embedder/embedder_test.go`
- Modify: `internal/consumer/apply.go` (call `Enqueue` after successful upsert)

- [ ] **Step 1: Write failing test**

Create `internal/embedder/embedder_test.go`:

```go
package embedder

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/kjkondratuk/slack-mirror/internal/vertex"
)

type recStore struct {
	mu     sync.Mutex
	stored []model.Embedding
	pend   []struct{ ch, ts, text string }
}

func (s *recStore) UpsertEmbedding(ctx context.Context, e model.Embedding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored = append(s.stored, e)
	return nil
}
func (s *recStore) UnembeddedMessages(ctx context.Context, m string, n int) ([]model.PendingEmbed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.PendingEmbed, 0, len(s.pend))
	for _, p := range s.pend {
		out = append(out, model.PendingEmbed{ChannelID: p.ch, TS: p.ts, Text: p.text})
	}
	return out, nil
}

func TestEmbedderProcessesEnqueuedBatch(t *testing.T) {
	st := &recStore{}
	vc := &vertex.FakeClient{
		EmbedFn: func(ctx context.Context, texts []string) ([][]float32, error) {
			out := make([][]float32, len(texts))
			for i := range out {
				out[i] = make([]float32, 768)
				out[i][0] = float32(i + 1)
			}
			return out, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := New(vc, st, "text-embedding-004", 3)
	go e.Run(ctx)

	e.Enqueue(context.Background(), "C1", "1.0", "hello")
	e.Enqueue(context.Background(), "C1", "2.0", "world")
	e.Enqueue(context.Background(), "C1", "3.0", "batch")

	deadline := time.After(2 * time.Second)
	for {
		st.mu.Lock()
		n := len(st.stored)
		st.mu.Unlock()
		if n == 3 {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("timed out; stored=%d", n)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestBackfillEmbedsAllPending(t *testing.T) {
	st := &recStore{pend: []struct{ ch, ts, text string }{
		{"C1", "1.0", "a"}, {"C1", "2.0", "b"},
	}}
	vc := &vertex.FakeClient{
		EmbedFn: func(ctx context.Context, texts []string) ([][]float32, error) {
			out := make([][]float32, len(texts))
			for i := range out {
				out[i] = make([]float32, 768)
			}
			return out, nil
		},
	}
	e := New(vc, st, "text-embedding-004", 10)
	if err := e.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.stored) != 2 {
		t.Fatalf("stored=%d", len(st.stored))
	}
}
```

- [ ] **Step 2: Write the implementation**

Create `internal/embedder/embedder.go`:

```go
// Package embedder produces vector embeddings for mirrored messages via
// Vertex AI and persists them to the store. Runs as one goroutine driven
// by an in-process channel; failures are logged and do not block mirroring.
package embedder

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/kjkondratuk/slack-mirror/internal/vertex"
)

// Store is the subset of the store this package needs.
type Store interface {
	UpsertEmbedding(ctx context.Context, e model.Embedding) error
	UnembeddedMessages(ctx context.Context, model string, limit int) ([]model.PendingEmbed, error)
}

type item struct{ ChannelID, TS, Text string }

type Embedder struct {
	client    vertex.Client
	store     Store
	model     string
	batchSize int
	queue     chan item
	log       *slog.Logger
}

func New(client vertex.Client, store Store, model string, batchSize int) *Embedder {
	return &Embedder{
		client: client, store: store, model: model, batchSize: batchSize,
		queue: make(chan item, 1024),
		log:   slog.Default(),
	}
}

func (e *Embedder) WithLogger(l *slog.Logger) *Embedder { e.log = l; return e }

// Enqueue is non-blocking: if the queue is full we drop and log. Missed
// items are picked up by the next Backfill sweep.
func (e *Embedder) Enqueue(ctx context.Context, channelID, ts, text string) {
	if text == "" {
		return
	}
	select {
	case e.queue <- item{ChannelID: channelID, TS: ts, Text: text}:
	default:
		e.log.Warn("embedder queue full; dropping (will be picked up by backfill)",
			"channel", channelID, "ts", ts)
	}
}

// Run drains the queue until ctx is cancelled. Batches items up to batchSize
// or every 500ms, whichever hits first.
func (e *Embedder) Run(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	buf := make([]item, 0, e.batchSize)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		if err := e.embedBatch(ctx, buf); err != nil {
			e.log.Warn("embed batch failed", "n", len(buf), "err", err)
		}
		buf = buf[:0]
	}
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case it := <-e.queue:
			buf = append(buf, it)
			if len(buf) >= e.batchSize {
				flush()
			}
		case <-tick.C:
			flush()
		}
	}
}

func (e *Embedder) embedBatch(ctx context.Context, items []item) error {
	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = it.Text
	}
	vecs, err := e.client.Embed(ctx, texts)
	if err != nil {
		return fmt.Errorf("embed: %w", err)
	}
	if len(vecs) != len(items) {
		return fmt.Errorf("embed: got %d vectors for %d texts", len(vecs), len(items))
	}
	for i, it := range items {
		if err := e.store.UpsertEmbedding(ctx, model.Embedding{
			ChannelID: it.ChannelID, TS: it.TS, Model: e.model, Vector: vecs[i],
		}); err != nil {
			e.log.Warn("upsert embedding failed", "channel", it.ChannelID, "ts", it.TS, "err", err)
		}
	}
	return nil
}

// Backfill embeds every currently-unembedded message. Safe to call at startup
// and periodically. Runs until nothing is left or the context is cancelled.
func (e *Embedder) Backfill(ctx context.Context) error {
	total := 0
	for {
		pend, err := e.store.UnembeddedMessages(ctx, e.model, e.batchSize)
		if err != nil {
			return fmt.Errorf("scan unembedded: %w", err)
		}
		if len(pend) == 0 {
			break
		}
		items := make([]item, len(pend))
		for i, p := range pend {
			items[i] = item{ChannelID: p.ChannelID, TS: p.TS, Text: p.Text}
		}
		if err := e.embedBatch(ctx, items); err != nil {
			return err
		}
		total += len(pend)
		e.log.Info("embed backfill progress", "batch", len(pend), "total", total)
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	e.log.Info("embed backfill complete", "total", total)
	return nil
}
```

- [ ] **Step 3: Run tests**

Run: `go test -race ./internal/embedder/ -v`
Expected: PASS.

- [ ] **Step 4: Wire `Enqueue` into the consumer's upsert path**

In `internal/consumer/apply.go`, add an interface field so `Apply` can call `Enqueue` after a successful upsert. The exact shape depends on the current Apply signature (read the file first). Add a small optional interface:

```go
// EmbedEnqueuer is optionally satisfied by embedder.Embedder.
type EmbedEnqueuer interface {
    Enqueue(ctx context.Context, channelID, ts, text string)
}
```

Thread an `EmbedEnqueuer` through `NewConsumer` (add a new parameter, wire in `serve.go` in Task 15). After the upsert succeeds in `Apply`, call `enqueuer.Enqueue(ctx, act.ChannelID, act.TS, act.Message.Text)`. Do not enqueue if enqueuer is nil.

- [ ] **Step 5: Run existing tests to confirm the interface change compiles**

Run: `go test -race ./internal/consumer/ -v`
Expected: PASS. Update `NewConsumer` call sites in tests to pass `nil` for the new arg where they don't care.

- [ ] **Step 6: Commit**

```bash
git add internal/embedder/ internal/consumer/
git commit -m "feat(embedder): async Vertex embedding pipeline with backfill sweep"
```

---

## Task 11: Vector search on `message_embeddings`

**Files:**
- Create: `internal/sqlitestore/vec_search.go`
- Create: `internal/sqlitestore/vec_search_test.go`

- [ ] **Step 1: Write failing test**

Create `internal/sqlitestore/vec_search_test.go`:

```go
package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestVectorSearchOrdersByDistance(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "v.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "t"})
	for _, tt := range []struct {
		ts  string
		vec []float32
	}{
		{"1.0", mkVec(768, 0.1)},
		{"2.0", mkVec(768, 0.9)},
		{"3.0", mkVec(768, 0.11)},
	} {
		_ = st.UpsertMessage(ctx, model.MessageRow{ChannelID: "C1", TS: tt.ts, Text: "x", Raw: []byte(`{}`)})
		_ = st.UpsertEmbedding(ctx, model.Embedding{ChannelID: "C1", TS: tt.ts, Model: "text-embedding-004", Vector: tt.vec})
	}
	hits, err := st.VectorSearch(ctx, mkVec(768, 0.1), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 || hits[0].TS != "1.0" {
		t.Fatalf("expected TS 1.0 closest; got %+v", hits)
	}
	// TS 3.0 (0.11) should be closer than TS 2.0 (0.9)
	if hits[1].TS != "3.0" {
		t.Fatalf("expected TS 3.0 second; got %+v", hits)
	}
}
```

- [ ] **Step 2: Implement `VectorSearch`**

Create `internal/sqlitestore/vec_search.go`:

```go
package sqlitestore

import (
	"context"
	"fmt"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// VectorSearch returns up to k message pointers ordered by ascending L2
// distance. vec1's virtual table does NOT accept `MATCH … AND k = ?` (that's
// sqlite-vec syntax); it uses an explicit distance function in ORDER BY with
// a LIMIT. vec1's HIDDEN `distance` column returns diagnostic JSON, so we
// alias vec1_l2_distance() directly.
//
// Score = 1 - distance so higher = better (matches the FTS5 rank convention
// used by the fusion step). L2 distance is unbounded but for text-embedding
// vectors (near-unit-norm) distances typically stay under 2, keeping the
// score sign-consistent with FTS5 rank.
func (s *Store) VectorSearch(ctx context.Context, query []float32, k int) ([]model.RankedHit, error) {
	q := vecJSON(query)
	rows, err := s.db.QueryContext(ctx, `
		SELECT meta.channel_id, meta.ts,
		       vec1_l2_distance(vec1_from_json(?), e.vector) AS d
		FROM message_embeddings e
		JOIN message_embedding_meta meta ON meta.rowid = e.rowid
		ORDER BY d
		LIMIT ?`, q, k)
	if err != nil {
		return nil, fmt.Errorf("vec search: %w", err)
	}
	defer rows.Close()
	var out []model.RankedHit
	for rows.Next() {
		var h model.RankedHit
		var dist float64
		if err := rows.Scan(&h.ChannelID, &h.TS, &dist); err != nil {
			return nil, err
		}
		h.Score = 1.0 - dist
		h.Source = "vec"
		out = append(out, h)
	}
	return out, rows.Err()
}
```

Note: vec1's planner recognizes `ORDER BY vec1_l2_distance(?, vector) LIMIT N` and pushes it into the indexed nearest-neighbor scan. Do NOT add `WHERE vector MATCH ...` — that's sqlite-vec syntax and errors on vec1.

- [ ] **Step 3: Run tests**

Run: `go test -race -run TestVectorSearch ./internal/sqlitestore/ -v`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sqlitestore/vec_search.go internal/sqlitestore/vec_search_test.go
git commit -m "feat(store): VectorSearch via vec1 L2-distance + LIMIT"
```

---

## Task 12: Query engine — rewrite, dual retrieval, RRF fusion

**Files:**
- Create: `internal/query/query.go`
- Create: `internal/query/rrf.go`
- Create: `internal/query/rrf_test.go`
- Create: `internal/query/query_test.go`

- [ ] **Step 1: Write failing test for RRF**

Create `internal/query/rrf_test.go`:

```go
package query

import (
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestRRFDedupsAndFuses(t *testing.T) {
	a := []model.RankedHit{{ChannelID: "C1", TS: "1.0"}, {ChannelID: "C1", TS: "2.0"}}
	b := []model.RankedHit{{ChannelID: "C1", TS: "2.0"}, {ChannelID: "C1", TS: "3.0"}}
	fused := ReciprocalRankFusion([][]model.RankedHit{a, b}, 60)
	if len(fused) != 3 {
		t.Fatalf("expected 3 unique, got %d", len(fused))
	}
	// TS 2.0 appears in both lists, so it should rank first after fusion.
	if fused[0].TS != "2.0" {
		t.Fatalf("expected 2.0 top; got %+v", fused)
	}
}
```

- [ ] **Step 2: Implement RRF**

Create `internal/query/rrf.go`:

```go
// Package query is the natural-language retrieval engine: query rewrite,
// hybrid FTS5+vector retrieval, RRF fusion, and hydration.
package query

import (
	"sort"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// ReciprocalRankFusion combines multiple ranked lists into one, dedupe by
// (channel_id, ts). k is the standard RRF constant (60 typical).
func ReciprocalRankFusion(lists [][]model.RankedHit, k int) []model.RankedHit {
	type key struct{ ch, ts string }
	scores := map[key]float64{}
	first := map[key]model.RankedHit{} // preserve first-seen metadata (source, etc.)
	for _, list := range lists {
		for rank, h := range list {
			kk := key{h.ChannelID, h.TS}
			scores[kk] += 1.0 / float64(k+rank+1) // rank is 0-indexed; RRF uses 1-indexed
			if _, ok := first[kk]; !ok {
				first[kk] = h
			}
		}
	}
	out := make([]model.RankedHit, 0, len(scores))
	for kk, s := range scores {
		h := first[kk]
		h.Score = s
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}
```

- [ ] **Step 3: Run RRF test**

Run: `go test -race ./internal/query/ -v`
Expected: PASS.

- [ ] **Step 4: Write failing test for QueryPlan parsing + engine**

Create `internal/query/query_test.go`:

```go
package query

import (
	"context"
	"testing"
	"time"
)

func TestParsePlanBasic(t *testing.T) {
	p, err := ParsePlan(`{"semantic_query":"drug database","author":"Caleb"}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.SemanticQuery != "drug database" {
		t.Errorf("semantic: %q", p.SemanticQuery)
	}
	if p.Author != "Caleb" {
		t.Errorf("author: %q", p.Author)
	}
}

func TestParsePlanDates(t *testing.T) {
	p, err := ParsePlan(`{"semantic_query":"x","after":"2026-06-01","before":"2026-06-30"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !p.After.Equal(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after: %v", p.After)
	}
	if !p.Before.Equal(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("before: %v", p.Before)
	}
}

func TestParsePlanFallbackOnInvalidJSON(t *testing.T) {
	p, err := ParsePlan(`not json`)
	if err == nil {
		t.Fatal("expected error")
	}
	_ = p
}

// engine test with fakes is in Task 13 (needs the store's hydration).
func TestEnginePlaceholder(t *testing.T)  {
	_ = context.Background()
}
```

- [ ] **Step 5: Implement `ParsePlan` and the engine skeleton**

Create `internal/query/query.go`:

```go
package query

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/kjkondratuk/slack-mirror/internal/vertex"
)

// Store is the subset of the sqlitestore surface used by the query engine.
type Store interface {
	Search(ctx context.Context, query string, limit int) ([]model.SearchHit, error)
	VectorSearch(ctx context.Context, query []float32, k int) ([]model.RankedHit, error)
	// Hydrate returns full Hit rows in the order of `keys` (drops missing).
	Hydrate(ctx context.Context, keys []model.MessageKey) ([]model.Hit, error)
}

type Engine struct {
	client vertex.Client
	store  Store
}

func NewEngine(client vertex.Client, store Store) *Engine {
	return &Engine{client: client, store: store}
}

// Answer runs the pipeline and returns up to topN hydrated hits.
func (e *Engine) Answer(ctx context.Context, userQuery string, topN int) ([]model.Hit, error) {
	plan, err := e.rewrite(ctx, userQuery)
	if err != nil {
		// Fallback: use raw text, no filters.
		plan = model.QueryPlan{SemanticQuery: userQuery}
	}
	// Parallel retrievals.
	type ftsResult struct {
		hits []model.SearchHit
		err  error
	}
	type vecResult struct {
		hits []model.RankedHit
		err  error
	}
	ftsCh := make(chan ftsResult, 1)
	vecCh := make(chan vecResult, 1)

	go func() {
		hits, err := e.store.Search(ctx, ftsQuery(plan.SemanticQuery), 30)
		ftsCh <- ftsResult{hits, err}
	}()
	go func() {
		vecs, err := e.client.Embed(ctx, []string{plan.SemanticQuery})
		if err != nil || len(vecs) == 0 {
			vecCh <- vecResult{nil, err}
			return
		}
		hits, err := e.store.VectorSearch(ctx, vecs[0], 100)
		vecCh <- vecResult{hits, err}
	}()

	fts := <-ftsCh
	vec := <-vecCh

	var lists [][]model.RankedHit
	if fts.err == nil {
		lists = append(lists, toRanked(fts.hits, "fts"))
	}
	if vec.err == nil {
		lists = append(lists, vec.hits)
	}

	fused := ReciprocalRankFusion(lists, 60)

	// Filter by plan filters after fusion via hydration + post-filter.
	keys := make([]model.MessageKey, 0, len(fused))
	for _, h := range fused {
		keys = append(keys, model.MessageKey{ChannelID: h.ChannelID, TS: h.TS})
	}
	hits, err := e.store.Hydrate(ctx, keys)
	if err != nil {
		return nil, err
	}
	hits = filterHits(hits, plan)
	if len(hits) > topN {
		hits = hits[:topN]
	}
	return hits, nil
}

func (e *Engine) rewrite(ctx context.Context, userQuery string) (model.QueryPlan, error) {
	raw, err := e.client.Rewrite(ctx, userQuery)
	if err != nil {
		return model.QueryPlan{}, err
	}
	return ParsePlan(raw)
}

func ParsePlan(raw string) (model.QueryPlan, error) {
	var v struct {
		SemanticQuery string `json:"semantic_query"`
		Author        string `json:"author"`
		Channel       string `json:"channel"`
		After         string `json:"after"`
		Before        string `json:"before"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return model.QueryPlan{}, fmt.Errorf("parse plan: %w", err)
	}
	if v.SemanticQuery == "" {
		return model.QueryPlan{}, fmt.Errorf("plan missing semantic_query")
	}
	p := model.QueryPlan{SemanticQuery: v.SemanticQuery, Author: v.Author, Channel: v.Channel}
	if v.After != "" {
		t, err := time.Parse("2006-01-02", v.After)
		if err != nil {
			return p, fmt.Errorf("after date: %w", err)
		}
		p.After = t
	}
	if v.Before != "" {
		t, err := time.Parse("2006-01-02", v.Before)
		if err != nil {
			return p, fmt.Errorf("before date: %w", err)
		}
		p.Before = t
	}
	return p, nil
}

// ftsQuery is a very light sanitizer that keeps the free-form query safe for FTS5.
func ftsQuery(s string) string {
	// FTS5 operators/quotes are stripped; the LLM already extracted the topic.
	// Users can still write queries directly and get reasonable matching.
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch r {
		case '"', '(', ')', ':', '*':
			out = append(out, ' ')
		default:
			out = append(out, r)
		}
	}
	return string(out)
}

func toRanked(hits []model.SearchHit, source string) []model.RankedHit {
	out := make([]model.RankedHit, len(hits))
	for i, h := range hits {
		out[i] = model.RankedHit{ChannelID: h.ChannelID, TS: h.TS, Source: source}
	}
	return out
}

// filterHits applies plan.Author/Channel/After/Before to hydrated hits.
// Empty filter fields are wildcards. Case-insensitive substring match on names.
func filterHits(hits []model.Hit, p model.QueryPlan) []model.Hit {
	out := hits[:0]
	for _, h := range hits {
		if p.Author != "" && !containsFold(h.AuthorName, p.Author) {
			continue
		}
		if p.Channel != "" && !containsFold(h.ChannelName, p.Channel) {
			continue
		}
		if !p.After.IsZero() && h.PostedAt.Before(p.After) {
			continue
		}
		if !p.Before.IsZero() && h.PostedAt.After(p.Before.Add(24*time.Hour)) {
			// Inclusive "before <date>" = strictly less than date+1d.
			continue
		}
		out = append(out, h)
	}
	return out
}

func containsFold(hay, needle string) bool {
	// Simple case-insensitive contains without allocating on the hot path
	// beyond one lowercase copy each.
	return len(needle) == 0 || indexFold(hay, needle) >= 0
}

func indexFold(s, sub string) int {
	// naïve; corpus is small and this is per-hit, not per-msg
	if sub == "" {
		return 0
	}
	ls := lower(s)
	lsub := lower(sub)
	for i := 0; i+len(lsub) <= len(ls); i++ {
		if ls[i:i+len(lsub)] == lsub {
			return i
		}
	}
	return -1
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
```

- [ ] **Step 6: Run tests**

Run: `go test -race ./internal/query/ -v`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/query/
git commit -m "feat(query): rewrite + hybrid FTS5/vec retrieval + RRF fusion + filters"
```

---

## Task 13: Store hydration for query results

**Files:**
- Create: `internal/sqlitestore/hydrate.go`
- Create: `internal/sqlitestore/hydrate_test.go`

- [ ] **Step 1: Write failing test**

Create `internal/sqlitestore/hydrate_test.go`:

```go
package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestHydrateReturnsFullHits(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "h.db"))
	defer st.Close()
	ctx := context.Background()

	_ = st.UpsertChannel(ctx, model.Channel{ID: "C1", Name: "technical"})
	_ = st.UpsertUser(ctx, model.User{ID: "U1", Username: "caleb", RealName: "Caleb Hamilton"})
	_ = st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "1.0", UserID: "U1", Text: "hello", Raw: []byte(`{}`),
	})
	// Threaded reply
	_ = st.UpsertMessage(ctx, model.MessageRow{
		ChannelID: "C1", TS: "2.0", ThreadTS: "1.0", UserID: "U1", Text: "reply", Raw: []byte(`{}`),
	})

	hits, err := st.Hydrate(ctx, []model.MessageKey{{ChannelID: "C1", TS: "2.0"}, {ChannelID: "C1", TS: "1.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
	if hits[0].TS != "2.0" || hits[0].AuthorName != "Caleb Hamilton" || hits[0].ChannelName != "technical" {
		t.Errorf("hit[0] = %+v", hits[0])
	}
	if hits[0].ThreadParent == nil || hits[0].ThreadParent.TS != "1.0" {
		t.Errorf("expected parent 1.0, got %+v", hits[0].ThreadParent)
	}
}
```

- [ ] **Step 2: Implement Hydrate**

Create `internal/sqlitestore/hydrate.go`:

```go
package sqlitestore

import (
	"context"
	"fmt"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// Hydrate returns full Hit rows in the same order as keys. Missing rows are
// silently dropped (they may have been deleted between retrieval and hydration).
// For threaded replies, ThreadParent is populated from the same DB.
func (s *Store) Hydrate(ctx context.Context, keys []model.MessageKey) ([]model.Hit, error) {
	out := make([]model.Hit, 0, len(keys))
	for _, k := range keys {
		row := s.db.QueryRowContext(ctx, `
			SELECT m.channel_id, m.ts, coalesce(m.thread_ts,''), coalesce(m.user_id,''),
			       coalesce(m.text,''), coalesce(m.subtype,''), m.posted_at, m.edited_at,
			       coalesce(c.name,''), coalesce(u.real_name, u.username, m.user_id, '')
			FROM messages m
			LEFT JOIN channels c ON c.id = m.channel_id
			LEFT JOIN users u ON u.id = m.user_id
			WHERE m.channel_id=? AND m.ts=?`, k.ChannelID, k.TS)
		var h model.Hit
		var postedAt, editedAt *string
		if err := row.Scan(
			&h.ChannelID, &h.TS, &h.ThreadTS, &h.UserID, &h.Text, &h.Subtype,
			&postedAt, &editedAt, &h.ChannelName, &h.AuthorName,
		); err != nil {
			continue
		}
		if postedAt != nil {
			if t, err := time.Parse(time.RFC3339, *postedAt); err == nil {
				h.PostedAt = t
			}
		}
		if editedAt != nil {
			if t, err := time.Parse(time.RFC3339, *editedAt); err == nil {
				h.EditedAt = &t
			}
		}
		if h.ThreadTS != "" && h.ThreadTS != h.TS {
			parent, _ := s.getParent(ctx, h.ChannelID, h.ThreadTS)
			h.ThreadParent = parent
		}
		files, err := s.filesForMessage(ctx, h.ChannelID, h.TS)
		if err != nil {
			return nil, fmt.Errorf("hydrate files %s/%s: %w", h.ChannelID, h.TS, err)
		}
		h.Files = files
		out = append(out, h)
	}
	return out, nil
}

func (s *Store) getParent(ctx context.Context, ch, ts string) (*model.MessageRow, error) {
	var r model.MessageRow
	var postedAt *string
	err := s.db.QueryRowContext(ctx, `
		SELECT channel_id, ts, coalesce(thread_ts,''), coalesce(user_id,''),
		       coalesce(text,''), coalesce(subtype,''), posted_at
		FROM messages WHERE channel_id=? AND ts=?`, ch, ts,
	).Scan(&r.ChannelID, &r.TS, &r.ThreadTS, &r.UserID, &r.Text, &r.Subtype, &postedAt)
	if err != nil {
		return nil, err
	}
	if postedAt != nil {
		if t, err := time.Parse(time.RFC3339, *postedAt); err == nil {
			r.PostedAt = t
		}
	}
	return &r, nil
}

func (s *Store) filesForMessage(ctx context.Context, ch, ts string) ([]model.FileRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, coalesce(f.name,''), coalesce(f.title,''), coalesce(f.mimetype,''),
		       coalesce(f.filetype,''), coalesce(f.size,0), coalesce(f.user_id,''),
		       coalesce(f.mode,''), coalesce(f.is_external,0),
		       coalesce(f.storage_uri,''), coalesce(f.sha256,''), f.download_state, coalesce(f.raw,'{}')
		FROM message_files mf JOIN files f ON f.id = mf.file_id
		WHERE mf.channel_id=? AND mf.message_ts=?`, ch, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FileRow
	for rows.Next() {
		var f model.FileRow
		var isExt int
		var raw string
		if err := rows.Scan(&f.ID, &f.Name, &f.Title, &f.Mimetype, &f.Filetype, &f.Size,
			&f.UserID, &f.Mode, &isExt, &f.StorageURI, &f.SHA256, &f.DownloadState, &raw); err != nil {
			return nil, err
		}
		f.IsExternal = isExt != 0
		f.Raw = []byte(raw)
		out = append(out, f)
	}
	return out, rows.Err()
}
```

- [ ] **Step 3: Run tests**

Run: `go test -race -run TestHydrate ./internal/sqlitestore/ -v`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sqlitestore/hydrate.go internal/sqlitestore/hydrate_test.go
git commit -m "feat(store): Hydrate returns full Hit rows with author, channel, parent, files"
```

---

## Task 14: `pending_shares` CRUD

**Files:**
- Create: `internal/sqlitestore/pending_shares.go`
- Create: `internal/sqlitestore/pending_shares_test.go`

- [ ] **Step 1: Write failing test**

```go
// internal/sqlitestore/pending_shares_test.go
package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingShareRoundtrip(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "p.db"))
	defer st.Close()
	ctx := context.Background()

	id, err := st.CreatePendingShare(ctx, "C1", []byte(`[{"type":"section"}]`), []string{"F1", "F2"}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("id empty")
	}
	got, err := st.GetPendingShare(ctx, id)
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if got.ChannelID != "C1" || len(got.FileIDs) != 2 || got.FileIDs[1] != "F2" {
		t.Fatalf("got: %+v", got)
	}
	if err := st.DeletePendingShare(ctx, id); err != nil {
		t.Fatal(err)
	}
	got2, _ := st.GetPendingShare(ctx, id)
	if got2 != nil {
		t.Fatal("expected nil after delete")
	}
}

func TestPurgeExpiredPendingShares(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "p2.db"))
	defer st.Close()
	ctx := context.Background()

	past, _ := st.CreatePendingShare(ctx, "C1", []byte(`[]`), nil, time.Now().Add(-1*time.Minute))
	future, _ := st.CreatePendingShare(ctx, "C1", []byte(`[]`), nil, time.Now().Add(time.Hour))
	if err := st.PurgeExpiredPendingShares(ctx); err != nil {
		t.Fatal(err)
	}
	if p, _ := st.GetPendingShare(ctx, past); p != nil {
		t.Error("past share not purged")
	}
	if f, _ := st.GetPendingShare(ctx, future); f == nil {
		t.Error("future share purged incorrectly")
	}
}
```

- [ ] **Step 2: Implement**

```go
// internal/sqlitestore/pending_shares.go
package sqlitestore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func (s *Store) CreatePendingShare(ctx context.Context, channelID string, blocksJSON []byte, fileIDs []string, expiresAt time.Time) (string, error) {
	id := shortID()
	filesJSON, _ := json.Marshal(fileIDs)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO pending_shares (id, channel_id, blocks_json, file_ids, expires_at)
		 VALUES (?, ?, ?, ?, ?)`,
		id, channelID, string(blocksJSON), string(filesJSON), expiresAt.UTC().Format(time.RFC3339),
	); err != nil {
		return "", fmt.Errorf("insert pending_share: %w", err)
	}
	return id, nil
}

func (s *Store) GetPendingShare(ctx context.Context, id string) (*model.PendingShare, error) {
	var (
		p       model.PendingShare
		blocks  string
		files   string
		expires string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, channel_id, blocks_json, file_ids, expires_at FROM pending_shares WHERE id=?`, id,
	).Scan(&p.ID, &p.ChannelID, &blocks, &files, &expires)
	if err != nil {
		return nil, nil // caller treats nil,nil as "not found"
	}
	p.BlocksJSON = []byte(blocks)
	_ = json.Unmarshal([]byte(files), &p.FileIDs)
	if t, err := time.Parse(time.RFC3339, expires); err == nil {
		p.ExpiresAt = t
	}
	return &p, nil
}

func (s *Store) DeletePendingShare(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_shares WHERE id=?`, id)
	return err
}

func (s *Store) PurgeExpiredPendingShares(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM pending_shares WHERE expires_at < strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
	)
	return err
}

func shortID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
```

- [ ] **Step 3: Run tests**

Run: `go test -race ./internal/sqlitestore/ -run PendingShare -v`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sqlitestore/pending_shares.go internal/sqlitestore/pending_shares_test.go
git commit -m "feat(store): pending_shares CRUD + expiry purge"
```

---

## Task 15: Response block builder (verbatim, DM & ephemeral variants)

**Files:**
- Create: `internal/bot/response.go`
- Create: `internal/bot/response_test.go`

- [ ] **Step 1: Write failing test**

```go
// internal/bot/response_test.go
package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

func TestBuildHitBlocksVerbatim(t *testing.T) {
	h := model.Hit{
		MessageRow: model.MessageRow{
			ChannelID: "C1", TS: "1.0", Text: "<@U9> pls review",
			PostedAt: time.Date(2026, 7, 14, 21, 10, 40, 0, time.UTC),
		},
		ChannelName: "technical",
		AuthorName:  "Rukmini",
	}
	blocks := BuildHitBlocks(h)
	// The verbatim text must appear literally.
	found := false
	for _, b := range blocks {
		s, _ := blockText(b)
		if strings.Contains(s, "<@U9> pls review") {
			found = true
		}
	}
	if !found {
		t.Fatalf("verbatim text not found in blocks: %+v", blocks)
	}
}

func TestBuildResponseIncludesHeader(t *testing.T) {
	blocks := BuildResponse("drug database", nil, false, "")
	found := false
	for _, b := range blocks {
		s, _ := blockText(b)
		if strings.Contains(s, "drug database") {
			found = true
		}
	}
	if !found {
		t.Fatal("query not in header")
	}
}

func TestBuildResponseIncludesShareButtonWhenEphemeral(t *testing.T) {
	blocks := BuildResponse("q", nil, true, "share:abc123")
	has := false
	for _, b := range blocks {
		if isShareActions(b) {
			has = true
		}
	}
	if !has {
		t.Fatal("expected share_to_channel action block")
	}
}
```

Helper `blockText` and `isShareActions` are private inspectors used in tests — implement them in `response_test.go` as small type switches over slack.Block variants.

- [ ] **Step 2: Implement `BuildHitBlocks` and `BuildResponse`**

Create `internal/bot/response.go`:

```go
package bot

import (
	"fmt"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
)

// BuildResponse renders a header + hit blocks (+ optional share button footer
// for ephemeral). shareValue is the button's action value ("share:<id>") — pass
// empty when ephemeral==false.
func BuildResponse(userQuery string, hits []model.Hit, ephemeral bool, shareValue string) []slack.Block {
	blocks := []slack.Block{
		slack.NewSectionBlock(
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("_Found %d match%s for %q_", len(hits), pluralS(len(hits)), userQuery),
				false, false),
			nil, nil),
	}
	for i, h := range hits {
		if i > 0 {
			blocks = append(blocks, slack.NewDividerBlock())
		}
		blocks = append(blocks, BuildHitBlocks(h)...)
	}
	if ephemeral && shareValue != "" {
		blocks = append(blocks, shareButtonBlock(shareValue))
	}
	if len(hits) == 0 {
		blocks = append(blocks, slack.NewSectionBlock(
			slack.NewTextBlockObject("mrkdwn",
				"_No matches found for that query. Try different keywords or broaden the search._",
				false, false), nil, nil))
	}
	return blocks
}

func BuildHitBlocks(h model.Hit) []slack.Block {
	var out []slack.Block
	// Thread parent context, if any.
	if h.ThreadParent != nil {
		out = append(out, slack.NewContextBlock("",
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("↳ replying to _%s_ · %s: %s",
					escape(h.AuthorName), h.ThreadParent.PostedAt.Format("Jan 2, 3:04 PM"),
					truncate(h.ThreadParent.Text, 200)),
				false, false)))
	}
	// Header line: author + channel + timestamp.
	out = append(out, slack.NewContextBlock("",
		slack.NewTextBlockObject("mrkdwn",
			fmt.Sprintf("*%s* in #%s · %s",
				escape(h.AuthorName), escape(h.ChannelName), h.PostedAt.Format("Jan 2, 2006 · 3:04 PM")),
			false, false)))
	// Verbatim body — split into <=3000-char chunks to fit Slack section limit.
	for _, chunk := range chunkText("> "+prefixEachLine(h.Text, "> "), 2900) {
		out = append(out, slack.NewSectionBlock(
			slack.NewTextBlockObject("mrkdwn", chunk, false, false), nil, nil))
	}
	// File attachments footer (DM: uploaded separately; ephemeral: hint only).
	if n := len(h.Files); n > 0 {
		out = append(out, slack.NewContextBlock("",
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("_%d attachment%s_", n, pluralS(n)),
				false, false)))
	}
	return out
}

func shareButtonBlock(value string) slack.Block {
	share := slack.NewButtonBlockElement("share_to_channel", value,
		slack.NewTextBlockObject("plain_text", "Share to Channel", false, false))
	share.Style = slack.StylePrimary
	dismiss := slack.NewButtonBlockElement("dismiss", "dismiss",
		slack.NewTextBlockObject("plain_text", "Dismiss", false, false))
	return slack.NewActionBlock("share_actions", share, dismiss)
}

// escape strips characters that would break Slack mrkdwn rendering of names.
func escape(s string) string {
	// Real names arrive already clean. This is defensive; no-op is fine here.
	return s
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

func chunkText(s string, max int) []string {
	if len(s) <= max {
		return []string{s}
	}
	var out []string
	for len(s) > max {
		cut := max
		if i := lastIndex(s[:max], '\n'); i > 0 {
			cut = i
		}
		out = append(out, s[:cut])
		s = s[cut:]
	}
	if len(s) > 0 {
		out = append(out, s)
	}
	return out
}

func prefixEachLine(s, prefix string) string {
	// Preserve verbatim content but ensure Slack renders the whole thing quoted.
	// For simplicity, first line already carries the prefix from the caller.
	// Subsequent newlines get "> " prepended.
	out := make([]byte, 0, len(s)+16)
	for i := 0; i < len(s); i++ {
		out = append(out, s[i])
		if s[i] == '\n' && i+1 < len(s) {
			out = append(out, prefix...)
		}
	}
	return string(out)
}

func lastIndex(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
```

- [ ] **Step 3: Run tests**

Run: `go test -race ./internal/bot/ -v`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/bot/response.go internal/bot/response_test.go
git commit -m "feat(bot): verbatim hit block builder + DM/ephemeral response layout"
```

---

## Task 16: File re-upload from GCS

**Files:**
- Create: `internal/bot/files.go`
- Create: `internal/bot/files_test.go`

- [ ] **Step 1: Write failing test with stubbed blob + slack client**

```go
// internal/bot/files_test.go
package bot

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

type stubBlobs struct {
	body string
}

func (s stubBlobs) Get(ctx context.Context, uri string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(s.body)), nil
}

type recSlack struct {
	uploaded []struct {
		Name    string
		Channel string
		Bytes   int64
	}
}

func (r *recSlack) UploadFileV2Context(ctx context.Context, params SlackUploadParams) error {
	r.uploaded = append(r.uploaded, struct {
		Name    string
		Channel string
		Bytes   int64
	}{params.Filename, params.Channel, params.FileSize})
	// drain reader so callers can close
	_, _ = io.Copy(io.Discard, params.Reader)
	return nil
}

func TestReuploadFilesSkipsExternal(t *testing.T) {
	sl := &recSlack{}
	bs := stubBlobs{body: "hello"}
	files := []model.FileRow{
		{FileRef: model.FileRef{ID: "F1", Name: "a.txt", Size: 5}, StorageURI: "gs://b/F1", DownloadState: "stored"},
		{FileRef: model.FileRef{ID: "F2", Name: "b.txt"}, DownloadState: "skipped"}, // external
	}
	if err := ReuploadFiles(context.Background(), sl, bs, "C1", files); err != nil {
		t.Fatal(err)
	}
	if len(sl.uploaded) != 1 || sl.uploaded[0].Name != "a.txt" {
		t.Fatalf("uploads: %+v", sl.uploaded)
	}
}
```

- [ ] **Step 2: Implement**

Create `internal/bot/files.go`:

```go
package bot

import (
	"context"
	"fmt"
	"io"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

// BlobReader is the subset of blobstore.Blobstore used here.
type BlobReader interface {
	Get(ctx context.Context, uri string) (io.ReadCloser, error)
}

// SlackUploadParams is our narrow view of slack.UploadFileV2Parameters.
type SlackUploadParams struct {
	Filename string
	FileSize int64
	Channel  string
	Reader   io.Reader
}

// SlackUploader wraps slack.Client.UploadFileV2Context.
type SlackUploader interface {
	UploadFileV2Context(ctx context.Context, params SlackUploadParams) error
}

func ReuploadFiles(ctx context.Context, up SlackUploader, blobs BlobReader, channelID string, files []model.FileRow) error {
	for _, f := range files {
		if f.DownloadState != "stored" || f.StorageURI == "" {
			continue
		}
		rc, err := blobs.Get(ctx, f.StorageURI)
		if err != nil {
			return fmt.Errorf("get %s: %w", f.StorageURI, err)
		}
		if err := up.UploadFileV2Context(ctx, SlackUploadParams{
			Filename: f.Name, FileSize: f.Size, Channel: channelID, Reader: rc,
		}); err != nil {
			rc.Close()
			return fmt.Errorf("upload %s: %w", f.Name, err)
		}
		rc.Close()
	}
	return nil
}
```

- [ ] **Step 3: Adapter for the real slack.Client**

Add to `internal/bot/files.go`:

```go
import "github.com/slack-go/slack"

type SlackClientAdapter struct{ Client *slack.Client }

func (a SlackClientAdapter) UploadFileV2Context(ctx context.Context, p SlackUploadParams) error {
	_, err := a.Client.UploadFileV2Context(ctx, slack.UploadFileV2Parameters{
		Filename: p.Filename,
		FileSize: int(p.FileSize),
		Channel:  p.Channel,
		Reader:   p.Reader,
	})
	return err
}
```

- [ ] **Step 4: Run tests**

Run: `go test -race ./internal/bot/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/bot/files.go internal/bot/files_test.go
git commit -m "feat(bot): file re-upload from GCS to Slack, skipping externals"
```

---

## Task 17: Bot handler — app_mention, message.im, share button

**Files:**
- Create: `internal/bot/handler.go`
- Create: `internal/bot/handler_test.go`

- [ ] **Step 1: Sketch the handler's public surface**

The handler owns:
- The engine (query pipeline)
- The store (pending_shares + file lookup)
- The slack client (Post message, PostEphemeral, upload files)
- The bot identity (for building attribution)

- [ ] **Step 2: Write failing test with fakes**

```go
// internal/bot/handler_test.go
package bot

import (
	"context"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack/slackevents"
)

type fakeEngine struct {
	answer []model.Hit
	err    error
}

func (f *fakeEngine) Answer(ctx context.Context, q string, n int) ([]model.Hit, error) {
	return f.answer, f.err
}

type fakeStore struct {
	created string
	got     *model.PendingShare
}

func TestHandleAppMentionPostsEphemeral(t *testing.T) {
	// Wire fakes: engine returns 1 hit; slack client records ephemeral post.
	// See handler.go for the exact constructor signature.
	// This test asserts:
	//   - chat.postEphemeral was called with user==the mentioner
	//   - the blocks include the Share to Channel button
	//   - a pending_shares row was created
	t.Skip("wire fakes once handler.New signature exists; run again")
	_ = slackevents.AppMentionEvent{}
}
```

Note: this test is a stub deliberately marked `t.Skip` until the concrete signatures land in Step 3. Replace the skip and expand assertions once `New(...)` is defined below.

- [ ] **Step 3: Implement the handler**

Create `internal/bot/handler.go`:

```go
package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

type Engine interface {
	Answer(ctx context.Context, userQuery string, topN int) ([]model.Hit, error)
}

type Store interface {
	CreatePendingShare(ctx context.Context, channelID string, blocksJSON []byte, fileIDs []string, expiresAt time.Time) (string, error)
	GetPendingShare(ctx context.Context, id string) (*model.PendingShare, error)
	DeletePendingShare(ctx context.Context, id string) error
	PurgeExpiredPendingShares(ctx context.Context) error
	FileByID(ctx context.Context, id string) (*model.FileRow, error)
}

type Slack interface {
	PostMessageContext(ctx context.Context, ch string, opts ...slack.MsgOption) (string, string, error)
	PostEphemeralContext(ctx context.Context, ch, userID string, opts ...slack.MsgOption) (string, error)
}

type Handler struct {
	engine    Engine
	store     Store
	blobs     BlobReader
	uploader  SlackUploader
	api       Slack
	sm        *socketmode.Client
	identity  Identity
	maxDM     int
	maxEphem  int
	log       *slog.Logger
}

func NewHandler(engine Engine, store Store, blobs BlobReader, uploader SlackUploader, api Slack, sm *socketmode.Client, identity Identity, maxDM, maxEphem int) *Handler {
	return &Handler{
		engine: engine, store: store, blobs: blobs, uploader: uploader, api: api, sm: sm,
		identity: identity, maxDM: maxDM, maxEphem: maxEphem, log: slog.Default(),
	}
}

// HandleAppMention answers with an ephemeral message plus a Share-to-Channel button.
func (h *Handler) HandleAppMention(ctx context.Context, ev *slackevents.AppMentionEvent) error {
	query := stripMention(ev.Text, h.identity.UserID)
	if strings.TrimSpace(query) == "" {
		return h.postEphemeralHelp(ctx, ev.Channel, ev.User)
	}
	hits, err := h.engine.Answer(ctx, query, h.maxEphem)
	if err != nil {
		h.log.Warn("engine.Answer", "err", err)
	}
	// Ephemeral: build blocks WITHOUT the file uploads (they go via Share).
	// Stage a pending share carrying the DM-shaped blocks + file ids.
	dmBlocks := BuildResponse(query, hits, false, "")
	dmBlocksJSON, _ := json.Marshal(dmBlocks)
	fileIDs := collectFileIDs(hits)
	shareID, err := h.store.CreatePendingShare(ctx, ev.Channel, dmBlocksJSON, fileIDs, time.Now().Add(24*time.Hour))
	if err != nil {
		return fmt.Errorf("create pending share: %w", err)
	}
	ephemBlocks := BuildResponse(query, hits, true, "share:"+shareID)
	_, err = h.api.PostEphemeralContext(ctx, ev.Channel, ev.User, slack.MsgOptionBlocks(ephemBlocks...))
	return err
}

// HandleDM answers a DM with a direct message including any file uploads.
func (h *Handler) HandleDM(ctx context.Context, ev *slackevents.MessageEvent) error {
	if ev.User == h.identity.UserID || ev.BotID == h.identity.BotID {
		return nil // ignore our own echoes
	}
	query := ev.Text
	if strings.TrimSpace(query) == "" {
		return h.postDMHelp(ctx, ev.Channel)
	}
	hits, err := h.engine.Answer(ctx, query, h.maxDM)
	if err != nil {
		h.log.Warn("engine.Answer", "err", err)
	}
	blocks := BuildResponse(query, hits, false, "")
	if _, _, err := h.api.PostMessageContext(ctx, ev.Channel, slack.MsgOptionBlocks(blocks...)); err != nil {
		return err
	}
	// Files: re-upload as separate messages so they attach visually.
	for _, hit := range hits {
		if err := ReuploadFiles(ctx, h.uploader, h.blobs, ev.Channel, hit.Files); err != nil {
			h.log.Warn("reupload files", "channel", ev.Channel, "err", err)
		}
	}
	return nil
}

// HandleBlockActions handles the Share to Channel and Dismiss buttons.
func (h *Handler) HandleBlockActions(ctx context.Context, cb *slack.InteractionCallback) error {
	if len(cb.ActionCallback.BlockActions) == 0 {
		return nil
	}
	act := cb.ActionCallback.BlockActions[0]
	switch act.ActionID {
	case "dismiss":
		// Ephemeral messages support delete_original via response_url in the callback.
		// Simplest: send a follow-up ephemeral with empty text to hide (Slack semantics).
		return nil
	case "share_to_channel":
		id := strings.TrimPrefix(act.Value, "share:")
		share, err := h.store.GetPendingShare(ctx, id)
		if err != nil || share == nil {
			return fmt.Errorf("pending share not found: %s", id)
		}
		var blocks []slack.Block
		if err := json.Unmarshal(share.BlocksJSON, &blocks); err != nil {
			return fmt.Errorf("decode blocks: %w", err)
		}
		// Attribution footer.
		blocks = append(blocks, slack.NewContextBlock("",
			slack.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("_shared by <@%s>_", cb.User.ID), false, false)))
		if _, _, err := h.api.PostMessageContext(ctx, share.ChannelID, slack.MsgOptionBlocks(blocks...)); err != nil {
			return err
		}
		// Files (from GCS -> Slack) attached to the same channel.
		for _, fid := range share.FileIDs {
			// One-shot loader from the store — see Task 18 for FileByID.
			_ = fid
		}
		_ = h.store.DeletePendingShare(ctx, id)
	}
	return nil
}

func (h *Handler) postEphemeralHelp(ctx context.Context, ch, user string) error {
	_, err := h.api.PostEphemeralContext(ctx, ch, user,
		slack.MsgOptionText("Ask me in plain English — e.g. `@bot what did we decide about DrugBank?`", false))
	return err
}
func (h *Handler) postDMHelp(ctx context.Context, ch string) error {
	_, _, err := h.api.PostMessageContext(ctx, ch,
		slack.MsgOptionText("Ask me in plain English — e.g. `what did we decide about DrugBank?`", false))
	return err
}

func stripMention(text, selfUserID string) string {
	prefix := "<@" + selfUserID + ">"
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), prefix))
}

func collectFileIDs(hits []model.Hit) []string {
	var ids []string
	for _, h := range hits {
		for _, f := range h.Files {
			if f.DownloadState == "stored" {
				ids = append(ids, f.ID)
			}
		}
	}
	return ids
}
```

- [ ] **Step 4: Now replace the test skip with real fakes**

Return to `internal/bot/handler_test.go` and implement fakes for `Engine`, `Store`, `Slack`, `BlobReader`, `SlackUploader`. Test that:
  1. `HandleAppMention` calls `PostEphemeralContext` once, includes a share button, and inserts a `pending_shares` row.
  2. `HandleDM` calls `PostMessageContext` once and calls `UploadFileV2Context` for each stored file.
  3. `HandleBlockActions` with `share_to_channel` looks up the share, posts to channel, deletes the row.

Full test code shape (add helpers to fake each interface, then compose):

```go
type fakeAPI struct {
	posted    []string // channels posted to
	ephemeral []string // (channel, user) pairs, comma-joined
}
func (f *fakeAPI) PostMessageContext(ctx context.Context, ch string, opts ...slack.MsgOption) (string, string, error) {
	f.posted = append(f.posted, ch); return "", "", nil
}
func (f *fakeAPI) PostEphemeralContext(ctx context.Context, ch, u string, opts ...slack.MsgOption) (string, error) {
	f.ephemeral = append(f.ephemeral, ch+","+u); return "", nil
}
```

Then wire and assert.

- [ ] **Step 5: Run tests**

Run: `go test -race ./internal/bot/ -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/bot/handler.go internal/bot/handler_test.go
git commit -m "feat(bot): app_mention/DM/block_actions handlers wired to engine + store"
```

---

## Task 18: Store's `FileByID` for the share flow

**Files:**
- Add to: `internal/sqlitestore/files.go` (append)
- Add to: `internal/sqlitestore/files_test.go` (append)

Small task — the share-to-channel handler needs to look up file rows by id.

- [ ] **Step 1: Test**

```go
func TestFileByID(t *testing.T) {
	dir := t.TempDir()
	st, _ := New(filepath.Join(dir, "f.db"))
	defer st.Close()
	ctx := context.Background()
	_ = st.UpsertFile(ctx, model.FileRow{
		FileRef: model.FileRef{ID: "F1", Name: "x.png", Size: 10}, DownloadState: "stored", StorageURI: "gs://b/F1",
	})
	got, err := st.FileByID(ctx, "F1")
	if err != nil || got == nil || got.Name != "x.png" || got.StorageURI != "gs://b/F1" {
		t.Fatalf("got: %+v %v", got, err)
	}
}
```

- [ ] **Step 2: Implement**

Append to `internal/sqlitestore/files.go`:

```go
func (s *Store) FileByID(ctx context.Context, id string) (*model.FileRow, error) {
	var f model.FileRow
	var isExt int
	var raw string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, coalesce(name,''), coalesce(title,''), coalesce(mimetype,''),
		       coalesce(filetype,''), coalesce(size,0), coalesce(user_id,''),
		       coalesce(mode,''), coalesce(is_external,0),
		       coalesce(storage_uri,''), coalesce(sha256,''), download_state, coalesce(raw,'{}')
		FROM files WHERE id=?`, id,
	).Scan(&f.ID, &f.Name, &f.Title, &f.Mimetype, &f.Filetype, &f.Size, &f.UserID, &f.Mode, &isExt,
		&f.StorageURI, &f.SHA256, &f.DownloadState, &raw)
	if err != nil {
		return nil, nil // "not found" sentinel
	}
	f.IsExternal = isExt != 0
	f.Raw = []byte(raw)
	return &f, nil
}
```

- [ ] **Step 3: Wire into `Handler.HandleBlockActions`**

`FileByID` is already declared on the `bot.Store` interface (from Task 17). Replace the placeholder loop inside the `share_to_channel` case in `handler.go` with a real one:

```go
for _, fid := range share.FileIDs {
    f, err := h.store.FileByID(ctx, fid)
    if err != nil || f == nil { continue }
    if err := ReuploadFiles(ctx, h.uploader, h.blobs, share.ChannelID, []model.FileRow{*f}); err != nil {
        h.log.Warn("reupload file", "id", fid, "err", err)
    }
}
```

- [ ] **Step 4: Run tests**

Run: `go test -race ./internal/... -v 2>&1 | tail -30`
Expected: all PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sqlitestore/files.go internal/sqlitestore/files_test.go internal/bot/handler.go
git commit -m "feat(store): FileByID; wire into bot share flow"
```

---

## Task 19: Wire everything into `Serve` behind `BOT_ENABLED`

**Files:**
- Modify: `internal/app/serve.go`
- Modify: `internal/consumer/consumer.go` (route `AppMentionEvent`, DM `MessageEvent`, and `InteractionCallback` to handlers)

- [ ] **Step 1: Extend the consumer to route new event types**

In `internal/consumer/consumer.go`, add fields for a bot handler and route inside the `EventTypeEventsAPI` and `EventTypeInteractive` cases:

```go
type BotHandler interface {
    HandleAppMention(ctx context.Context, ev *slackevents.AppMentionEvent) error
    HandleDM(ctx context.Context, ev *slackevents.MessageEvent) error
    HandleBlockActions(ctx context.Context, cb *slack.InteractionCallback) error
}

// In Consumer struct add:
//     bot        BotHandler
// In NewConsumer signature and struct init accordingly.

// Inside the Run() event switch:
case socketmode.EventTypeInteractive:
    cb, ok := evt.Data.(slack.InteractionCallback)
    if !ok { continue }
    if evt.Request != nil { c.client.Ack(*evt.Request) }
    if c.bot != nil {
        if err := c.bot.HandleBlockActions(ctx, &cb); err != nil {
            c.log.Warn("block_actions", "err", err)
        }
    }
```

Extend the CallbackEvent branch to route `AppMentionEvent` to `HandleAppMention` and IM-typed MessageEvent (`ev.ChannelType == "im"`) to `HandleDM`. The regular channel MessageEvent path stays unchanged (goes to the storer/mirror).

- [ ] **Step 2: Update `Serve` to build the bot subsystems when `cfg.BotEnabled`**

In `internal/app/serve.go`, add — right after the `st, cleanup, err := backend.Select(...)` line — a block guarded by `cfg.BotEnabled`:

```go
var (
    embedderInst *embedder.Embedder
    botHandler   consumer.BotHandler
)
if cfg.BotEnabled {
    vc, err := vertex.New(ctx, cfg.VertexProject, cfg.VertexLocation, cfg.EmbeddingModel, cfg.RewriteModel)
    if err != nil {
        return fmt.Errorf("vertex client: %w", err)
    }
    defer vc.Close()
    // Only the sqlite backend implements the embedding/vector methods needed
    // by the bot. Assert here to fail loudly if misconfigured.
    sqStore, ok := st.(*sqlitestore.Store)
    if !ok {
        return fmt.Errorf("bot: BOT_ENABLED requires STORE_BACKEND=sqlite")
    }
    embedderInst = embedder.New(vc, sqStore, cfg.EmbeddingModel, cfg.BotEmbedBatchSize).WithLogger(log)
    go embedderInst.Run(ctx)
    go func() {
        if err := embedderInst.Backfill(ctx); err != nil {
            log.Warn("embed backfill", "err", err)
        }
    }()
    id, err := bot.ResolveIdentity(ctx, bot.SlackAuthAdapter{Client: api})
    if err != nil {
        return fmt.Errorf("bot identity: %w", err)
    }
    // Filter must know self IDs so we don't mirror our own posts.
    filter.SelfUserID = id.UserID
    filter.SelfBotID  = id.BotID
    engine := query.NewEngine(vc, sqStore)
    botHandler = bot.NewHandler(engine, sqStore, blobs, bot.SlackClientAdapter{Client: api},
        api, sm, id, cfg.BotMaxHitsDM, cfg.BotMaxHitsEphemeral)
}
```

Adjust `NewConsumer` call to pass `embedderInst` (which satisfies `consumer.EmbedEnqueuer`) and `botHandler`:

```go
c := consumer.NewConsumer(sm, st, res, filter, log, healthState, downloader, embedderInst, botHandler)
```

Where `embedderInst` may be nil when the bot is disabled — consumer handles nil gracefully.

- [ ] **Step 3: Verify the storer type assertion assumption**

Read `internal/backend/backend.go` to check the concrete type returned by `Select`. If it returns an interface, ensure `sqlitestore.Store` satisfies both `embedder.Store` and `query.Store`. Add explicit `var _ embedder.Store = (*sqlitestore.Store)(nil)` in `sqlitestore.go` to catch drift at compile time.

- [ ] **Step 4: Build**

Run: `go build ./...`
Expected: no errors.

- [ ] **Step 5: Run entire test suite**

Run: `go test -race -count=1 ./... 2>&1 | tail -30`
Expected: all PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/app/serve.go internal/consumer/consumer.go internal/sqlitestore/sqlitestore.go
git commit -m "feat(bot): wire embedder + query engine + handlers into serve behind BOT_ENABLED"
```

---

## Task 20: End-to-end smoke test locally

**Files:** none (procedural task; results captured as a scratch note the engineer discards)

- [ ] **Step 1: Bring up a local mirror DB with a seeded corpus**

```bash
# Copy the prod-restored snapshot from our earlier session.
cp /tmp/mirror.db /tmp/bot-smoke.db
```

- [ ] **Step 2: Start `serve` locally with the bot enabled but without Slack**

Set env:
```bash
export STORE_BACKEND=sqlite SQLITE_PATH=/tmp/bot-smoke.db
export SLACK_APP_TOKEN=... SLACK_BOT_TOKEN=...   # a dev app, not prod
export BOT_ENABLED=true
export VERTEX_PROJECT=curonow-project
export GOOGLE_APPLICATION_CREDENTIALS=$HOME/.config/gcloud/application_default_credentials.json
go run ./cmd/slack-mirror serve 2>&1 | tee /tmp/serve.log
```

Watch for:
- `embed backfill complete, total=N` line
- `socketmode connected`
- No errors from vertex client construction

- [ ] **Step 3: Manual smoke matrix**

Exercise (as recorded in the design spec's rollout section) — for each, confirm the observed behavior matches expectation. Record results:

1. DM the dev bot: `"what did we discuss about drug interactions"` → matches, verbatim.
2. DM: `"messages from Caleb about integrations"` → filtered by author.
3. DM: `"deploy issues last week"` → filtered by date.
4. DM: `"asdfjklasdfjkl"` (nonsense) → "No matches found".
5. In `#dev-test`, `@bot what about drug interactions` → ephemeral, only you see it.
6. Click "Share to Channel" → public message with same content + files.
7. Verify `SELECT * FROM messages WHERE user_id=(bot user id)` in the DB is empty (anti-mirror working).
8. Delete a mirrored message in Slack via the API. Wait 2s. Verify `SELECT * FROM message_embeddings WHERE ts=<deleted>` returns 0 rows.

- [ ] **Step 4: If any step fails, fix in place and repeat**

If a category fails, open a follow-up task, revert to the last passing commit if needed, and re-plan.

- [ ] **Step 5: Commit the observation results as a scratch note**

Optional — keep a short `docs/superpowers/notes/2026-07-XX-bot-smoke-results.md` if any surprises came up. Otherwise proceed to rollout.

---

## Rollout (post-plan)

Ops steps that live outside this repo. Recorded here so nothing gets forgotten:

1. Terraform (deploy repo): grant `roles/aiplatform.user` to `slack-mirror-prod@curonow-project.iam.gserviceaccount.com`.
2. Update the Slack app manifest with the new scopes (`chat:write`, `im:history`, `im:write`) and events (`app_mention`, `message.im`); enable interactivity. Reinstall the app to the workspace.
3. Publish a new container image tag.
4. Update the VM's systemd unit to reference the new image digest; keep `BOT_ENABLED=false` initially.
5. Restart the VM. Watch logs for `embed backfill complete`.
6. Flip `BOT_ENABLED=true` in the systemd env drop-in; systemd reload + restart.
7. Run the smoke matrix as yourself.
8. Announce in `#all-curonow`, noting that queries currently span all bot-monitored channels including `#data-privacy-and-security-compliance`.
