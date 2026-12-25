# 12. Business Strategy — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Business Model

DockShift dirancang sebagai platform DevOps *self-hosted* berbasis *image deployment* dan *state-machine tracking* yang berjalan di atas infrastruktur milik pengguna sendiri. Nilai ekonomi utamanya hadir melalui efisiensi waktu *deployment* dan *rollback*, pengurangan *overhead* operasional pada *server* ringan, serta pemisahan antara *control plane* (`dockshift-server`) dan *execution agent* (`dockshift-agent`).

---

## Pricing Strategy

Model harga diarahkan berbasis tingkatan kebutuhan operasional dan jumlah *node* terkelola:
* **Community / Self-Hosted Core:** Cocok untuk *developer* individu atau proyek awal dengan kebutuhan *deployment* dasar dan manajemen *single-node*.
* **Pro / Team:** Ditujukan untuk tim kecil-menengah yang membutuhkan pengelolaan multi-tim/role lebih lengkap, riwayat *audit* lebih panjang, dan dukungan rilis/pembaruan terkelola.
* **Enterprise / Custom:** Disesuaikan untuk organisasi dengan kebutuhan *multi-node* skala besar, kebijakan kepatuhan khusus, dan *Service Level Agreement* (SLA) terdedikasi.

---

## Cost Estimation

Komponen biaya pengembangan dan operasional mencakup:
* **Pengembangan:** Waktu rekayasa Go (`dockshift-server`, `dockshift-agent`, `dockshift` CLI), *frontend* React + Vite + Tailwind CSS + shadcn/ui, pengujian otomatis, dan pemeliharaan dokumentasi.
* **Operasional:** Biaya *server* VPS/host untuk lingkungan pengembangan, pengujian/staging, serta *registry* dan penyimpanan *backup* pendukung.

---

## Infrastructure Cost Analysis

Karena DockShift bersifat *self-hosted* dan menggunakan SQLite dalam mode WAL sebagai basis data utama di tahap awal:
* **Server & Compute:** Dapat berjalan pada VPS berukuran kecil hingga menengah karena *binary* Go hemat memori dan tidak mensyaratkan *runtime* Node.js maupun *database server* terpisah di produksi.
* **Database & Storage:** Biaya penyimpanan berfokus pada ruang disk persisten untuk SQLite WAL, volume aplikasi, *log*, dan *image* Docker.
* **Bandwidth & Cloud:** Trafik jaringan utama berasal dari *pull image* dari *container registry*, trafik aplikasi pengguna melalui Caddy, dan sinkronisasi status/*log* antar-*server* dan *agent*.

---

## Monetization Strategy

Pendapatan dapat dikembangkan melalui:
* Lisensi berbayar atau paket berlangganan untuk fitur kolaborasi tim, manajemen *multi-node* lanjutan, dan *audit/compliance*.
* Layanan *managed support*, konsultasi migrasi/setup *self-hosted*, atau paket instalasi khusus untuk perusahaan.

---

## Competitor Analysis

Alternatif di ranah *self-hosted* PaaS / deployment tools meliputi *open-source* PaaS berbasis Docker/Compose, *container orchestration* penuh, atau skrip CI/CD kustom:
* **PaaS berbasis Compose/Buildpack:** Sering menyertakan banyak fitur bawaan yang menambah kompleksitas dan konsumsi *resource* pada *server* kecil.
* **Orchestrator Penuh:** Memberikan skalabilitas tinggi, tetapi terlalu berat untuk tim kecil atau *single-node* yang mengutamakan kesederhanaan.
* **Skrip Deployment Manual:** Murah di awal, namun rawan inkonsistensi *state*, *rollback* lambat, dan minim visibilitas riwayat *deployment*.

---

## Product Positioning

DockShift diposisikan sebagai platform *deployment* dan *rollback* *self-hosted* yang **ringan, eksplisit, dan terkendali**—menggabungkan kecepatan *image-based deployment*, kejelasan *state machine*, isolasi akses Docker *socket* melalui *agent*, serta kemudahan penggunaan lewat Web UI *embedded* dan CLI.

---

## Market Research

Target pengguna utama mencakup *indie developer*, *startup* tahap awal, agensi/konsultan teknis, dan tim *engineering* internal yang mengelola aplikasi di VPS atau *bare metal* sendiri tanpa ingin bergantung penuh pada PaaS mahal atau *setup* orkestrasi yang rumit.

---

## Scalability Strategy

* **Teknis:** Mempertahankan arsitektur modular pada `dockshift-server`, memisahkan *repository layer* agar opsi basis data lain dapat ditambahkan di masa depan, serta mendukung penambahan *execution node* melalui `dockshift-agent`.
* **Bisnis:** Memperkenalkan fitur bernilai tambah secara bertahap seiring pertumbuhan basis pengguna dari *single-node* ke penggunaan tim dan *multi-node*.

---

## Licensing & Legal Considerations

* Seluruh *library* pihak ketiga (Go *modules*, paket *frontend*, Docker SDK, Caddy) harus diperiksa kompatibilitas lisensinya sebelum distribusi rilis.
* Kredensial, *secret* terenkripsi (`AES-256-GCM`), dan data operasional pengguna tetap berada di lingkungan host pengguna dengan kebijakan privasi serta pembatasan pencatatan data sensitif yang jelas.

---

## Customer Support Strategy

* **Dokumentasi Mandiri:** Menyediakan dokumentasi arsitektur, panduan instalasi, referensi CLI (`--dry-run`, `deploy`, `rollback`, `status`, `logs`), dan *troubleshooting* yang jelas.
* **Kanal Bantuan:** Menggunakan *issue tracker* / diskusi repositori untuk pelaporan *bug* dan masukan fitur, serta jalur dukungan langsung sesuai tingkatan paket layanan.

---

## Product Growth Strategy

* **Onboarding Cepat:** Mempermudah *setup* awal melalui *binary* tunggal dengan *embedded* Web UI, alur *node pairing* yang ringkas, dan dukungan `--dry-run` di CLI.
* **Loop Penggunaan Berulang:** Mendorong adopsi melalui integrasi *webhook* CI/CD, *rollback* cepat saat rilis bermasalah, dan ekspansi dari satu *project*/*node* ke seluruh layanan tim.
