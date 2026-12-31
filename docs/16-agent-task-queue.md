# 16. Agent Task Queue, Lease, Retry & Fencing — DockShift

> **Status:** Diimplementasikan pada Phase 3.5 (`dockshift-server`)  
> **Project:** DockShift  
> **Scope:** Persistent agent task queue, polling, lease, renewal, retry, recovery, dan fencing  
> **Tanggal:** 2026-12-31

Dokumen ini menjelaskan kontrak internal dan HTTP Phase 3.5. Fase ini **tidak**
menjalankan Docker, menarik image, membuat container, healthcheck, reverse
proxy, cutover rollback, menampilkan log deployment, atau melaporkan state
deployment dari agent. Semua batasan tersebut berada di luar scope.

---

## 1. Persistent Task Queue & Lifecycle

Tabel `agent_tasks` (`migrations/0006_agent_tasks.up.sql`) menyimpan satu task
persisten per deployment:

| Kolom | Definisi |
|---|---|
| `id` | `TEXT PRIMARY KEY NOT NULL` |
| `deployment_id` | `TEXT NOT NULL UNIQUE`, FK ke `deployments(id)` `ON DELETE RESTRICT` |
| `node_id` | `TEXT NOT NULL`, FK ke `nodes(id)` `ON DELETE RESTRICT` |
| `status` | `TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','leased','completed','failed'))` |
| `attempt` | `INTEGER NOT NULL DEFAULT 0 CHECK (attempt >= 0)` |
| `max_attempts` | `INTEGER NOT NULL DEFAULT 3 CHECK (max_attempts > 0)` |
| `lease_token` | `TEXT` (nullable, terisi hanya saat lease aktif) |
| `leased_at` | `TEXT` (nullable) |
| `lease_expires_at` | `TEXT` (nullable) |
| `created_at` | `TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP` |
| `updated_at` | `TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP` |

Constraint dan indeks:

- `UNIQUE (deployment_id)`: satu deployment maksimal satu task;
- `CHECK (status IN ('pending','leased','completed','failed'))`;
- `CHECK (attempt >= 0)` dan `CHECK (max_attempts > 0)`;
- `idx_agent_tasks_node_status ON agent_tasks(node_id, status)` untuk polling;
- partial unique index `idx_agent_tasks_one_leased_per_node ON agent_tasks(node_id) WHERE status = 'leased'` yang menjamin maksimal satu task `leased` per node.

Status task dan transisi yang diizinkan:

```text
pending --(claim)--> leased --(complete/fail)--> completed/failed
leased  --(lease kedaluwarsa, attempt < max_attempts)--> pending
leased  --(lease kedaluwarsa, attempt >= max_attempts)--> failed
```

- `pending`: task siap di-claim; tidak memiliki lease token.
- `leased`: task sedang dimiliki satu node dan satu lease token aktif.
- `completed`: task selesai; lease token dihapus; hanya diizinkan bila
  deployment sudah berstate `active`.
- `failed`: task gagal terminal; lease token dihapus; pada `Fail` eksplisit,
  deployment in-progress ditransisikan ke `failed` secara atomik sesuai state
  machine Phase 3.3.

Task juga tetap ada setelah restart/reopen database. Database SQLite adalah
sumber kebenaran; tidak ada mutex atau state lease in-memory.

---

## 2. Pembuatan Task & Transaction Boundary

Task awal dibuat otomatis saat deploy atau rollback idempotent berhasil:

1. Validasi input dan hash idempotency key / request fingerprint.
2. Lookup idempotency dilakukan sebelum validasi mutable (aturan Phase 3.4).
3. Di dalam satu transaksi SQLite:
   - `deployments` row dibuat dengan state `queued`;
   - `deployment_requests` row dibuat;
   - satu `agent_tasks` row dibuat dengan status `pending`, `attempt = 0`,
     `max_attempts = 3`, `node_id` diambil dari relasi project → node.
4. Jika salah satu insert gagal, seluruh transaksi rollback: tidak ada
   deployment, request, maupun task yang tertinggal.

Replay dengan idempotency key dan payload yang sama mengembalikan deployment,
request, dan task yang sudah ada tanpa membuat task baru. Key sama dengan
payload berbeda tetap menghasilkan conflict. Project yang node-nya tidak ada
atau kosong mengembalikan error bertipe (`ErrInvalidProjectNode` /
`*InvalidProjectNodeError`) dan membatalkan transaksi.

`DeploymentOperationResult` sekarang membawa `Task *repository.AgentTask`
selain `Deployment` dan `Request`. Pada replay, task dicari berdasarkan
`deployment_id`.

---

## 3. Polling HTTP Contract

Endpoint:

```http
POST /api/v1/agent/tasks/poll
X-Agent-Token: <agent token>
```

Aturan:

- Autentikasi memakai middleware agent yang sudah ada (`X-Agent-Token`).
  Node identity diambil **hanya** dari hasil autentikasi middleware
  (`authmiddleware.NodeID(ctx)`), tidak pernah dari body/query/header lain.
- Body request tidak dibaca dan diabaikan; JSON `node_id` tidak dapat
  memalsukan node lain.
- Hanya task milik node terautentikasi yang dapat di-claim.
- Jika tidak ada task yang dapat di-claim, atau node masih memegang lease
  aktif yang belum kedaluwarsa, server membalas `204 No Content` tanpa body.
- Poll bersifat atomik: recovery lease kedaluwarsa dan claim dilakukan dalam
  satu transaksi SQLite, sehingga dua poll bersamaan tidak dapat memiliki task
  yang sama.

Response sukses `200 OK` (`Cache-Control: no-store`):

```json
{
  "task_id": "task-...",
  "deployment_id": "dep-...",
  "project_id": "project-...",
  "kind": "deploy",
  "image_tag": "v1.2.3",
  "attempt": 1,
  "lease_token": "<64 hex chars>",
  "lease_expires_at": "2026-12-31T10:02:00Z"
}
```

- `kind` adalah `deploy` atau `rollback`.
- Payload tidak pernah memuat environment variable (`env_vars` tetap di luar
  kontrak ini).
- `lease_expires_at` diserialisasi sebagai RFC3339 UTC. Di database timestamp
  task disimpan dalam format UTC `YYYY-MM-DD HH:MM:SS` dan dibandingkan dengan
  `julianday(...)`.

Status error HTTP:

| Kondisi | HTTP |
|---|---|
| Token agent tidak ada / tidak valid | `401 Unauthorized` |
| Task tidak ditemukan | `404 Not Found` (renew) |
| Lease token salah, task bukan milik node, task sudah tidak `leased`/token sudah diganti, atau lease kedaluwarsa | `409 Conflict` |
| Task/service belum dikonfigurasi | `503 Service Unavailable` |
| Database busy/locked | `503 Service Unavailable` |

---

## 4. Lease, Renewal & Fencing

Konfigurasi default:

- durasi lease: **2 menit** (`task.DefaultLeaseDuration`);
- `max_attempts`: **3** (`task.DefaultMaxAttempts`);
- maksimal satu task `leased` per node (partial unique index).

Saat claim berhasil, dalam transaksi yang sama repository:

- memilih task `pending` tertua milik node berdasarkan
  `ORDER BY created_at ASC, rowid ASC` (strict FIFO). `rowid` SQLite
  digunakan sebagai tie-breaker stabil untuk `created_at` yang identik,
  bukan UUID/ID acak, dan tetap bertahan setelah database reopen;
- menolak claim jika node masih memiliki lease aktif yang belum kedaluwarsa;
- menaikkan `attempt` sebesar 1;
- membuat `lease_token` acak dari 32 byte `crypto/rand` (64 karakter hex);
- mengisi `leased_at`, `lease_expires_at`, dan `updated_at`;
- mengubah status menjadi `leased` dengan update bersyarat
  (`WHERE status = 'pending' AND attempt = <expected>`) dan memeriksa
  `RowsAffected() == 1`.

`attempt` **bukan** fencing token dan tidak pernah dipakai sebagai kredensial.

### Renewal

Endpoint:

```http
POST /api/v1/agent/tasks/{task_id}/renew
X-Agent-Token: <agent token>
Content-Type: application/json

{"lease_token":"<lease token>"}
```

- Body dibatasi 4 KiB, decoding ketat (`DisallowUnknownFields`), dan
  `lease_token` wajib tidak kosong.
- Renewal hanya berhasil jika task ditemukan, `node_id` sama dengan node
  terautentikasi, status `leased`, token cocok (perbandingan constant-time),
  dan `lease_expires_at` belum lewat.
- Update memperpanjang `lease_expires_at = now + 2 menit` secara atomik dengan
  predicate ID, node, status, token, dan expiry. Token lama/tidak valid tidak
  mengubah expiry.
- Response `200 OK` (`Cache-Control: no-store`):

```json
{
  "task_id": "task-...",
  "lease_expires_at": "2026-12-31T10:04:30Z"
}
```

### Fencing

Validasi lease (`ValidateLease`, `RenewLease`, `Complete`, `Fail`) selalu
memeriksa seluruh kondisi berikut:

1. task ID ada;
2. node ID sama dengan node terautentikasi/pemilik task;
3. status task `leased`;
4. `lease_token` cocok dengan token tersimpan (constant-time);
5. `lease_expires_at` belum kedaluwarsa.

Token lama setelah reclaim, token milik node lain, token salah, token setelah
task selesai/failed, dan token setelah lease kedaluwarsa semuanya ditolak
(`ErrInvalidLease`/`ErrLeaseExpired`). Claim ulang selalu menghasilkan token
baru; token lama tidak pernah valid kembali.

---

## 5. Retry & Max-Attempt Exhaustion

- Setiap claim menaikkan `attempt` (claim pertama = attempt 1).
- Jika lease kedaluwarsa dan `attempt < max_attempts`, task dikembalikan ke
  `pending` dengan `attempt` tetap, lease token/timestamp dihapus, dan task
  dapat di-claim ulang dengan token baru.
- Jika lease kedaluwarsa dan `attempt >= max_attempts`, task ditandai `failed`
  dan lease dibersihkan.
- Pada kondisi exhausted tersebut, dalam transaksi yang sama deployment yang
  masih berada pada state in-progress (`queued`, `pulling`, `starting`,
  `healthcheck`) diubah ke `failed`, `state_version` dinaikkan, `error_message`
  diisi alasan max attempts, dan `finished_at` diisi. Ini menjaga agar
  deployment tidak tertahan selamanya pada state non-terminal dan konsisten
  dengan state machine Phase 3.3.
- Task `pending` yang sudah memiliki `attempt >= max_attempts` ditolak saat
  claim dengan `ErrTaskMaxAttemptsExceeded`.

---

## 6. Recovery Strategy

Recovery lease kedaluwarsa diimplementasikan di repository
(`RecoverExpiredLeases` / `recoverExpiredLeasesTx`) memakai transaksi SQLite
dan update bersyarat berbasis `julianday(lease_expires_at) <= julianday(now)`.
Tidak ada sumber kebenaran in-memory.

Strategi yang dipakai adalah **startup recovery + lazy recovery**:

- **Startup:** `cmd/dockshift-server/main.go` memanggil
  `AgentTaskService.RecoverExpiredLeases` sebelum server melayani request dan
  mencatat jumlah task yang di-requeue/fail.
- **Lazy:** setiap `POST /api/v1/agent/tasks/poll` memanggil `ClaimNext`, yang
  terlebih dahulu me-recover lease kedaluwarsa secara global di dalam transaksi
  claim yang sama sebelum memilih task pending.
- Tidak ada background sweeper/worker terpisah pada fase ini. Tanpa background
  sweeper, recovery lease kedaluwarsa **hanya** terjadi saat startup server
  atau saat poll berikutnya; di antara dua kejadian itu lease kedaluwarsa tetap
  tersimpan sebagai `leased` sampai recovery berjalan.

Konsekuensi:

- Task `pending` bertahan setelah restart/reopen database.
- Lease yang belum kedaluwarsa tidak diambil alih node lain, termasuk setelah
  server restart.
- Lease yang sudah kedaluwarsa saat server mati akan di-recover saat startup
  atau saat poll berikutnya.
- Lease kedaluwarsa tidak dapat diperpanjang sebelum recovery: renewal
  memeriksa expiry dan menolak dengan `ErrLeaseExpired` tanpa mengubah
  `lease_expires_at`.
- Reopen database lalu poll memakai token lama tetap ditolak setelah reclaim.

---

## 7. Task Status vs Deployment State

Fase ini tidak menambahkan endpoint pelaporan state deployment dari agent.
Hubungan keduanya setelah hardening:

- Deploy/rollback membuat deployment `queued` **dan** task `pending` dalam satu
  transaksi.
- `Complete` eksplisit hanya berhasil bila deployment sudah `active`. Jika
  deployment masih `queued`, `pulling`, `starting`, `healthcheck`, `failed`,
  atau `rolled_back`, operasi ditolak dengan `ErrTaskDeploymentState` /
  `*TaskDeploymentStateError` dan task tetap `leased` tanpa mutasi apa pun.
  Ini mencegah task selesai sementara deployment masih queued/in-progress.
- `Fail` eksplisit adalah operasi terminal. Dalam satu transaksi, task
  divalidasi lease-nya, deployment dibaca, transisi `in-progress -> failed`
  divalidasi lewat state machine Phase 3.3 (`Snapshot.Apply`), lalu task
  diubah menjadi `failed` dan deployment diubah menjadi `failed`
  (`state_version + 1`, `error_message`, `finished_at`) secara atomik. Jika
  deployment sudah `failed`, retry `Fail` bersifat idempoten pada deployment;
  jika deployment `active` atau `rolled_back`, seluruh operasi ditolak dan
  task tetap `leased`.
- Jika update task gagal, perubahan deployment di transaksi yang sama
  di-rollback.
- Exhausted lease recovery mengubah task menjadi `failed` dan deployment
  in-progress menjadi `failed` secara atomik. Deployment yang sudah `active`,
  `failed`, atau `rolled_back` tidak ditimpa karena state machine tidak
  mengizinkan transisi tersebut.
- `Complete` dan `Fail` belum diekspos lewat HTTP pada Phase 3.5; keduanya
  adalah API internal service/repository yang disiapkan untuk integrasi
  pelaporan agent Phase 3.6.

---

## 8. Known Limitations

- Endpoint HTTP hanya `poll` dan `renew`; belum ada endpoint `complete`,
  `fail`, deployment state report, atau riwayat status deployment.
- `Complete` dan `Fail` sengaja dibatasi sebagai API internal Phase 3.5
  (tidak terdaftar di router/HTTP) dan disiapkan untuk Phase 3.6.
- Tidak ada background sweeper; recovery hanya berjalan saat startup atau
  polling, sehingga lease kedaluwarsa dapat tetap berstatus `leased` sampai
  salah satu kejadian tersebut berlangsung.
- Payload poll tidak memuat environment variable atau konfigurasi runtime
  lain.
- Tidak ada eksekusi Docker/image pull/container/healthcheck/reverse proxy di
  fase ini.
- SQLite tetap single-writer; konkurensi tinggi dapat menghasilkan
  `419/517` busy dan dipetakan ke `DatabaseBusyError`/HTTP 503.
- Task dan lease disimpan sebagai timestamp teks UTC tanpa presisi sub-detik.

---

## 9. Implementasi & Test

File utama:

- `migrations/0006_agent_tasks.up.sql`, `.down.sql`
- `internal/task/status.go`
- `internal/repository/agent_task.go`
- `internal/service/agent_task.go`
- `internal/service/deployment_idempotency.go`
- `internal/handler/agent_task.go`
- `internal/router/router.go`
- `cmd/dockshift-server/main.go`

Cakupan test integrasi (`internal/integration/agent_task_*_test.go`):

- migration fresh dan existing (up/down/reapply, kolom, FK, CHECK, index,
  partial unique, data lama utuh);
- pembuatan task otomatis pada deploy/rollback, replay tanpa task ganda,
  rollback penuh saat insert task gagal atau node project invalid, jumlah row
  eksak;
- typed error repository dan service;
- poll FIFO termasuk `created_at` identik dengan ID yang berlawanan urutan
  leksikografis (tie-breaker `rowid`) dan FIFO tetap benar setelah database
  reopen, isolasi node, `204`, auth no-token/invalid-token, body spoofing
  diabaikan, payload kontrak tanpa env var, header `no-store`;
- `Complete` ditolak untuk seluruh deployment non-`active` (queued, pulling,
  starting, healthcheck, failed, rolled_back) tanpa mutasi task/deployment dan
  berhasil hanya saat deployment `active`;
- `Fail` mentransisikan deployment in-progress ke `failed` secara atomik,
  idempoten pada deployment `failed`, menolak deployment `active`/`rolled_back`,
  dan me-rollback perubahan deployment bila update task gagal;
- renewal sukses, token salah, token node lain, lease kedaluwarsa, token lama
  setelah reclaim, token baru setelah reclaim;
- recovery lazy dan startup, exhaustion 3 attempt mengubah task dan deployment
  menjadi `failed`, reopen persistence;
- polling bersamaan pada node yang sama dan lintas node dengan maksimal satu
  task leased per node.
