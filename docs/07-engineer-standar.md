# 7. Development Strategy — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Development Methodology

* **Metode Kerja:** `[Iterative / Kanban dengan milestone fase (MVP -> Fase Lanjutan)]`
* **Alasan Pemilihan:** `[Cocok untuk pengembangan modular bertahap berbasis state machine dan kontrak antar-komponen tanpa seremoni berat di fase awal.]`
* **Siklus Iterasi & Rilis:** `[Pecah fitur menjadi task kecil yang dapat diuji; rilis tag/binary secara bertahap setelah kriteria penerimaan fase terpenuhi.]`

---

## Repository Structure

Struktur *monorepo* awal untuk memisahkan *control plane* (`dockshift-server`), *execution agent* (`dockshift-agent`), CLI (`dockshift`), dan *embedded* Web UI:

```text
dockshift/
├── cmd/
│   ├── server/              # Entrypoint binary dockshift-server (Go + chi + embed.FS)
│   ├── agent/               # Entrypoint binary dockshift-agent (Docker Engine + Caddy)
│   └── cli/                 # Entrypoint binary dockshift CLI (deploy, rollback, status, logs)
├── internal/
│   ├── auth/                # Login, JWT/bearer token, paired node token, middleware
│   ├── node/                # Manajemen node & pairing
│   ├── project/             # Konfigurasi project, healthcheck, env/secret terenkripsi
│   ├── deployment/          # State machine deployment, idempotency, rollback logic
│   ├── docker/              # Adapter Docker Go SDK (pull, run, inspect, stop, logs)
│   ├── proxy/               # Adapter Caddy / reverse proxy
│   ├── storage/             # SQLite WAL setup, migrasi SQL, implementasi repository
│   └── ui/                  # Embedded frontend assets (embed.FS)
├── web/                     # React + Vite + TypeScript + Tailwind + shadcn/ui SPA
├── migrations/              # File migrasi SQL berversi
├── docs/                    # Dokumentasi produk, arsitektur, stack, UI/UX, security, dev
├── scripts/                 # Helper build, test, dan dev environment lokal
├── go.mod
└── go.sum

```

---

## Git Branching Strategy

* **Branch Utama:**
* `main`: `[Selalu berisi kode stabil/siap rilis dan tag versi (mis. v0.1.0).]`
* `develop` *(opsional)*: `[Branch integrasi fitur sebelum masuk ke main.]`


* **Branch Kerja:**
* `feat/<nama-fitur>`: `[Pengembangan fitur baru, mis. feat/deployment-state-machine]`
* `fix/<deskripsi-bug>`: `[Perbaikan bug atau edge case, mis. fix/sqlite-wal-lock]`
* `chore/<tugas-teknis>`: `[Konfigurasi build, docs, linter, atau CI]`


* **Aturan Merge:** `[Gunakan Pull Request ke branch target dengan pemeriksaan CI dan review sebelum di-merge; hindari push langsung ke main.]`

---

## Coding Standards

* **Go (`dockshift-server`, `dockshift-agent`, `dockshift` CLI):**
* `[Format kode standar dengan gofmt, jalankan go vet dan golangci-lint.]`
* `[Gunakan error wrapping eksplisit (fmt.Errorf("...: %w", err)) dan kembalikan HTTP status/error payload yang konsisten.]`
* `[Pisahkan handler HTTP (chi), service/state logic, dan repository SQLite agar mudah di-unit test.]`


* **TypeScript / React (`web/`):**
* `[Aktifkan strict mode TypeScript, hindari any yang tidak perlu, dan pisahkan tipe data API dari komponen presentasi.]`
* `[Masking nilai secret secara default dan cegah double-submit pada aksi deploy/rollback.]`



---

## Naming Conventions

| Kategori | Aturan / Konvensi | Contoh |
| --- | --- | --- |
| **Package & Folder Go** | `[lowercase singular tanpa underscore/camelCase]` | `deployment`, `storage`, `docker`, `auth` |
| **File Go & SQL** | `[snake_case deskriptif]` | `state_machine.go`, `0001_init.up.sql` |
| **Exported Type / Interface / Func Go** | `[PascalCase jelas sesuai domain]` | `DeploymentState`, `DockerClient`, `TriggerDeploy` |
| **Komponen & Hook React** | `[PascalCase untuk komponen, camelCase dengan prefix use untuk hook]` | `LogViewer.tsx`, `StatusBadge.tsx`, `useDeployments.ts` |
| **Branch & Commit** | `[kebab-case untuk branch; conventional commits untuk pesan commit]` | `feat/node-pairing`, `feat(deployment): add healthcheck transition` |

---

## Documentation Standards

* **Format & Lokasi:** `[Simpan dokumentasi teknis dalam format Markdown (.md) di folder docs/ beserta diagram Mermaid bila relevan.]`
* **Sinkronisasi Perubahan:** `[Perbarui dokumen terkait (kontrak API, skema DB, alur state machine, atau ADR) setiap kali ada perubahan desain atau perilaku sistem.]`
* **Kejelasan:** `[Gunakan bahasa yang lugas, sertakan status dokumen serta tanggal pembaruan, dan hindari spesifikasi imajiner yang belum tervalidasi.]`

---

## Development Environment

* **Prasyarat Lokal:** `[Go toolchain, Node.js/pnpm untuk build web/, Docker Engine lokal untuk menguji agent, serta Git.]`
* **Menjalankan Backend & Embedded UI:**
1. `[Build asset frontend di web/ hingga menghasilkan dist/.]`
2. `[Jalankan migrasi / startup dockshift-server dengan konfigurasi lokal dan SQLite WAL.]`


* **Menjalankan Agent & CLI Lokal:** `[Jalankan dockshift-agent terhubung ke instance test/lokal dan uji perintah dockshift (--dry-run, deploy, rollback, status, logs).]`

---

## Environment Configuration

| Environment | Tujuan | Konfigurasi & Penyimpanan Utama |
| --- | --- | --- |
| **Development** | `[Pengembangan & debugging lokal]` | `[SQLite lokal, master encryption key dev, debug log aktif, tanpa ekspos publik.]` |
| **Staging / Test VPS** | `[Uji integrasi server + agent + Docker + Caddy]` | `[Isolasi data uji, paired token terpisah, uji skenario gagal healthcheck & rollback.]` |
| **Production** | `[Layanan aktif self-hosted]` | `[SQLite WAL pada volume persisten, master key di luar repo/DB, HTTPS/TLS, log aman dari secret.]` |

---

## Issue Tracking

* **Sistem Pelacakan:** `[GitHub Issues / Project Board (atau tracker tim yang dipakai)]`
* **Label & Klasifikasi:** `[Gunakan label tipe (bug, enhancement, chore), komponen (server, agent, cli, ui, docs), dan prioritas (P0, P1, P2, P3).]`
* **Kriteria Selesai (Definition of Done):** `[Kode terimplementasi, lolos test/lint relevan, tidak mengekspos secret, dan dokumentasi/kontrak terkait diperbarui.]`

---

## Code Review Strategy

* **Fokus Pemeriksaan:**
* `[Kebenaran logika state machine, idempotency, dan penanganan error/rollback.]`
* `[Keamanan: autentikasi/otorisasi, validasi input, enkripsi/masking secret, dan isolasi Docker socket.]`
* `[Keterbacaan kode, batas tanggung jawab antar-modul, dan cakupan pengujian.]`


* **Etika & Alur Review:** `[Berikan masukan spesifik dan konstruktif; selesaikan komentar kritikal sebelum merge.]`

---

## Pull Request Guidelines

* **Isi PR:** `[Sertakan ringkasan perubahan, tautan issue terkait, catatan migrasi/konfigurasi (jika ada), dan bukti pengujian (hasil go test / build / screenshot UI).]`
* **Ukuran PR:** `[Usahakan PR berukuran wajar dan terfokus pada satu fitur/perbaikan agar review cepat dan minim konflik.]`
* **Syarat Merge:** `[Semua check otomatis (build, lint, test) hijau dan minimal satu persetujuan reviewer terpenuhi.]`

---

## Dependency Management

* **Go (`go.mod` / `go.sum`):** `[Jaga dependensi tetap minimal; gunakan go mod tidy setelah menambah/menghapus paket dan tinjau pembaruan minor/patch secara berkala.]`
* **Frontend (`package.json` / lockfile):** `[Kunci versi lewat lockfile, hindari paket berat yang tidak dibutuhkan, dan audit kerentanan dependensi secara rutin.]`
* **Keamanan Dependensi:** `[Periksa kerentanan dependensi (mis. govulncheck dan audit paket frontend) sebelum rilis.]`
