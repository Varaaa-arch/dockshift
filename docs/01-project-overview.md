# 1. Project Foundation — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** [2026-12-23]

---

## Project Overview

**DockShift** adalah *self-hosted deployment and operations control plane* *open source* untuk beban kerja berbasis *container* (Docker), yang dirancang ringan, modular, dan terpisah antara *control plane* (`dockshift-server`) dan *execution agent* (`dockshift-agent`).

* **Konsep Utama:** Memisahkan lapisan manajemen/API/dashboard (`dockshift-server`) dari lapisan eksekusi Docker Engine (`dockshift-agent`), dengan inti yang ringkas dan modul tambahan yang bersifat opsional.
* **Alur Kerja Singkat:**
  1. Pengguna mendaftarkan *project*, *image*, *health check*, dan *environment/secret* melalui dashboard atau CLI (`dockshift`).
  2. *Deployment* dipicu (manual, webhook, atau CI/CD) dan tercatat mengikuti *state machine* (`queued` → `pulling` → `starting` → `healthcheck` → `active` / `failed` / `rolled_back`).
  3. `dockshift-agent` menarik *image*, menjalankan *container* baru, memverifikasi *health check*, mengatur *routing*/HTTPS, dan mendukung *rollback* ke versi sebelumnya yang sehat.

---

## Problem Statement

Mengelola *deployment* dan operasional aplikasi di server *self-hosted* / VPS sering menghadapi dua masalah utama:

1. **Alur terfragmentasi & rawan salah:** Proses *pull image*, *restart container*, pengecekan *health/log*, pengaturan *reverse proxy*/SSL, dan *rollback* masih sering bergantung pada perintah SSH atau skrip manual yang terpisah-pisah.
2. **Terlalu berat untuk skala kecil-menengah:** Solusi *all-in-one* sering menyalakan banyak layanan pendukung sekaligus (database berat, *queue* eksternal, atau *stack observability* penuh) sehingga membebani VPS dengan sumber daya terbatas.

---

## Project Objectives

* Menyediakan alur *deployment container* yang terstruktur dengan *state machine* yang jelas dan riwayat rilis yang dapat ditelusuri.
* Menyediakan mekanisme *rollback* cepat (via CLI maupun dashboard) ketika rilis baru bermasalah.
* Memisahkan akses Docker Engine ke *agent* khusus agar *control plane* tidak perlu me-*mount* Docker *socket* secara langsung.
* Menjaga *footprint* inti tetap ringan agar nyaman dijalankan di *single node* pada tahap awal sebelum berkembang ke *multi-node*.

---

## Vision & Mission

* **Vision:** [Tuliskan visi jangka panjang proyek, misalnya: Menjadi *control plane* *self-hosted* untuk *container* yang ringan, transparan, dan dapat diandalkan dari *single VPS* hingga infrastruktur *multi-node*.]
* **Mission:** [Tuliskan misi pengembangan, misalnya: Membangun *core* *deployment* dan *rollback* yang hemat sumber daya, memisahkan *control plane* dan *agent* secara jelas, serta menyediakan CLI/API yang konsisten tanpa memaksa aktivasi modul berat di awal.]

---

## Target Audience

* **Solo Developer & Indie Maker:** Mengelola beberapa aplikasi/layanan di VPS pribadi dan membutuhkan alur *deploy* serta *rollback* yang rapi tanpa *overhead* besar.
* **Backend / DevOps Engineer:** Membutuhkan *control plane* *self-hosted* ringan untuk *staging*, *internal apps*, atau *sandbox*.
* **Tim Kecil:** Ingin menstandarkan proses rilis *container* tanpa kompleksitas orkestrasi skala besar sejak awal.

---

## User Personas

### Persona 1: [Nama Persona, mis. Raka] — [Peran, mis. Indie Full-Stack Developer]
* **Konteks & Lingkungan:** [Mengelola beberapa aplikasi berbasis Docker di 1–2 VPS dengan RAM terbatas.]
* **Kebutuhan (*Goals*):** [*Deploy* cepat, *health check* sebelum trafik dialihkan, *log* mudah diakses, dan *rollback* instan saat rilis bermasalah.]
* **Hambatan (*Pain Points*):** [Langkah *deploy* manual yang merepotkan atau *tool* yang terlalu berat untuk spesifikasi server kecil.]
* **Perilaku:** [Mengutamakan *setup* ringkas, dokumentasi jelas, dan alur kerja yang bisa diotomatisasi.]

### Persona 2: [Nama Persona, mis. Nadia] — [Peran, mis. Backend / DevOps Engineer]
* **Konteks & Lingkungan:** [Terbiasa dengan Docker, *reverse proxy*, *health check*, dan *pipeline* CI/CD.]
* **Kebutuhan (*Goals*):** [*State* *deployment* yang jelas, pemisahan *control plane* dan *agent*, serta CLI yang mudah dipanggil dari *script* atau CI/CD.]
* **Hambatan (*Pain Points*):** [Perilaku *deploy* yang tidak konsisten, akses Docker *socket* yang kurang terisolasi, atau sulit melacak versi terakhir yang sehat.]
* **Perilaku:** [Memperhatikan *error handling*, *idempotency*, dan kejelasan status gagal/sukses.]

---

## Value Proposition

* **Inti Ringan (*Lightweight Core*):** Dirancang agar tetap hemat memori dan mudah dijalankan tanpa menyalakan banyak layanan tambahan secara paksa.
* **Pemisahan *Control Plane* & *Agent*:** Mengisolasi komunikasi API/dashboard dari eksekusi Docker Engine serta memberi jalur pengembangan menuju *multi-node*.
* **Fokus pada Rilis & *Rollback*:** Mengutamakan kejelasan status *deployment*, *health check*, dan pemulihan cepat ke versi sebelumnya.

---

## Project Scope

### In Scope
* `dockshift-server`: REST API, autentikasi, manajemen *project* & *environment/secret*, pencatatan *state* *deployment*, dan antarmuka web.
* `dockshift-agent`: Eksekusi *container* via Docker Engine, *health check*, *rollback*, *log streaming*, dan integrasi *reverse proxy*.
* `dockshift` CLI: Perintah utama untuk memicu *deploy*, *rollback*, melihat status, dan membaca *log*.
* Pengembangan bertahap dari *single-node* menuju otomasi (*webhook*/notifikasi), *backup*, dan *multi-node*.

### Out of Scope (Fase Inti)
* Menjadi pengganti penuh Kubernetes atau sistem orkestrasi *cluster* berskala besar.
* Mewajibkan *full observability stack* aktif pada instalasi dasar.
* *Build source code* menjadi *image* di dalam *control plane* pada fase awal (fokus pada *image-based deployment*).

---

## Project Limitations

* **Sumber Daya & Waktu:** Pengembangan dilakukan bertahap sehingga fitur per fase perlu dijaga agar tidak melebar (*scope creep*).
* **Topologi Awal:** Fokus awal berada pada stabilitas *single-node* sebelum *high availability* dan *multi-node* matang.
* **Keamanan Host:** Keamanan operasional tetap bergantung pada konfigurasi host/Docker Engine, perlindungan *secret*, dan pembatasan akses jaringan.

---

## Success Criteria

* **Fungsional:** Pengguna dapat mengonfigurasi *project*, menjalankan *deploy* dengan *health check*, memantau *log*, dan melakukan *rollback* ke versi sebelumnya dengan lancar.
* **Efisiensi & Keandalan:** Layanan berjalan stabil di lingkungan uji/VPS target dengan transisi *state* *deployment* dan *error handling* yang akurat.
* **Kualitas Kode:** *Test* dan pemeriksaan otomatis berjalan hijau di CI untuk perubahan inti.

---

## Definition of Done

Suatu *item* pekerjaan dianggap **Done** jika memenuhi seluruh kriteria berikut:

* [ ] Implementasi sesuai spesifikasi dan tidak menyisakan *placeholder* kritis pada alur utama.
* [ ] Lolos *lint*, *type/static check*, serta *unit*/*integration test* yang relevan.
* [ ] *Error state* dan *edge case* (seperti gagal *pull* atau gagal *health check*) tertangani dengan jelas.
* [ ] Tidak ada *secret*, *credential*, atau data sensitif yang masuk ke repositori.
* [ ] Dokumentasi atau catatan konfigurasi terkait sudah diperbarui dan diuji secara nyata.
