# 4. Technology Stack — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Ringkasan Stack

| Kategori | Teknologi Pilihan | Peran Utama |
| :--- | :--- | :--- |
| **Programming Languages** | Go, TypeScript, SQL | Backend/Agent/CLI (Go), Web UI (TS), Skema & Migrasi (SQL) |
| **Frontend Framework** | React + Vite (SPA), Tailwind CSS, shadcn/ui | Dashboard web statis yang di-`embed` ke binary server |
| **Backend Framework** | Go `net/http` + **`go-chi/chi`** | REST API, middleware auth/logging, dan serving SPA |
| **Database / DBMS** | SQLite (WAL mode) — *opsional: PostgreSQL* | Penyimpanan state deployment, project, node, dan secret terenkripsi |
| **Cache & Message Broker** | In-memory queue / Go channels | Antrean tugas ringan tanpa dependensi eksternal di single-node |
| **API Technology** | REST API (JSON over HTTPS) + SSE | Komunikasi UI/CLI/Webhook ↔ Server dan sinkronisasi Agent |
| **Auth & Authorization** | JWT / Bearer Token + `X-Agent-Token` | Autentikasi user/CLI dan paired token per node |
| **Infrastructure** | Linux VPS, Docker Engine, Caddy | Runtime container dan reverse proxy/Auto-HTTPS |
| **DevOps Tools** | Docker, GHCR/Docker Hub, GitHub Actions, `dockshift` CLI | CI/CD build/release, distribusi image, dan eksekusi deploy/rollback |

---

## Programming Languages

* **Go:** Bahasa utama untuk `dockshift-server`, `dockshift-agent`, dan `dockshift` CLI (single binary, hemat memori, konkurensi kuat).
* **TypeScript:** Bahasa utama untuk Web Dashboard agar kontrak tipe API dan komponen UI lebih aman.
* **SQL:** Untuk skema, migrasi berversi, dan query data state/project/deployment.

---

## Frontend Framework

* **React + Vite (SPA):** Dibuild menjadi asset statis ringan dan di-`embed` ke binary `dockshift-server` via `embed.FS` (tanpa runtime Node.js di server produksi).
* **Tailwind CSS + shadcn/ui:** Komponen UI bersih dan cepat diiterasi untuk manajemen project, env/secret, status deployment, dan log.

---

## Backend Framework

* **Go Standard Library (`net/http`) + `go-chi/chi`:** Dipilih sebagai router utama karena:
  * 100% idiomatik `http.Handler` / `http.HandlerFunc` standar Go.
  * Dependency minimal dan ringan, selaras dengan prinsip *lightweight core*.
  * Bersih untuk middleware (`Logger`, `Recoverer`, `Timeout`, `RealIP`), streaming log (SSE), serta serving *embedded* React SPA via `http.FileServer(http.FS(...))`.

---

## Database / DBMS

* **SQLite (mode WAL — `PRAGMA journal_mode=WAL;`):** Database default untuk instalasi single-node tanpa perlu layanan database terpisah.
* **PostgreSQL (Fase Lanjutan):** Opsi database eksternal lewat lapisan repository jika beban tulis multi-node meningkat.

---

## Cache & Message Broker

* **In-Memory Queue / Go Channels (MVP):** Menangani antrean task deployment ringan di dalam proses tanpa menambah RAM untuk Redis/broker eksternal.
* **External Broker / Redis (Opsional / Fase Lanjutan):** Hanya ditambahkan jika arsitektur berkembang ke *distributed worker* skala besar.

---

## API Technology

* **REST API (JSON over HTTPS):** Standar komunikasi antara Web UI, CLI, Webhook CI/CD, dan `dockshift-server`.
* **SSE (Server-Sent Events) / Chunked Stream:** Untuk streaming log deployment dan status container secara ringan lewat `net/http` + `chi`.
* **Idempotency:** Mendukung header `Idempotency-Key` pada endpoint pemicu deploy/rollback.

---

## Authentication & Authorization

* **JWT / Bearer Token & API Token:** Autentikasi sesi dashboard dan perintah CLI/CI.
* **Paired Node Token (`X-Agent-Token`):** Kredensial khusus per node untuk komunikasi `dockshift-agent` ↔ `dockshift-server`.
* **RBAC (Bertahap):** Dimulai dari autentikasi dasar, lalu diperluas ke role (*admin*, *deployer*, *viewer*) pada fase lanjutan.

---

## Infrastructure

* **Linux VPS / Bare Metal:** Host utama untuk control plane dan execution node.
* **Docker Engine:** Runtime container di node eksekusi yang dikelola `dockshift-agent` via Docker Go SDK.
* **Caddy:** Reverse proxy untuk routing domain dinamis dan sertifikat TLS otomatis (Let's Encrypt).
* **Persistent Storage:** Volume lokal untuk file SQLite WAL, konfigurasi, dan data persisten container.

---

## Cloud / Hosting Provider

* **Self-Hosted / Cloud-Agnostic:** Bebas dijalankan di Hetzner, DigitalOcean, Vultr, Linode, AWS EC2, atau server *on-premise* yang mendukung Linux dan Docker Engine.

---

## DevOps Tools

* **Container Registry:** GHCR, Docker Hub, atau private registry untuk distribusi image.
* **GitHub Actions:** CI/CD untuk `go vet`, `go test`, build binary/image rilis DockShift, serta pemicu deploy aplikasi pengguna.
* **`dockshift` CLI:** Perintah `deploy`, `rollback`, `status`, dan `logs` dengan flag `--dry-run` serta `--json`.

---

## Monitoring & Observability Tools

* **Structured Logging & State History:** Pencatatan transisi state machine (`queued` → `pulling` → `starting` → `healthcheck` → `active` / `failed` / `rolled_back`) dan error langsung di database/log DockShift.
* **Health Checks (HTTP / TCP):** Verifikasi kesehatan container baru sebelum pengalihan trafik.
* **Observability Eksternal (Opsional):** Prometheus/Grafana/Loki hanya diaktifkan sebagai profil tambahan di luar core.

---

## Development Tools

* **IDE / Editor:** VS Code atau GoLand (dukungan Go, TypeScript/React, SQL).
* **Toolchain:** Go compiler, Node.js/pnpm (untuk build frontend), `make` / task runner, Git, Docker CLI lokal.
* **Quality & Testing:** `go test`, `go vet`, `golangci-lint`, dan TypeScript/ESLint checker.

---

## Third-Party Services

* **Container Registry (GHCR / Docker Hub / Private Registry):** Penyimpanan image aplikasi.
* **Let's Encrypt (via Caddy):** Penerbitan dan perpanjangan SSL/TLS otomatis.
* **Notification Webhooks (Discord / Telegram — Opsional):** Notifikasi status deploy, gagal, atau rollback.
* **S3-Compatible Object Storage (Opsional):** Penyimpanan backup database dan konfigurasi pada fase lanjutan.
