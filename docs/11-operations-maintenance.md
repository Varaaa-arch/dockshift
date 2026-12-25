# 11. Operations & Maintenance — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## SLA / SLO / SLI

| Indikator / Target | Definisi & Pengukuran | Target / Catatan |
| :--- | :--- | :--- |
| **SLI (Service Level Indicator)** | `[Ketersediaan endpoint control plane, keberhasilan/durasi transisi state deployment, dan tingkat keberhasilan health check.]` | `[Diukur dari log, status state machine, dan pengecekan kesehatan.]` |
| **SLO (Service Level Objective)** | `[Target internal keandalan layanan dan respons sistem pada kondisi operasi normal.]` | `[Mis. % uptime control plane & % deploy sehat per periode; sesuaikan dengan kebutuhan tim.]` |
| **SLA (Service Level Agreement)** | `[Komitmen tingkat layanan bila diterapkan untuk pengguna/tim internal atau eksternal.]` | `[Opsional / sesuaikan dengan kebijakan operasional self-hosted.]` |

---

## Incident Response Plan

1. **Deteksi & Triage:** `[Identifikasi gangguan (control plane tidak responsif, agent offline/heartbeat putus, deploy gagal berulang, atau routing proxy bermasalah) dan tentukan tingkat dampaknya.]`
2. **Mitigasi Cepat:** `[Amankan layanan aktif: lakukan rollback ke versi sehat terakhir, hentikan container bermasalah, atau pulihkan proses/service dockshift-server / dockshift-agent.]`
3. **Diagnosis & Root Cause:** `[Periksa log deployment/container, status Docker Engine & Caddy, serta kondisi database SQLite WAL.]`
4. **Pemulihan & Verifikasi:** `[Pastikan state deployment kembali normal, health check lulus, dan trafik berjalan sesuai tujuan.]`
5. **Post-Mortem:** `[Catat kronologi, penyebab utama, dampak, dan tindakan pencegahan agar masalah serupa tidak berulang.]`

---

## Error Handling Strategy

* **Konsistensi Error API & CLI:** `[Kembalikan kode status HTTP yang tepat, pesan error terstruktur yang aman (tanpa membocorkan secret atau stack internal sensitif), serta exit code yang jelas pada CLI.]`
* **State Machine & Retry:** `[Catat error_message pada deployment yang gagal, validasi transisi state agar tidak terjadi status inkonsisten, dan gunakan Idempotency-Key untuk mencegah efek ganda saat retry.]`
* **Perlindungan Layanan Lama:** `[Jika deployment baru gagal saat pull atau health check, pertahankan container versi lama tetap melayani trafik hingga masalah ditangani.]`

---

## Backup Schedule

| Jenis Data | Frekuensi | Metode / Lokasi Penyimpanan | Catatan Retensi |
| :--- | :--- | :--- | :--- |
| **Database SQLite WAL** | `[Harian (atau lebih sering sesuai aktivitas)]` | `[Backup konsisten SQLite ke volume/folder cadangan atau object storage kompatibel S3]` | `[Simpan beberapa snapshot harian/mingguan sesuai kapasitas.]` |
| **Konfigurasi & Master Key Host** | `[Saat ada perubahan atau terjadwal]` | `[Simpan di lokasi aman terpisah dari database/repo dengan izin terbatas]` | `[Pastikan secret/master key tidak bocor ke log atau repo.]` |
| **Data Persisten Aplikasi** | `[Berkala sesuai kebutuhan project]` | `[Volume/snapshot host atau storage terkelola]` | `[Sesuaikan dengan kebutuhan data tiap project.]` |

---

## Recovery Time Objective (RTO)

* **Target RTO:** `[Durasi maksimal yang dapat diterima untuk mengembalikan layanan/project kembali aktif setelah gangguan atau kegagalan.]`
* **Skenario & Estimasi:**
  * `[Rollback aplikasi ke rilis sehat sebelumnya: estimasi menit singkat via UI atau dockshift rollback.]`
  * `[Pemulihan control plane / node dari backup: bergantung ukuran data, pull image, dan verifikasi health check.]`

---

## Recovery Point Objective (RPO)

* **Target RPO:** `[Batas maksimal kehilangan data yang dapat diterima diukur dari waktu terjadinya insiden hingga titik backup/pencatatan terakhir.]`
* **Catatan Konsistensi:** `[Sesuaikan jadwal backup database SQLite WAL dan pencatatan konfigurasi project/deployment dengan toleransi kehilangan data yang diinginkan.]`

---

## Versioning Strategy

* **Versi Rilis DockShift:** `[Gunakan Semantic Versioning (SemVer, mis. vMAJOR.MINOR.PATCH) untuk binary/image dockshift-server, dockshift-agent, dan dockshift CLI.]`
* **Versi API:** `[Gunakan prefix versi pada endpoint REST API (mis. /api/v1/...) agar perubahan kontrak dapat dikelola secara terukur.]`
* **Kompatibilitas Server & Agent:** `[Catat kompatibilitas versi antara dockshift-server dan dockshift-agent saat melakukan pembaruan.]`

---

## Update & Patch Management

* **Pembaruan Komponen DockShift:** `[Uji rilis baru di lingkungan staging/uji terlebih dahulu, lalu perbarui dockshift-server dan dockshift-agent secara terencana.]`
* **Security Patch & Base Image:** `[Terapkan patch keamanan OS, Docker Engine, Caddy, dependensi Go/frontend, serta image aplikasi secara rutin—prioritaskan kerentanan kritikal/tinggi.]`

---

## Maintenance Schedule

* **Jadwal Pemeliharaan Rutin:** `[Tetapkan jendela waktu pemeliharaan (mis. di luar jam sibuk) untuk migrasi besar, rotasi kredensial, pembersihan image/log lama, dan uji restore backup.]`
* **Pemberitahuan:** `[Informasikan jadwal pemeliharaan atau potensi gangguan singkat kepada pengguna/tim terkait sebelumnya.]`

---

## Technical Debt Management

* **Pencatatan Technical Debt:** `[Catat kompromi teknis, shortcut MVP, atau area yang perlu direfaktor di issue tracker / dokumentasi dengan konteks dampak dan prioritas.]`
* **Prioritisasi & Penyelesaian:** `[Alokasikan waktu secara berkala pada tiap iterasi/milestone untuk melunasi technical debt yang berdampak pada stabilitas, keamanan, atau kemudahan pengembangan.]`

---

## System Health Monitoring

* **Komponen yang Dipantau:**
  * **`dockshift-server`:** `[Ketersediaan API, akses database SQLite WAL, dan pemrosesan antrean/state.]`
  * **`dockshift-agent`:** `[Status online/heartbeat node, konektivitas ke control plane dan Docker Engine, serta pembaruan konfigurasi Caddy.]`
  * **Host & Workload:** `[Penggunaan CPU, RAM, disk, status container, dan hasil health check HTTP/TCP.]`

---

## Capacity Planning

* **Faktor Pertumbuhan:** `[Jumlah project aktif, frekuensi deploy/rollback, ukuran image container, volume log/riwayat deployment, dan jumlah node.]`
* **Langkah Kapasitas:** `[Pantau tren penggunaan resource disk/memori/CPU secara berkala; bersihkan/arsipkan log & image lama, batasi konkurensi operasi berat, atau tambah kapasitas/node saat mendekati batas.]`
