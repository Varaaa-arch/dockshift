# 6. Security Engineering — DockShift

> **Status:** Draft  
> **Project:** DockShift (`dockshift-server`, `dockshift-agent`, `dockshift` CLI)  
> **Last Updated:** 2026-12-23

---

## Threat Modeling

| Aset Kritis | Ancaman / Vektor Serangan | Dampak | Mitigasi Utama |
| :--- | :--- | :--- | :--- |
| **Docker Socket & Container Runtime** | Akses tidak sah ke Docker daemon / *container escape* atau *image* berbahaya | Pengambilalihan *host* atau *downtime* layanan | Isolasi Docker *socket* hanya di `dockshift-agent`; tarik *image* dari *registry* tepercaya & batasi *privilege*. |
| **Secrets & Environment Variables** | Kebocoran kredensial, *token*, atau *secret* aplikasi lewat DB/API/log | Kompromi layanan aplikasi pengguna | Enkripsi *at rest* (`AES-256-GCM`), *masking* di API/UI/log, dan simpan *master key* di luar database. |
| **Control Plane API & Paired Agent Token** | *Brute-force*, pencurian *token*, atau *replay* perintah *deploy/rollback* | Eksekusi *deploy*/*rollback* ilegal atau gangguan status | Autentikasi ketat (`Bearer` token + `X-Agent-Token`), TLS/HTTPS, *rate limiting*, dan `Idempotency-Key`. |
| **Database SQLite WAL** | Akses baca/tulis langsung ke file database atau *corrupt state* | Kehilangan riwayat atau manipulasi *state* | Izin file sistem operasi ketat (`0600`/`0700`), mode WAL, dan *backup* terenkripsi. |

---

## Authentication Security

* **Autentikasi Pengguna & CLI:** `[Gunakan hashing password yang kuat (mis. Argon2id/bcrypt), token/JWT dengan masa berlaku terukur, serta rotasi/pencabutan token jika terkompromi.]`
* **Autentikasi Node (`dockshift-agent`):** `[Gunakan paired node token unik per agent (disimpan dalam bentuk hash di server, dikirim via header X-Agent-Token) dan validasi node sebelum memproses tugas.]`
* **Kebijakan Sesi & Kredensial:** `[Terapkan aturan panjang/kompleksitas kredensial, proteksi brute-force pada endpoint login, dan hindari penyimpanan token plain-text di log atau URL.]`

---

## Authorization (RBAC / ABAC)

* **Model Akses Awal:** `[Pisahkan akses publik/unauthenticated (login/webhook terverifikasi), user terautentikasi, dan node agent.]`
* **Pengembangan Role (RBAC):** `[Rencanakan peran seperti admin, deployer, dan viewer untuk membatasi manajemen node/user, pemicu deploy/rollback, serta akses baca log/status.]`
* **Prinsip Least Privilege:** `[Setiap komponen, token, dan proses hanya diberi hak akses minimum yang benar-benar diperlukan untuk menjalankan tugasnya.]`

---

## Input Validation & Sanitization

* **Validasi Payload & Parameter:** `[Validasi seluruh input API, CLI, dan webhook di sisi server (nama project, image repo/tag, port, path health check, domain, dan target rollback) sebelum diproses atau disimpan.]`
* **Pencegahan Injection & Path/Command Abuse:** `[Gunakan parameterized query pada SQL, hindari konkatenasi string mentah ke shell/perintah sistem, dan sanitasi karakter kontrol pada log/output.]`
* **Penolakan Input Tidak Valid:** `[Kembalikan HTTP status code yang jelas (mis. 400/422) dengan pesan error aman tanpa membocorkan detail internal sistem.]`

---

## Data Encryption

* **Encryption in Transit:** `[Wajibkan HTTPS/TLS untuk komunikasi eksternal (UI, CLI, webhook) dan komunikasi server ↔ agent; gunakan sertifikat valid (mis. Caddy/Let's Encrypt).]`
* **Encryption at Rest:** `[Enkripsi nilai secret dan variabel sensitif menggunakan AES-256-GCM dengan nonce acak per nilai sebelum disimpan ke SQLite.]`
* **Manajemen Kunci Enkripsi:** `[Simpan master encryption key melalui environment variable atau secret file terproteksi di host, bukan hardcode di source code atau repositori.]`

---

## Secrets Management

* **Penyimpanan & Akses Secret:** `[Simpan secret terenkripsi di database; dekripsi hanya saat dibutuhkan oleh alur pengiriman konfigurasi/runtime dan jangan kembalikan nilai plain-text pada GET API standar.]`
* **Redaksi Log & Respons:** `[Saring atau mask nilai secret dan token autentikasi agar tidak tercetak ke stdout, file log, atau respons error.]`
* **Rotasi & Pencabutan:** `[Sediakan mekanisme pembaruan nilai secret per project serta pencabutan/penggantian paired token node atau API token.]`

---

## OWASP Security Considerations

| Kategori Risiko | Penerapan di DockShift |
| :--- | :--- |
| **Broken Access Control** | Periksa otorisasi di setiap *handler* API dan pisahkan *scope* token *user* dengan token *agent*. |
| **Cryptographic Failures** | Gunakan `AES-256-GCM` untuk *secret*, *hash* kuat untuk *password*/*token*, dan TLS untuk trafik. |
| **Injection** | Gunakan *query* terparameterisasi, validasi ketat *image tag*/*domain*/*port*, dan hindari *shell injection*. |
| **Insecure Design** | Isolasi Docker *socket* dari `dockshift-server`, wajibkan *health check* sebelum *switch* trafik, dan pertahankan *container* lama saat gagal. |
| **Security Misconfiguration** | Hindari *default secret* lemah, batasi *CORS*/port eksposur, dan amankan izin file konfigurasi/DB di host. |
| **Logging & Monitoring Failures** | Catat peristiwa autentikasi, *pairing*, *deploy*, *rollback*, dan *error* penting tanpa mengekspos *secret*. |

---

## Dependency Vulnerability Scanning

* **Go & Frontend Dependencies:** `[Jalankan pemindaian kerentanan dependensi secara rutin (mis. govulncheck untuk Go dan audit paket npm/pnpm untuk Web UI) di lokal maupun pipeline CI.]`
* **Container & Base Image:** `[Perbarui base image serta tool build/runtime secara berkala dan periksa kerentanan image rilis sebelum dipublikasikan.]`
* **Kebijakan Patch:** `[Tetapkan target waktu perbaikan untuk kerentanan kritikal/tinggi dan catat pengecualian jika ada.]`

---

## Security Testing

* **Unit & Integration Security Tests:** `[Uji validasi input, autentikasi/otorisasi endpoint, enkripsi/dekripsi secret, dan penolakan transisi state ilegal.]`
* **Negative & Abuse Testing:** `[Uji skenario token tidak valid, replay/retry dengan Idempotency-Key, payload malformed, dan percobaan akses tanpa izin.]`
* **Static Analysis & Secret Scanning:** `[Jalankan linter keamanan/statis dan pemindaian secret di repositori/CI agar credential tidak sengaja ter-commit.]`

---

## Rate Limiting

* **Endpoint Sensitif:** `[Terapkan rate limiting pada endpoint login/autentikasi dan pemicu webhook/API untuk meredam brute-force serta lonjakan request tidak wajar.]`
* **Perlindungan Resource:** `[Batasi ukuran body request dan jumlah operasi deploy/pull konkuren agar VPS kecil tidak kehabisan CPU, memori, atau disk.]`
* **Respons Pembatasan:** `[Kembalikan status HTTP 429 (Too Many Requests) secara konsisten saat batas terlampaui.]`

---

## Audit Logging

| Peristiwa / Aktivitas | Data yang Dicatat | Catatan Privasi / Keamanan |
| :--- | :--- | :--- |
| **Autentikasi & Node Pairing** | `[Timestamp, actor/node_id, hasil sukses/gagal, sumber/IP]` | Jangan catat *password*, *token* mentah, atau *secret*. |
| **Perubahan Project & Env/Secret** | `[Timestamp, actor, project_id, jenis perubahan (create/update/delete)]` | Catat nama *key* env, bukan nilai *secret* mentahnya. |
| **Deployment & Rollback** | `[Timestamp, actor/trigger, project_id, deployment_id, image_tag, transisi state, error]` | Simpan *idempotency key* dan alasan kegagalan bila ada. |

---

## Security Incident Response Plan

1. **Deteksi & Identifikasi:** `[Pantau alert/log mencurigakan, kegagalan autentikasi berulang, anomali deploy/rollback, atau laporan insiden.]`
2. **Kontainmen (Containment):** `[Cabut/rotasi token yang diduga bocor, blokir akses mencurigakan, hentikan container bermasalah, atau isolasi node terdampak.]`
3. **Investigasi & Root Cause:** `[Periksa audit log, riwayat deployment, konfigurasi, dan status container tanpa merusak bukti forensik penting.]`
4. **Pemulihan (Recovery):** `[Pulihkan layanan ke state/image yang bersih dan terverifikasi, rotasi seluruh secret/kredensial terkait, serta lakukan deploy ulang terkontrol.]`
5. **Post-Mortem & Pencegahan:** `[Dokumentasikan kronologi, akar masalah, dan tindakan perbaikan (patch, aturan baru, atau pengujian tambahan) agar tidak terulang.]`
