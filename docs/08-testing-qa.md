# 8. Testing & Quality Assurance — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Unit Testing

* **Cakupan Komponen:** `[Uji logika state machine deployment, validasi transisi status, enkripsi/dekripsi AES-256-GCM secret, generator/validator idempotency key, dan helper/komponen UI kritis secara terisolasi.]`
* **Isolation & Mocking:** `[Gunakan interface adapter untuk Docker client, health checker, proxy, dan repository agar unit test berjalan cepat tanpa bergantung pada daemon Docker eksternal.]`
* **Perintah / Tool:** `[go test ./... dan test runner frontend (mis. Vitest / Jest) untuk komponen & utility.]`

---

## Integration Testing

* **Cakupan Interaksi:** `[Uji query repository terhadap SQLite WAL (termasuk migrasi skema dan concurrency/locking dasar), alur polling & pelaporan state antara dockshift-server dan dockshift-agent, serta integrasi agent dengan Docker Engine lokal/test dan Caddy.]`
* **Skenario Utama:** `[Deploy sukses dengan health check lulus, health check gagal tanpa memutus container lama, serta rollback ke rilis sehat sebelumnya.]`
* **Pembersihan Lingkungan:** `[Pastikan container test, volume, dan file database sementara dibersihkan setelah pengujian selesai.]`

---

## API Testing

* **Endpoint & Kontrak:** `[Uji endpoint autentikasi, node pairing, CRUD project, manajemen env/secret, trigger deploy/rollback, pengambilan log, serta endpoint komunikasi agent.]`
* **Verifikasi Request & Response:** `[Periksa HTTP status code (200/201/202/400/401/403/404/409/429), struktur JSON, header Idempotency-Key, dan pastikan nilai secret tidak bocor pada response standar.]`

---

## End-to-End Testing

* **Alur Pengguna & Operator:** `[Uji alur menyeluruh dari login/pairing node -> pembuatan project & env -> trigger deploy via UI/CLI -> transisi state hingga active -> pengecekan log -> trigger rollback -> verifikasi status akhir.]`
* **CLI & `--dry-run`:** `[Uji perintah dockshift deploy, rollback, status, dan logs termasuk flag --dry-run (tanpa mengubah state runtime) dan exit code saat sukses maupun gagal.]`

---

## Performance Testing

* **Metrik Utama:** `[Latensi respons endpoint REST API inti, waktu pemrosesan transisi state, waktu startup/pull/healthcheck deployment, dan penggunaan CPU/RAM/disk pada VPS target.]`
* **Kondisi Uji:** `[Bandingkan performa pada beban normal vs. saat beberapa deployment atau streaming log berjalan bersamaan.]`

---

## Load Testing

* **Target Beban:** `[Simulasikan polling agent berkala, pembacaan status/log oleh banyak klien, serta antrean deployment berurutan dalam batas kapasitas target.]`
* **Indikator Sehat:** `[Tidak ada error tak terduga, tidak terjadi dead-lock/lock timeout berkepanjangan pada SQLite WAL, dan latensi tetap dalam batas wajar.]`

---

## Stress Testing

* **Batas Ekstrem:** `[Uji sistem saat terjadi lonjakan request, antrean deployment penuh, kegagalan pull image/health check berulang, atau keterbatasan resource memori/disk pada node.]`
* **Perilaku yang Diharapkan:** `[Sistem gagal secara terkontrol (graceful degradation / 429 / state failed dengan pesan error jelas) tanpa crash total atau korupnya data state.]`

---

## Security Testing

* **Pengujian Keamanan:** `[Uji penolakan akses tanpa token / token salah / scope salah, uji replay/retry dengan Idempotency-Key, uji input tidak valid/berbahaya, serta verifikasi masking secret di UI/API/log.]`
* **Pemindaian Statis & Dependensi:** `[Jalankan govulncheck, audit dependensi frontend, dan pemindaian secret sebelum merge atau rilis.]`

---

## Regression Testing

* **Strategi Regresi:** `[Jalankan suite unit & API/integration test secara otomatis di CI pada setiap Pull Request dan sebelum rilis tag baru.]`
* **Area Kritis Regresi:** `[State machine deployment, rollback, autentikasi user & agent, enkripsi/masking secret, dan kompatibilitas kontrak API.]`

---

## Test Coverage Target

| Modul / Area | Target Cakupan | Catatan |
| :--- | :--- | :--- |
| **State Machine & Domain Logic** | `[>= 80%]` | `[Prioritas tinggi pada transisi state, idempotency, dan rollback.]` |
| **Auth, Crypto & Validation** | `[>= 80%]` | `[Fokus pada enkripsi/dekripsi secret, auth middleware, dan validasi input.]` |
| **API Handler & Repository** | `[>= 70%]` | `[Kombinasi unit test dan integration test SQLite WAL.]` |
| **Web UI & CLI** | `[Sesuai alur kritis]` | `[Utamakan alur deploy, rollback, env masking, dan --dry-run.]` |

---

## QA Acceptance Criteria

* `[Seluruh unit, integration, dan API test utama lulus tanpa kegagalan.]`
* `[Skenario penerimaan MVP (deploy sukses, deploy gagal tanpa downtime, manual rollback, isolasi Docker socket & masking secret, serta CLI --dry-run) terverifikasi.]`
* `[Tidak ada bug severity Critical atau High yang terbuka tanpa mitigasi/keputusan resmi.]`
* `[Dokumentasi kontrak API, konfigurasi, dan cara menjalankan pengujian sudah sesuai dengan implementasi.]`

---

## Bug Tracking & Resolution

| Severity | Definisi | Target Penanganan |
| :--- | :--- | :--- |
| **Critical** | `[Sistem crash, kehilangan/korupsi data state, kebocoran secret, atau kegagalan isolasi keamanan utama.]` | `[Hentikan rilis; tangani segera sebagai prioritas tertinggi.]` |
| **High** | `[Fitur inti gagal (deploy/rollback/auth/healthcheck macet) tanpa workaround aman.]` | `[Selesaikan sebelum rilis fase/milestone terkait.]` |
| **Medium** | `[Masalah fungsional terbatas dengan workaround jelas atau isu tampilan/UX yang mengganggu.]` | `[Jadwalkan pada iterasi aktif atau rilis berikutnya.]` |
| **Low** | `[Kosmetik minor, typo, atau peningkatan kecil non-kritis.]` | `[Catat di backlog dan kerjakan saat ada slot.]` |
