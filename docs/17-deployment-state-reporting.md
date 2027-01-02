# 17. Deployment State Reporting & Events — DockShift

> **Status:** Diimplementasikan pada Phase 3.6 (`dockshift-server`); diperluas pada Phase 4.3 (`dockshift-server` + `dockshift-agent`)
> **Project:** DockShift  
> **Scope:** Event deployment persisten, service reporting state, endpoint state agent; Phase 4.3 menambah pelaporan identitas container pada state `starting`
> **Tanggal:** 2026-12-31 (diperbarui 2027-01-02)

Dokumen ini menjelaskan kontrak internal dan HTTP Phase 3.6. Fase ini **tidak**
menjalankan Docker, menarik image, membuat container, healthcheck, reverse
proxy, menampilkan deployment log, menyediakan read API riwayat/status,
menambah background sweeper, atau membangun orkestrasi rollback baru. Semua
batasan tersebut berada di luar scope.

Phase 4.3 memperluas kontrak pelaporan state secara **aditif**: agent dapat
menyertakan `container_id` dan `container_name` pada laporan state `starting`
untuk mempersistensikan identitas container hasil eksekusi. Agent Phase 4.3
hanya melaporkan `pulling`, `starting`, dan `failed`; healthcheck, `active`,
dan cutover tetap menjadi batas Phase 4.4–4.6 dan dijelaskan di
`docs/22-container-configuration.md`.

---

## 1. Persistent Deployment Events

Migrasi `migrations/0007_deployment_events.up.sql` menambahkan tabel
`deployment_events`:

| Kolom | Definisi |
|---|---|
| `id` | `INTEGER PRIMARY KEY AUTOINCREMENT` |
| `deployment_id` | `TEXT NOT NULL`, FK ke `deployments(id)` `ON DELETE RESTRICT` |
| `task_id` | `TEXT NOT NULL`, FK ke `agent_tasks(id)` `ON DELETE RESTRICT` |
| `node_id` | `TEXT NOT NULL`, FK ke `nodes(id)` `ON DELETE RESTRICT` |
| `from_state` | `TEXT NOT NULL` dengan `CHECK` tujuh state deployment |
| `to_state` | `TEXT NOT NULL` dengan `CHECK` tujuh state deployment |
| `state_version` | `INTEGER NOT NULL CHECK (state_version >= 1)` |
| `lease_token_hash` | `TEXT NOT NULL CHECK (length = 64)` |
| `error_message` | `TEXT` (nullable, hanya untuk transisi `failed`) |
| `created_at` | `TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP` |

Constraint tambahan:

- `CHECK (from_state <> to_state)`: event hanya mencatat perubahan state nyata;
- unique index `idx_deployment_events_deployment_version` pada
  `(deployment_id, state_version)` mencegah dua event untuk versi yang sama;
- index `idx_deployment_events_deployment_id` pada `(deployment_id, id)` dan
  `idx_deployment_events_task_id` pada `(task_id, id)`.

`lease_token_hash` adalah digest SHA-256 hex dari lease token yang dipakai saat
report. Lease token mentah tidak pernah disimpan di event, tidak ditulis ke log,
dan tidak dikembalikan di response/detail error.

Migrasi `0007_deployment_events.down.sql` menghapus ketiga index lalu tabel
`deployment_events`. Down migration bersifat destruktif terhadap riwayat event
dan replay receipt, tetapi tidak mengubah tabel deployment, task, project,
maupun node. Foreign key `ON DELETE RESTRICT` mencegah penghapusan data
deployment/task/node yang masih memiliki event.

Repository `DeploymentEventRepository` (`internal/repository/deployment_event.go`)
menyediakan:

- `WithTx(tx)` untuk terikat ke transaksi pemanggil;
- `WithTransaction(ctx, fn)` yang reused bila sudah terikat transaksi;
- `Create(ctx, event)` dengan validasi state, versi positif, dan panjang hash;
- `FindByDeploymentAndVersion(ctx, deploymentID, version)`;
- `ListByDeploymentID(ctx, deploymentID)` berurutan `id ASC`.

Error bertipe: `ErrDeploymentEventNotFound` /
`*DeploymentEventNotFoundError` (juga cocok dengan `sql.ErrNoRows`),
`ErrDeploymentEventConflict` / `*DeploymentEventConflictError`,
`ErrInvalidDeploymentEvent` / `*InvalidDeploymentEventError`, serta
`ErrDatabaseBusy` / `*DatabaseBusyError`.

---

## 2. Endpoint State Agent

```http
POST /api/v1/agent/deployments/{deployment_id}/state
X-Agent-Token: <agent token>
Content-Type: application/json
```

Request body (strict JSON, `DisallowUnknownFields`, maksimal 8 KiB, tanpa
trailing JSON):

```json
{
  "task_id": "task-...",
  "lease_token": "<64 hex chars>",
  "state": "starting",
  "expected_version": 2,
  "error_message": "",
  "container_id": "container-id",
  "container_name": "dockshift-project-...-dep-...-<hash12>"
}
```

- `task_id`, `lease_token`, `state`, dan `expected_version` wajib ada;
  `expected_version` harus integer non-negatif dan tidak boleh string/negatif.
- `error_message` opsional dan hanya boleh untuk `state: "failed"`. Nilai
  di-trim, maksimal 1024 byte, UTF-8 valid, tanpa karakter kontrol. Nilai kosong
  untuk `failed` diganti default `"agent reported deployment failure"`.
  `error_message` pada state selain `failed` ditolak.
- `container_id` dan `container_name` opsional dan **hanya** boleh dikirim
  untuk `state: "starting"`. Keduanya harus dikirim berpasangan; ID harus
  berupa identifier aman (alfanumerik awal, karakter `_ . -`, maksimal 256),
  dan nama harus sama persis dengan nama container deterministik untuk
  `project_id`/`deployment_id` deployment tersebut. Pelanggaran aturan ini
  ditolak `400 Bad Request`. Identitas yang berbeda dari identitas yang sudah
  tersimpan ditolak `409 Conflict`; pengulangan identitas yang sama
  idempoten. Identitas tidak boleh dikirim pada `pulling`, `healthcheck`,
  `active`, atau `failed`.
- Node identity diambil **hanya** dari context middleware `RequireAgentToken`
  (`authmiddleware.NodeID(ctx)`), bukan dari body, query, atau path. Field
  `node_id` di body ditolak sebagai unknown field.

State yang boleh dikirim agent: `pulling`, `starting`, `healthcheck`, `active`,
dan `failed`. Agent tidak boleh mengirim `queued` atau `rolled_back`;
`rolled_back` khusus server dan ditolak dengan error server-controlled
transition.

Response sukses `200 OK` (`Content-Type: application/json`,
`Cache-Control: no-store`):

```json
{
  "deployment_id": "dep-...",
  "task_id": "task-...",
  "state": "starting",
  "state_version": 2,
  "container_id": "container-id",
  "container_name": "dockshift-project-...-dep-...-<hash12>"
}
```

`container_id` dan `container_name` memakai `omitempty`: response tanpa
identitas container tetap berisi tepat empat field
(`deployment_id`, `task_id`, `state`, `state_version`), sedangkan response
dengan identitas menambahkan dua field tersebut. Response tidak pernah memuat
lease token, agent token, maupun `error_message`.

### Validasi lease dan kepemilikan

Sebelum perubahan state, service memvalidasi di dalam transaksi:

1. task ada dan `task.deployment_id == deployment_id`;
2. `task.node_id == node_id` dari auth context;
3. deployment ada dan project milik node yang sama;
4. untuk report non-replay: task berstatus `leased`, lease token cocok
   (constant-time), dan lease belum kedaluwarsa.

Task yang sudah tidak `leased`, token lama setelah reclaim, node/task yang
salah, dan lease kedaluwarsa ditolak tanpa mengubah deployment, task, project,
maupun event.

### Error HTTP

| Kondisi | HTTP |
|---|---|
| Token agent tidak ada/tidak valid, atau context node kosong | `401 Unauthorized` |
| JSON tidak valid/unknown field/trailing body/body > 8 KiB/field wajib hilang/error_message tidak valid | `400 Bad Request` |
| `container_id`/`container_name` tidak berpasangan, tidak valid, dikirim di luar state `starting`, atau nama tidak sesuai identitas deployment | `400 Bad Request` |
| Task, deployment, atau project tidak ditemukan | `404 Not Found` |
| Lease salah, task bukan milik node/deployment, task tidak `leased`, atau lease kedaluwarsa | `409 Conflict` |
| Transisi tidak valid, state terminal, atau state khusus server | `409 Conflict` |
| Identitas container berbeda dari identitas yang sudah tersimpan | `409 Conflict` |
| `expected_version` stale/future, receipt event konflik, cutover deployment normal/rollback tidak valid | `409 Conflict` |
| Service/repository belum dikonfigurasi atau database busy | `503 Service Unavailable` |
| Error internal lainnya | `500 Internal Server Error` |

Seluruh error memakai `http.Error` polos tanpa detail internal; token tidak
pernah disertakan dalam pesan error.

---

## 3. Service Reporting & Transaction Boundary

`DeploymentStateService.ReportState`
(`internal/service/deployment_state.go`) menjalankan seluruh alur dalam **satu
transaksi SQLite** melalui `DeploymentEventRepository.WithTransaction`:

1. Validasi input, normalisasi `error_message`, dan validasi bentuk pasangan
   identitas container (sebelum menyentuh DB).
2. Buka transaksi dan baca task, deployment, serta project.
3. Validasi kepemilikan task/deployment/project, validasi identitas container
   terhadap `project_id`/`deployment_id` dan identitas tersimpan, lalu
   validasi state yang boleh dilaporkan agent.
4. Cek receipt event pada `expected_version + 1` untuk replay (lihat bagian 4).
5. Validasi lease task (status `leased`, token, expiry, node).
6. Terapkan transisi dengan state machine bersama
   `deployment.Snapshot.Apply` melalui
   `DeploymentRepository.ApplyStateTransition` (`internal/repository/deployment.go`),
   termasuk optimistic concurrency `expected_version` dan timestamp clock
   service. Tidak ada tabel aturan transisi duplikat di service. Identitas
   container dipersistensikan ke kolom `deployments.container_id` dan
   `deployments.container_name`.
7. Jika state berubah:
   - tulis event deployment dengan `from_state`, `to_state`, `state_version`,
     `task_id`, `node_id`, `lease_token_hash`, timestamp, dan `error_message`;
   - `pulling`/`starting`/`healthcheck`: perpanjang lease task;
   - `failed`: ubah task menjadi `failed` dan bersihkan lease;
   - `active`: lakukan cutover lalu ubah task menjadi `completed` dan bersihkan
     lease.
8. Jika state sama (same-state report): tidak ada event/versi baru; lease
   diperpanjang untuk state in-progress, atau task diselesaikan/digagalkan untuk
   `active`/`failed`, semuanya tetap dalam transaksi. Same-state `starting`
   dengan identitas container mempersistensikan identitas tersebut tanpa
   menaikkan `state_version` dan tetap memperpanjang lease; identitas yang sama
   pada retry bersifat idempoten.

Jika salah satu langkah gagal, seluruh perubahan state deployment, event,
pointer aktif, transisi source rollback, dan task di-rollback.

### Efek `active` dan cutover

- `active` hanya dapat dicapai dari `healthcheck` (atau same-state `active`
  bila sudah `active`). `active` sebelum `healthcheck` ditolak state machine.
- **Normal deploy** (`kind=deploy`):
  - cutover membaca `projects.active_deployment_id` di dalam transaksi SQLite
    yang sama dengan report `healthcheck -> active`;
  - jika belum ada deployment aktif, ini diperlakukan sebagai first
    deployment: deployment baru menjadi `active`, pointer project diisi, task
    menjadi `completed`, dan tidak ada source lama yang diubah;
  - jika ada deployment aktif berbeda, source harus milik project yang sama
    dan berstatus `active`. Source ditransisikan server
    `active -> rolled_back` melalui state machine bersama dengan
    `state_version + 1`; `finished_at` historis source dipertahankan; event
    source ditulis dengan `from_state`, `to_state`, `state_version` milik
    source, `task_id`, `node_id`, `lease_token_hash`, dan timestamp laporan
    `active`;
  - deployment baru sudah menjadi `active` sebelum source lama menjadi
    `rolled_back`; pointer project pindah ke deployment baru; task menjadi
    `completed`; event deployment baru dan event source memakai
    `state_version` masing-masing;
  - bila deployment normal memiliki `replaces_deployment_id`, nilai tersebut
    harus cocok dengan `projects.active_deployment_id` saat cutover. Source
    stale/tidak cocok dan source yang tidak aktif ditolak (cutover invalid)
    dan seluruh transaksi rollback.
- **Rollback** (`kind=rollback`, Opsi B): deployment rollback baru menjadi
  `active`; source yang ditunjuk `replaces_deployment_id` harus `active` dan
  merupakan `active_deployment_id` project saat ini, lalu ditransisikan server
  `active -> rolled_back` dengan `state_version + 1`; event untuk source juga
  ditulis dengan task/node/hash/timestamp yang sama; pointer project dipindahkan
  ke deployment rollback; task rollback menjadi `completed`. Deployment target
  (`rollback_target_deployment_id`) tidak diubah.
- **Replace gagal**: hanya deployment pengganti yang menjadi `failed`; task
  menjadi `failed`; source/target dan pointer aktif tidak berubah.
- Source normal maupun rollback tidak pernah tersimpan sebagai `rolled_back`
  sebelum deployment baru valid menjadi `active`; keduanya berada dalam
  transaksi yang sama. Jika cutover source invalid, update source gagal,
  insert event source gagal, update pointer gagal, atau completion task gagal,
  seluruh perubahan deployment/event/pointer/task di-rollback. Untuk rollback,
  source yang bukan active pointer saat ini ditolak dengan
  `ErrRollbackCutover` (`409`); untuk normal deploy source invalid ditolak
  dengan `ErrDeploymentCutover` (`409`).

---

## 4. Idempotensi, Retry, dan Terminal Replay

Setiap perubahan state menaikkan `state_version` tepat satu dan menulis event
dengan versi tersebut. Replay dideteksi dengan mencari event pada
`(deployment_id, expected_version + 1)`:

- Event harus milik `task_id` dan `node_id` yang sama;
- `to_state` event harus sama dengan state yang diminta (jika berbeda → konflik
  versi `409`);
- SHA-256 lease token harus cocok dengan `lease_token_hash` event
  (perbandingan constant-time; token salah → `409`);
- untuk `failed`, `error_message` ternormalisasi harus sama dengan yang
  tersimpan (berbeda → conflict `409`).

Replay mengembalikan `200 OK` dengan response yang sama seperti penerapan
pertama, termasuk identitas container yang sudah tersimpan (jika ada), tanpa
menaikkan `state_version`, tanpa menulis event, tanpa mengubah
deployment/task/project, dan tanpa memperpanjang lease task. Pemeriksaan replay
dilakukan sebelum validasi lease saat ini agar retry report terminal
(`active`/`failed`) tetap aman walaupun penerapan pertama sudah membersihkan
lease task; kepemilikan tetap dibuktikan lewat hash lease token di receipt
event. Validasi bentuk dan kecocokan identitas container tetap dilakukan
sebelum pemeriksaan replay.

Replay event nonterminal juga tidak memperpanjang lease. Agent yang masih
membutuhkan lease harus memanggil endpoint renew task
(`POST /api/v1/agent/tasks/{task_id}/renew`) secara eksplisit; perpanjangan
lease hanya terjadi pada report non-replay (transisi baru atau same-state
terhadap versi saat ini).

Aturan retry:

- Retry **identik** (termasuk `expected_version` asli dan `error_message` asli)
  mengembalikan response sukses yang sama dan tidak menduplikasi versi/event,
  termasuk jika response pertama hilang.
- Retry report nonterminal yang sudah diterapkan juga merupakan replay aman;
  tidak ada event baru dan lease tidak diperpanjang (gunakan endpoint `/renew`
  bila lease masih dibutuhkan).
- Report same-state terhadap versi saat ini (misalnya `pulling` saat sudah
  `pulling` dengan `expected_version` sekarang) bukan replay event: tidak
  menaikkan versi, tidak menambah event, tetapi tetap memvalidasi lease dan
  memperpanjang lease (atau menyelesaikan task untuk `active`/`failed`).
  Same-state `starting` dengan pasangan `container_id`/`container_name` yang
  sama mempersistensikan/mengonfirmasi identitas container dan memperpanjang
  lease; identitas berbeda ditolak `409 Conflict`.
- Retry dengan state berbeda pada `expected_version` yang sama, token berbeda,
  atau `error_message` berbeda untuk `failed` ditolak `409 Conflict`.
- Concurrency: SQLite single-writer membuat dua report identik berjalan
  berurutan; satu menerapkan (`Changed=true`) dan satu menjadi replay
  (`Replay=true`), dengan satu event. Dua report konflik pada versi yang sama
  menghasilkan tepat satu pemenang dan satu `409 Conflict`.

---

## 5. Batasan & Known Limitations

- Kontrak pelaporan state sendiri tidak menjalankan Docker, image pull,
  container, healthcheck nyata, reverse proxy, deployment log, read API
  status/riwayat, frontend, atau background sweeper.
- Agent Phase 4.3 hanya melaporkan `pulling`, `starting`, dan `failed`.
  Setelah container berhasil di-start, agent melaporkan same-state `starting`
  dengan identitas container dan tidak melaporkan `healthcheck`, `active`,
  atau sukses cutover; fase pasca-start menunggu Phase 4.4–4.6.
- Orkestrasi pembuatan rollback (Phase 3.7) di luar scope; Phase 3.6 hanya
  menangani cutover saat report `active` untuk deployment rollback yang sudah
  ada, dan Phase 4.3 tidak melakukan cutover/aktivasi rollback.
- Event append-only belum memiliki API pembacaan publik.
- Replay event nonterminal tidak memperpanjang lease; agent wajib memanggil
  endpoint `/renew` sendiri bila masih membutuhkan lease.
- Same-state report `failed`/`active` pada versi saat ini membutuhkan lease
  yang masih valid; setelah lease dibersihkan, retry aman yang didukung adalah
  replay report terminal asli dengan `expected_version` sebelum transisi.
- SQLite tetap single-writer; kondisi busy dipetakan ke HTTP `503`.

---

## 6. Test Coverage Utama

- `internal/integration/deployment_state_transition_test.go`: seluruh transisi
  agent valid (lifecycle normal pertama, failure dari setiap state
  in-progress), state tidak valid/server-only, stale/konflik versi, validasi
  kepemilikan/lease, dan aturan `error_message`.
- `internal/integration/deployment_state_cutover_test.go`: replay same-state,
  replay nonterminal tanpa perpanjangan lease, replay terminal,
  first-deployment cutover tanpa source lama, cutover normal yang mengubah
  source lama menjadi `rolled_back` beserta event dan `finished_at` yang
  dipertahankan, konsistensi/staleness `replaces_deployment_id`, kegagalan
  replacement, rollback Opsi B sukses/gagal, cutover source tidak valid,
  atomic rollback via trigger SQLite (update source, insert event source,
  update pointer, completion task, rollback source event), concurrent
  duplicate (satu cutover) dan conflicting report, terminal retry setelah
  normal cutover, serta terminal response-loss retry.
- `internal/integration/deployment_state_http_test.go`: auth, strict JSON,
  batas body, error mapping, response contract tanpa token, node spoofing,
  lifecycle HTTP termasuk cutover normal dan event source lama, serta replay
  terminal.
- `internal/integration/deployment_event_migration_test.go`: skema/constraint/
  index/FK migrasi 0007, down/up, upgrade database 0006, reopen SQLite,
  persistensi dan replay setelah reopen, serta kontrak repository event.
- `internal/integration/container_config_test.go`: persistensi identitas
  container pada same-state `starting`, replay yang mengembalikan identitas
  tersimpan, perpanjangan lease, konflik identitas, identitas pada transisi
  `starting`, serta deployment aktif lama tidak berubah.
- `internal/integration/deployment_state_identity_http_test.go`: kontrak HTTP
  identitas container (response 4 field tanpa identitas dan 6 field dengan
  identitas, `400` untuk identitas invalid/parsial/nama salah, `409` untuk
  konflik, replay `200` mengembalikan identitas, `no-store`, tanpa kebocoran
  kredensial, jumlah event/versi stabil).
