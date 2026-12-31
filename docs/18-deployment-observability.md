# 18 — Deployment Observability

Phase 3.7 adds persistent deployment logs, an agent log ingestion API,
and three admin read endpoints: deployment detail, deployment logs, and
deployment history.

---

## Endpoints

### Agent log ingestion

```
POST /api/v1/agent/deployments/{deployment_id}/logs
```

**Authentication:** `X-Agent-Token` header (agent token, same as all
agent endpoints).

**Node identity** comes exclusively from the middleware context. The
request body must not contain `node_id`; the endpoint rejects unknown
fields.

**Request body** (JSON, max 1 200 000 bytes):

```json
{
  "task_id":     "task-abc123",
  "lease_token": "64-hex-char-lease-token",
  "entries": [
    { "sequence": 1, "level": "info",  "message": "Pulling container image" },
    { "sequence": 2, "level": "debug", "message": "Layer 1/4 cached" },
    { "sequence": 3, "level": "warn",  "message": "Retrying pull" },
    { "sequence": 4, "level": "error", "message": "Pull failed" }
  ]
}
```

**Success response** (200):

```json
{
  "deployment_id": "deploy-abc123",
  "accepted":      4
}
```

Headers: `Content-Type: application/json`, `Cache-Control: no-store`.

---

### Admin — deployment detail

```
GET /api/v1/deployments/{deployment_id}
```

**Authentication:** `Authorization: Bearer <token>` (admin JWT).

**Node identity:** `node_id` is resolved from the historical
`agent_tasks` record for the deployment (executor node). If no historical
task exists, the service falls back to the project's current `node_id`.
Fallback limitation: when no task record exists, the returned node may not
represent the original executor and may reflect current project ownership.

**Response** (200):

```json
{
  "id":                            "deploy-abc123",
  "project_id":                    "project-xyz",
  "image_tag":                     "v2.3.1",
  "kind":                          "deploy",
  "state":                         "active",
  "state_version":                 4,
  "node_id":                       "node-prod-1",
  "replaces_deployment_id":        "deploy-prev",
  "rollback_target_deployment_id": null,
  "error_message":                 null,
  "created_at":                    "2026-01-15 10:00:00",
  "started_at":                    "2026-01-15 10:00:05",
  "finished_at":                   "2026-01-15 10:01:12"
}
```

Nullable fields (`replaces_deployment_id`, `rollback_target_deployment_id`,
`error_message`, `started_at`, `finished_at`) are `null` when not set.

---

### Admin — deployment logs

```
GET /api/v1/deployments/{deployment_id}/logs
```

**Authentication:** `Authorization: Bearer <token>`.

**Query parameters:**

| Parameter | Type    | Default | Maximum | Description                             |
|-----------|---------|---------|---------|------------------------------------------|
| `after`   | integer | 0       | —       | Exclusive cursor: return entries with `sequence > after` |
| `limit`   | integer | 50      | 200     | Number of entries per page              |

**Response** (200):

```json
{
  "deployment_id": "deploy-abc123",
  "entries": [
    { "sequence": 1, "level": "info",  "message": "Pulling image",  "created_at": "2026-01-15 10:00:05" },
    { "sequence": 2, "level": "debug", "message": "Layer 1/4 done", "created_at": "2026-01-15 10:00:06" }
  ],
  "next_cursor": 2
}
```

`next_cursor` is `null` when no further pages exist. Pass it as `?after=<n>`
to retrieve the next page.

Entries are ordered by `sequence` ascending, then by internal `id` for
stability. New writes are also validated for contiguous sequence order.

---

### Admin — deployment history

```
GET /api/v1/projects/{project_id}/deployments
```

**Authentication:** `Authorization: Bearer <token>`.

**Query parameters:**

| Parameter | Type   | Default | Maximum | Description                                   |
|-----------|--------|---------|---------|------------------------------------------------|
| `after`   | string | —       | —       | Cursor: deployment ID of the last seen entry  |
| `limit`   | integer | 20     | 100     | Number of entries per page                    |

Results are ordered newest first by `(created_at DESC, id DESC)` for
stable tie-breaking when two deployments share a timestamp.

**Response** (200):

```json
{
  "project_id": "project-xyz",
  "entries": [
    {
      "id":          "deploy-abc123",
      "kind":        "deploy",
      "state":       "active",
      "image_tag":   "v2.3.1",
      "created_at":  "2026-01-15 10:00:00",
      "finished_at": "2026-01-15 10:01:12"
    }
  ],
  "next_cursor": "deploy-abc123"
}
```

`next_cursor` is `null` on the last page. `finished_at` is `null` for
in-progress or queued deployments.

An unknown `project_id` returns an empty list rather than 404 because
the history query does not perform a separate project existence check;
this is consistent with how other list endpoints behave.

---

## Authentication requirements

| Endpoint                                       | Mechanism         |
|------------------------------------------------|-------------------|
| `POST /agent/deployments/{id}/logs`            | `X-Agent-Token`   |
| `GET  /deployments/{id}`                       | `Bearer` token    |
| `GET  /deployments/{id}/logs`                  | `Bearer` token    |
| `GET  /projects/{id}/deployments`              | `Bearer` token    |

---

## Log entry validation

Each entry in an ingestion batch must pass all of the following checks
before any entry is inserted. A batch fails atomically if any entry
is invalid.

| Field      | Rule                                                         |
|------------|--------------------------------------------------------------|
| `sequence` | Integer in `[1, 2^53 - 1]`. Must be unique within the batch.|
| `level`    | One of `debug`, `info`, `warn`, `error`.                     |
| `message`  | Non-empty, ≤ 4096 bytes, valid UTF-8, no control characters. |

Control characters include everything matched by `unicode.IsControl`:
U+0000–U+001F and U+007F–U+009F. This covers NUL, horizontal tab, LF,
CR, and ESC.

**Batch limits:** maximum 200 entries per request; maximum request body
1 200 000 bytes.

---

## Sequence rules

Sequences are agent-assigned integers starting at 1. The server enforces:

- The first log sequence for a deployment must be `1`.
- New sequences must be contiguous: each new batch must start at
  `max(existing_sequence) + 1` (or `1` when no logs exist yet).
- Sequence gaps are rejected (for example, inserting `3` when only `1`
  exists returns a conflict).
- Out-of-order new entries are rejected. Within a batch, sequences must
  be strictly increasing, and the batch must continue contiguously from
  persisted state.
- Duplicate sequences within a single batch are rejected before touching
  the database.
- Exact retries are idempotent: same `(deployment_id, sequence)` with the
  same `level` and `message` is a no-op.
- Conflicting duplicate entries return `409`: same sequence with
  different `level`/`message` is rejected.
- Mixed existing and new contiguous entries are supported when existing
  entries are exact replays and new entries continue contiguously.

The database UNIQUE constraint on `(deployment_id, sequence)` remains the
final arbitration point.

---

## Log retry semantics

Log ingestion is idempotent at the entry level. The server uses a
transactional sequence/check-then-insert strategy:

1. Read `max(sequence)` for the deployment and reject new entries that are
   not contiguous after that max.
2. For every entry in the batch, read any existing row at
   `(deployment_id, sequence)`.
3. If the row exists with **identical** `level` and `message`, it is
   treated as an exact replay (no-op for that entry).
4. If the row exists with **different** `level` or `message`, the whole
   batch is rejected with HTTP 409.
5. If no row exists, the entry is inserted with `INSERT OR IGNORE`; a
   post-insert row readback confirms whether a concurrent write stored the
   same content (idempotent) or conflicting content (409).

This means:

- An exact retry of an already-persisted batch always returns 200.
- A conflicting retry (same sequence, different content) always returns 409.
- Concurrent duplicate submissions of an identical batch all return 200;
  only one stored row remains.
- Mixed batches (some exact-replay existing entries and some new
  contiguous entries) succeed if no conflict exists.

The server does **not** rely solely on a pre-insert existence check.
The database UNIQUE constraint and post-insert readback remain the final
arbitration points for concurrent races.

---

## Pagination

Both log and history endpoints use **keyset (cursor) pagination**.

**Logs:** the cursor is a `sequence` number (integer). Pass `?after=<n>`
to retrieve entries with `sequence > n`. The response includes
`next_cursor` as an integer when more pages exist, `null` otherwise.

**History:** the cursor is a deployment ID (string). The server resolves
the cursor to a `(created_at, id)` pair and uses a keyset condition to
fetch the next page. The response includes `next_cursor` as a string ID
when more pages exist, `null` otherwise.

Cursor validation for history:

- Unknown history cursor returns `400`.
- Cross-project history cursor (cursor deployment exists but belongs to
  another project) returns `400`.
- A valid cursor with no remaining records returns `200` with an empty
  `entries` list and `next_cursor: null`.

---

## Redaction guarantees and limitations

**What the server reliably prevents:**

- Lease tokens are never stored. The ingestion handler validates the
  lease through the existing `AgentTaskRepository.ValidateLease`
  function, which performs a constant-time comparison against the stored
  token; the token itself is not passed to the repository layer for
  storage.
- Authentication credentials (`X-Agent-Token`, `Authorization`) are
  never included in stored log entries.
- Error responses never echo back the lease token or agent token that
  was supplied in the request.
- Control characters (tab, newline, NUL, etc.) in log messages are
  rejected before storage.
- Log messages exceeding 4096 bytes are rejected.

**What the server cannot reliably prevent:**

- Application secrets (passwords, API keys, JWT tokens, connection
  strings) embedded in log message text are not detected or redacted.
  The server treats `message` as opaque UTF-8 text.
- Partial secrets that an agent constructs across multiple messages are
  not detectable.

**Agent responsibility:** agents must redact sensitive values from log
messages before transmitting them. The server provides no secret
detection or scanning capability.

**What is explicitly not implemented:** an in-band secret management
system, pattern-based secret scanning, or key-word redaction lists.

---

## Error responses

All endpoints return plain-text error bodies. JSON error bodies are not
used.

| HTTP status | Condition                                                           |
|-------------|---------------------------------------------------------------------|
| 400         | Malformed JSON, unknown fields, validation failure                  |
| 401         | Missing or invalid authentication credential                        |
| 404         | Deployment or project not found                                     |
| 409         | Invalid/expired lease, wrong node, task-deployment mismatch, log conflict |
| 503         | Service not configured, database busy                               |
| 500         | Unexpected internal error                                           |

Task-not-found errors are returned as 409 rather than 404 to avoid
leaking whether unrelated task IDs exist.

---

## Transaction boundaries

**Log ingestion** runs in a single SQLite transaction:

1. Find task by ID, validate task-deployment-node ownership.
2. Find deployment, verify node owns the deployment's project.
3. `ValidateLease`: read task, validate status, token, expiry.
4. Read max persisted sequence for the deployment and validate contiguous
   batch start.
5. For each entry: read existing row to detect exact replay vs. conflict
   (phase 1).
6. For each new entry: `INSERT OR IGNORE`, then verify affected/row content
   for concurrent-race safety (phase 2).

The entire sequence either commits or rolls back together. No log entries
are written unless the lease is valid at the time of the transaction.

**Admin reads** do not use transactions beyond the implicit per-query
transaction provided by SQLite in WAL mode.

---

## Concurrency analysis

| Race                                      | Outcome                                                    |
|-------------------------------------------|------------------------------------------------------------|
| Log ingestion vs. lease expiration        | Expiry check is inside the same transaction as the insert; an expired lease causes the whole transaction to roll back. |
| Log ingestion vs. lease renewal           | Renewal extends expiry before the next ingest; both use independent transactions and WAL concurrency is safe. |
| Concurrent identical batches              | Phase 2 `INSERT OR IGNORE` absorbs the duplicate; all concurrent requests return 200. |
| Concurrent conflicting batches            | The first committed transaction wins; subsequent transactions detect the conflict in phase 1 and return 409. |
| Log ingestion vs. terminal state report   | Both are independent transactions. Logs already written remain readable after a terminal state transition. |

No external queues, Redis, background workers, or WebSocket connections
are introduced.

---

## Security considerations

- The ingestion endpoint is on the agent-auth route group
  (`RequireAgentToken`), not the bearer-token route group.
- Admin read endpoints are on the bearer-token route group
  (`RequireBearer`).
- Logs are written with the node_id of the authenticated agent, not
  any value from the request body.
- The `deployment_logs` table has `ON DELETE RESTRICT` foreign keys on
  both `deployment_id` and `node_id`, preventing silent orphan creation.
- The database CHECK constraint on `level` enforces the allowed values at
  the storage layer independently of the application-level validation.

---

## Explicitly excluded features

The following are not implemented in Phase 3.7:

- WebSocket or server-sent event (SSE) streaming of live logs.
- Real-time log forwarding or push-based delivery.
- Log search or full-text indexing.
- Log retention policies or automatic expiry.
- Log export.
- Per-project or per-node log quotas.
- In-band secret scanning or key-word redaction.
- Redis, external queues, or any new infrastructure.
- Background workers.
- Docker execution.
