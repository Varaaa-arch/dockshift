# 3. Technical Architecture — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Architecture Style

* **Gaya Arsitektur:** Modular Monolith pada Control Plane (`dockshift-server`) + Separated Execution Agent (`dockshift-agent`) + CLI (`dockshift`).
* **Alasan Pemilihan:** Memudahkan pengembangan dan pengujian awal di satu repositori terstruktur tanpa kompleksitas microservices berlebih, sekaligus mengisolasi akses Docker socket hanya ke agent di node eksekusi.
* **Pembagian Peran Utama:**
  * `dockshift-server` (Control Plane): REST API, autentikasi user dan agent, manajemen project serta secret/env terenkripsi, pencatatan state machine deployment, dan penyajian Web UI yang di-embed.
  * `dockshift-agent` (Execution Plane): Menarik image, menjalankan container baru, memverifikasi health check, mengatur routing Caddy, menghentikan container lama saat rilis sehat, serta melaporkan transisi state dan log.
  * `dockshift` (CLI): Klien baris perintah untuk memicu deploy dan rollback, mengecek status/riwayat/log, serta mendukung flag `--dry-run` dan `--json`.

---

## System Architecture Diagram

```mermaid
flowchart LR
    User["Developer / Admin"]
    CI["CI/CD / Webhook"]

    subgraph CP["Control Plane (dockshift-server)"]
        API["REST API + Auth"]
        UI["Embedded Web UI"]
        DB[("SQLite WAL")]
    end

    subgraph DP["Execution Plane (Node)"]
        Agent["dockshift-agent"]
        Docker["Docker Engine"]
        Proxy["Reverse Proxy (Caddy)"]
    end

    Registry["Container Registry"]

    User --> UI
    User --> API
    CI --> API
    API --> DB
    API <--> Agent
    Agent --> Docker
    Agent --> Proxy
    Docker <--> Registry

```

---

## Component Architecture

| Komponen | Tanggung Jawab Utama | Berinteraksi Dengan |
| --- | --- | --- |
| **`dockshift-server`** | Menyajikan REST API, autentikasi user dan node pairing, enkripsi secret (`AES-256-GCM`), pencatatan state machine deployment, dan serving Web UI statis (`embed.FS`). | SQLite WAL, `dockshift-agent`, CLI, Web UI, Webhook CI/CD |
| **`dockshift-agent`** | Mengambil/menerima tugas deploy dan rollback, pull image, menjalankan container baru, cek health check (HTTP/TCP), update route Caddy, stop container lama, dan mengirim status serta log. | `dockshift-server`, Docker Engine, Container Registry, Caddy |
| **`dockshift` CLI** | Memicu deploy dan rollback, melihat status/riwayat/log, serta mendukung `--dry-run` dan `--json` untuk skrip atau CI/CD. | `dockshift-server` REST API |
| **Web UI** | Antarmuka pengguna (React + Vite + TypeScript) untuk mengelola project, env/secret, memicu deploy/rollback, dan memantau log serta status. | `dockshift-server` REST API / stream |
| **SQLite WAL** | Menyimpan data user, node, project, env terenkripsi, dan riwayat/state deployment. | `dockshift-server` |

---

## Database Architecture

* **Database Utama:** SQLite dalam mode **WAL (`PRAGMA journal_mode=WAL;`)** agar pembacaan status/riwayat dan penulisan state berjalan efisien pada single-node tanpa database eksternal terpisah.
* **Migrasi Skema:** Migrasi SQL berversi saat startup atau via perintah migrasi terstruktur.
* **Enkripsi Data Sensitif:** Nilai secret/env sensitif dienkripsi saat disimpan (at rest) menggunakan `AES-256-GCM` dengan nonce unik dan master key di luar database.
* **Rencana Skalabilitas Data:** Menggunakan lapisan repository terpisah dari service layer agar dukungan database lain (seperti PostgreSQL) dapat ditambahkan pada fase lanjutan.

---

## Entity Relationship Diagram (ERD)

```mermaid
erDiagram
    USERS {
        string id PK
        string email UK
        string password_hash
        string role
        datetime created_at
    }
    NODES {
        string id PK
        string name
        string agent_token_hash
        string status
        datetime last_seen_at
    }
    PROJECTS {
        string id PK
        string node_id FK
        string name UK
        string image_repo
        string default_tag
        int container_port
        string domain
        string healthcheck_path
        int healthcheck_timeout_sec
        datetime created_at
    }
    ENV_VARS {
        string id PK
        string project_id FK
        string key_name
        string value_encrypted
        string nonce
        boolean is_secret
    }
    DEPLOYMENTS {
        string id PK
        string project_id FK
        string image_tag
        string state
        string previous_deployment_id FK
        string idempotency_key UK
        string error_message
        datetime started_at
        datetime finished_at
    }

    NODES ||--o{ PROJECTS : hosts
    PROJECTS ||--o{ ENV_VARS : configures
    PROJECTS ||--o{ DEPLOYMENTS : tracks
    DEPLOYMENTS ||--o| DEPLOYMENTS : rolls_back_from

```

---

## API Architecture

* **Protokol & Format:** REST over HTTPS dengan payload JSON dan HTTP status code standar (`200`, `201`, `202`, `400`, `401`, `403`, `404`, `409`, `500`).
* **Autentikasi User / CLI:** Bearer token / JWT atau API token tervalidasi per sesi/akun.
* **Autentikasi Agent:** Paired token khusus per node melalui header `X-Agent-Token`.
* **Idempotency & Concurrency:** Mendukung `Idempotency-Key` pada endpoint pemicu deploy/rollback agar retry jaringan tidak membuat deployment ganda.

---

## API Contract & Specification

| Endpoint | Method | Auth | Request / Response Singkat |
| --- | --- | --- | --- |
| `/api/v1/auth/login` | `POST` | Public | Req: `{"email","password"}` -> `200` `{"access_token"}` |
| `/api/v1/nodes/pair` | `POST` | Admin | Req: `{"name"}` -> `201` `{"node_id","pair_token"}` |
| `/api/v1/projects` | `GET`, `POST` | User | `POST` Req: `{"name","node_id","image_repo","container_port"}` -> `201` |
| `/api/v1/projects/{id}/envs` | `GET`, `PUT` | User | `PUT` Req: `{"vars":[{"key":"...","value":"...","is_secret":true}]}` -> `200` |
| `/api/v1/projects/{id}/deployments` | `POST`, `GET` | User / CI | `POST` Req: `{"image_tag":"..."}` -> `202` `{"deployment_id","state":"queued"}` |
| `/api/v1/deployments/{id}/rollback` | `POST` | User | Req: `{"target_deployment_id":"..."}` -> `202` `{"deployment_id","state":"queued"}` |
| `/api/v1/deployments/{id}/logs` | `GET` | User | `200` log deployment dan container |
| `/api/v1/agent/tasks/poll` | `POST` | Agent | Req: `{"node_id","status"}` -> `200` task / `204` |
| `/api/v1/agent/deployments/{id}/state` | `POST` | Agent | Req: `{"state":"...","error_message":"..."}` -> `200` |

---

## Data Flow Diagram (DFD)

```mermaid
flowchart TD
    A["CLI / UI / Webhook"] -->|"1. Request Deploy + Idempotency Key"| B["dockshift-server API"]
    B -->|"2. Simpan State (queued) & Env Terenkripsi"| C[("SQLite WAL")]
    D["dockshift-agent"] -->|"3. Ambil Task & Konfigurasi"| B
    D -->|"4. Pull Image & Jalankan Container Baru"| E["Docker Engine"]
    D -->|"5. Jalankan Health Check"| E
    D -->|"6. Lapor Transisi State"| B
    D -->|"7. Update Routing & Stop Container Lama (Jika Sehat)"| F["Caddy Proxy"]
    D -->|"8. Lapor Final State & Logs"| B
    B -->|"9. Perbarui Riwayat & Error"| C

```

---

## Third-Party Integrations

* **Docker Engine:** Menjalankan container, memeriksa status/health, mengambil log, dan mengelola image/container lama via Docker Go SDK.
* **Container Registry:** Sumber image container (Docker Hub, GHCR, atau registry privat dengan kredensial terkelola).
* **Caddy:** Mengatur routing domain dan sertifikat TLS otomatis (Let's Encrypt) via Caddy Admin API.
* **CI/CD & Webhook:** Memicu deployment otomatis dari pipeline eksternal atau webhook.
* **Integrasi Tambahan (Opsional):** Webhook notifikasi (Discord/Telegram) dan object storage kompatibel S3 untuk backup.

---

## Design Patterns

* **State Machine Pattern:** Membatasi dan memvalidasi transisi status deployment (`queued` -> `pulling` -> `starting` -> `healthcheck` -> `active` / `failed` / `rolled_back`) agar hanya perpindahan status yang sah yang terjadi.
* **Repository Pattern:** Memisahkan akses data/database dari logika bisnis.
* **Adapter / Interface Pattern:** Membungkus integrasi eksternal (Docker, health check, Caddy proxy, notifier) agar mudah di-mock dan diuji.
* **Idempotent Command Pattern:** Menjaga operasi deploy/rollback tetap aman saat terjadi pengulangan request.

---

## Architecture Decision Records (ADR)

| ID | Keputusan | Alasan | Konsekuensi |
| --- | --- | --- | --- |
| **ADR-01** | Bahasa Go untuk Server, Agent, dan CLI | Binary tunggal, hemat memori, cocok untuk operasi konkuren dan CLI. | Perlu menjaga disiplin struktur modul Go dan error handling. |
| **ADR-02** | SQLite WAL mode sebagai DB awal | Tanpa dependensi DB eksternal di single-node, mudah di-setup. | Beban tulis multi-node tinggi ke depan perlu opsi DB lain. |
| **ADR-03** | Pemisahan Control Plane (`server`) dan Agent | Mengisolasi akses Docker socket dan mendukung arah multi-node. | Membutuhkan kontrak autentikasi dan sinkronisasi state antar-komponen. |
| **ADR-04** | Frontend statis di-embed ke binary server | Menghindari kebutuhan runtime Node.js terpisah untuk dashboard di server. | Perlu menyertakan build asset frontend saat kompilasi release. |

---

## Scalability Considerations

* **Skala Awal (Single-Node):** Batasi konkurensi deploy/pull, pertahankan footprint ringan, dan gunakan indeks query yang tepat pada tabel riwayat deployment.
* **Skala Menengah–Besar (Multi-Node & Pertumbuhan Data):** Tambahkan dukungan multi-agent per node, bersihkan/arsipkan log dan image lama secara berkala, serta pisahkan modul berat ke profil opsional.
