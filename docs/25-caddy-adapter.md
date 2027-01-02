# 25. Caddy Adapter & Routing Management — DockShift

> Status: Diimplementasikan (Phase 4.5, `feat/caddy-adapter`)
> Scope: Caddy Admin API client + route read/ensure/check (tanpa cutover orkestrasi)

## Tujuan

Menyediakan adapter pada agent untuk membaca, memvalidasi, membuat/memperbarui, dan memverifikasi route Caddy melalui Caddy Admin API. Phase ini tidak melakukan cutover deployment, tidak mengganti active pointer, tidak stop/remove container.

## Komponen

- `internal/caddy/client.go` — HTTP client Caddy Admin API (configurable URL/token, timeout, context cancel, error handling, redaction).
- `internal/caddy/route.go` — model route, validasi, ensure/check route by stable `@id`.
- `internal/caddy/route_test.go` — unit tests dengan `httptest`.

## Konfigurasi agent

Env (opsional, untuk endpoint Caddy):
- `DOCKSHIFT_CADDY_ADMIN_URL` — base URL Admin API (mis. `http://127.0.0.1:2019`).
- `DOCKSHIFT_CADDY_ADMIN_TOKEN` — bearer token opsional (tidak pernah di-log).

URL divalidasi (http/https, no credentials). Token direduksi di `Config.String()`.

## API Caddy yang digunakan

Caddy v2 Admin API (JSON config):
- `GET /config/...` / `GET /id/<id>` — baca config/route.
- `POST /config/apps/http/servers/<server>/routes` — tambah route (append) saat route belum ada.
- `PATCH /id/<id>` — update route yang sudah ada by stable `@id`.

Tidak menggunakan `/load` (menghindari overwrite full config). Tidak mengarang endpoint dry-run.

## Cara route dikelola

- Route DockShift diidentifikasi dengan `@id` stabil.
- `EnsureRoute`:
  1. Validasi desired route (id, server, host, upstream host:port).
  2. GET `/id/<id>`.
  3. Jika ada dan ekuivalen => no-op (idempotent).
  4. Jika ada tapi beda => PATCH `/id/<id>` lalu verify.
  5. Jika tidak ada => pastikan routes server ada, cek duplikat by @id, POST route baru, lalu verify.
- `CheckRoute` mengembalikan exists/match/actual upstreams/hosts untuk consistency check.

Route non-DockShift tidak diubah/dihapus.

## Validasi & safe update

- Validasi lokal sebelum request: host, upstream `host:port`, port range, id/server required.
- Caddy melakukan validasi saat apply config; error API diperlakukan gagal.
- Setelah apply sukses, adapter membaca ulang route dan memverifikasi actual == desired.
- Tidak ada full-config overwrite; scope perubahan terbatas pada route `@id`/append routes.
- Jika update gagal, route lama tidak dimutasi oleh adapter (request gagal; fake test membuktikan).

## Error handling

- Connection refused/timeout/cancel/network error => `ErrRequestFailed`.
- HTTP non-2xx => error dengan status (body disanitasi, truncated).
- Config/path invalid => `ErrInvalidConfig`/`ConfigError`.
- Route missing server/routes path => `ErrRouteNotFound`.
- Post-apply mismatch => `ErrConfigConflict`.

## Batasan

- Belum terintegrasi ke orkestrasi deployment/cutover (Phase 4.6).
- Tidak stop/remove container, tidak ubah active pointer.
- Asumsi struktur Caddy JSON umum (`apps.http.servers.<name>.routes`, reverse_proxy upstream dial). Struktur non-standar dapat butuh adaptasi.
- Belum ada mekanisme lock distributed untuk concurrent admin writes di luar Caddy.

## Testing

`internal/caddy/route_test.go` (httptest): read config, create route, preserve other routes, update idempotent, invalid upstream ditolak tanpa call API, apply failure tidak mutasi route existing, client invalid config, connection refused, cancel/timeout, consistency check.
