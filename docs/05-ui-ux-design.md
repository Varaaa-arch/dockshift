# 5. UI/UX & Design — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server` Embedded Web UI)  
> **Last Updated:** 2026-12-23

---

## Design Principles

* **Clarity Over Decoration:** Utamakan kejelasan status *deployment* (`queued`, `pulling`, `starting`, `healthcheck`, `active`, `failed`, `rolled_back`), *error message*, dan *log* dibanding elemen dekoratif berlebihan.
* **Operator Speed & Low Friction:** Alur inti seperti memicu *deploy*, melihat *log* gagal, dan melakukan *rollback* harus bisa diakses dalam sedikit klik tanpa tersesat di menu berlapis.
* **Safe-by-Default Visuals:** Bedakan secara tegas aksi aman (cek status/baca *log*), aksi berisiko sedang (*trigger deploy*), dan aksi pemulihan/perubahan trafik (*rollback*, hapus *project*, rotasi *secret*).
* **Lightweight & Responsive UI:** Tampilan bersih, cepat dimuat sebagai *embedded* SPA, dan tetap nyaman dibaca di layar laptop maupun *viewport* lebih kecil saat memantau status darurat.

---

## Design System

| Elemen | Standar / Acuan | Catatan Implementasi |
| :--- | :--- | :--- |
| **Color Palette** | `[Netral gelap/terang + semantic status: success/active, warning/in-progress, destructive/failed, muted/rolled_back]` | Pastikan kontras warna teks dan *badge* status mudah dibedakan. |
| **Typography** | `[Sans-serif untuk UI/heading + monospace untuk image tag, path, env key, dan log]` | Gunakan *tabular numbers* untuk durasi, *timestamp*, dan port. |
| **Spacing & Layout** | `[Skala spacing Tailwind CSS (kelipatan 4px) + sidebar navigasi & area konten utama]` | Pertahankan *padding* konsisten pada *card*, tabel, dan panel *log*. |
| **Visual Elements** | `[Ikon garis konsisten, status badge, toast/alert, dan panel log monospace]` | Masking nilai *secret* secara *default* pada tampilan form/tabel. |

---

## Wireframes

### 1. Halaman Daftar Project & Status Node
```text
+-------------------------------------------------------------------+
| [Logo DockShift]   Nodes: 1 Online        [User Menu]     [+ New] |
+-----------------+-------------------------------------------------+
| Sidebar Nav     | Projects                                        |
| - Projects      | [Search project...]      [Filter: All / Active] |
| - Nodes         |-------------------------------------------------|
| - Deployments   | app-api       | node-vps-1 | active  | v1.4.2   |
| - Settings      |               | [Deploy] [Rollback] [Logs]      |
|                 | worker-queue  | node-vps-1 | failed  | v1.3.0   |
|                 |               | [Deploy] [Rollback] [Logs]      |
+-----------------+-------------------------------------------------+

```

### 2. Halaman Detail Project, Env/Secret & Deployment Log

```text
+-------------------------------------------------------------------+
| <- Back to Projects | app-api (v1.4.2 - active)     [Deploy] [Rollback]|
+-------------------------------------------------------------------+
| Tabs: [Overview] [Deployments & Logs] [Env & Secrets] [Healthcheck]|
|-------------------------------------------------------------------|
| Latest Deployment: #42 | State: active | Duration: 14s            |
| Image: ghcr.io/org/app:v1.4.2                                     |
|                                                                   |
| Deployment & Container Log (monospace)                            |
| pulling ghcr.io/org/app:v1.4.2...                      |
| starting container dockshift-app-api-42...             |
| healthcheck GET /health -> 200 OK                      |
| deployment active                                      |
+-------------------------------------------------------------------+

```

---

## High-Fidelity Mockups

* **Daftar Mockup / Referensi Visual:**
* `[Mockup 01 — Login & Node Pairing Screen]` — `[Link/path aset Figma atau screenshot]`
* `[Mockup 02 — Projects Dashboard & State Badges]` — `[Link/path aset Figma atau screenshot]`
* `[Mockup 03 — Project Detail, Env/Secret Masking & Live Log Viewer]` — `[Link/path aset Figma atau screenshot]`
* `[Mockup 04 — Rollback Confirmation Modal]` — `[Link/path aset Figma atau screenshot]`



---

## Responsive Design

| Breakpoint / Ukuran Layar | Adaptasi Tata Letak | Prioritas Konten |
| --- | --- | --- |
| **Desktop (`>= 1024px`)** | *Sidebar* tetap + tabel multi-kolom + panel *log* lebar. | Akses cepat ke daftar *project*, *state* aktif, *log*, dan tombol aksi. |
| **Tablet (`768px - 1023px`)** | *Sidebar* dapat diciutkan/ditoggle + tabel menyesuaikan kolom penting. | Status *deployment*, *health check*, dan pemicu *deploy/rollback*. |
| **Mobile (`< 768px`)** | Navigasi *drawer* + *card* ringkas menggantikan tabel lebar + *horizontal scroll* pada *log*. | Cek status cepat, baca *error* terakhir, dan eksekusi *rollback* darurat. |

---

## Accessibility

* **Kontras & Keterbacaan:** Penuhi rasio kontras teks yang memadai serta jangan mengandalkan warna saja untuk membedakan status *deployment* (sertakan label teks seperti `active`, `failed`, `rolled_back`).
* **Keyboard & Focus Navigation:** Pastikan seluruh tombol, *input*, *modal*, dan *tab* dapat dijangkau via *keyboard* dengan *focus ring* yang terlihat jelas.
* **Semantic HTML & ARIA:** Gunakan elemen HTML semantik, label form yang jelas, dan atribut status yang sesuai untuk *alert*/*error* serta *modal* konfirmasi.

---

## User Experience Flow

### 1. Menjalankan Deployment Baru dari UI

`Buka detail project` → `Klik Deploy (pilih/konfirmasi image tag)` → `Lihat state berubah (queued → pulling → starting → healthcheck)` → `Pantau log` → `Selesai (active atau failed dengan detail error)`.

### 2. Melakukan Rollback Saat Rilis Bermasalah

`Lihat status failed / masalah pada rilis aktif` → `Klik Rollback (pilih versi sehat sebelumnya)` → `Konfirmasi target rilis & dampak trafik` → `Pantau proses pemulihan` → `Verifikasi versi sehat kembali aktif`.

### 3. Mengelola Environment Variable & Secret

`Buka tab Env & Secrets` → `Tambah/ubah key & value (tandai sebagai secret bila sensitif)` → `Simpan` → `Nilai secret tetap disamarkan di UI`.

---

## Component Library

Dibangun di atas **React + TypeScript + Tailwind CSS + shadcn/ui** dengan komponen *reusable* berikut:

| Komponen | Kegunaan Utama |
| --- | --- |
| **`StatusBadge`** | Menampilkan status *deployment* dan *node* (`queued`, `pulling`, `starting`, `healthcheck`, `active`, `failed`, `rolled_back`, `online`/`offline`). |
| **`LogViewer`** | Menampilkan *log* *deploy* dan *container* dengan font *monospace*, *auto-scroll* opsional, *copy*, dan *filter* teks. |
| **`SecretInput`** | Input *key/value* untuk *environment variable* & *secret* dengan kontrol *mask/unmask* dan penanda *secret*. |
| **`ConfirmActionModal`** | Dialog konfirmasi untuk aksi penting seperti *rollback*, hapus *project*, atau *revoke* token *node*. |
| **`DataTable` / `EmptyState`** | Tabel riwayat *deployment*/*project* serta tampilan kosong saat belum ada data atau *node* belum terhubung. |

---

## Interaction Design

* **Feedback Instan:** Setiap aksi (`Deploy`, `Rollback`, simpan `Env`, *pair node*) langsung menampilkan *loading state* pada tombol dan *feedback* sukses/gagal yang jelas.
* **Pembaruan Status & Log:** Perbarui status *deployment* dan *log* secara berkala atau melalui *stream* tanpa membekukan interaksi halaman.
* **Pencegahan Kesalahan Aksi:** Tampilkan informasi versi tujuan sebelum *rollback* dieksekusi dan cegah *double-submit* saat *request* sedang berjalan.

---

## Prototype

* **Status Prototype:** `[Draft / Interactive Wireframe / Belum dibuat]`
* **Tautan / File:** `[Isi link Figma, Storybook, atau catatan prototype lokal jika ada]`
* **Skenario Uji Alur:**
1. `[Uji alur login, pairing node, dan pembuatan project]`
2. `[Uji alur trigger deploy, melihat transisi state, dan membaca log gagal]`
3. `[Uji alur manual rollback ke versi sehat sebelumnya]`
