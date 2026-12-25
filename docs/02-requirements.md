# 2. Product & Requirements — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Functional Requirements

Daftar fungsi dan kemampuan wajib yang harus dimiliki sistem:

* **FR-01 — Manajemen Akun & Akses:** Mendukung autentikasi pengguna (JWT/token) serta pengelolaan *paired token* untuk autentikasi aman antara `dockshift-server` dan `dockshift-agent`.
* **FR-02 — Manajemen Project & Konfigurasi:** Membuat, membaca, mengubah, dan menghapus *project* dengan atribut *image registry & tag*, port aplikasi, *domain/routing* (opsional/fase lanjutan), konfigurasi *health check* (HTTP/TCP), serta *environment variable* dan *secret* terenkripsi.
* **FR-03 — Deployment & State Machine:** Memicu *deployment* (melalui dashboard, CLI, atau *webhook*) serta mencatat transisi status (`queued` → `pulling` → `starting` → `healthcheck` → `active` / `failed` / `rolled_back`).
* **FR-04 — Health Check sebelum Traffic Switch:** `dockshift-agent` wajib memverifikasi *health check* pada *container* baru sebelum mengalihkan trafik atau menandainya sebagai `active`.
* **FR-05 — Rollback Versi:** Mendukung *manual rollback* ke versi *deployment* sehat (`active`) sebelumnya melalui dashboard maupun CLI (`dockshift rollback`), serta *auto-rollback* saat gagal *health check*/*crash* pada fase lanjutan.
* **FR-06 — Log & Status Runtime:** Menampilkan status *container* terkini, riwayat *deployment*, dan *log* aplikasi maupun proses *deploy*.
* **FR-07 — CLI (`dockshift`):** Menyediakan perintah `deploy`, `rollback`, `status`, dan `logs` dengan dukungan flag `--dry-run` serta format *output* yang ramah untuk skrip dan *pipeline* CI/CD.
* **FR-08 — Otomasi & Notifikasi (Fase Lanjutan):** Menerima *webhook* Git/registry untuk pemicu *deploy* otomatis dan mengirim notifikasi status ke Discord/Telegram.

---

## Non-Functional Requirements

Standar kualitas yang harus dipenuhi sistem:

| Kategori | Standar / Kebutuhan |
| :--- | :--- |
| **Performa & Efisiensi Resource** | *Control plane* dan *agent* ringan agar nyaman berjalan pada VPS berspesifikasi kecil; pencatatan *state* menggunakan SQLite dalam mode **WAL** (`Write-Ahead Logging`) secara *default*. |
| **Keamanan Data & Secret** | Nilai *secret*/*env* sensitif dienkripsi saat disimpan (*at rest* menggunakan AES-256-GCM) dan tidak muncul dalam bentuk *plain text* pada respons API standar maupun *log*. |
| **Isolasi Runtime** | Akses Docker *socket* diisolasi hanya di `dockshift-agent`, sedangkan `dockshift-server` (API & dashboard) tidak me-*mount* Docker *socket* secara langsung. |
| **Reliabilitas & Idempotency** | Kegagalan *pull image* atau *health check* pada rilis baru tidak menjatuhkan *container* aktif yang sedang melayani trafik; komunikasi *server ↔ agent* terautentikasi dan mendukung *idempotency key*. |
| **Maintainability & Portabilitas** | Pemisahan kode yang jelas antar-komponen (*server*, *agent*, *CLI*, *UI*), mudah dikompilasi menjadi *binary*, dan memiliki pengujian otomatis (*CI*) pada alur kritis. |

---

## Core Features

Fitur utama yang menjadi inti produk DockShift:

* **Single-Node Deployment & Health Check:** Menarik *image* container, menyalakan *container* baru, dan memverifikasi *health check* sebelum dianggap aktif.
* **Manual Rollback:** Mengembalikan aplikasi ke *image* sehat terakhir dengan cepat saat rilis baru bermasalah (via dashboard atau CLI).
* **Project, Env & Secret Management:** Mengatur konfigurasi aplikasi serta *environment variable* dan *secret* terenkripsi per *project*.
* **Deployment State Tracking & History:** Menyimpan catatan setiap percobaan *deploy*, transisi *state*, waktu eksekusi, status akhir, dan alasan kegagalan.
* **Web Dashboard & CLI Dasar:** Kontrol *project*, pemicu *deploy/rollback*, dan pemantauan status serta *log*.

---

## Supporting Features

Fitur pendukung yang melengkapi fungsi utama secara bertahap:

* **Dynamic Reverse Proxy & Auto-HTTPS (Caddy):** Pemetaan domain ke *container* aktif dan sertifikat TLS otomatis (Let's Encrypt).
* **Git/Registry Webhook & Notifikasi:** Pemicu *deploy* otomatis saat *image* baru tersedia serta notifikasi status ke Discord atau Telegram.
* **Real-Time Log Streaming:** *Stream* log container dan proses *deploy* secara langsung (WebSocket/SSE atau CLI).
* **Auto-Rollback & Cleanup:** *Rollback* otomatis saat *health check*/*crash* gagal dan pembersihan *image* lama yang tidak terpakai.
* **Backup & Observability Opsional:** *Backup* database/konfigurasi ke penyimpanan kompatibel S3 serta modul *metrics/log* tambahan di luar *core*.

---

## User Stories

| ID | Sebagai... | Saya ingin... | Agar... |
| :--- | :--- | :--- | :--- |
| **US-01** | Developer | mendaftarkan *project* dan *secret* terenkripsi lalu menjalankan *deploy* dengan *health check* | aplikasi baru hanya menerima trafik jika benar-benar sehat. |
| **US-02** | Developer | melakukan *rollback* ke versi sehat sebelumnya dalam satu langkah saat rilis baru bermasalah | *downtime* dan dampak gangguan dapat ditekan seminimal mungkin. |
| **US-03** | DevOps Engineer | memicu `dockshift deploy` dan `dockshift rollback` dari CLI dengan opsi `--dry-run` | alur rilis *image* bisa diotomatisasi di *pipeline* CI/CD atau skrip. |
| **US-04** | Operator Server | `dockshift-server` tidak me-*mount* Docker *socket* secara langsung | risiko keamanan pada *control plane* lebih terisolasi. |
| **US-05** | Operator Server | melihat riwayat *deployment*, status *state machine*, dan *log* dalam satu tempat | proses *troubleshooting* saat rilis gagal menjadi lebih cepat dan jelas. |

---

## User Journey

1. **Onboarding & Setup:** Pengguna menjalankan `dockshift-server` dan `dockshift-agent`, melakukan *pairing* aman menggunakan token, lalu login ke dashboard atau mengautentikasi CLI.
2. **Konfigurasi Project:** Pengguna membuat *project* baru, mengisi nama *image* & tag, port, konfigurasi *health check*, serta *environment variable*/*secret*.
3. **Deployment Pertama:** Pengguna memicu *deploy* (manual, CLI, atau *webhook*), memantau transisi *state* hingga `active`, lalu mengecek *log* dan status *container*.
4. **Penanganan Insiden / Rollback:** Saat rilis baru gagal *health check* atau bermasalah di lapangan, pengguna memeriksa detail kegagalan dan memicu *rollback* ke versi sehat sebelumnya.
5. **Pengembangan Operasional:** Pengguna mengaktifkan domain/HTTPS via Caddy, *webhook* CI/CD, notifikasi Discord/Telegram, atau *backup* ke S3 sesuai kebutuhan.

---

## User Flow

### 1. Alur Deployment
`Trigger (UI / CLI / Webhook)` → Validasi input & *idempotency key* → Catat status `queued` → `dockshift-agent` menjalankan `pulling` → `starting` (*container* baru) → `healthcheck` →
* **Jika lolos:** Alihkan trafik ke *container* baru → Hentikan *container* lama secara halus → Set status `active`.
* **Jika gagal:** Pertahankan *container* lama tetap aktif → Hentikan/bersihkan *container* baru → Set status `failed`.

### 2. Alur Manual Rollback
`Pilih project & target rilis sehat sebelumnya` → Validasi target rilis → Buat *task rollback* → Pastikan *image* target tersedia → Jalankan *container* target & cek kesehatan → Alihkan trafik kembali → Perbarui status `rolled_back` / rilis aktif.

---

## Use Case Diagram

### Diagram Interaksi (Mermaid)

```mermaid
flowchart LR
    Dev["Developer / DevOps"]
    CI["CI/CD / Webhook"]
    Agent["dockshift-agent"]
    Docker["Docker Engine"]
    Proxy["Caddy Proxy"]

    subgraph Server["dockshift-server"]
        UC1["Auth & Node Pairing"]
        UC2["Project & Secret Env"]
        UC3["Trigger & Track Deploy"]
        UC4["Trigger Rollback"]
        UC5["Logs & History"]
    end

    Dev --> UC1
    Dev --> UC2
    Dev --> UC3
    Dev --> UC4
    Dev --> UC5
    CI --> UC3

    UC3 --> Agent
    UC4 --> Agent
    UC5 --> Agent
    Agent --> Docker
    Agent --> Proxy

```


## MVP Definition

Versi minimum **DockShift** yang sudah memiliki nilai nyata dan dapat digunakan di 1 VPS:

* [ ] `dockshift-server` dan `dockshift-agent` terhubung dengan autentikasi *paired token*.
* [ ] CRUD *project* serta manajemen *environment variable* dan *secret* terenkripsi.
* [ ] *State machine deployment* berbasis Docker *image* (`queued` → `pulling` → `starting` → `healthcheck` → `active` / `failed`) lengkap dengan *health check*.
* [ ] *Manual rollback* ke rilis sehat terakhir melalui web dashboard maupun CLI (`dockshift rollback`).
* [ ] Web dashboard dasar dan tampilan *log* serta riwayat *deployment*.

---

## Feature Prioritization

| Prioritas | Fitur / Komponen | Urgensi | Dampak | Kompleksitas | Fase |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **P0 (MVP)** | Auth, Node Pairing, Project & Encrypted Env, Deploy + Health Check, Manual Rollback, CLI & UI Dasar | Sangat Tinggi | Sangat Tinggi | Sedang | Phase 1 |
| **P1** | Caddy Auto-Routing/HTTPS, Git/Registry Webhook, Live Log Stream, Notifikasi Discord/Telegram | Tinggi | Tinggi | Sedang | Phase 2 |
| **P2** | Auto-Rollback saat gagal *health check*, Audit Log & RBAC, Backup ke S3, Image Auto-Prune | Sedang | Tinggi | Sedang–Tinggi | Phase 3 |
| **P3** | Multi-Node Agent Management, Dukungan PostgreSQL, Zero-Downtime Self-Upgrade, Observability Opsional | Menengah | Tinggi (Jangka Panjang) | Tinggi | Phase 4 |

---

## Future Features & Expansion

* **Multi-Node Agent Orchestration:** Mengelola banyak VPS/agent dari satu `dockshift-server` dengan pemilihan *node* per *project*.
* **Canary / Blue-Green Traffic Shifting:** Pengalihan trafik bertahap dan kebijakan *auto-rollback* yang lebih terukur.
* **Observability & Backup Opsional:** Profil modul tambahan untuk *metrics/log* serta jadwal *backup/restore* terotomasi ke penyimpanan kompatibel S3.
* **RBAC & Audit Trail Tim:** Pemisahan peran (*admin*, *deployer*, *viewer*) dan riwayat perubahan konfigurasi maupun rilis yang lengkap.

---

## Acceptance Criteria

| ID | Fitur / Skenario | Kondisi Penerimaan (Acceptance Criteria) |
| :--- | :--- | :--- |
| **AC-01** | **Deploy Sukses** | Saat *image* valid dan *health check* lulus dalam batas waktu yang ditentukan, *deployment* berpindah ke `active`, aplikasi baru melayani trafik, dan riwayat rilis tersimpan lengkap. |
| **AC-02** | **Deploy Gagal Tanpa Downtime** | Saat *image* gagal di-*pull* atau *health check* gagal, status berakhir di `failed`, versi lama tetap berjalan normal tanpa memutus trafik aktif, dan detail *error* tercatat jelas. |
| **AC-03** | **Manual Rollback** | Saat pengguna memicu *rollback* ke rilis sehat sebelumnya, sistem mengembalikan aplikasi ke *image* target, memverifikasi kondisinya, dan mencatat hasil *rollback* pada riwayat. |
| **AC-04** | **Keamanan Secret & Socket** | Nilai *secret* tidak tampil dalam bentuk *plain text* pada respons API standar maupun *log*, dan `dockshift-server` berjalan tanpa akses langsung ke Docker *socket*. |
| **AC-05** | **CLI & Dry-Run** | Perintah `dockshift deploy` dan `dockshift rollback` mendukung `--dry-run` untuk pratinjau aksi tanpa mengubah *state* runtime serta mengembalikan *exit code* yang jelas saat sukses atau gagal. |
