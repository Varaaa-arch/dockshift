# 23. Health Check Configuration — DockShift

> **Status:** Diimplementasikan pada Phase 4.4.1 (`dockshift-server` + contract package)
> **Project:** DockShift
> **Scope:** Kontrak konfigurasi health check, validasi, persistensi JSON, kompatibilitas legacy, dan pengiriman config ke agent
> **Tanggal:** 2027-01-02
> **Baseline:** branch `feat/health-check-engine` (setelah merge Phase 4.3 ke `main`)

Dokumen ini menjelaskan Phase 4.4.1: kontrak konfigurasi health check yang akan
dipakai Phase 4.4 berikutnya oleh agent untuk memeriksa kesiapan container baru.
Phase 4.4.1 **hanya** menambah model, validasi, persistensi, dan pengiriman
konfigurasi. Phase 4.4.1 **tidak** mengeksekusi health check.

## 1. Ruang Lingkup

Diimplementasikan:

- field `Healthcheck` pada `internal/containerconfig.Config`;
- validasi HTTP/TCP health check;
- parser/marshaller JSON ketat (`healthcheck_json`);
- resolusi kompatibilitas untuk project legacy;
- migrasi aditif `0010_health_check_configuration`;
- persistensi `projects.healthcheck_json`;
- health check config ikut dikirim dalam `config` task poll.

Di luar scope (Phase 4.4 berikutnya / phase lain):

- HTTP/TCP health checker;
- retry execution engine;
- Docker health status polling;
- transisi deployment ke `healthcheck`/`active` berdasarkan hasil probe;
- Caddy routing / traffic switch;
- cutover, cleanup container lama, rollback execution.

## 2. Schema Konfigurasi

`containerconfig.Healthcheck`:

```json
{
  "enabled": true,
  "type": "http",
  "timeout_seconds": 30,
  "interval_seconds": 10,
  "failure_threshold": 3,
  "http_path": "/health",
  "http_port": 8080,
  "http_expected_status": 200,
  "tcp_port": 0
}
```

Field:

| Field | Tipe | Arti |
|---|---|---|
| `enabled` | bool | Mengaktifkan health check. Jika `false`, field lain diabaikan dan tidak ada health check yang dijadwalkan. |
| `type` | string | `http` atau `tcp` (wajib saat enabled). |
| `timeout_seconds` | int | Timeout satu probe, detik, > 0 saat enabled. |
| `interval_seconds` | int | Interval antar probe, detik, > 0 saat enabled. |
| `failure_threshold` | int | Jumlah kegagalan berturut-turut sebelum dianggap gagal, > 0 saat enabled. |
| `http_path` | string | Path HTTP absolut (`/...`) untuk probe HTTP. |
| `http_port` | int | Port container target probe HTTP, 1..65535. |
| `http_expected_status` | int | Status HTTP yang dianggap sehat, 100..599. |
| `tcp_port` | int | Port container target probe TCP, 1..65535. |

`Config` sekarang memuat:

```json
{
  "image_repo": "ghcr.io/example/app",
  "env": [],
  "ports": [],
  "volumes": [],
  "cpu_limit_nano": 0,
  "memory_limit_bytes": 0,
  "healthcheck": { "...": "..." }
}
```

## 3. Validasi

Aturan:

- `enabled=false` selalu valid; field lain diabaikan.
- `enabled=true` membutuhkan `type` yang dikenal (`http` atau `tcp`).
- `timeout_seconds`, `interval_seconds`, `failure_threshold` harus positif.
- HTTP: `http_path` wajib, harus diawali `/`, tanpa whitespace/control char, panjang maksimal 2048; `http_port` valid 1..65535; `http_expected_status` 100..599.
- TCP: `tcp_port` valid 1..65535.
- JSON parsing ketat: object JSON, `DisallowUnknownFields`, menolak trailing JSON.
- Error memakai `containerconfig.ErrInvalidConfig` + `*ValidationError{Field,Reason}`.
- Error tidak menyertakan nilai environment variable/secret.

Contoh error field:

- `healthcheck.type`
- `healthcheck.timeout_seconds`
- `healthcheck.interval_seconds`
- `healthcheck.failure_threshold`
- `healthcheck.http_path`
- `healthcheck.http_port`
- `healthcheck.http_expected_status`
- `healthcheck.tcp_port`

## 4. Default / Disabled Behavior

- Konfigurasi disabled eksplisit (`enabled:false`) valid dan disimpan sebagai JSON kanonis.
- Project tanpa konfigurasi health check eksplisit (`healthcheck_json` kosong) tetap valid.
- Untuk project legacy yang punya `healthcheck_path` dan `healthcheck_timeout_sec`,
  `ResolveProjectHealthcheck` menurunkan health check HTTP enabled dengan default:
  - `type=http`
  - `timeout_seconds` = legacy `healthcheck_timeout_sec`
  - `interval_seconds` = 10
  - `failure_threshold` = 3
  - `http_path` = legacy `healthcheck_path`
  - `http_port` = legacy `container_port`
  - `http_expected_status` = 200
- Jika tidak ada config JSON eksplisit dan tidak ada legacy path/timeout yang
  bermakna, hasilnya disabled.
- Saat config JSON eksplisit disediakan, JSON tersebut menjadi sumber kebenaran.

## 5. Contoh

HTTP:

```json
{
  "enabled": true,
  "type": "http",
  "timeout_seconds": 30,
  "interval_seconds": 10,
  "failure_threshold": 3,
  "http_path": "/health",
  "http_port": 8080,
  "http_expected_status": 200,
  "tcp_port": 0
}
```

TCP:

```json
{
  "enabled": true,
  "type": "tcp",
  "timeout_seconds": 5,
  "interval_seconds": 2,
  "failure_threshold": 5,
  "http_path": "",
  "http_port": 0,
  "http_expected_status": 0,
  "tcp_port": 5432
}
```

Disabled:

```json
{
  "enabled": false,
  "type": "",
  "timeout_seconds": 0,
  "interval_seconds": 0,
  "failure_threshold": 0,
  "http_path": "",
  "http_port": 0,
  "http_expected_status": 0,
  "tcp_port": 0
}
```

## 6. Persistensi & Kompatibilitas

Migrasi aditif: `migrations/0010_health_check_configuration.up.sql`

- menambah `projects.healthcheck_json TEXT NOT NULL DEFAULT ''`.
- tidak mengubah data lama.
- tidak menyentuh migration lama.

Down migration menghapus kolom `healthcheck_json`.

Kompatibilitas:

- project lama tanpa kolom JSON health check sebelumnya tetap valid setelah migrasi (default `''`);
- konfigurasi deployment existing tidak berubah;
- endpoint/kontrak poll task tetap sama kecuali penambahan field `config.healthcheck` (additive);
- agent/runtime existing yang sudah memvalidasi `containerconfig.Config` tetap dapat menerima config karena field tervalidasi.

## 7. Batasan

- Belum ada eksekusi probe HTTP/TCP.
- Belum ada retry/scheduler health check.
- Belum ada transisi `starting -> healthcheck -> active` berdasarkan hasil probe.
- Belum ada integrasi Caddy/cutover/cleanup/rollback.
- `healthcheck_json` saat ini disimpan di project (bukan snapshot immutable per deployment). Keterbatasan snapshot konfigurasi historis deployment tetap ada seperti Phase 4.3.
