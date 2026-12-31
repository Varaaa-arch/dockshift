# 19. Milestone 3 Final Verification — DockShift

> **Status:** Hardening & verification completed for Milestone 3 scope (Phase 3.1–3.8)  
> **Project:** DockShift  
> **Tanggal:** 2026-12-31  
> **Baseline:** `main` / `origin/main` @ `0ea9d13` (`merge: integrate deployment observability`)

Dokumen ini merangkum verifikasi akhir Milestone 3 (deployment lifecycle). Dokumen ini hanya mengklaim perilaku yang dibuktikan oleh kode dan test yang ada.

---

## 1. Ringkasan Phase 3.1–3.8

- **3.1–3.2 (state machine):** model state deployment, transisi legal/ilegal, source guard (agent/server), optimistic concurrency (`state_version`), timestamp lifecycle.
- **3.3 (persistence):** repository SQLite untuk deployment/project/request/task/event/log, migrasi, constraint/index/FK, transaksi.
- **3.4 (idempotency):** deploy/rollback idempotent request record, fingerprint conflict, satu deployment in-progress per project, atomic create deployment+request+task.
- **3.5 (agent task/lease):** poll/claim, lease token, renew, reclaim expired lease, fencing, attempt limit, completion/failure task.
- **3.6 (state reporting/events):** endpoint state agent lease-fenced, deployment event append-only, replay/idempotency, normal cutover + rollback Option B atomik, terminal replay aman.
- **3.7 (observability):** deployment log ingestion (lease-fenced, redaction, contiguous sequence, idempotent replay/conflict), admin read detail/logs/history, cursor validation, historical node identity.
- **3.8 (hardening/final verification):** audit cakupan test, tambah regression/E2E test gap, verifikasi penuh (`gofmt`, build, test, race, vet, make check, diff check), dokumentasi final.

---

## 2. State Machine & Aturan Transisi

State: `queued`, `pulling`, `starting`, `healthcheck`, `active`, `failed`, `rolled_back`.

Aturan utama (dibuktikan oleh state machine + integration tests):
- Transisi ilegal ditolak (`ErrInvalidTransition` / HTTP conflict mapping).
- `active` dan `rolled_back` terminal; agent tidak dapat mengubahnya secara langsung.
- `rolled_back` adalah transisi server-controlled (cutover), bukan report agent.
- `failed` hanya dari state in-progress valid (`queued|pulling|starting|healthcheck`).
- Optimistic concurrency: stale/future `expected_version` ditolak.
- Retry state report identik (termasuk terminal replay) aman/idempotent; payload berbeda menghasilkan conflict.
- Replay terminal tetap aman setelah lease dibersihkan (receipt event + hash lease token).

## 3. Idempotency & Concurrency Guarantees

- Idempotency key sama + fingerprint sama => replay result (satu deployment/request).
- Idempotency key sama + fingerprint berbeda => conflict.
- Key berbeda tetap dibatasi oleh satu deployment in-progress per project.
- Concurrent identical deploy/rollback: satu winner, sisanya replay.
- Concurrent conflicting deploy: satu winner, sisanya conflict.
- Deploy vs rollback concurrent (gap hardening test): tepat satu operasi menang, satu in-progress conflict, tidak ada dua deployment in-progress.
- Transaksi deploy/rollback/create-task/request bersifat atomik; kegagalan task creation/request insert di-rollback.

## 4. Agent Task Lifecycle & Lease

- Poll/claim memberikan task leased dengan lease token (dibuktikan payload/DB).
- Satu task tidak bisa diklaim bersamaan oleh dua agent (same-node/cross-node tests existing).
- Lease token lama setelah reclaim/expiry ditolak.
- Node lain tidak bisa renew/report state/log task milik node berbeda.
- Task completed/failed tidak bisa diklaim ulang (regression test Phase 3.8).
- Lease expiry dan attempt limit konsisten (lazy recovery + exhaustion tests existing).
- Terminal deployment state menyelesaikan/menggagalkan task secara atomik; failure-injection tests membuktikan rollback saat update task gagal.

## 5. Normal Deployment Cutover & Rollback Option B

### Normal replacement
- Deployment baru `active`; deployment aktif lama dipindahkan ke `rolled_back` oleh server.
- Project active pointer berpindah ke deployment baru.
- Event deployment baru dan deployment lama tercatat.
- Task baru completed.
- Atomic (failure-injection tests: old deployment update, old event insert, pointer update, task completion, dll).

### Rollback Option B
- Deployment rollback baru menjadi `active`.
- Source active (current active pointer) menjadi `rolled_back`.
- Target historis tidak diubah.
- Active pointer berpindah ke deployment rollback baru.
- Failed rollback menjaga active deployment sebelumnya.
- Self-reference/missing source-target/cross-project reference/pointer mismatch ditolak.
- Error precedence rollback dipertahankan (pointer mismatch tetap `ErrRollbackCutover`, tidak dioverride lookup error) dengan regression test.

## 6. Deployment Events & Logs

### Events
- Append-only `deployment_events` (migration 0007), unique `(deployment_id, state_version)`.
- Menyimpan from/to state, version, task/node, lease token hash (bukan token mentah), error message (failed), timestamp.
- Replay memakai receipt event; terminal replay aman.

### Logs
- Append-only `deployment_logs` (migration 0008), unique `(deployment_id, sequence)`.
- Sequence mulai dari 1, contiguous; gap/out-of-order baru ditolak.
- Exact replay idempotent; same-sequence content berbeda => conflict.
- Concurrent identical append aman; concurrent conflicting append => conflict.
- Lease/task/node ownership divalidasi; pattern redaction dilakukan sebelum persist.
- Pagination keyset logs (`after` sequence) dan history (`after` deployment id).
- Unknown/cross-project history cursor => 400; valid exhausted cursor => 200 empty list.
- Deployment detail `node_id` memakai historical task node bila ada; fallback ke project node (limitasi didokumentasikan).

## 7. Endpoint yang Tersedia (Milestone 3 relevan)

Agent (X-Agent-Token):
- `POST /api/v1/agent/pair` (pairing)
- `POST /api/v1/agent/heartbeat`
- `POST /api/v1/agent/tasks/poll`
- `POST /api/v1/agent/tasks/{task_id}/renew`
- `POST /api/v1/agent/deployments/{deployment_id}/state`
- `POST /api/v1/agent/deployments/{deployment_id}/logs`

Admin (Bearer):
- `POST /api/v1/nodes/pairing`
- `GET /api/v1/deployments/{deployment_id}`
- `GET /api/v1/deployments/{deployment_id}/logs?after=&limit=`
- `GET /api/v1/projects/{project_id}/deployments?after=&limit=`
- `GET /api/v1/projects` (NotImplemented)
- `GET /api/v1/nodes` (NotImplemented)
- `GET /api/v1/deployments` (NotImplemented)

## 8. Hasil Integration/Regression Test (Phase 3.8)

Test baru Phase 3.8:
- `TestMilestone3DeployAndRollbackConcurrentInProgress` (`internal/integration/milestone3_hardening_test.go`) — PASS
- `TestMilestone3CompletedAndFailedTasksCannotBeClaimedAgain` (`internal/integration/milestone3_hardening_test.go`) — PASS
- `TestMilestone3EndToEndHTTPFlow` (`internal/integration/milestone3_e2e_test.go`) — PASS

Cakupan E2E (HTTP handler + service + repo + SQLite asli, kecuali create deployment yang memakai service karena endpoint create belum diekspos router):
1. Normal first deployment: create (service), poll (HTTP), state reports/log ingest (HTTP), admin detail/logs/history (HTTP), verifikasi DB state/version/events/task/pointer.
2. Replacement: deployment baru active, lama rolled_back, pointer/event/task konsisten.
3. Failed deployment: failed dari in-progress, task failed, active pointer lama tetap.
4. Rollback Option B: rollback deployment active, source rolled_back, target historis tidak berubah, pointer pindah.
5. Retry/replay: idempotent create replay, terminal state replay, exact log replay; tidak ada duplikasi deployment/event/log.
6. Unauthorized/stale agent: wrong node/invalid token ditolak, DB tidak berubah.

## 9. Verification Commands (Phase 3.8)

Semua dijalankan pada workspace Phase 3.8:

| Command | Exit |
|---|---:|
| `gofmt -l .` | 0 |
| `go build ./...` | 0 |
| `go test ./...` | 0 |
| `go test -race ./...` | 0 |
| `go vet ./...` | 0 |
| `make check` | 0 |
| `git diff --check` | 0 |

## 10. Limitasi / Ditunda

- Belum ada Docker execution, image pull, container lifecycle nyata, healthcheck runtime nyata, reverse proxy.
- Admin create/list project/node/deployment endpoint masih NotImplemented (kecuali read detail/logs/history Phase 3.7).
- Tidak ada SSE/WebSocket log streaming, log search/export/retention/quota.
- Tidak ada background worker/scheduler.
- Redaction berbasis pola (bukan deteksi secret umum).
- Historical node identity fallback memakai current project node bila task historis tidak ada.
- SQLite single-writer; busy di-retry terbatas.

## 11. Konfirmasi

- Tidak ada commit, push, atau merge.
- Tidak ada fitur di luar scope Milestone 3.
