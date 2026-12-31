# 15. Deployment & Rollback Idempotency — DockShift

> **Status:** Diimplementasikan pada Phase 3.4 (`dockshift-server`)  
> **Project:** DockShift  
> **Scope:** Persistent deployment/rollback request idempotency, replay/conflict, dan rollback Option B  
> **Tanggal:** 2026-12-31

Dokumen ini menjelaskan kontrak internal Phase 3.4. Endpoint HTTP **belum**
diimplementasikan pada fase ini; kontrak HTTP di bagian akhir adalah rancangan
untuk fase berikutnya.

---

## 1. Idempotency Scope

Setiap request deploy atau rollback diidentifikasi oleh scope:

```text
(project_id, actor_id, operation_kind, idempotency_key_hash)
```

- `operation_kind` hanya `deploy` atau `rollback`.
- `actor_id` berasal dari aktor terautentikasi pada layer HTTP nanti.
- Scope yang sama dengan key yang sama menyimpan maksimal satu
  `deployment_requests` row dan satu `deployments` row.
- Key yang sama pada actor, project, atau operation kind berbeda adalah request
  yang terpisah dan tidak saling memengaruhi.
- Tidak ada cache in-memory; database SQLite adalah sumber kebenaran
  persisten, termasuk setelah server/database dibuka ulang.

Implementasi:

- Tabel: `deployment_requests` (`migrations/0005_deployment_requests.up.sql`).
- Repository: `repository.DeploymentRequestRepository` dengan operasi `Create`,
  `FindByScopeAndKey`, dan `FindByDeploymentID`.
- Service: `service.DeploymentService.Deploy` dan
  `service.DeploymentService.Rollback` pada
  `internal/service/deployment_idempotency.go`.

---

## 2. Idempotency Key Validation & Hashing

Aturan validasi key (`deployment.ValidateIdempotencyKey`):

- Key tidak boleh kosong.
- Panjang maksimal **128 byte** UTF-8 (`len(key)`), bukan jumlah karakter.
- Key yang seluruhnya whitespace ditolak.
- Key yang valid tidak di-trim atau dinormalisasi; byte asli yang di-hash.

Hash key (`deployment.HashIdempotencyKey`):

```text
idempotency_key_hash = lowercase_hex(SHA-256(raw key bytes))
```

- Hanya hash 64 karakter lowercase hex yang disimpan di
  `deployment_requests.idempotency_key_hash`; raw `Idempotency-Key` tidak pernah
  disimpan, di-log, atau dimasukkan ke pesan error.
- Kolom hash dilindungi `CHECK (length(...) = 64)` pada migration.
- Error validasi bertipe `*deployment.InvalidIdempotencyKeyError` dan memenuhi
  `errors.Is(err, deployment.ErrInvalidIdempotencyKey)`.

---

## 3. Canonical Request Fingerprint

Setiap request juga disimpan sebagai fingerprint SHA-256 deterministik
(`request_hash`) untuk membedakan reuse key dengan payload berbeda.

### Deploy

Input fingerprint:

- versi format kanonik (`dockshift.deployment.request.v1`);
- `operation_kind = deploy`;
- `project_id`;
- `image_tag` yang sudah divalidasi/di-trim oleh service.

### Rollback

Input fingerprint:

- versi format kanonik (`dockshift.deployment.request.v1`);
- `operation_kind = rollback`;
- `project_id`;
- `target_deployment_id`.

Fingerprint **tidak** memasukkan timestamp, ID deployment yang di-generate, nama
actor, atau nilai `idempotency_key`. ID deployment dan timestamp baru dibuat
setelah lookup idempotency dan tidak memengaruhi hash.

Encoding kanonik menggunakan field length-prefixed:

```text
<byte_length>:<nilai>|<byte_length>:<nilai>|...
```

Encoding ini mencegah ambiguitas batas field (misalnya `ab` + `c` berbeda dari
`a` + `bc`). Hasil akhirnya adalah lowercase hex SHA-256 melalui
`deployment.HashDeployRequest` dan `deployment.HashRollbackRequest`. Field wajib
yang kosong menghasilkan `*deployment.InvalidRequestFingerprintError` /
`deployment.ErrInvalidRequestFingerprint`.

---

## 4. Replay & Conflict Behavior

Lookup idempotency selalu dijalankan **sebelum** validasi state mutable (project
in-progress, pointer active, atau state deployment target):

1. **Key belum pernah dipakai** → validasi state mutable, lalu buat deployment
   dan request dalam satu transaksi. Hasil `Replay = false`.
2. **Key sama + `request_hash` sama** → kembalikan deployment yang sudah ada
   dengan `Replay = true`, walaupun state deployment, pointer active project,
   atau kondisi in-progress sudah berubah sejak request pertama. Tidak ada
   deployment/request baru yang dibuat.
3. **Key sama + `request_hash` berbeda** → tolak dengan
   `*repository.IdempotencyConflictError` (`errors.Is(err,
   repository.ErrIdempotencyConflict)`). Key tidak pernah dipakai untuk menimpa
   request lama.
4. **Key baru saat project punya deployment in-progress** → tolak dengan
   `*repository.DeploymentInProgressError` /
   `repository.ErrDeploymentInProgress` (`ErrConcurrentDeployment` adalah alias
   untuk sentinel yang sama).

Error domain/service yang dikembalikan bersifat typed, antara lain:

- `deployment.ErrInvalidIdempotencyKey` / `ErrInvalidRequestFingerprint`;
- `repository.ErrIdempotencyConflict`;
- `repository.ErrDeploymentInProgress` / `ErrConcurrentDeployment`;
- `repository.ErrProjectNotFound`, `ErrDeploymentNotFound`,
  `ErrCrossProjectDeployment`;
- `service.ErrRollbackTargetNotEligible`, `ErrRollbackTargetIsCurrent`,
  `ErrNoActiveDeployment`;
- `repository.ErrDatabaseBusy` (`*repository.DatabaseBusyError`).

Kegagalan persistence tak terduga dibungkus `*service.DeploymentOperationError`
dengan pesan aman (`ErrDeploymentOperationFailed`); detail SQLite mentah tidak
dibocorkan ke pesan error yang dikembalikan.

---

## 5. Rollback Option B (Append-Only)

Rollback tidak memutasi deployment lama. Rollback membuat **deployment baru**:

- `id`: ID deployment baru;
- `project_id`: project yang diminta;
- `kind = rollback`;
- `state = queued`;
- `image_tag`: image tag dari deployment target;
- `replaces_deployment_id`: deployment yang menjadi current active saat request;
- `rollback_target_deployment_id`: deployment target rollback.

Service rollback tidak mengubah deployment target, deployment current active,
`projects.active_deployment_id`, maupun lifecycle state lain.

Validasi rollback (setelah lookup idempotency):

1. Project harus ada.
2. Target harus ada dan dimiliki project yang sama
   (`ErrDeploymentNotFound` / `ErrCrossProjectDeployment`).
3. Target harus pernah mencapai state `active`. Pada lifecycle saat ini state
   yang eligible adalah `active` dan historical `rolled_back`.
4. Project harus memiliki current active deployment yang valid (pointer
   `projects.active_deployment_id` menunjuk deployment berstatus `active`);
   jika tidak → `ErrNoActiveDeployment`.
5. Target tidak boleh sama dengan current active deployment
   (`ErrRollbackTargetIsCurrent`).
6. Tidak boleh ada deployment in-progress lain di project yang sama
   (`ErrDeploymentInProgress`).

Jika seluruh validasi lulus, deployment rollback `queued` dan
`deployment_requests` row dibuat atomik dalam transaksi yang sama.

---

## 6. Transaction Boundary & Atomicity

`DeploymentRepository.WithTransaction` memakai pola `DBTX`/`withTransaction`
yang sudah ada: transaksi pemanggil (`*sql.Tx`) di-reuse tanpa nested
transaction; selain itu `*sql.DB` membuka satu transaksi.

Dalam satu transaksi service menjalankan:

1. lookup `deployment_requests` berdasarkan scope + hash key;
2. jika ditemukan: verifikasi `request_hash`, baca deployment, selesai (replay
   atau conflict);
3. jika belum ada: validasi state mutable, generate ID, insert deployment, lalu
   insert request;
4. commit.

Jika insert deployment atau insert request gagal, seluruh transaksi di-rollback
sehingga tidak ada partial row (deployment tanpa request atau sebaliknya).
`TestIdempotentDeployFailureRollsBackTransaction` dan
`TestIdempotentRollbackFailureRollsBackTransaction` memverifikasi hal ini dengan
trigger SQLite yang menggagalkan insert request setelah insert deployment.

---

## 7. Concurrency Handling

- Sumber kebenaran konkurensi adalah constraint database:
  - `UNIQUE (project_id, actor_id, operation_kind, idempotency_key_hash)` pada
    `deployment_requests`;
  - partial unique index `idx_deployments_one_in_progress_per_project` pada
    `deployments`.
- Tidak ada `INSERT OR IGNORE`, tidak ada mutex in-memory sebagai mekanisme
  correctness, dan tidak ada retry tanpa batas.
- Error UNIQUE saat fase insert diklasifikasikan menjadi typed error
  (`IdempotencyConflictError` atau `DeploymentInProgressError`).
- Service melakukan retry terbatas (maksimal 3 attempt) hanya untuk race fase
  insert, lalu melakukan re-lookup aman: bila request pemenang race sudah
  terlihat, hasilnya replay (hash sama) atau idempotency conflict (hash beda);
  bila tidak, error typed in-progress/conflict dikembalikan.
- Error SQLite `BUSY`/`LOCKED` tidak dianggap replay atau conflict: error
  tersebut dipetakan ke `*repository.DatabaseBusyError` /
  `repository.ErrDatabaseBusy` dan diteruskan tanpa menyembunyikan kondisinya.
- Asumsi deployment: satu instance `dockshift-server` dengan SQLite single
  writer (`MaxOpenConns(1)`, WAL untuk file database, `busy_timeout=5000`).

Test konkurensi mencakup deploy identik, deploy dengan key sama payload beda,
deploy key berbeda, rollback identik, dan rollback key berbeda; masing-masing
memverifikasi jumlah baris deployment/request tepat dan ID yang dikembalikan
konsisten.

---

## 8. Migration `0005_deployment_requests`

File:

- `migrations/0005_deployment_requests.up.sql`
- `migrations/0005_deployment_requests.down.sql`

Kolom:

| Kolom | Keterangan |
|---|---|
| `id` | Primary key request |
| `project_id` | FK ke `projects(id)` `ON DELETE RESTRICT` |
| `deployment_id` | FK ke `deployments(id)` `ON DELETE RESTRICT` |
| `actor_id` | Aktor request |
| `operation_kind` | `CHECK IN ('deploy','rollback')` |
| `idempotency_key_hash` | SHA-256 hex 64 karakter |
| `request_hash` | SHA-256 hex 64 karakter |
| `created_at` | Timestamp default `CURRENT_TIMESTAMP` |

Constraint dan indeks:

- `UNIQUE (project_id, actor_id, operation_kind, idempotency_key_hash)`;
- index `idx_deployment_requests_deployment_id` pada `deployment_id`;
- foreign key ke project dan deployment.

Down migration menghapus indeks dan tabel `deployment_requests`; data
deployment/project/lifecycle tidak diubah. Riwayat request hilang saat down
sehingga backup diperlukan bila replay history perlu dipertahankan. Migrasi
diuji pada database fresh maupun database yang sudah berada di versi 0004
(up, down, dan reapply).

---

## 9. Future HTTP Contract (Belum Diimplementasikan)

Kontrak yang direncanakan untuk fase endpoint HTTP:

### Header

- `Idempotency-Key` **wajib** untuk endpoint deploy dan rollback.
- Key divalidasi dengan aturan yang sama: non-empty, maksimal 128 byte,
  whitespace-only ditolak; raw key hanya hidup di layer request dan tidak
  disimpan/di-log.
- Key valid diteruskan apa adanya (tanpa trim) ke layer idempotency.

### `POST /api/v1/projects/{id}/deployments`

Request body:

```json
{"image_tag": "v1.0.0"}
```

Perilaku:

- Request baru yang valid: `202 Accepted` dengan deployment `queued` dan ID
  deployment.
- Retry key sama + payload sama: `202 Accepted` dengan ID deployment yang sama
  dan header `Idempotency-Replayed: true`; tidak membuat row baru.
- Key sama + payload beda: `409 Conflict` (idempotency conflict).
- Project punya deployment in-progress dengan key baru: `409 Conflict`.
- Validasi input/key gagal: `400 Bad Request`.
- Project tidak ditemukan: `404 Not Found`.

### `POST /api/v1/deployments/{id}/rollback`

`{id}` adalah deployment yang sedang menjadi source/current active; body:

```json
{"target_deployment_id": "dep_..."}
```

Perilaku:

- Request baru yang valid: `202 Accepted` membuat deployment rollback baru
  (`kind=rollback`, `state=queued`) sesuai Option B.
- Retry key sama + target sama: `202 Accepted` dengan ID deployment rollback
  yang sama dan `Idempotency-Replayed: true`, walaupun pointer active/state
  sudah berubah.
- Key sama + target beda: `409 Conflict`.
- Target tidak ada / project tidak cocok / target belum pernah active / tidak
  ada active deployment / target sama dengan current active / ada deployment
  in-progress: `404` atau `409` sesuai klasifikasi typed error masing-masing.
- Validasi input/key gagal: `400 Bad Request`.

Pada endpoint rollback, idempotency lookup tetap dilakukan sebelum validasi
state mutable, sehingga replay request lama tidak berubah menjadi error hanya
karena state project/deployment sudah bergerak.

---

## 10. Out of Scope Phase 3.4

- Handler dan route HTTP (`Idempotency-Key` header parsing belum ada).
- Agent task queue/polling, lease/fencing, state reporting.
- Deployment logs, Docker execution, container health checks.
- Rollback cutover dan perubahan `projects.active_deployment_id`.
- Endpoint status/history API.
- Redis atau infrastruktur tambahan.
