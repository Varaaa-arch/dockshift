# 13. Development Roadmap — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Phase 1 — Foundation

* **Project Initialization:** Menetapkan identitas proyek DockShift, pemisahan komponen (`dockshift-server`, `dockshift-agent`, `dockshift` CLI), dan struktur awal ruang kerja.
* **Problem & Requirement Analysis:** Merumuskan masalah *deployment* dan *rollback* pada *self-hosted* *single-node*/*multi-node* serta kebutuhan fungsional dan non-fungsional utama.
* **Project Specification:** Mendokumentasikan spesifikasi sistem, alur *state machine* *deployment*, kontrak API, dan keamanan secara menyeluruh.
* **Scope Definition:** Menetapkan batas fitur inti dan mencegah *scope creep* yang membebani *footprint* sistem.
* **MVP Planning:** Menentukan cakupan rilis minimum yang mencakup *image-based deployment*, *health check*, *rollback*, *secret/env* terenkripsi, *embedded* UI, dan CLI dasar.

---

## Phase 2 — Architecture & Design

* **System Architecture:** Merancang pola *modular monolith* pada `dockshift-server` (Go + `chi` + `embed.FS` + SQLite WAL) yang terpisah dari `dockshift-agent` (Docker Engine + Caddy) dan `dockshift` CLI.
* **Database Design:** Merancang skema tabel utama (`users`, `nodes`, `projects`, `env_vars`, `deployments`), relasi, indeks, serta penggunaan mode SQLite WAL.
* **API Design:** Menetapkan *endpoint* REST API, autentikasi *user* & *agent*, mekanisme `Idempotency-Key`, dan *streaming* *log*.
* **UI/UX Design:** Merancang tata letak dashboard React + Vite + Tailwind CSS + shadcn/ui untuk daftar *project*, status *deployment*, *log*, dan pengelolaan *env/secret*.
* **Security Architecture:** Merancang isolasi Docker *socket* pada *agent*, enkripsi `AES-256-GCM` untuk *secret*, autentikasi berbasis token, dan *masking* data sensitif.

---

## Phase 3 — Development Environment

* **Repository Setup:** Menyiapkan struktur *monorepo* (`cmd/`, `internal/`, `web/`, `migrations/`, `docs/`, `scripts/`) dan aturan *branching*/*PR*.
* **Development Environment:** Menyiapkan lingkungan pengembangan lokal dengan Go toolchain, Node.js/pnpm, Docker Engine, dan database SQLite lokal.
* **Tooling Configuration:** Mengonfigurasi *linter*, *formatter*, *test runner*, dan skrip otomatisasi *build* *frontend* + *binary* Go.
* **Coding Standards:** Menerapkan konvensi penamaan, pemisahan *layer* (`handler`, `service/state`, `repository`), dan standar dokumentasi.
* **Local Infrastructure:** Menyiapkan instance Docker lokal dan *registry*/*proxy* uji untuk memvalidasi interaksi `dockshift-agent`.

---

## Phase 4 — Core Development

* **Backend Development:** Membangun `dockshift-server` berbasis `go-chi/chi` dengan *handler* REST API, *middleware*, dan *state machine* *deployment*.
* **Frontend Development:** Membangun *web dashboard* React + Vite + TypeScript yang di-*embed* ke *binary* *server* via `embed.FS`.
* **Database Implementation:** Mengimplementasikan koneksi SQLite WAL, migrasi SQL berversi, dan *repository layer* untuk seluruh entitas.
* **Core Feature Implementation:** Membangun *node pairing*, manajemen *project* & *env/secret*, eksekusi *deploy* & *rollback* via *agent*, serta *command* CLI (`--dry-run`, `deploy`, `rollback`, `status`, `logs`).
* **Authentication & Authorization:** Mengimplementasikan *login*/*bearer token* untuk *user*/*CLI* serta *paired node token* (`X-Agent-Token`) untuk *agent*.

---

## Phase 5 — Integration

* **API Integration:** Menghubungkan *frontend* SPA dan *CLI* ke *endpoint* REST API serta *log stream* `dockshift-server`.
* **External Service Integration:** Menghubungkan `dockshift-agent` dengan Docker Engine (Docker Go SDK), *container registry*, dan Caddy.
* **Data Flow Integration:** Memastikan alur data dari pemicu *deploy/rollback* hingga pencatatan *state* akhir dan riwayat *error* berjalan konsisten.
* **System Integration:** Menguji skenario lengkap *deploy* sehat, gagal *health check* tanpa memutus *container* lama, dan *rollback* ke versi sebelumnya.
* **Error Handling:** Menyelaraskan format *error* API, pesan kegagalan *state machine*, dan *exit code* CLI.

---

## Phase 6 — Testing & Hardening

* **Unit & Integration Testing:** Menguji *state machine*, enkripsi/dekripsi `AES-256-GCM`, validasi input, dan *repository* SQLite WAL.
* **End-to-End Testing:** Memvalidasi alur lengkap dari *login*/*pairing* hingga *deploy*, baca *log*, dan *rollback*.
* **Performance Testing:** Mengukur latensi API, durasi proses *deploy*, dan konsumsi CPU/RAM/disk pada lingkungan uji.
* **Security Assessment:** Memeriksa kontrol akses, *masking* *secret*, *rate limiting*, dan pemindaian kerentanan dependensi.
* **Bug Fixing:** Memperbaiki *bug* dan *edge case* yang ditemukan selama pengujian.
* **Code Quality Review:** Meninjau keterbacaan kode, batas modul, dan *technical debt* sebelum masuk ke tahap rilis.

---

## Phase 7 — Infrastructure & Deployment

* **Docker Configuration:** Menyiapkan konfigurasi *container*/*image* dan isolasi akses Docker *socket* pada *node* eksekusi.
* **CI/CD Implementation:** Mengotomatisasi *test*, *lint*, *build* *binary*/*image* rilis, dan pemicu *deploy* aplikasi.
* **Infrastructure Setup:** Menyiapkan VPS/host Linux, DNS, Caddy + TLS otomatis, dan penyimpanan persisten untuk SQLite WAL.
* **Staging Deployment:** Melakukan *deployment* uji ke lingkungan *staging* sebelum rilis ke *production*.
* **Production Deployment:** Merilis `dockshift-server`, `dockshift-agent`, dan `dockshift` CLI ke lingkungan *production*.

---

## Phase 8 — Production Readiness

* **Monitoring Setup:** Mengaktifkan pemantauan *heartbeat* *node*, status *deployment*, dan *resource* *host*.
* **Logging Setup:** Mengonfigurasi pengumpulan *log* *deployment*/*container* dan rotasi *log* *host* yang aman dari *secret*.
* **Alerting Setup:** Mengaktifkan notifikasi saat *deploy* gagal, *rollback* terjadi, atau *node* *offline*.
* **Backup & Recovery:** Memverifikasi jadwal *backup* SQLite WAL/konfigurasi serta prosedur *restore*.
* **Security Verification:** Melakukan pemeriksaan akhir konfigurasi TLS, izin file, kredensial, dan kontrol akses *production*.
* **Production Readiness Review:** Menjalankan *checklist* kelayakan rilis (*Go / No-Go*) sebelum peluncuran resmi.

---

## Phase 9 — Launch & Maintenance

* **Official Release:** Meluncurkan versi resmi DockShift beserta catatan rilis dan panduan penggunaan.
* **User Feedback Collection:** Mengumpulkan masukan pengguna terkait alur *deploy*, *rollback*, UI, dan CLI.
* **Bug Fixing:** Menangani *issue* dan *bug* pasca-rilis berdasarkan prioritas dampak.
* **Performance Optimization:** Mengoptimalkan *query*, pembersihan *log*/*image* lama, dan efisiensi *resource*.
* **Feature Improvements:** Mengembangkan fitur lanjutan secara bertahap (seperti dukungan *multi-node* lebih luas, *RBAC* lanjutan, atau integrasi tambahan).
* **Continuous Maintenance:** Melakukan *patch* keamanan, pembaruan dependensi, *backup* rutin, dan evaluasi *technical debt* berkelanjutan.
