# 21. Docker Engine Adapter — DockShift

> **Status:** Diimplementasikan pada Phase 4.2 (`internal/docker`)
> **Project:** DockShift
> **Scope:** Adapter Docker Engine berbasis official Docker Go SDK: konfigurasi, inisialisasi client, pull image, lifecycle container, log, klasifikasi error, pengujian, keamanan
> **Tanggal:** 2027-01-01
> **Baseline:** branch `feat/docker-engine-adapter` @ `209db6a` (`merge: integrate agent runtime`)

Dokumen ini menjelaskan adapter Docker Engine untuk `dockshift-agent`. Adapter
ini **hanya** menyediakan operasi Docker tingkat dasar yang aman dan dapat
diuji. Phase 4.2 **tidak** mengimplementasikan executor deployment,
orchestration, healthcheck aktif, Caddy, traffic switching, cleanup otomatis,
eksekusi rollback, scheduler, atau background worker. Runtime agent Phase 4.1
tidak diubah; wiring adapter ke executor menjadi batas Phase berikutnya.

---

## 1. Arsitektur & Batas Tanggung Jawab

Implementasi berada di package `internal/docker`:

- `config.go` — konfigurasi environment, default, validasi host, redaksi.
- `client.go` — interface `Engine`, `Adapter`, inisialisasi client, `Ping`
  dengan negosiasi API, timeout, dan `Close`.
- `pull.go` — `RegistryAuth`, validasi image/auth, encoding auth, `PullImage`.
- `identity.go` — label ownership DockShift dan nama container deterministik.
- `validation.go` — validasi request dan builder tipe Moby/container.
- `lifecycle.go` — create, inspect, start, stop, remove, proteksi ownership.
- `logs.go` — pembacaan log stdout/stderr terdemultiplex dan streaming.
- `errors.go` — sentinel kategori error dan pemetaan error SDK/context.

Alur ketergantungan:

```text
internal/docker.Adapter
  ├─ Config + batas waktu per operasi
  ├─ Engine interface ──► *client.Client (official Docker Go SDK)
  └─ error classification ──► *Error (Operation, Category, Err)
```

`Engine` adalah subset official SDK client yang dipakai adapter. `*client.Client`
mengimplementasikannya secara langsung, sedangkan test dapat menyuntikkan fake
tanpa Docker daemon melalui `NewWithEngine`.

Batas yang sengaja tidak disentuh:

- Tidak ada akses Docker socket dari `dockshift-server`; adapter berada di sisi
  agent.
- Tidak ada task processor/executor deployment, healthcheck, Caddy, traffic
  switch, rollback execution, automatic cleanup, scheduler, atau worker.
- Tidak ada registry management di luar kebutuhan pull image.

---

## 2. Dependency & Versi

Project memakai Go `1.27.5` dengan modul resmi Moby yang dipisahkan:

| Dependency | Versi | Penggunaan |
|---|---|---|
| `github.com/moby/moby/client` | `v0.6.4` | Official Docker Go SDK client: `New`, `Ping`, `ImagePull`, `ContainerCreate/Start/Inspect/Stop/Remove/Logs`, tipe opsi/result |
| `github.com/moby/moby/api` | `v1.57.1` | Tipe API container/network/mount/registry, `authconfig` |
| `github.com/containerd/errdefs` | `v1.0.0` | Deteksi kelas error (`IsNotFound`, `IsConflict`, `IsUnauthorized`, `IsPermissionDenied`, `IsAlreadyExists`) |
| `github.com/distribution/reference` | `v0.6.0` | Validasi normalized image reference |

SDK v0.6.4 mengaktifkan negosiasi API version secara default; adapter tetap
memanggil `Ping` dengan `client.PingOptions{NegotiateAPIVersion: true}` untuk
memvalidasi konektivitas sekaligus menegosiasikan versi API daemon.

---

## 3. Konfigurasi & Inisialisasi Client

### Environment variable

| Environment variable | Wajib | Default | Validasi |
|---|---|---|---|
| `DOCKSHIFT_DOCKER_HOST` | Tidak | `unix:///var/run/docker.sock` (`client.DefaultDockerHost`) | URL host Docker `unix`, `tcp`, `http`, atau `https`; tidak boleh kosong setelah trim, tanpa whitespace/control character, tanpa credentials, path, query, atau fragment; unix harus path absolut; port bila ada harus `1..65535` |
| `DOCKSHIFT_DOCKER_REQUEST_TIMEOUT` | Tidak | `30s` | Go duration `> 0`; kosong memakai default |
| `DOCKSHIFT_DOCKER_PULL_TIMEOUT` | Tidak | `10m` | Go duration `> 0`; kosong memakai default |

`LoadConfig()` membaca environment proses; `LoadConfigFromEnv(getenv)`
memudahkan test. `Config{}` yang dibuat manual memakai `WithDefaults()` sebelum
validasi, sehingga field nol/kosong menjadi default. Nilai negatif tetap
ditolak oleh `Validate()`.

`ConfigError` membungkus `ErrInvalidConfig`; pesannya hanya memuat nama
field/variable dan alasan, tidak pernah host mentah yang mungkin mengandung
credentials. `Config.String()` juga meredaksi userinfo bila `Config` dibuat
manual dengan host ber-credentials.

### `New` / `NewWithEngine`

`New(ctx, cfg)`:

1. Menerapkan default dan memvalidasi config.
2. Membuat `*client.Client` dengan `client.WithHost(cfg.Host)`,
   `client.WithTimeout(max(RequestTimeout, PullTimeout))`, dan `WithScheme`
   untuk host `http://`/`https://`.
3. Memanggil `Ping` dengan context turunan yang dibatasi `RequestTimeout`
   (plus context pemanggil) dan negosiasi API version.
4. Menutup underlying client bila inisialisasi gagal.
5. Mengembalikan `ErrDaemonUnavailable` (atau kategori context bila
   timeout/cancel) untuk kegagalan konektivitas, tanpa membocorkan credential.

`NewWithEngine(ctx, cfg, engine)` melakukan validasi dan `Ping` yang sama
terhadap `Engine` injeksi. Constructor ini mengambil alih ownership `engine`
dan menutupnya bila validasi atau inisialisasi gagal. `Adapter.Close()` aman
dipanggil berulang (idempotent) dan operasi setelah `Close` ditolak dengan
`ErrAdapterUnavailable`.

Tidak ada logging credential/config sensitif di adapter; error hanya berisi
kategori, nama operasi, dan error SDK/context yang sudah dibersihkan.

---

## 4. Public API

Tipe dan method utama:

```go
type Engine interface {
    Close() error
    Ping(ctx context.Context, options client.PingOptions) (client.PingResult, error)
    ImagePull(ctx context.Context, refStr string, options client.ImagePullOptions) (client.ImagePullResponse, error)
    ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error)
    ContainerStart(ctx context.Context, containerID string, options client.ContainerStartOptions) (client.ContainerStartResult, error)
    ContainerInspect(ctx context.Context, containerID string, options client.ContainerInspectOptions) (client.ContainerInspectResult, error)
    ContainerStop(ctx context.Context, containerID string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
    ContainerRemove(ctx context.Context, containerID string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
    ContainerLogs(ctx context.Context, containerID string, options client.ContainerLogsOptions) (client.ContainerLogsResult, error)
}

func New(ctx context.Context, cfg Config) (*Adapter, error)
func NewWithEngine(ctx context.Context, cfg Config, engine Engine) (*Adapter, error)
func (a *Adapter) Close() error

func (a *Adapter) PullImage(ctx context.Context, request PullImageRequest) error

func (a *Adapter) CreateContainer(ctx context.Context, request CreateContainerRequest) (CreateContainerResult, error)
func (a *Adapter) InspectContainer(ctx context.Context, containerRef string) (ContainerInfo, error)
func (a *Adapter) StartContainer(ctx context.Context, containerRef string) error
func (a *Adapter) StopContainer(ctx context.Context, containerRef string, timeout *int) error
func (a *Adapter) RemoveContainer(ctx context.Context, containerRef string) error

func (a *Adapter) ContainerLogs(ctx context.Context, request ContainerLogsRequest) (ContainerLogsResult, error)
func (a *Adapter) StreamContainerLogs(ctx context.Context, request ContainerLogsRequest, stdout, stderr io.Writer) error
```

Helper publik identitas: `ContainerName(identity)`, konstanta label
`LabelManaged`, `LabelManagedBy`, `LabelProjectID`, `LabelDeploymentID`,
`ManagedByValue`. Konstanta batas log: `DefaultMaxLogBytes` (1 MiB per stream)
dan `MaxLogBytes` (8 MiB per stream).

---

## 5. Image Pull

`PullImage(ctx, PullImageRequest{Image, Auth})`:

- Memvalidasi image dengan `reference.ParseNormalizedNamed`; menolak URL,
  whitespace/control character, image kosong/terlalu panjang.
- `RegistryAuth` opsional berisi `Username`, `Password`, `ServerAddress`,
  `IdentityToken`, `RegistryToken`. Bila ada, minimal satu field terisi;
  password/token tidak boleh mengandung control character. `String()` dan
  `GoString()` meredaksi password/token.
- Auth di-encode dengan `authconfig.Encode` ke `client.ImagePullOptions.RegistryAuth`
  dan hanya dikirim ke daemon melalui header `X-Registry-Auth`; tidak pernah
  ditulis ke log, pesan error, atau field request lain.
- Operasi dibatasi `PullTimeout` dan menghormati context pemanggil. Response
  stream dibaca sampai selesai melalui `response.Wait(ctx)` lalu selalu
  ditutup dengan once-guarded close; hook `context.AfterFunc` menutup response
  saat context dibatalkan agar pembacaan yang menunggu tidak menggantung.
- Error daemon/stream dipetakan ke `ErrRegistryAuthenticationFailed`,
  `ErrImageNotFound`, `ErrImagePullFailed`, `ErrOperationTimeout`,
  `ErrOperationCanceled`, atau `ErrDaemonUnavailable`, sambil membungkus error
  asli.
- Pull tidak melakukan manajemen registry (login/logout, prune, dsb.) dan
  tidak otomatis dipanggil oleh `CreateContainer`; pemanggil memutuskan kapan
  image perlu ditarik.

---

## 6. Container Lifecycle

### Identitas & ownership

`ContainerIdentity{ProjectID, DeploymentID}` keduanya wajib, maksimal 64 byte,
diawali alfanumerik, dan hanya boleh berisi alfanumerik, `_`, `.`, `-`.
`ContainerName` menghasilkan nama deterministik:

```text
dockshift-<project-id>-<deployment-id>-<12 hex pertama SHA-256(project + NUL + deployment)>
```

Hash mencegah tabrakan kombinasi ID yang ambigu. Setiap container yang dibuat
adapter selalu diberi label:

- `dockshift.managed=true`
- `dockshift.managed-by=dockshift-agent`
- `dockshift.project-id=<project>`
- `dockshift.deployment-id=<deployment>`

User labels tidak boleh memakai prefix `dockshift.`. Sebuah container dianggap
owned hanya jika kedua label manajemen cocok dan identitas project/deployment
valid. Container tanpa label ownership, label tidak lengkap, atau identitas
berbeda ditolak dengan `ErrContainerNotOwned` dan tidak pernah diubah,
dihentikan, dihapus, atau dibaca log-nya.

### Operasi

Semua operasi memvalidasi input (container ref aman tanpa slash/whitespace
terlarang, image, env `KEY=value`, labels, port, mount, restart policy, timeout
non-negatif) **sebelum** memanggil Docker API.

- **`CreateContainer`** — memeriksa container dengan nama deterministik lebih
  dulu. Jika ada dan owned dengan identitas sama, mengembalikan
  `Reused=true` tanpa memodifikasi container. Jika ada tetapi non-owned/identitas
  berbeda, mengembalikan `ErrContainerNotOwned`. Jika belum ada, membuat
  container dengan image, env, port bindings/exposed ports, bind/volume mounts,
  labels, dan restart policy (`no`, `always`, `on-failure`, `unless-stopped`).
  Konflik nama akibat race men-trigger inspect ulang; pemenang race hanya
  dipakai ulang bila owned dengan identitas sama, selain itu
  `ErrContainerAlreadyExists`. Create tidak menghapus/mengubah container lama.
- **`InspectContainer`** — mengembalikan `ContainerInfo` yang sudah disanitasi:
  ID, nama, image, state, flag running/paused/restarting, exit code, restart
  count, health string, labels, identitas, ownership. Field environment container
  tidak pernah dimasukkan ke `ContainerInfo` maupun error.
- **`StartContainer`** — inspect ownership lalu start berdasarkan ID container.
- **`StopContainer`** — inspect ownership; container yang missing atau sudah
  berhenti diperlakukan sebagai no-op sukses (idempotent). Timeout grace period
  opsional diteruskan ke Docker.
- **`RemoveContainer`** — inspect ownership; container missing adalah no-op
  sukses. Remove tidak memakai `Force` dan tidak menghapus volume; container
  yang masih running menghasilkan `ErrContainerRemoveFailed` (konflik dari
  daemon).

Semua operasi memakai timeout `RequestTimeout` turunan context pemanggil dan
mengembalikan error tanpa panic.

---

## 7. Logs

`ContainerLogsRequest` mendukung `ShowStdout`, `ShowStderr`, `Tail`, `Timestamps`,
`Follow`, dan `MaxBytes`. Jika kedua stream tidak dipilih, keduanya diambil.
`Tail` harus kosong, `all`, atau bilangan desimal non-negatif. `MaxBytes`
default `DefaultMaxLogBytes` (1 MiB per stream), maksimum `MaxLogBytes`
(8 MiB per stream), negatif ditolak.

- `ContainerLogs` membaca stream ke buffer terbatas per stream dan
  mengembalikan `Stdout`, `Stderr`, serta flag truncation; tidak pernah membaca
  seluruh log tanpa batas ke memori.
- `StreamContainerLogs` menyalin stdout/stderr ke writer terpisah dengan buffer
  tetap (konstan) dan writer `nil` berarti discard. `MaxBytes` tidak memotong
  streaming; batas memori dijaga oleh ukuran buffer, bukan akumulasi.
- Container non-TTY memakai format multiplexed Docker (header 8 byte: stream
  type + panjang frame); frame stdout/stderr dipisahkan ke writer masing-masing.
  Tipe system error (3) menjadi error log; header/panjang tidak valid atau
  frame terpotong menjadi `ErrContainerLogsFailed`.
- Container TTY diperiksa lewat inspect dan stream mentah disalurkan ke stdout.
- Stream response selalu ditutup; `context.AfterFunc` menutup stream saat
  context cancel/timeout sehingga `Read` yang menunggu bisa berhenti. Timeout
  memakai `RequestTimeout`.
- Missing container menjadi `ErrContainerNotFound`; non-owned menjadi
  `ErrContainerNotOwned` sebelum API log dipanggil.
- Environment container tidak pernah dicatat/dikembalikan oleh operasi log.

---

## 8. Klasifikasi Error

Semua error adapter dibungkus `*Error`:

```go
type Error struct {
    Operation string
    Category  error
    Err       error
}
```

`Error` mendukung `errors.Is` terhadap `Category` dan `errors.As`/`Unwrap`
terhadap `Err`, sehingga error SDK/context asli tetap dapat diperiksa. Pesan
error tidak memuat credential registry, token, atau nilai env.

Sentinel kategori:

| Kategori | Kapan muncul |
|---|---|
| `ErrInvalidConfig` | Config/host/durasi tidak valid atau engine injeksi nil |
| `ErrInvalidRequest` | Validasi request/input gagal sebelum Docker API |
| `ErrAdapterUnavailable` | Adapter sudah ditutup atau engine tidak tersedia |
| `ErrDaemonUnavailable` | Ping/koneksi daemon gagal (socket tidak ada, permission, DNS, connection failed) |
| `ErrImageNotFound` | Pull/ create melaporkan image tidak ada atau manifest unknown |
| `ErrRegistryAuthenticationFailed` | Pull ditolak autentikasi/otorisasi registry |
| `ErrImagePullFailed` | Kegagalan pull lain (HTTP/stream/daemon) |
| `ErrContainerNotFound` | Inspect/start/stop/remove/logs menemukan container tidak ada |
| `ErrContainerAlreadyExists` | Create konflik nama dan tidak ada container owned yang bisa dipakai ulang |
| `ErrContainerNotOwned` | Container ada tetapi bukan milik DockShift/identitas berbeda |
| `ErrContainerCreateFailed` | Kegagalan create lain atau inspect awal gagal |
| `ErrContainerStartFailed` | Kegagalan start |
| `ErrContainerInspectFailed` | Kegagalan inspect selain not-found |
| `ErrContainerStopFailed` | Kegagalan stop |
| `ErrContainerRemoveFailed` | Kegagalan remove (termasuk konflik container running) |
| `ErrContainerLogsFailed` | Kegagalan logs/stream/frame/writer |
| `ErrOperationTimeout` | Deadline context habis atau timeout jaringan/operasi |
| `ErrOperationCanceled` | Context pemanggil dibatalkan |

Urutan klasifikasi: kegagalan context/timeout lebih dulu, lalu daemon
unavailable, lalu pemetaan spesifik operasi (not-found/conflict/unauthorized/
pesan error pull). Error asli tetap dibungkus. Adapter tidak pernah panic saat
Docker API mengembalikan error.

---

## 9. Testing

Test standar **tidak membutuhkan Docker daemon**:

- Unit test memakai `fakeEngine` (`internal/docker/fake_test.go`) untuk
  memverifikasi validasi sebelum API, opsi request, reuse/konflik ownership,
  lifecycle, log demux/truncation/cancellation, error mapping, redaksi, dan
  `Close`.
- Integration test HTTP memakai `httptest.Server` sebagai fake Docker HTTP API
  dan **real official SDK client** melalui `New`: membuktikan negosiasi API
  (`/_ping` → `/v1.47/...`), header `X-Registry-Auth` ter-decode, pull
  stream/error, lifecycle lengkap, proteksi container non-owned, error HTTP,
  dan pembatalan context.
- Cakupan statement package `internal/docker`: **89.2%**; 66 fungsi test
  top-level (termasuk subtest).

Real daemon test bersifat opt-in dan dikecualikan dari build normal oleh build
tag `integration`:

```bash
# Hanya kompilasi/skip tanpa env:
go test -tags=integration ./internal/docker -run TestRealDockerDaemonIntegration -count=1

# Uji koneksi/negosiasi API terhadap daemon nyata:
DOCKSHIFT_DOCKER_INTEGRATION=1 \
  go test -tags=integration ./internal/docker -run TestRealDockerDaemonIntegration -count=1

# Uji pull + lifecycle container (memakai image yang tersedia/ingin ditarik):
DOCKSHIFT_DOCKER_INTEGRATION=1 \
DOCKSHIFT_DOCKER_INTEGRATION_IMAGE=nginx:1.25 \
  go test -tags=integration ./internal/docker -run TestRealDockerDaemonIntegration -count=1
```

`make check`, `go test ./...`, dan `go test -race ./...` tidak memerlukan
Docker daemon.

---

## 10. Keamanan

- **Credential registry** tidak pernah ditulis ke log, error, atau URL;
  `RegistryAuth.String()`/`GoString()` meredaksi password/identity token/
  registry token. Auth hanya dikirim ke daemon lewat header
  `X-Registry-Auth`.
- **Env container** tidak pernah dirender oleh `CreateContainerRequest.String()`
  (hanya jumlah entri), tidak dimasukkan ke `ContainerInfo`, dan tidak
  dikembalikan oleh log/error adapter. Pemanggil tetap harus berhati-hati agar
  tidak menaruh secret pada label container atau pesan log aplikasi.
- **Ownership** ditegakkan sebelum start/stop/remove/logs/inspect; container
  non-owned tidak pernah disentuh. Nama deterministik dan label identitas
  mencegah reuse container milik deployment lain.
- **Validasi input** dilakukan sebelum API Docker: image reference, container
  ref, nama/identitas, env, labels (prefix `dockshift.` dicadangkan), port/IP,
  mount path, restart policy.
- **Timeout & cancellation** diterapkan pada setiap operasi; response/stream
  ditutup; log memakai memori terbatas; stream log tidak diakumulasi tanpa
  batas.
- **Isolasi server:** tidak ada perubahan yang memberi `dockshift-server` akses
  ke Docker socket. Hanya package agent `internal/docker` yang memakai SDK.

---

## 11. Keterbatasan yang Diketahui

- Adapter belum di-wire ke `cmd/dockshift-agent` atau `TaskProcessor`; runtime
  Phase 4.1 tetap memakai placeholder. Orkestrasi deployment adalah Phase
  berikutnya.
- Tidak ada healthcheck aktif, Caddy/traffic switching, cleanup otomatis,
  rollback execution, retry scheduler, atau background worker.
- TLS untuk host `https://` memakai konfigurasi default SDK; `Config` belum
  menyediakan opsi CA custom, client certificate/mTLS, atau `DOCKER_TLS_VERIFY`
  style. Host `tcp://` memakai perilaku default SDK.
- `StreamContainerLogs` tidak memberlakukan batas total `MaxBytes` (streaming
  berkelanjutan, misalnya `Follow`), tetapi memakai buffer konstan; gunakan
  `ContainerLogs` bila membutuhkan hasil terbatas di memori.
- `RequestTimeout` juga membatasi durasi `Follow` log; untuk streaming lebih
  lama, panggil dengan konfigurasi timeout yang sesuai dan hormati context.
- `RemoveContainer` tidak memaksa container running dan tidak menghapus volume;
  pemanggil harus stop terlebih dahulu.
- Ownership berbasis label dapat dipalsukan oleh pihak yang sudah memiliki akses
  Docker socket; keamanan host/socket tetap menjadi batas kepercayaan utama.
- `ContainerInfo` memuat labels container; jangan menaruh secret pada label.
- Negosiasi API version mengikuti daemon yang terhubung; tidak ada pinning versi
  API tertentu.
- Tidak ada manajemen registry (login/logout/token refresh) atau verifikasi
  digest/image signature; pull hanya meneruskan image reference dan auth ke
  daemon.
