# 22. Container Configuration & Deployment Execution — DockShift

> **Status:** Diimplementasikan pada Phase 4.3 (`dockshift-server` + `dockshift-agent`)
> **Project:** DockShift
> **Scope:** Translasi dan validasi konfigurasi container project, pengiriman config pada poll task, eksekusi `pull -> create -> start` oleh agent, identitas container deterministik, persistensi/pelaporan identitas, idempotensi, keamanan secret, dan perlindungan container aktif lama
> **Tanggal:** 2027-01-02
> **Baseline:** branch `feat/docker-engine-adapter` @ `eccb412` (`feat: implement Docker engine adapter`)

Dokumen ini menjelaskan Phase 4.3: validasi dan translasi konfigurasi
container project menjadi konfigurasi Docker, lalu eksekusi deployment task
`pull -> create -> start` oleh `dockshift-agent` menggunakan adapter Phase 4.2.
Phase 4.3 **tidak** melakukan health check, routing Caddy, atomic cutover,
aktivasi `active`, rollback cutover, atau cleanup container. Semua batasan itu
berada di luar scope.

---

## 1. Ruang Lingkup & Batas Fase

Diimplementasikan pada Phase 4.3:

- model konfigurasi container transport-neutral yang dipakai bersama server
  dan agent (`internal/containerconfig`);
- field konfigurasi baru pada project: image repository, env var, port
  mapping, volume mapping, dan batas CPU/memory dasar;
- migrasi aditif `0009_container_configuration` untuk kolom konfigurasi project
  dan identitas container deployment;
- perakitan `config` saat claim task (termasuk dekripsi env var) dan
  pengiriman lewat payload poll;
- `DockerTaskProcessor` di agent: validasi, translasi, `pull -> create ->
  start`, pelaporan state `pulling`/`starting`/`failed`, dan pelaporan
  identitas container;
- persistensi identitas container (`container_id`, `container_name`) pada
  deployment dan kontrak state report aditif;
- reuse container milik DockShift dengan identitas deterministik setelah
  verifikasi kompatibilitas konfigurasi, penolakan container non-owned, dan
  jaminan container aktif lama tidak disentuh;
- wiring processor ke `cmd/dockshift-agent` dan env/encryptor ke
  `cmd/dockshift-server`.

Sengaja **di luar scope**:

- Phase 4.4 Health Check Engine (healthcheck nyata dan transisi
  `starting -> healthcheck`);
- Phase 4.5 Caddy Adapter dan perubahan routing/reverse proxy;
- Phase 4.6 Atomic Deployment Cutover (transisi `healthcheck -> active`,
  perubahan `projects.active_deployment_id`, cutover normal/rollback,
  `active -> rolled_back`);
- eksekusi rollback khusus/cutover rollback, rollback execution;
- stop/remove/cleanup container lama atau container gagal;
- retry scheduler/background worker baru, streaming log container, registry
  credential management, dan advanced scheduling.

Task kind `deploy` dan `rollback` memakai jalur translasi/eksekusi container
yang sama. Phase 4.3 tidak memiliki logika rollback khusus: tidak mengubah
source `active -> rolled_back`, tidak memindahkan pointer aktif, dan tidak
melaporkan `active`/`healthcheck`.

**Temuan rollback (belum diperbaiki, diblokir):** task `rollback` saat ini
menerima `config` yang dirakit dari konfigurasi project **saat claim**, bukan
konfigurasi historis deployment target. Milestone 3 hanya menyimpan `image_tag`
per deployment dan tidak memiliki snapshot/revisi konfigurasi per deployment
(port, volume, limit, env terenkripsi). Karena itu rollback dengan konfigurasi
project yang sudah berubah dapat menjalankan image target dengan config yang
salah. Perbaikan aman membutuhkan perluasan arsitektur: snapshot konfigurasi
immutable per deployment (port, volume, limit, dan env terenkripsi atau
referensi revisi konfigurasi) yang ditangkap saat deployment dibuat dan
dipertahankan untuk target rollback, perubahan kontrak API/claim, serta migrasi
skema. Perbaikan tersebut sengaja tidak diimplementasikan sebagai workaround
dalam Phase 4.3.

---

## 2. Arsitektur & Batas Tanggung Jawab

### Server (`dockshift-server`)

- `internal/containerconfig/config.go` — model konfigurasi, validasi,
  helper JSON, determinisme nama container, dan redaksi secret.
- `internal/repository/project.go` — menyimpan/membaca kolom konfigurasi
  project dan memvalidasi JSON/limit.
- `internal/service/proejct.go` — validasi image/port/volume/limit dan
  kanonalisasi JSON saat project dibuat.
- `internal/repository/env_var.go` — dukungan transaksi (`WithTx`) untuk
  pembacaan env var di dalam transaksi claim.
- `internal/service/agent_task.go` — `buildTaskConfig` merakit `Config` saat
  claim: port efektif, volume, env var terdekripsi, limit, validasi, komposisi
  image, dan validasi identitas.
- `internal/handler/agent_task.go` — payload poll aditif dengan
  `deployment_state`, `deployment_state_version`, dan `config`;
  `Cache-Control: no-store` pada `200` dan `204`.
- `internal/service/deployment_state.go`, `internal/repository/deployment.go`,
  `internal/handler/deployment_state.go` — validasi, persistensi, replay, dan
  konflik identitas container pada state report.
- `cmd/dockshift-server/main.go` — memuat encryptor dan wiring
  `WithAgentTaskEnvConfig(envRepo, encryptor)`.

Server **tidak** memiliki akses Docker socket. Server hanya memvalidasi
konfigurasi, mengirim task, dan mempersistensikan identitas yang dilaporkan
agent.

### Agent (`dockshift-agent`)

- `internal/agent/docker_processor.go` — `DockerTaskProcessor` dan interface
  sempit `ContainerRuntime` (`PullImage`, `CreateContainer`,
  `StartContainer`; sengaja tanpa stop/remove).
- `internal/agent/client.go` — decoding dan validasi ketat payload poll/state
  serta pengiriman field identitas aditif.
- `internal/agent/runtime.go` — `SessionStateReport`/`TaskSession` meneruskan
  identitas container.
- `internal/docker` — adapter Phase 4.2 yang diperluas dengan limit resource,
  validasi request sebelum operasi Docker, redaksi request/error, dan
  verifikasi kompatibilitas konfigurasi container existing saat reuse
  (`reuse.go`, label fingerprint `dockshift.config-sha256`).
- `cmd/dockshift-agent/main.go` — mengganti placeholder dengan
  `DockerTaskProcessor`; adapter Docker diinisialisasi **lazy** pada operasi
  Docker pertama melalui `lazyDockerRuntime`.

Pemisahan ini menjaga Docker socket hanya di agent dan membuat unit/integration
test normal tidak memerlukan Docker daemon.

---

## 3. Model Konfigurasi & Validasi

Package `internal/containerconfig` mendefinisikan konfigurasi transport-neutral:

```go
type Config struct {
    ImageRepo        string          `json:"image_repo"`
    Env              []EnvVar        `json:"env"`
    Ports            []PortMapping   `json:"ports"`
    Volumes          []VolumeMapping `json:"volumes"`
    CPULimitNano     int64           `json:"cpu_limit_nano"`
    MemoryLimitBytes int64           `json:"memory_limit_bytes"`
}
```

`ImageTag` tetap berasal dari deployment/task dan digabung menjadi
`image_repo:image_tag`.

### Image

- `ValidateImageRepo`: repository Docker valid tanpa tag/digest, tanpa URL,
  whitespace, atau karakter kontrol; panjang maksimal 512.
- `ValidateImageTag`: tag wajib ada dan sesuai grammar Docker
  `^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`.
- `ValidateImage`: image gabungan wajib memiliki tag eksplisit dan tidak
  memiliki digest.
- `ComposeImage(repo, tag)` memvalidasi keduanya lalu membentuk `repo:tag`.

### Environment variable

- `ValidateEnv`: key unik dengan pola `^[A-Za-z_][A-Za-z0-9_]*$`; nilai tidak
  boleh mengandung `\x00`, `\r`, atau `\n`; maksimal 4096 entri.
- Nilai env adalah **secret**. `EnvVar.String`/`GoString`,
  `Config.String`/`GoString`, error validasi, error processor, dan log tidak
  pernah menyertakan nilai env. Error hanya menyebut index/key dan alasan.
- Nilai env hanya dikirim ke agent lewat poll (nested di `config.env`) dan
  hanya diteruskan ke Docker sebagai `KEY=value`; nilai diredaksi sebagai
  `[REDACTED]` bila muncul di error.

### Port mapping

- `PortMapping{container_port, host_port, host_ip}`.
- `container_port` wajib `1..65535`; `host_port` `0..65535` (`0` berarti Docker
  mengalokasikan host port); `host_ip` opsional harus IP valid; container port
  duplikat ditolak; maksimal 1024 mapping.
- `EffectivePorts`: jika `ports_json` berisi mapping, mapping tersebut dipakai;
  jika kosong, fallback ke `projects.container_port` lama sebagai
  `<container_port>/tcp` dengan host port kosong/`0`.

### Volume mapping

- `VolumeMapping{type, source, target, read_only}`.
- `target` wajib path absolut container, unik, tanpa whitespace/karakter
  kontrol; `source` wajib diisi; `type` boleh kosong (inferensi adapter),
  `bind`, atau `volume`.
- `bind` mewajibkan source path absolut host; `volume` mewajibkan nama volume
  tanpa `/`; maksimal 1024 mount.

### Batas resource dasar

- `CPULimitNano`: `0` berarti tanpa limit; negatif atau lebih dari
  `MaxNanoCPUs = 1024 * 1e9` ditolak.
- `MemoryLimitBytes`: `0` berarti tanpa limit; jika positif minimal
  `MinMemoryLimitBytes = 6 MiB` dan maksimal `MaxMemoryLimitBytes = 1 TiB`.
- Translasi ke Docker: `container.Resources{NanoCPUs, Memory}` hanya diisi bila
  limit positif. Tidak ada advanced scheduling, blkio, device, atau NUMA.

### Identitas container

- `project_id` dan `deployment_id` wajib alfanumerik awal, karakter
  `A-Za-z0-9_.-`, maksimal 64.
- Nama container deterministik:
  `dockshift-<project>-<deployment>-<12 hex SHA-256(project + NUL + deployment)>`.
- Fungsi derivasi sama dipakai server (`containerconfig.ContainerName`) dan
  adapter Docker (`docker.ContainerName`) sehingga identitas dapat diverifikasi
  server saat dilaporkan.

### Validasi JSON project

- `ports_json` dan `volumes_json` disimpan sebagai JSON kanonis (`[]` untuk
  kosong). Parser memakai decoder ketat (`DisallowUnknownFields`, menolak
  trailing JSON).
- `ValidateLimits` diterapkan baik di service maupun repository.
- `ValidationError` membungkus `ErrInvalidConfig` dan tidak pernah memuat nilai
  secret.

---

## 4. Database & Migrasi 0009

Migrasi aditif `migrations/0009_container_configuration.up.sql`:

Tabel `projects`:

| Kolom | Definisi | Default |
|---|---|---|
| `volumes_json` | `TEXT NOT NULL` | `'[]'` |
| `ports_json` | `TEXT NOT NULL` | `'[]'` |
| `cpu_limit_nano` | `INTEGER NOT NULL` | `0` |
| `memory_limit_bytes` | `INTEGER NOT NULL` | `0` |

Tabel `deployments`:

| Kolom | Definisi |
|---|---|
| `container_id` | `TEXT` nullable |
| `container_name` | `TEXT` nullable |

- Kolom identitas deployment tetap `NULL` sampai agent melaporkan identitas
  setelah container berhasil di-start.
- Migrasi tidak mengubah tabel lain, tidak mengubah data lama, dan tidak
  menyentuh `dockshift.db` lokal.
- `migrations/0009_container_configuration.down.sql` menghapus kolom deployment
  lalu kolom project dalam urutan terbalik.
- Repository `ProjectRepository.Create` memvalidasi dan menkanonikalisasi
  `ports_json`/`volumes_json` serta memvalidasi limit. Semua query
  select/scan project dan deployment diperbarui untuk kolom baru.

---

## 5. Kontrak Poll Task (Aditif)

`POST /api/v1/agent/tasks/poll` mengembalikan field lama ditambah:

- `deployment_state` dan `deployment_state_version` — state deployment saat
  claim, dipakai agent untuk memulai laporan state dengan versi yang benar dan
  melanjutkan retry;
- `config` — `containerconfig.Config` lengkap.

Detail:

- `AgentTaskService.Poll` merakit config **di dalam transaksi claim**.
  `buildTaskConfig` membaca project, menghitung `EffectivePorts`, membaca env
  var via `EnvVarRepository.WithTx`, mendekripsi nilai dengan
  `security.Encryptor`, lalu memvalidasi `Config`, komposisi image, dan field
  identitas.
- Env var diurutkan berdasarkan `key_name`; ciphertext tidak pernah dikirim ke
  agent, hanya nilai terdekripsi.
- `WithAgentTaskEnvConfig(envVars, encryptor)` mengaktifkan env; production
  `cmd/dockshift-server/main.go` memuat encryption key dan wiring repository.
  Jika wiring tidak lengkap atau dekripsi/validasi gagal, transaksi claim
  di-rollback sehingga task tidak mendapat lease.
- Respons poll memakai `Cache-Control: no-store` pada `200` dan `204`. Nilai
  env hanya berada di `config.env`; field top-level `env`, `env_vars`, dan
  `environment` tetap tidak ada.
- Agent memvalidasi payload poll secara ketat: field wajib, `kind`,
  `deployment_state`, keberadaan `deployment_state_version`, `config`, image,
  dan `lease_expires_at`.
- Config diambil dari konfigurasi project **saat claim** (bukan snapshot
  historis). Untuk task `rollback` ini adalah gap yang diblokir dan belum
  selamat: kontrak Milestone 3 tidak menyimpan snapshot konfigurasi historis
  per deployment, sehingga rollback tidak dapat menggunakan konfigurasi target
  secara aman tanpa perluasan arsitektur (lihat bagian 1 dan 12).

Dokumentasi kontrak queue lengkap ada di `docs/16-agent-task-queue.md`.

---

## 6. Kontrak State Report & Identitas Container

`POST /api/v1/agent/deployments/{deployment_id}/state` menerima field aditif
opsional:

- `container_id`;
- `container_name`.

Aturan:

- Hanya boleh dikirim untuk `state: "starting"`; keduanya harus berpasangan.
- `container_id` harus identifier aman (alfanumerik awal, `_ . -`, maksimal
  256).
- `container_name` harus sama dengan nama deterministik dari
  `project_id`/`deployment_id`.
- Pelanggaran bentuk/state/nama → `400 Bad Request`; identitas berbeda dari
  yang sudah tersimpan → `409 Conflict`; identitas sama yang diulang bersifat
  idempoten.
- Service memvalidasi bentuk dan kecocokan identitas di dalam transaksi sebelum
  pemeriksaan replay dan validasi lease. Replay mengembalikan identitas yang
  sudah tersimpan tanpa mutasi/event baru dan tanpa memperpanjang lease.
- Persistensi:
  - transisi state yang membawa identitas menyimpannya di kolom deployment;
  - same-state `starting` dengan identitas menyimpan/mengonfirmasi identitas
    lewat `updateDeploymentIdentityTx` **tanpa** menaikkan `state_version` dan
    tanpa event baru, tetapi tetap memperpanjang lease;
  - transisi state biasa tanpa identitas tidak mengubah identitas yang sudah
    ada.
- Response memakai `omitempty` untuk kedua field identitas: response tanpa
  identitas tetap tepat empat field (`deployment_id`, `task_id`, `state`,
  `state_version`); response dengan identitas menambah `container_id` dan
  `container_name`. `Cache-Control: no-store` tetap berlaku.
- Agent Phase 4.3 **tidak** melaporkan `healthcheck`, `active`, atau sukses
  cutover. Setelah `StartContainer` sukses, agent melaporkan same-state
  `starting` dengan identitas container; deployment tetap `starting`.

Dokumentasi kontrak state lengkap ada di `docs/17-deployment-state-reporting.md`.

---

## 7. Alur Eksekusi Agent

`DockerTaskProcessor.ProcessTask` menerima `Task` dan `TaskSession`:

1. Validasi runtime/session/context; parse `DeploymentState`.
   State yang dapat dieksekusi hanya `queued`, `pulling`, dan `starting`.
   State lain (misalnya `healthcheck`, `active`, `failed`, `rolled_back`)
   ditolak langsung tanpa laporan state dan tanpa operasi Docker.
2. Validasi metadata task: `task_id`, `deployment_id`, `project_id`, `kind`
   (`deploy`/`rollback`), field identitas, `Config`, komposisi image.
3. Translasi ke `docker.CreateContainerRequest` (image, env, port, mount,
   limit, identity) dan validasi request pull/create melalui
   `ValidatePullImageRequest`/`ValidateCreateContainerRequest` **sebelum**
   operasi Docker atau laporan state apa pun.
4. Jika state awal bukan `starting`: laporkan `pulling` (dengan
   `expected_version` dari task), lalu gunakan `state_version` hasil response.
5. `PullImage(image)`.
6. `CreateContainer(request)`. Adapter memvalidasi ulang, memeriksa container
   dengan nama deterministik, lalu hanya me-reuse container owned dengan
   identitas dan konfigurasi yang kompatibel; jika tidak ada, membuat baru.
   Konfigurasi existing yang berbeda ditolak
   `ErrContainerConfigMismatch` (dibungkus `ErrContainerCreateFailed`) tanpa
   mutasi container. Hasil create divalidasi: ID tidak kosong, nama sama
   dengan nama deterministik, identity sama dengan task.
7. Jika state awal bukan `starting`: laporkan `starting`.
8. `StartContainer(created.ID)`. Adapter memeriksa ownership container sebelum
   memanggil Docker start; start idempoten untuk container owned yang sudah
   berjalan.
9. Setelah start sukses, laporkan same-state `starting` dengan
   `container_id` dan `container_name` untuk mempersistensikan identitas dan
   memperpanjang lease.
10. Log ringkas hanya berisi task/deployment/container ID dan nama; tidak
    pernah env atau lease token.

Urutan ini memastikan sukses tidak pernah dilaporkan sebelum operasi Docker
yang disyaratkan benar-benar berhasil.

### Retry & idempotensi

- Retry saat deployment sudah `starting` (misalnya lease habis setelah create
  atau setelah start tetapi sebelum laporan identitas berhasil) melewati
  laporan transisi `pulling`/`starting`, menarik image lagi, memanggil
  `CreateContainer` yang me-reuse container owned dengan nama deterministik
  hanya bila konfigurasinya kompatibel (tanpa duplikat), memanggil
  `StartContainer` idempoten, lalu melaporkan identitas. Jika konfigurasi task
  retry berbeda dari container existing, reuse ditolak dengan
  `ErrContainerConfigMismatch` alih-alih menjalankan container yang salah
  konfigurasi.
- Retry saat deployment masih `pulling` mengirim same-state `pulling` untuk
  memperpanjang lease lalu melanjutkan pull/create/start.
- Container non-owned atau container dengan nama sama tetapi identitas
  DockShift berbeda ditolak `ErrContainerNotOwned`; processor tidak pernah
  mengadopsi, menghentikan, atau menghapusnya.
- Retry tidak membuat container duplikat karena nama deterministik dan reuse
  oleh adapter. Kegagalan yang sudah dilaporkan `failed` bersifat terminal
  sesuai state machine Phase 3; retry berikutnya memakai deployment/identity
  baru, sedangkan retry task yang belum terminal (lease expiry/reclaim,
  response hilang, state masih `pulling`/`starting`) memakai jalur idempoten
  yang sama.

### Kegagalan, cancellation, dan timeout

- Error Docker/validasi (non-canceled) dilaporkan sebagai `failed` dengan
  `error_message` yang diredaksi, dibatasi 1024 byte, UTF-8 valid, tanpa
  karakter kontrol. Error asli tetap dibungkus (`Unwrap`/`errors.Is`).
- Jika `ctx.Err() != nil` (shutdown, cancellation, atau timeout parent),
  processor **tidak** mengirim laporan `failed`; recovery diserahkan ke jalur
  lease expiry/requeue server.
- Error laporan state dikembalikan dan tidak pernah dianggap sukses; error
  laporan `failed` digabung (`errors.Join`) dengan error penyebab.
- Adapter menerapkan timeout per operasi (`RequestTimeout` untuk
  ping/create/start/inspect dan `PullTimeout` untuk pull) serta menghormati
  context cancellation. Error adapter diklasifikasikan (`ErrImagePullFailed`,
  `ErrContainerNotOwned`, `ErrContainerAlreadyExists`,
  `ErrContainerConfigMismatch`, `ErrOperationCanceled`,
  `ErrOperationTimeout`, dll.) dan dibungkus tanpa membocorkan env/auth.
  Pesan mismatch hanya menyebut kategori/field aman (misalnya `environment`,
  `ports`, `mounts`, `resource limits`) tanpa nilai env.
- Lease diperpanjang oleh runtime selama task berjalan dan oleh laporan state
  in-progress; fencing tetap divalidasi server (task, node, lease token,
  expiry, versi state). Report dengan versi/token basi ditolak `409`.

### Runtime lazy Docker

`cmd/dockshift-agent/main.go` membungkus adapter Docker dengan
`lazyDockerRuntime`: `docker.New` (termasuk ping/negosiasi API) baru dipanggil
pada operasi Docker pertama. Agent dapat start, heartbeat, dan poll tanpa
daemon Docker saat belum ada task; `Close` menutup adapter bila sudah
diinisialisasi.

---

## 8. Translasi ke Docker & Identitas

Translasi `DockerTaskProcessor`:

| Config | Docker request |
|---|---|
| `ImageRepo` + task `ImageTag` | `Image: "<repo>:<tag>"` |
| `Env` | `[]string{"KEY=value", ...}` |
| `Ports` | `PortBinding{ContainerPort: "<port>/tcp", HostPort: "<host_port atau kosong>", HostIP: ...}` |
| `Volumes` | `VolumeMount{Type, Source, Target, ReadOnly}` |
| `CPULimitNano` / `MemoryLimitBytes` | `container.Resources.NanoCPUs` / `Memory` |
| `project_id`, `deployment_id` | `ContainerIdentity` → nama deterministik + label ownership |

Adapter Phase 4.2 menambahkan label:

- `dockshift.managed=true`
- `dockshift.managed-by=dockshift-agent`
- `dockshift.project-id=<project_id>`
- `dockshift.deployment-id=<deployment_id>`
- `dockshift.config-sha256=<sha256>` — fingerprint konfigurasi supported
  (image, nama key env tanpa nilai, exposed port, port binding, mount, label
  non-fingerprint, restart policy, limit CPU/memory). Nilai env dan label
  fingerprint sendiri tidak di-hash; nilai env tidak pernah masuk label/log.

Perilaku ownership/idempotensi:

- Create memeriksa container dengan nama deterministik terlebih dahulu.
- Container owned dengan identitas sama di-reuse (`Reused=true`) hanya jika
  konfigurasi supported kompatibel: image, env (key dan nilai; urutan bebas),
  exposed port dan binding (host port kosong menerima port hasil alokasi
  Docker; unspecified host IP dinormalisasi), mount, restart policy
  ternormalisasi, limit resource, dan label yang diminta.
- Jika fingerprint label ada, fingerprint harus cocok dengan konfigurasi
  request; extra env/label/exposed port yang diwarisi image ditoleransi hanya
  dengan fingerprint cocok.
- Container legacy tanpa fingerprint label hanya di-reuse bila seluruh
  konfigurasi supported cocok persis (termasuk jumlah env/exposed port dan
  tanpa label ekstra); jika ada tambahan yang tidak dapat diatribusikan ke
  image default, reuse ditolak fail-closed.
- Konfigurasi existing yang tidak kompatibel ditolak
  `ErrContainerConfigMismatch` (dibungkus `ErrContainerCreateFailed`) tanpa
  create/stop/remove; pesan error hanya kategori/field aman dan tidak memuat
  nilai env. Snapshot env hanya disimpan in-memory selama perbandingan.
- Container non-owned atau identitas berbeda ditolak `ErrContainerNotOwned`.
- Konflik nama saat create (race) di-inspect ulang; hanya owned dengan
  identitas dan konfigurasi kompatibel yang boleh di-reuse, selain itu error.
- `StartContainer` meng-inspect ownership sebelum start dan memulai container
  berdasarkan ID hasil create/reuse.
- `CreateContainerRequest.String()` meredaksi env sebagai `[REDACTED:n]`;
  `RegistryAuth` meredaksi password/token; `ContainerInfo` tidak memuat env,
  port, mount, resource, atau snapshot konfigurasi.

---

## 9. Perlindungan Container Aktif Lama

Phase 4.3 tidak pernah menghentikan atau menghapus container aktif lama:

- Interface `ContainerRuntime` yang diberikan ke `DockerTaskProcessor` hanya
  memiliki `PullImage`, `CreateContainer`, dan `StartContainer`; tidak ada
  `StopContainer`/`RemoveContainer`.
- Adapter membuat/menjalankan container baru dengan nama deterministik
  berdasarkan `deployment_id` baru; container aktif lama memiliki nama dan
  identitas deployment berbeda sehingga tidak di-inspect, di-start, di-stop,
  maupun di-remove.
- `StartContainer` dan `CreateContainer` menolak container non-owned sebelum
  operasi destruktif/mutasi.
- Processor tidak melaporkan `active`/`healthcheck` dan tidak menyentuh
  `projects.active_deployment_id`; kegagalan deployment baru dilaporkan
  `failed` tanpa mengubah pointer aktif.
- Test adapter+processor memverifikasi container aktif lama tetap running dan
  tidak ada panggilan inspect/start/stop/remove terhadapnya, baik pada eksekusi
  pertama maupun retry.

---

## 10. File yang Ditambah / Diubah

Ditambah:

- `internal/containerconfig/config.go`, `config_test.go`
- `internal/agent/docker_processor.go`
- `internal/agent/docker_processor_test.go`
- `internal/agent/docker_processor_adapter_test.go`
- `internal/docker/reuse.go` (verifikasi kompatibilitas reuse + fingerprint)
- `internal/integration/container_config_test.go`
- `internal/integration/deployment_state_identity_http_test.go`
- `internal/integration/migration_legacy_fixtures_test.go`
- `migrations/0009_container_configuration.up.sql`
- `migrations/0009_container_configuration.down.sql`
- `docs/22-container-configuration.md`
- `docs/laporan/phase-4.3-container-configuration.md`

Diubah:

- `cmd/dockshift-agent/main.go`, `cmd/dockshift-server/main.go`
- `internal/agent/client.go`, `client_test.go`, `runtime.go`
- `internal/docker/lifecycle.go`, `pull.go`, `validation.go`,
  `identity.go`, `errors.go`, `fake_test.go`, `http_integration_test.go`,
  `lifecycle_test.go`
- `internal/handler/agent_task.go`, `deployment_state.go`
- `internal/repository/project.go`, `deployment.go`, `env_var.go`
- `internal/service/agent_task.go`, `deployment_state.go`, `proejct.go`
- `internal/integration/agent_task_http_test.go`,
  `agent_task_migration_test.go`, `database_test.go`,
  `deployment_event_migration_test.go`, `deployment_log_migration_test.go`,
  `deployment_migration_test.go`, `deployment_request_migration_test.go`
- `docs/16-agent-task-queue.md`, `docs/17-deployment-state-reporting.md`

Tidak diubah: `dockshift.db`, `docs/14-deployment-architecture.md`,
`docs/20-agent-runtime.md`, dan laporan phase sebelumnya.

---

## 11. Test & Verifikasi

Test normal tidak memerlukan Docker daemon:

- `internal/containerconfig/config_test.go` — validasi image/tag, env
  (redaksi nilai), port, volume, limit, JSON ketat, identitas/nama
  deterministik, `EffectivePorts`.
- `internal/agent/docker_processor_test.go` — fake `ContainerRuntime`:
  validasi sebelum Docker, urutan pull/create/start dan laporan state,
  kegagalan pull/create/start, hasil create invalid, error laporan state,
  retry saat `starting`/`pulling`, cancellation/timeout, redaksi secret,
  ketiadaan stop/remove.
- `internal/docker/lifecycle_test.go` — reuse kompatibel untuk seluruh field
  supported, penolakan konfigurasi berbeda (image, nilai/key env, port, mount
  source/read-only, CPU/memory, restart policy, label, fingerprint diubah)
  tanpa create/stop/remove, normalisasi urutan env/host IP dan tambahan warisan
  image dengan fingerprint, reuse legacy yang cocok persis, penolakan legacy
  dengan env ekstra, dan redaksi nilai env pada error/test fingerprint.
- `internal/agent/docker_processor_adapter_test.go` — adapter asli Phase 4.2 +
  fake `docker.Engine`: translasi nama/label/env/port/mount/limit, start by ID,
  idempotensi retry tanpa create duplikat, penolakan container non-owned,
  penolakan reuse owned yang konfigurasinya tidak kompatibel (tanpa mutasi,
  laporan `failed`, tanpa kebocoran secret), container aktif lama tidak
  disentuh.
- `internal/integration/container_config_test.go` — persistensi/validasi
  konfigurasi project, dekripsi env pada poll, rollback claim saat config
  invalid/dekripsi gagal, payload HTTP poll (`no-store`, tanpa field env
  top-level), persistensi/replay/konflik identitas deployment, deployment aktif
  lama tidak berubah, dan regresi lease pasca-identitas `starting` (requeue
  tanpa mutasi `starting`/identitas/deployment aktif lama, penolakan token
  basi, penerimaan same-state identity dengan lease baru tanpa event/versi
  baru, serta exhaustion menjadi `failed` dengan identitas tetap).
- `internal/integration/deployment_state_identity_http_test.go` — kontrak HTTP
  identitas container dan error mapping.
- Test migrasi diperbarui untuk skema versi 9, urutan down, kolom identitas,
  dan fixture legacy.

Verifikasi final (format, build, unit/integration test, race, vet, `make
check`, `git diff --check`, status git) dicatat di
`docs/laporan/phase-4.3-container-configuration.md`.

---

## 12. Limitasi & Batas Phase Berikutnya

- **Lifecycle pasca-start (limitasi intentional sampai Phase 4.4–4.6):**
  setelah `StartContainer` sukses dan laporan identitas `starting` berhasil,
  `ProcessTask` mengembalikan hasil dan runtime menghentikan renewal lease
  (`stopRenew`/`session.markFinished`). Deployment tetap `starting` dengan
  identitas container tersimpan. Saat lease kedaluwarsa, server me-requeue task
  dengan sisa attempt atau menandai task dan deployment `failed` bila attempt
  habis. Requeue tidak mengubah state/identitas deployment, menolak token lease
  lama, dan retry memakai lease baru; container owned yang sudah berjalan
  di-reuse/di-start idempoten. Container yang sudah berjalan tidak dihentikan
  dan container aktif lama tetap utuh. Ini sengaja dipertahankan sampai kontrak
  lifecycle Phase 4.4–4.6 (healthcheck/`active`/completion) tersedia; tidak ada
  protokol lease/fencing baru di Phase 4.3. Regresi dicakup oleh
  `TestStartingDeploymentLeaseExpiryRequeuesSafelyAfterIdentityReport`.
- **Rollback historical config (diblokir, belum diperbaiki):** task `rollback`
  tidak dapat memakai konfigurasi historis deployment target karena Milestone 3
  tidak menyimpan snapshot/revisi konfigurasi per deployment (hanya
  `image_tag`). `buildTaskConfig` membaca konfigurasi project saat claim untuk
  semua task kind, termasuk `rollback`. Perbaikan aman membutuhkan snapshot
  konfigurasi immutable per deployment (port, volume, limit, dan env terenkripsi
  atau referensi revisi konfigurasi) yang ditangkap saat deployment dibuat dan
  dipertahankan untuk target rollback, diikuti perubahan kontrak API/claim dan
  migrasi skema. Ini adalah keputusan arsitektur di luar scope Phase 4.3;
  jangan menganggap perilaku config terkini sebagai benar untuk rollback.
- Tidak ada health check, Caddy routing, traffic switch, atomic cutover,
  aktivasi, rollback cutover/execution, atau perubahan
  `active_deployment_id`.
- Tidak ada stop/remove/cleanup container lama, container gagal, atau orphan;
  semua itu di luar scope.
- Reuse container memeriksa nama deterministik, ownership/identitas, dan
  konfigurasi supported melalui fingerprint `dockshift.config-sha256` +
  perbandingan langsung (image, env key/value, port, mount, label, restart
  policy, limit). Container existing dengan konfigurasi berbeda ditolak
  `ErrContainerConfigMismatch`; container yang dibuat sebelum fingerprint
  (tanpa label) hanya di-reuse bila konfigurasi cocok persis, fail-closed bila
  ada tambahan yang tidak dapat diatribusikan. Nilai env hanya dibandingkan
  in-memory dan tidak pernah masuk error/log/`ContainerInfo`.
- Tidak ada manajemen registry credential pada task/config; pull memakai
  default daemon.
- Tidak ada ingestion/streaming log container pada Phase 4.3.
- Batas SQLite single-writer dan kontrak lease/retry Milestone 3 tetap
  berlaku.
