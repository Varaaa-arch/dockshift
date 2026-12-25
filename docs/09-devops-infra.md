# 9. DevOps & Infrastructure — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Containerization (Docker)

* **Aplikasi Pengguna (Workload):** `[Dideploy sebagai Docker image dari container registry; dijalankan oleh dockshift-agent dengan konfigurasi port, env/secret, dan health check.]`
* **Komponen DockShift:** `[dockshift-server, dockshift-agent, dan dockshift CLI dapat didistribusikan sebagai binary Go atau container image sesuai kebutuhan host; akses Docker socket diisolasi pada node eksekusi agent.]`
* **Kebersihan Image & Volume:** `[Gunakan tag image yang jelas (hindari mengandalkan :latest tanpa versi), simpan data persisten pada named volume/bind mount terkelola, dan bersihkan image/container tidak terpakai secara berkala.]`

---

## Container Orchestration

* **Pendekatan Awal:** `[Single-node / multi-node Docker Engine yang dikelola langsung oleh dockshift-agent tanpa orchestrator berat seperti Kubernetes di fase awal.]`
* **Alasan & Batas:** `[Menjaga kompleksitas operasional dan footprint resource tetap rendah pada VPS self-hosted; evaluasi orkestrasi lebih lanjut hanya jika skala beban kerja benar-benar menuntutnya.]`

---

## CI/CD Pipeline

* **Build & Test (DockShift Repo):** `[Jalankan go vet, go test, build/lint frontend React + Vite, serta build binary/image rilis saat Pull Request dan tag rilis.]`
* **Deploy Aplikasi Pengguna:** `[Picu deployment baru melalui webhook CI/CD, API, atau perintah dockshift deploy setelah image aplikasi berhasil di-push ke registry.]`
* **Dry-Run & Exit Code:** `[Manfaatkan --dry-run untuk validasi awal bila diperlukan dan pastikan exit code CLI/API terpantau di pipeline.]`

---

## Infrastructure as Code (IaC)

* **Konfigurasi Deklaratif:** `[Simpan konfigurasi server, systemd service / compose / Caddyfile, skrip setup VPS, dan migrasi SQL di repositori Git.]`
* **Reproducibility:** `[Pastikan provisi node baru atau pembaruan konfigurasi dapat direproduksi secara konsisten tanpa perubahan manual yang tidak terdokumentasi.]`

---

## Reverse Proxy

* **Komponen Utama:** `[Caddy sebagai reverse proxy untuk meneruskan trafik domain ke container aplikasi yang sedang aktif.]`
* **Pembaruan Routing:** `[Perbarui route tujuan hanya setelah container baru lulus health check, lalu hentikan container lama agar transisi trafik tetap aman.]`

---

## SSL/TLS Configuration

* **Sertifikat Otomatis:** `[Aktifkan HTTPS/TLS otomatis melalui Caddy (mis. Let's Encrypt / ACME) untuk endpoint dashboard/API dan domain aplikasi pengguna.]`
* **Keamanan Koneksi:** `[Wajibkan koneksi terenkripsi pada komunikasi eksternal dan komunikasi antara dockshift-server dengan dockshift-agent.]`

---

## DNS Configuration

* **Record Domain:** `[Arahkan record A / AAAA domain utama control plane (dockshift-server) dan domain tiap project ke alamat IP publik VPS/node target.]`
* **Verifikasi Propagasi:** `[Pastikan resolusi DNS aktif sebelum mengandalkan penerbitan sertifikat TLS otomatis dan akses publik.]`

---

## Deployment Strategy

* **Strategi Utama:** `[Health-checked replacement / zero-downtime-style switch: tarik image baru -> jalankan container baru -> cek health check -> alihkan route proxy -> hentikan container lama.]`
* **Kegagalan & Rollback:** `[Jika pull atau health check gagal, tandai deployment sebagai failed tanpa menghentikan container lama; dukung rollback manual (dan auto-rollback pada fase lanjutan) ke rilis sehat terakhir.]`

---

## Database Migration Strategy

* **Migrasi Berversi:** `[Simpan skrip migrasi SQL berurutan (mis. up/down) dan jalankan secara terstruktur saat startup atau via perintah migrasi.]`
* **Keamanan Skema & SQLite WAL:** `[Aktifkan mode WAL pada SQLite, jaga kompatibilitas perubahan skema, dan lakukan backup database sebelum migrasi besar.]`

---

## Logging Infrastructure

* **Log Deployment & Container:** `[Kumpulkan log proses deployment dan output container melalui dockshift-agent ke dockshift-server / penyimpanan terkelola.]`
* **Log Sistem & Retensi:** `[Gunakan journald / file log terotasi di host dan terapkan retensi/pembersihan berkala agar disk tidak penuh; pastikan secret tidak tercatat dalam plain text.]`

---

## Metrics & Monitoring

* **Status Sistem & Node:** `[Pantau status online/heartbeat node, status state machine deployment, riwayat sukses/gagal, serta penggunaan CPU, RAM, dan disk host.]`
* **Health Check Aplikasi:** `[Pantau hasil pemeriksaan kesehatan HTTP/TCP container sebelum dan sesudah pengalihan trafik.]`

---

## Alerting System

* **Kondisi Pemicu Alert:** `[Deployment gagal (failed), rollback dijalankan, node offline/gagal heartbeat, atau resource host mendekati batas kritis.]`
* **Kanal Notifikasi:** `[Kirim notifikasi ke kanal yang dikonfigurasi (mis. webhook Discord/Telegram pada fase terkait) dengan informasi project, image tag, dan ringkasan error.]`

---

## Backup Strategy

* **Data yang Dicadangkan:** `[Database SQLite WAL (gunakan mekanisme backup aman agar konsisten), konfigurasi project/node, master key/konfigurasi host secara aman, serta data persisten penting.]`
* **Jadwal & Penyimpanan:** `[Jalankan backup terjadwal (mis. harian) dan simpan salinan di lokasi terpisah/aman (mis. storage kompatibel S3 atau penyimpanan cadangan terisolasi).]`

---

## Disaster Recovery

1. **Penilaian Dampak:** `[Identifikasi komponen terdampak: satu container project, satu node agent, atau seluruh control plane/host.]`
2. **Pemulihan Cepat Aplikasi:** `[Lakukan rollback ke image/deployment sehat terakhir pada project terdampak.]`
3. **Pemulihan Node / Control Plane:** `[Jika node atau host rusak, provisi ulang lingkungan, pasang/hubungkan kembali dockshift-agent atau pulihkan database & konfigurasi dari backup terbaru.]`
4. **Verifikasi Pasca-Insiden:** `[Pastikan health check lulus, routing proxy aktif, dan catat evaluasi/perbaikan agar tidak berulang.]`
