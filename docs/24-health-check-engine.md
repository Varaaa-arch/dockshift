# 24. Health Check Engine — DockShift

> Status: Diimplementasikan pada Phase 4.4 (`feat/health-check-engine`)
> Scope: HTTP/TCP probe, retry/interval, agent integration, state reporting, lease safety, failure reporting
> Tanggal: 2027-01-02

## Ringkasan

Phase 4.4 menambah health check engine di agent untuk memastikan container BARU benar-benar siap sebelum dianggap healthy. Health check berjalan setelah container start dan identity dilaporkan. Container lama tidak dihentikan, tidak dihapus, dan tidak ada cutover/routing.

Lifecycle:

`queued -> pulling -> starting -> healthcheck -> healthy`
Failure: `healthcheck -> failed`

`healthy` berarti container baru lulus health check. `healthy` **bukan** active production container dan tidak memicu cutover.

## Komponen

- `internal/agent/healthcheck.go` — probe HTTP/TCP + runner retry/interval/timeout.
- `internal/agent/docker_processor.go` — integrasi pull/create/start/report/healthcheck/healthy/failed.
- `internal/docker/lifecycle.go` — `InspectContainer` expose `NetworkIPs` + `PublishedPorts` (sanitized) untuk resolusi target.
- `internal/deployment/state.go` + `transition.go` — tambah state `healthy` dan transisi valid.
- `internal/service/deployment_state.go` — menerima `healthy` dari agent, menyelesaikan task (tanpa cutover).
- `migrations/0011_deployment_healthy_state.*.sql` — rebuild schema CHECK untuk state `healthy` (deployments + deployment_events; tabel referensi direbuild untuk menjaga FK).

## HTTP checker

- `GET http://<resolved-target><http_path>`
- sukses hanya jika status == `http_expected_status`.
- timeout per-attempt via context deadline.
- error dibedakan: request/connection error, timeout, unexpected status.
- redirect tidak diikuti (`ErrUseLastResponse`).
- body dibaca terbatas lalu ditutup.

## TCP checker

- dial TCP ke target ter-resolve.
- sukses jika koneksi terbuka.
- koneksi selalu ditutup.
- timeout per-attempt via context deadline.

## Resolusi target probe

Target ditentukan dari Docker inspect container (bukan localhost asumtif):
1. IP jaringan container (`NetworkSettings.Networks[*].IPAddress`), dipilih deterministik (nama network terurut), skip loopback jika ada non-loopback.
2. Fallback: host port published untuk container port target (`PublishedPorts["<port>/tcp"]`) hanya jika bind host adalah alamat non-loopback eksplisit. Binding loopback/unspecified (`127.0.0.1`, `0.0.0.0`, `::`, kosong) tidak diasumsikan reachable dari agent (agent bisa berjalan di container lain).

Jika target tidak bisa diresolve => health check gagal dengan error jelas (tanpa asumsi localhost membabi buta).

## Retry / interval / timeout

- `timeout_seconds`: timeout per attempt.
- `interval_seconds`: tunggu antar attempt (context-aware sleep, tidak busy loop).
- `failure_threshold`: jumlah kegagalan berturut-turut sebelum gagal.
- sukses pada attempt mana pun menghentikan retry.
- context cancellation/deadline menghentikan proses.
- tidak ada infinite retry.

## Disabled healthcheck

`enabled=false` => probe di-skip secara eksplisit (`Skipped=true`), bukan failure. Processor tetap melaporkan `healthcheck` lalu `healthy` (deployment tidak menggantung).

## State reporting

- Setelah start sukses + identity reported (`starting`), agent report `healthcheck`.
- Probe berjalan.
- Sukses: report `healthy`.
- Gagal/threshold exceeded: report `failed` dengan `error_message` ter-sanitasi.
- Duplicate report/state conflict ditangani oleh service/state machine existing (idempotent/conflict sesuai aturan).
- `healthy` menyelesaikan task lease (Complete) tanpa cutover active pointer. Repository task Complete menerima deployment `healthy` atau `active`.

## Lease renewal

Runtime lease renewal loop tetap berjalan selama task diproses (`startLeaseRenewal` sampai session terminal/finished). Karena health check dijalankan di dalam `ProcessTask` (sebelum return), renewal tetap aktif selama probe. Report state `healthcheck` juga merenew lease di server. Cancellation menghentikan renewal.

## Failure reporting / redaction

Error message disanitasi (control chars, UTF-8, max length) dan nilai env var di-redact. Error membedakan HTTP/TCP connection/timeout/unexpected status, target unresolved, context cancellation, threshold exceeded. Secret/env tidak masuk error/log.

## Active container protection

- Processor/runtime tidak memiliki operasi stop/remove.
- Health check hanya inspect/probe; tidak menyentuh container lama.
- Tidak ada Caddy/routing/cutover/cleanup.

## Keterbatasan

- `healthy` belum memicu cutover/activation (Phase 4.5+).
- Down migration 0011 menghapus row `healthy` (jika ada) saat rollback schema.
- Probe target fallback ke published host port hanya jika IP container tidak tersedia; asumsi jaringan Docker standar.
- Belum ada endpoint/UI baru.
- Test coverage difokuskan pada unit/integration kritis; belum ada full e2e dengan Docker daemon nyata.
