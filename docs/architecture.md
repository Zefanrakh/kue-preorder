# Kue Preorder — Blueprint Arsitektur Go & System Design

Blueprint teknis untuk membangun platform preorder kue sebagai sistem **matang**:
benar, datanya utuh, teruji, observable, gagal dengan aman, dan mudah dirawat
bertahun-tahun. Bisa langsung dipakai sebagai konteks proyek di Claude Code.

> Prinsip pengarah: **matang ≠ rumit.** Ini bukan microservices, tapi *modular monolith*
> Go dengan batas domain yang tegas. Kematangannya ada di kualitas engineering, bukan di
> banyaknya komponen.

**Versi 2.** Keputusan teknis dan aturan bisnis sudah ditetapkan (lihat §27). Perubahan
utama dari v1: resep dua tingkat (varian → komponen → bahan), stok berbasis ledger dengan
penanganan bahan rusak, DP dengan SOP ketat, jadwal ulang massal dengan permintaan maaf ke
pelanggan, dan pengiriman lewat Biteship.

---

## 1. Definisi "matang" untuk proyek ini

| Pilar | Artinya di sini |
|---|---|
| **Benar** | Hitungan uang dan bahan tidak boleh salah. Uang disimpan sebagai integer, bukan float. Rumus punya invariant yang diuji. |
| **Integritas data** | Operasi kritis berjalan dalam satu transaksi. Webhook dan job **idempoten**, jadi tidak ada tagihan ganda atau order ganda. |
| **Batas domain jelas** | Modul saling bicara lewat interface (port), tidak mengakses tabel modul lain secara langsung. |
| **Teruji** | Engine (recipe + aggregation) coverage mendekati 100%. Integration test memakai Postgres sungguhan. |
| **Observable** | Log terstruktur, trace, dan error tracking. Kalau ada yang salah, langsung ketahuan di mana. |
| **Gagal dengan aman** | Retry berbatas, dead-letter, dan outbox. Kegagalan sebagian tidak merusak state. Kalau ragu, sistem memilih yang aman (misalnya tidak menghitung stok yang belum dicek). |
| **Aman** | Verifikasi JWT dan signature webhook, otorisasi di service, validasi input di batas sistem. |
| **Mudah dirawat** | Dependency stabil, migrasi forward-only, kontrak API bertipe, CI yang ketat. |

---

## 2. Prinsip arsitektur

1. **Modular monolith.** Satu binary `api` dan satu binary `worker`, dari satu codebase. Modul domain dipisah tegas dan berkomunikasi lewat interface, bukan lewat jaringan.
2. **Satu otak.** Semua logika bisnis ada di Go. Next.js hanya menampilkan halaman dan memanggil Go lewat client bertipe. Next.js **tidak pernah** mengakses database langsung.
3. **Aturan dependensi.** `recipe` adalah engine murni **tanpa dependensi** (tanpa DB, tanpa HTTP). Modul lain boleh bergantung ke `recipe`; `recipe` tidak bergantung ke modul mana pun. `platform` (lintas-modul) dipakai semua modul dan tidak bergantung ke modul domain.
4. **Ports & adapters.** Setiap integrasi luar (supplier, channel, payment, kurir) ada di balik interface. Implementasinya bisa diganti dan di-mock saat test.
5. **Correctness dulu.** Engine dibangun dan dibuktikan benar (M1) sebelum UI.
6. **Ledger, bukan angka yang ditimpa.** Stok dan pembayaran dicatat sebagai riwayat pergerakan (append-only). Saldo selalu dihitung dari riwayat, tidak pernah di-update langsung.
7. **Siap multi-tenant, tapi belum multi-tenant.** Kolom `tenant_id` sudah ada dan selalu dipakai untuk scoping sejak awal, dengan satu tenant default.

---

## 3. Tech stack

| Lapisan | Pilihan | Alasan |
|---|---|---|
| Bahasa | Go 1.26+ | Error eksplisit, tipe kuat, concurrency rapi, dependency stabil. Minimal 1.26 karena pgx v5.11 dan tool (golangci-lint, goose, buf) membutuhkannya |
| HTTP / RPC | **ConnectRPC + buf** (protobuf) | Kontrak bertipe dari ujung ke ujung, client TypeScript di-generate otomatis |
| Akses DB | **pgx** + **sqlc** | Query SQL bertipe, tanpa ORM |
| Migrasi | **goose** | Forward-only, versi jelas, tanpa auto-migrate |
| Job queue | **River** | Antrean job berbasis Postgres. Enqueue bisa ikut transaksi data |
| Rumus dari user | **expr-lang/expr** | Evaluator ekspresi yang bisa di-sandbox |
| Database, Auth, Storage | **Supabase** | Postgres + Auth (JWT) + Storage foto produk dan bukti bayar (§9.10) |
| Pembayaran | **Midtrans** (Snap), lewat klien HTTP tipis di balik port `payments.Provider` (diputuskan 2026-09-27, §27.2) | Tagihan DP dan pelunasan; QRIS, VA, e-wallet, minimarket |
| Pengiriman | **Biteship API** | Ongkir multi-kurir, draft order, kurir instan, tracking |
| Email | Resend (REST) | Struk, tagihan, notifikasi |
| WhatsApp | Meta Cloud API atau BSP (Qiscus, Mekari Qontak) | Notifikasi pelanggan + adapter procurement |
| Log | `log/slog` (JSON) | Structured logging bawaan standard library |
| Trace / metric | OpenTelemetry | Span di job, webhook, dan agregasi |
| Error tracking | Sentry | Alert |
| Test infra | testcontainers-go | Postgres sungguhan di integration test |
| Lint | golangci-lint | Gerbang CI |
| Frontend | Next.js / React di monorepo yang sama | Memakai client TS hasil codegen |

---

## 4. Arsitektur tingkat tinggi

```mermaid
flowchart TD
    subgraph Frontend[Next.js - tampilan saja]
      SHOP[Storefront - pengunjung dan pelanggan]
      DASH[PWA dashboard ibu]
      CMS[Admin CMS]
    end

    subgraph Bin[Binary Go - satu-satunya otak]
      API[cmd/api - Connect/HTTP]
      WORKER[cmd/worker - River jobs]
    end

    subgraph Supabase
      AUTH[Supabase Auth - JWT]
      DB[(Postgres)]
      STORE[Storage - foto]
    end

    MIDTRANS[Midtrans]
    BITESHIP[Biteship]
    WA[WhatsApp API]
    RESEND[Resend]

    Frontend -->|login| AUTH
    Frontend -->|typed client + JWT| API
    API -->|verifikasi JWT via JWKS| AUTH
    API --> DB
    WORKER --> DB
    MIDTRANS -->|webhook| API
    BITESHIP -->|webhook| API
    WA -->|pesan masuk| API
    WORKER --> MIDTRANS
    WORKER --> BITESHIP
    WORKER --> WA
    WORKER --> RESEND
```

Alur utama: pelanggan bayar DP → webhook Midtrans masuk ke `api` → order jadi `confirmed` dan event ditulis ke outbox dalam transaksi yang sama → `worker` menghitung ulang batch → daftar belanja di dashboard ibu ter-update → ibu belanja → pelunasan masuk → produksi → kurir Biteship dipanggil di hari pengambilan.

---

## 5. Struktur repo (monorepo)

```
/cmd
  /api                 # server Connect/HTTP
  /worker              # River worker
  /internal/app        # pilihan wiring yang sama untuk api dan worker (mis. provider pembayaran)
/internal
  /recipe              # ENGINE MURNI: model, fit, evaluate. TANPA db/http
  /aggregation         # batch → daftar belanja (bergantung ke recipe + port)
  /catalog             # produk, varian, komponen, bahan, supplier, resep
    domain.go  service.go  repo.go
    /postgres          # implementasi repo + kode sqlc
    /connect           # handler RPC
  /inventory           # lot stok, ledger pergerakan, cek stok, bahan rusak
  /orders              # lifecycle order, jadwal ulang
  /scheduling          # cutoff, slot pengambilan, hari libur, kapasitas
  /payments            # DP, pelunasan, refund, metode bayar dan biayanya, Midtrans, ledger pembayaran
  /shipping            # Biteship: ongkir, draft order, konfirmasi, tracking
  /procurement         # port Adapter + manual + whatsapp
  /channels            # port Adapter + web + tokopedia
  /notifications       # template + kirim email/WA
  /identity            # verifikasi JWT, customers, resolusi tenant
  /media               # foto di Supabase Storage: upload, path yang sah, tautan bukti bayar
  /platform            # db, jobs, outbox, idempotency, config, log, telemetry, clock
/api
  /proto               # file .proto (buf), sumber kontrak
  /gen/go /gen/ts      # hasil codegen
/db
  /migrations          # goose
  /queries             # file .sql untuk sqlc
/web                   # Next.js (memakai /api/gen/ts)
/deploy                # Dockerfile, config deploy
/docs
  architecture.md      # dokumen ini
  screens.md           # rencana layar M5: isi tiap layar, RPC-nya, celah API
  whatsapp-templates.md
  /design              # brief desain, logo, ilustrasi buatan sendiri
    /moodboard         # gambar referensi; tidak di-commit (.gitignore)
```

**Aturan dependensi:**
- `recipe` tidak mengimpor apa pun dari `internal/`. Lebih ketat lagi, `recipe` hanya boleh mengimpor standard library, `expr-lang/expr`, dan (di test) `pgregory.net/rapid`. (`depguard`, daftar izin)
- `aggregation` hanya mengimpor `recipe`, `platform`, dan paket akar modul lain (tempat interface service-nya). (`internal/archtest`)
- Modul tidak pernah mengimpor paket `postgres/` milik modul lain. `cmd/` boleh, karena di sanalah semua adapter dirakit. (`internal/archtest`)
- Waktu selalu lewat `platform/clock` (bukan `time.Now()`, `time.Since()`, atau `time.Until()` langsung), supaya cutoff dan tenggat bisa diuji. Zona bisnis selalu `clock.Jakarta`; `time.Local` dan `Time.Local()` dilarang, karena zona server bukan zona toko. Tanggal kalender WIB memakai `clock.Date`. (`forbidigo`)

`depguard` dan `forbidigo` berjalan di golangci-lint. Dua aturan lainnya tidak bisa dinyatakan secara umum di `depguard`, jadi `internal/archtest` memeriksanya dari graf import hasil `go list`, termasuk import di file test. `archtest` juga menjaga repo tidak memakai pool langsung (lihat "Satu transaksi lintas modul"), dan tidak ada modul selain `identity` yang memeriksa peran staf sendiri (§8, "Registry izin").

**Satu transaksi lintas modul** (sejak M2.4). Kadang satu unit kerja menyentuh tabel milik beberapa modul, misalnya order (milik `orders`) dan pembayaran pertamanya (milik `payments`), dan keduanya harus tersimpan atau batal bersama.
- Service yang mengatur unit kerja itu memanggil `db.Tx(ctx, fn)` lewat interface `Transactor`.
- Semua repo mengakses database lewat `db.Conn(ctx)`, jadi repo modul mana pun yang dipanggil di dalam `fn` otomatis ikut transaksi yang sama.
  - Query yang langsung ke pool akan mengambil koneksi kedua selama transaksinya berjalan. Kalau cukup banyak transaksi berjalan bersamaan, semuanya saling menunggu koneksi (#80: empat hitungan ulang batch di server 4 CPU macet satu menit).
  - `internal/archtest` menolak `Pool()` di seluruh `cmd/` dan `internal/` selain `platform/`, baik repo yang memintanya maupun `cmd/` yang memberikannya ke repo. `TestAPI_OneConnectionIsEnough` (`cmd/api`) menjalankan satu hari pesanan dengan pool berisi satu koneksi.
- `InTx` milik repo, kalau dipanggil di dalam `Tx`, menjadi savepoint dari transaksi luar.
- Hasilnya: setiap tabel tetap diurus modul pemiliknya, tidak ada modul yang mengimpor paket `postgres/` milik modul lain, dan domain tidak pernah menyentuh `pgx`.

---

## 6. Modul domain dan tanggung jawabnya

| Modul | Tanggung jawab | Port yang diekspos |
|---|---|---|
| `identity` | Verifikasi JWT Supabase, data `customers`, resolusi `tenant_id`, staf, dan registry izin admin (§8) | `CustomerService`, `TenantResolver`, `Authorize`, `Can` |
| `catalog` | Produk, varian, komponen, bahan, supplier, resep non-linear | `Service` (CMS, dengan otorisasi), `Storefront` (toko publik: hanya yang dijual, tanpa login), `Reader` (baca in-process untuk checkout dan agregasi, per tenant, tanpa peran) |
| `recipe` | Hitung kebutuhan bahan per komponen dari model | `Model` (murni) |
| `inventory` | Lot stok, ledger, cek stok harian, pencatatan bahan dibuang | `InventoryService` |
| `orders` | Lifecycle order, jadwal ulang massal | `OrderService` |
| `scheduling` | Cutoff per produk, tanggal pengambilan yang sah, hari libur | `Service` (CMS: setelan dan tanggal libur), `Settings.Plan` (murni: jadwal satu order, dipakai checkout) |
| `aggregation` | Batch → daftar belanja (`batch_requirements`) | `BatchService` |
| `payments` | Kebijakan DP, invoice, pelunasan, refund, ledger | `PaymentService` |
| `shipping` | Ongkir, draft order, konfirmasi kurir, tracking | `ShippingService` |
| `procurement` | Kirim PO ke supplier, lacak status | `Adapter` (manual / whatsapp) |
| `channels` | Normalisasi order dari channel luar | `Adapter` (web / tokopedia) |
| `notifications` | Template dan pengiriman email/WA | `Notifier` |
| `media` | Foto produk dan foto bukti pembayaran di Supabase Storage (§9.10) | `Service`: `Upload` (owner), `CheckProductPhoto` dan `CheckPaymentProof` (dipakai `catalog` dan `orders`), `PaymentProofURL` |
| `platform` | db, jobs, outbox, idempotency, clock, config, log, telemetry (OpenTelemetry + Sentry), storage (client Supabase Storage) | — |

---

## 7. Kontrak API bertipe

Satu sumber kebenaran di `/api/proto` (buf). `buf generate` menghasilkan server Go **dan** client TypeScript. Kalau backend berubah dan frontend tidak cocok, frontend langsung gagal kompilasi.

CI menjalankan `buf lint` dan `buf breaking` untuk mendeteksi perubahan kontrak yang merusak client lama.

Tata letak:
- Paket proto per modul: `kuepreorder.<modul>.v1` di `api/proto/kuepreorder/<modul>/v1/`. Lint `STANDARD`, breaking `FILE`.
- `buf.gen.yaml` memakai managed mode untuk `go_package`. Plugin Go (`protoc-gen-go`, `protoc-gen-connect-go`) dijalankan lewat `go tool`, jadi versinya ikut `go.mod` dan selalu cocok dengan library runtime. Plugin TS (`buf.build/bufbuild/es`, protobuf-es v2) dikunci versinya di BSR; client memakai `@connectrpc/connect` v2.
- Hasil generate (`api/gen/go`, `api/gen/ts`) di-commit.

Service yang sudah ada: `kuepreorder.identity.v1.IdentityService` (`WhoAmI`), `kuepreorder.identity.v1.StaffService` (kelola staf dan tautan undangan, 6 RPC, §8), `kuepreorder.catalog.v1.CatalogAdminService` (CMS katalog, resep, dan profil toko, 28 RPC), `kuepreorder.catalog.v1.StorefrontService` (toko publik: `ListShopProducts`, `GetShopProduct`, `GetShopProfile`), `kuepreorder.scheduling.v1.ScheduleAdminService` (setelan jadwal dan tanggal libur), `kuepreorder.scheduling.v1.ShopScheduleService` (`GetShopSchedule`, kalender storefront, publik), `kuepreorder.orders.v1.CheckoutService` (`QuoteOrder`, publik), `kuepreorder.orders.v1.CustomerOrderService` (`PlaceOrder`, `ListMyOrders`, `GetMyOrder`, untuk pelanggan yang masuk dengan WhatsApp), dan `kuepreorder.media.v1.MediaService` (`UploadImage`, owner, §9.10). Tanggal ditulis `2006-01-02` dan jam `15:04`, keduanya waktu Asia/Jakarta. Semuanya dipasang di `cmd/api` dengan urutan interceptor yang sama: tracing → rate limit → auth → buang NUL → handler, panic menjadi `Internal`, request maksimal 1 MiB. **Route dengan batas lebih besar** wajib memeriksa token dan izin serta membatasi request bersamaan di lapisan HTTP, karena Connect membaca seluruh pesan sebelum interceptor berjalan, dan batasnya dihitung untuk codec JSON (#70). Saat ini hanya `MediaService`: foto maksimal 5 MiB, dan pesannya boleh sampai sekitar 6,7 MiB supaya foto 5 MiB tetap muat dalam JSON, yang mengirim bytes sebagai base64 (§9.10).

**Konvensi kontrak** (berlaku untuk service berikutnya juga):
- Handler di `internal/<modul>/connect` hanya menerjemahkan proto ↔ domain. Aturan, normalisasi, dan otorisasi tetap di service.
- **Satu pengecualian: karakter NUL (U+0000) dibuang di satu tempat**, sebelum handler, karena ini batas penyimpanan Postgres dan bukan aturan bisnis: interceptor `platform/rpctext` membersihkan setiap string di request, termasuk isi list, map, dan pesan bersarang. String protobuf boleh berisi NUL, tetapi `text` Postgres tidak bisa menyimpannya (SQLSTATE 22021), sehingga dulu menjadi `Internal` dan alert palsu (#64). Modul tidak perlu mengurusnya, dan field teks baru langsung ikut terlindungi. Yang tidak lewat request Connect (webhook, klaim JWT) tetap diurus kodenya sendiri.
- Error domain yang dipakai semua modul ada di `platform/apperr` (`ErrNotFound`, `ErrForbidden`, `ErrUnauthenticated`, `ValidationError`); modul mengekspornya ulang dengan namanya sendiri (`catalog.ErrNotFound`). Pemetaannya ke kode Connect ada di satu tempat, `platform/rpcerr`, termasuk parsing ID (`rpcerr.IDs`).
- ID berupa string UUID. ID kosong diteruskan sebagai `uuid.Nil` agar service menjawab dengan pesannya sendiri ("Pilih produknya."). ID yang bukan UUID langsung `InvalidArgument` untuk field itu, sebelum otorisasi. Yang bocor hanya fakta bahwa string itu bukan UUID, tidak ada data yang ikut bocor.
- RPC baca ditandai `NO_SIDE_EFFECTS`, jadi client boleh memanggilnya lewat HTTP GET (`useHttpGet` di connect-web) dan hasilnya bisa di-cache. Storefront memakainya.
- Pesan untuk pelanggan terpisah dari pesan CMS (`ShopProduct` dan `ShopVariant` vs `Product` dan `Variant`), supaya field internal seperti SKU, menit produksi, dan resep tidak pernah ikut keluar ke publik hanya karena ditambahkan ke CMS.
- Uang `int64` rupiah, yang di TypeScript menjadi `bigint`. Nilai enum `UNSPECIFIED` berarti "pakai default" kalau default-nya ada (aturan sisa, cara pesan), dan kalau tidak ada, ditolak seperti input kosong.
- Parameter resep dikirim sebagai string JSON (`params_json`). Isinya dijamin JSON, formatnya tidak (jsonb Postgres menata ulang spasi).
- **Error:**

  | Error domain | Kode Connect | Detail |
  |---|---|---|
  | `ValidationError` | `InvalidArgument` | `kuepreorder.validation.v1.FieldErrors`: nama field request (snake_case) → pesan bahasa Indonesia |
  | `ValidationError` dengan `Conflict` (slug/SKU/nama sudah dipakai) | `AlreadyExists` | `FieldErrors` |
  | `ErrNotFound` (termasuk record tenant lain) | `NotFound` | — |
  | `ErrForbidden` | `PermissionDenied` | — |
  | `identity.ErrMFARequired` (`apperr.DeniedError`: perannya boleh, tetapi masuknya tanpa faktor kedua, §8) | `PermissionDenied` | `Precondition` dengan `reason` `mfa_required`. Client meminta kode autentikator, lalu mengirim ulang permintaannya |
  | `identity.ErrUnauthenticated` | `Unauthenticated` | — |
  | `apperr.PreconditionError` (permintaan benar, tapi ada yang harus terjadi dulu) | `FailedPrecondition` | `kuepreorder.validation.v1.Precondition`: `reason` yang stabil untuk client (`phone_required`, `too_many_unpaid`) dan `message` bahasa Indonesia |
  | `apperr.ErrUnavailable` (layanan yang dibutuhkan sedang mati atau belum disetel, misalnya Storage) | `Unavailable` | Pesan generik: coba lagi nanti. Detailnya di log ERROR (dan Sentry), karena seseorang perlu melihatnya |
  | client membatalkan request (context request `Canceled`, misalnya tab ditutup saat upload) | `Canceled` | Dicatat di bawah ERROR, karena bukan gangguan |
  | lainnya | `Internal` | Pesan generik; detailnya hanya di log ERROR (dan Sentry) |

  Form di `web/` membaca detail lewat `ConnectError.findDetails(FieldErrorsSchema)` dan menandai setiap field yang disebut.

---

## 8. Auth (Supabase)

1. Pelanggan atau staf login di Next.js memakai `supabase-js`. Supabase Auth memberi JWT. Pelanggan masuk dengan OTP WhatsApp (poin 5). Staf masuk dengan email dan kata sandi (lihat "Staf" di bawah).
2. Next.js mengirim JWT di header setiap panggilan ke Go.
3. Go memverifikasi JWT memakai JWKS Supabase (di-cache, dirotasi otomatis), lalu memetakan `sub` ke `customers.auth_user_id`.
4. Peran (pelanggan / admin / ibu) disimpan di tabel `staff_roles` milik aplikasi, bukan di klaim JWT, supaya bisa dicabut seketika.
5. **Pelanggan masuk dengan OTP WhatsApp, tanpa password** (diputuskan 2026-09-26). Supabase Auth memakai login nomor HP; kodenya dikirim `api` lewat WhatsApp melalui **Send SMS Hook** Supabase (tersedia di paket Free dan Pro; dibangun di M2.5). Tidak ada checkout tanpa nomor terverifikasi, jadi satu nomor adalah satu orang dan notifikasi tidak salah alamat. Pelanggan melihat pesanannya setelah masuk; tidak ada lagi `guest_access_token`. Melihat katalog dan meminta penawaran (`QuoteOrder`) tetap tanpa login. Setiap OTP berbayar, jadi permintaan OTP dibatasi per nomor dan per IP, dan diberi Turnstile setelah Cloudflare terpasang (§22).

**Pengiriman kode OTP** (`identity/otp`, sejak M2.5; memakai hook HTTP, diputuskan 2026-09-26):
- Supabase membuat kodenya, lalu memanggil `POST /hooks/supabase/send-sms` di `api` dengan tanda tangan Standard Webhooks (`platform/webhook`). Hook versi Postgres tidak dipakai, karena kodenya harus tersimpan di tabel dan kegagalan kirim tidak terlihat pelanggan.
- Urutannya:
  1. Verifikasi tanda tangan, dengan toleransi waktu 5 menit.
  2. Periksa nomor HP dan kode 6 digit.
  3. Periksa batas per nomor.
  4. Catat `webhook-id` di `webhook_events`, supaya percobaan ulang Supabase tidak mengirim dua kali.
  5. Kirim template WhatsApp.
  6. Tandai selesai.

  Kalau pengiriman gagal, catatannya dilepas lagi supaya percobaan ulang bisa mengirim. **Kodenya tidak pernah disimpan** dan tidak pernah masuk log. Nomor HP di log disamarkan (`+62812****890`).
- **Batas**: 5 kode per jam per nomor (§27), ditambah jeda 60 detik dari Supabase. Supabase juga punya batas kiriman per jam untuk seluruh project, yang perlu dinaikkan sebelum go-live.
- **Kegagalan kirim**:

  | Penyebab | Status HTTP | Pesan ke pelanggan | Log |
  |---|---|---|---|
  | Nomor tidak punya WhatsApp | `400` | "Nomor ini tidak bisa menerima pesan WhatsApp" | INFO |
  | WhatsApp sedang gangguan | `503` (Supabase mencoba ulang) | "Coba lagi sebentar" | WARN |
  | Masalah di pihak kita, misalnya token kedaluwarsa | `500` | Pesan umum | ERROR, jadi alert |

  Jawaban hook selalu berbentuk `{"error": {"http_code", "message"}}`, dan pesannya langsung ditampilkan Supabase kepada pelanggan.
- **Template**: kategori Authentication, bahasa Indonesia, tombol "Salin kode". Teks utamanya ditetapkan Meta. Tambahan yang dipakai: kalimat keamanan ("jangan bagikan kode ini") dan masa berlaku ("kedaluwarsa dalam 5 menit"). Kode berlaku **5 menit**, diatur di Supabase.
- **Development**: tanpa `WHATSAPP_*`, kode ditulis ke log (`otp.LogSender`). Environment lain menolak start tanpa WhatsApp. Nomor test Supabase dengan kode tetap juga bisa dipakai untuk mencoba login tanpa mengirim apa pun.

**Mengaktifkan login OTP** (pekerjaan pemilik, setelah `api` di-deploy dengan HTTPS):
1. **Meta**:
   - Buat portofolio bisnis dan daftarkan nomor WhatsApp toko. **Verifikasi bisnis (NIB) tidak wajib untuk mulai** (diputuskan 2026-10-19, §27): akun yang belum terverifikasi dibatasi sekitar 250 percakapan yang dimulai toko per 24 jam. Saat membuat akun, cek apakah template Authentication disetujui untuk akun yang belum terverifikasi; kalau ditolak, login memakai OTP email dulu (§27).
   - Buat template kategori **Authentication**, bahasa **Indonesian**, tombol **Copy code**, dengan kalimat keamanan dan masa berlaku 5 menit.
   - Buat *system user* dengan token permanen.
   - Isi `WHATSAPP_API_TOKEN`, `WHATSAPP_PHONE_NUMBER_ID` (ID nomor, bukan nomornya), dan `WHATSAPP_OTP_TEMPLATE` (nama template) di environment server.
2. **Supabase**:
   - Di Authentication → Sign In / Providers, nyalakan **Phone** dengan OTP 6 digit yang berlaku 300 detik.
   - Di Authentication → Hooks, tambahkan **Send SMS** tipe HTTPS ke `https://api.<domain>/hooks/supabase/send-sms`.
   - Simpan secret yang ditampilkan ke `SUPABASE_SEND_SMS_HOOK_SECRET`.
   - Naikkan batas kiriman per jam di Rate Limits.
3. **Cek sebelum go-live**:
   - Coba satu nomor sungguhan dan satu nomor test.
   - Pastikan `DefaultBaseURL` di `platform/whatsapp` (versi Graph API) belum dipensiunkan Meta.

**Staf** (`identity.StaffService`, sejak M5.6; ADR 0001):
- **Masuk** dengan email dan kata sandi Supabase (`signInWithPassword`), lalu `WhoAmI` untuk peran. Akun tanpa peran staf melihat "Akun ini bukan akun staf toko." Cara ini tidak bergantung pada template WhatsApp.
- **Menambah staf** lewat tautan undangan buatan aplikasi. Server tidak memegang kunci admin Supabase, dan sistem tidak mengirim email.
  1. Owner mengisi email dan peran (`InviteStaff`). Server membuat token acak 128 bit yang hanya tampil sekali, dan hanya menyimpan SHA-256-nya.
  2. Web membuat tautan dengan token di fragment (`…/staf/gabung#<token>`), supaya token tidak masuk log server atau proxy.
  3. Owner mengirim tautan itu sendiri, misalnya lewat WhatsApp.
  4. Penerima membuka tautan, mendaftar (`signUp`) atau masuk dengan email yang diundang, lalu web memanggil `AcceptStaffInvite`.
- **Aturan undangan:**
  - Berlaku 7 hari dan hanya bisa dipakai sekali.
  - Mengundang lagi email yang masih punya undangan menggantikan undangan lama; tautan lama berhenti berlaku.
  - Email yang sudah menjadi staf ditolak (`AlreadyExists`). Email hanya ASCII, supaya huruf kecil di Go dan `lower()` Postgres selalu sama.
  - Undangan hanya bisa diterima oleh pengguna yang masuk dengan email itu (huruf besar-kecil tidak dibedakan). Penolakannya `FailedPrecondition`:
    - `email_required`: masuk tanpa email, misalnya dengan WhatsApp;
    - `invite_invalid`: token tidak dikenal, sudah dipakai, dicabut, atau kedaluwarsa;
    - `invite_other_email`: masuk dengan email lain;
    - `already_staff`: akun itu sudah staf.
- **Kelola staf** (owner, layar C8):
  - `ListStaff`: staf dan undangan yang masih berlaku.
  - `RevokeStaffInvite`: membatalkan undangan.
  - `SetStaffRole`: tepat satu peran per staf.
  - `RemoveStaff`: mencabut semua peran. Akun Supabase-nya tetap ada, tetapi tidak lagi membuka CMS atau PWA. Orang itu bisa diundang lagi.
  - Mencabut staf, atau memberinya peran yang tidak memegang `staff.invite` (hari ini: menurunkan owner), juga membatalkan undangan terbuka yang dibuatnya, supaya ia tidak bisa masuk lagi lewat tautan yang ia kirim sendiri.
  - `AcceptStaffInvite` dengan token yang tidak cocok dengan undangan mana pun ditolak sebelum kunci staf diambil, jadi tebakan tidak menahan perubahan owner.
- **Owner terakhir** tidak bisa dicabut atau diturunkan menjadi kitchen (`last_owner`).
  - Setiap perubahan staf berjalan dalam satu transaksi di bawah advisory lock per tenant, jadi dua owner yang saling mencabut atau mundur bersamaan tetap menyisakan satu owner.
  - Peran owner pemanggil diperiksa ulang setelah kunci diambil, jadi owner yang baru dicabut tidak bisa menyelesaikan perubahan yang sedang menunggu.
- **Setiap perubahan diaudit** (§22). Peran berlaku sejak request berikutnya, karena `Principal` membaca `staff_roles` setiap request.

**Mengaktifkan login staf** (pekerjaan pemilik di Supabase):
1. Di Authentication → Sign In / Providers, pastikan **Email** menyala dan pendaftaran baru diizinkan.
2. Matikan **Confirm email** sampai SMTP sendiri (Resend) terpasang. SMTP bawaan Supabase hanya mengirim ke anggota tim project, jadi tanpa ini staf tidak bisa menyelesaikan pendaftaran.
   - Selama itu, akun bisa dibuat dengan email apa pun. Akun seperti itu tidak punya peran, dan pengaman undangan adalah rahasia tautannya.
   - Setelah SMTP terpasang, nyalakan lagi.
3. Atur panjang minimal kata sandi (Authentication → Policies), misalnya 8.
4. Lupa kata sandi lewat email baru bisa setelah SMTP terpasang. Sebelum itu, owner mencabut akses staf itu lalu mengundangnya lagi dengan email lain.

**Faktor kedua untuk owner** (MFA, sejak #106; ADR 0007 sampai 0009):
- Aksi yang mengubah uang, produk dan varian yang dijual, jadwal order, profil toko, dan semua aksi staf hanya bisa dilakukan setelah owner memasukkan kode 6 digit dari aplikasi autentikator (TOTP Supabase). Kata sandi yang bocor saja tidak cukup. Aksinya ditandai 🔐 di tabel di bawah. Mencatat jawaban jadwal ulang termasuk, karena "pelanggan menolak" membatalkan order dan membuat refund terutang (§16). Membuat varian termasuk, karena varian baru membawa harga. Mengubah produk dan varian termasuk, karena yang murah bisa diberi nama yang mahal. Memindahkan order termasuk, karena alasan bebasnya sampai ke pelanggan. Pratinjaunya dan teks pesannya tidak, padahal pesan pertama memulai waktu pelanggan untuk menjawab (§16). Yang masih cukup dengan kata sandi, dan kenapa, ada di ADR 0009.
- Supabase menulis tingkat sesi di klaim `aal`: `aal1` setelah kata sandi atau OTP WhatsApp, `aal2` setelah kode diverifikasi. Go hanya menerima `aal2`. Token tanpa klaim itu dianggap satu faktor.
- Kode diminta sekali setiap kali masuk, bukan setiap aksi: sesinya tetap `aal2` saat tokennya diperbarui, sampai owner keluar.
- Tanpa faktor kedua, owner mendapat `PermissionDenied` dengan `reason` `mfa_required` (§7). Kitchen dan pelanggan tidak pernah mendapat alasan itu, dan tidak ada aksi dapur yang memintanya.

**Mengaktifkan faktor kedua** (pekerjaan pemilik, **sebelum go-live**):
1. Di dashboard Supabase, Authentication → Multi-Factor, pastikan **TOTP** menyala untuk pendaftaran dan verifikasi (bawaannya menyala, gratis). MFA lewat telepon tidak dipakai dan berbayar.
2. Daftarkan faktor owner. Layarnya menyusul di CMS (M5); sebelum itu lewat perintah di README "Faktor kedua untuk owner".
   - **Lakukan segera setelah akun owner dibuat.** Akun yang belum punya faktor bisa didaftari faktor pertama hanya dengan kata sandi, jadi pencuri kata sandi yang lebih cepat bisa mendaftarkan HP-nya sendiri. Setelah satu faktor terverifikasi, menambah atau menghapus faktor butuh `aal2`.
   - Hal yang sama berlaku untuk setiap orang yang menjadi owner. Yang diundang mendaftar segera setelah menerima undangannya. Staf yang dinaikkan menjadi owner (`SetStaffRole`) mendaftar **sebelum** perannya diubah.
   - Lakukan sebelum CAPTCHA dinyalakan di Supabase (#107). Setelah itu masuk dengan kata sandi butuh token CAPTCHA, dan perintah di README tidak bisa mengirimnya.
3. Daftarkan juga perangkat kedua sebagai cadangan. Supabase tidak menyediakan kode pemulihan untuk pengguna aplikasi.
4. Kalau semua perangkat hilang: di dashboard, Authentication → Users, buka akunnya, lalu **Remove MFA factors**, dan daftarkan faktor baru saat itu juga. Akun dashboard Supabase karena itu juga harus memakai MFA.

**Verifikasi token** (`internal/identity`):
- Kunci publik diambil dari `<SUPABASE_URL>/auth/v1/.well-known/jwks.json`, di-refresh tiap jam. Token dengan `kid` baru (rotasi key) memicu refresh paling sering sekali per menit; refresh itu diberi waktu hingga 5 detik, dan `kid` tak dikenal berikutnya di menit yang sama langsung ditolak alih-alih menunggu slot berikutnya. Gagal mengambil JWKS saat start tidak menghentikan `api`; token ditolak sampai key berhasil dimuat, dan kegagalannya di-log.
- Hanya algoritma **ES256/RS256** yang diterima. HS256 (secret lama) dan `none` ditolak, sehingga token tidak bisa memilih algoritma yang lebih lemah.
- Klaim yang diperiksa: `iss` = `<SUPABASE_URL>/auth/v1`, `aud` = `authenticated`, `exp` wajib, `iat` tidak di masa depan, toleransi selisih jam 30 detik, waktu dari `platform/clock`. `role` harus `authenticated`, bukan anonymous sign-in, dan `sub` harus UUID. `aal` dibaca ke `Principal.MFA`.

**Autentikasi vs otorisasi:**
- Interceptor Connect hanya **mengautentikasi**. Tanpa header `Authorization`, request lanjut sebagai anonim. Header yang ada tapi tidak valid langsung `Unauthenticated`, supaya client dengan sesi rusak tidak diam-diam menjadi anonim. Token tidak pernah di-log.
- Service tiap modul **mengotorisasi**: aksi admin lewat `identity.Authorize` (registry izin di bawah), dan RPC milik pelanggan lewat `identity.Service.Principal(ctx)` atau `EnsureCustomer` (user, tenant, `customer_id`).
- Mode single-tenant: `api` menolak start kalau jumlah tenant bukan tepat satu.

**Registry izin** (`internal/identity/permissions.go`, sejak M5.11; ADR 0006):
- Satu registry berisi semua modul admin, aksinya, dan peran yang memegangnya. Izin ditulis `modul.aksi`, misalnya `orders.cancel`. Aksi umumnya `read`, `create`, `update`, `delete`, `publish`; aksi yang tidak cocok dengan itu punya nama sendiri (`cancel`, `advance`, `change_price`). `publish` belum dipakai modul mana pun.
- Registry juga menandai izin yang butuh faktor kedua (`ownerWithMFA`, ADR 0007).
- Satu fungsi yang memutuskan: `identity.Can(principal, modul, aksi)`, untuk peran dan cara masuk pemanggil saat itu. Service memanggilnya lewat `identity.Authorize(ctx, principals, modul, aksi)`, yang sekaligus mengembalikan pemanggilnya. Pengaman route upload (`RequirePermission`, §9.10) menanyakan hal yang sama.
- **Yang tidak ada di registry ditolak, juga untuk owner.** Peran baru mulai tanpa izin apa pun. Siapa pun yang memegang sebuah aksi di suatu modul juga bisa membaca modul itu. Satu-satunya pengecualian `photos`, yang tidak punya `read`: foto dilihat lewat produk atau pesanannya.
- Di luar `internal/identity`, tidak ada kode yang memeriksa peran sendiri (`internal/archtest`).
- `cmd/api/permissions_test.go` mendaftar setiap RPC beserta izin, peran, dan apakah butuh faktor kedua. RPC baru membuat test merah sampai didaftarkan di sana, sebagai RPC staf, publik, atau pelanggan.
- Izin yang ditolak dicatat di log INFO dengan namanya (`permission denied`, `needs orders.cancel`), tetapi tidak dikirim ke client.

**Siapa boleh apa** (ditegakkan di service tiap modul; diputuskan 2026-09-25). 🔐 di belakang sebuah izin berarti owner harus masuk dengan faktor kedua untuk izin itu. Perubahan di sini diikuti perubahan di registry dan di test-nya:

| Aksi | Izin di registry | `owner` | `kitchen` (ibu) | pelanggan / anonim |
|---|---|---|---|---|
| Produk, varian, **harga**, supplier, kemasan | `products`: `create`, `update` 🔐; `variants`: `create` 🔐, `update` 🔐, `change_price` 🔐; `suppliers`, `packs`: `create`, `update` | ✅ | ❌ (hanya lihat) | ❌ |
| Profil toko: cerita, alamat, tautan peta, nomor WhatsApp | `shop_profile.update` 🔐 | ✅ | ❌ (hanya lihat) | ✅ lihat lewat storefront |
| Upload foto produk dan foto bukti pembayaran (`UploadImage`, §9.10) | `photos.create` | ✅ | ❌ | ❌ |
| Staf: lihat, undang, batalkan undangan, ubah peran, cabut akses (`StaffService`) | `staff`: `read` 🔐, `invite` 🔐, `update` 🔐, `delete` 🔐 | ✅ | ❌ | ❌ |
| Menerima undangan staf (`AcceptStaffInvite`) | — | — | — | ✅ siapa pun yang masuk dengan email yang diundang |
| Komponen, bahan, dan resep (termasuk titik ukur) | `components`, `ingredients`: `create`, `update`; `recipes.update` | ✅ | ✅ | ❌ |
| Melihat seluruh katalog di CMS | `read` di modul katalog dan `shop_profile` | ✅ | ✅ | ❌ |
| Melihat yang dijual di storefront | — | ✅ | ✅ | ✅ |
| Setelan jadwal (buffer belanja, jam ambil, kapasitas) | `schedule_settings.update` | ✅ | ❌ (hanya lihat) | ❌ |
| Setelan pembayaran: aturan DP dan tarif biaya admin per metode (`PaymentSettingsService`) | `payment_settings.update` 🔐 | ✅ | ❌ (hanya lihat) | ❌ |
| Batch dan daftar belanja per tanggal, "Hitung ulang", dan "Produksi selesai" (`BatchService`) | `batches`: `read`, `recompute`, `complete` | ✅ | ✅ | ❌ |
| Stok: belanja masuk, cek "masih bagus / buang", stok opname (`InventoryService`) | `stock`: `read`, `receive`, `check`, `count` | ✅ | ✅ | ❌ |
| Pesanan pembelian ke supplier: pesan, terima, batal (`ProcurementService`) | `purchase_orders`: `read`, `create`, `receive`, `cancel` | ✅ | ✅ | ❌ |
| Tanggal libur | `closed_dates`: `read`, `create`, `delete` | ✅ | ✅ | ❌ |
| Penawaran order: harga, DP, dan jadwal (`QuoteOrder`) | — | ✅ | ✅ | ✅ |
| Memesan dan melihat order sendiri (`PlaceOrder`, `ListMyOrders`, `GetMyOrder`) | — | ❌ tanpa nomor HP | ❌ tanpa nomor HP | ✅ pelanggan dengan nomor terverifikasi; anonim ❌ |
| Melihat semua order di CMS dan membuka foto bukti pembayarannya (`ListOrders`, `GetOrder`, `GetPaymentProofUrl`) | `orders.read` | ✅ | ✅ | ❌ |
| Status produksi: diproduksi, siap diambil, selesai (`AdvanceOrder`) | `orders.advance` | ✅ | ✅ | ❌ |
| **Uang**: pembayaran manual, pembatalan, DP hangus, refund (`RecordManualPayment`, `CancelOrder`) | `orders.record_payment` 🔐, `orders.cancel` 🔐 | ✅ | ❌ | ❌ |
| Jadwal ulang massal: pratinjau, pemindahan, dan pesan permintaan maaf (`PreviewReschedule`, `RescheduleOrders`, `GetRescheduleMessages`) | `reschedules`: `read`, `create` 🔐 | ✅ | ❌ | ❌ |
| Menjawab jadwal ulang (`AnswerReschedule`) | — | ❌ | ❌ | ✅ pelanggan, pesanannya sendiri |
| Mencatat jawaban yang datang lewat WhatsApp, melihat refund terutang, dan mencatat refund (`RecordRescheduleAnswer`, `ListRefundsOwed`, `RecordRefund`) | `reschedules.record_answer` 🔐; `refunds`: `read`, `record` 🔐 | ✅ | ❌ | ❌ |

Tanpa login hasilnya `Unauthenticated`; login tanpa peran yang cocok hasilnya `PermissionDenied`. Storefront publik tidak memeriksa peran dan hanya menampilkan yang dijual: produk aktif yang punya minimal satu varian aktif, beserta varian aktifnya saja (termurah dulu). Tenant diambil dari `TenantResolver`, bukan dari orangnya. Slug dicocokkan tanpa membedakan huruf besar-kecil. Token yang ada tapi rusak tetap `Unauthenticated`.
- Peran `owner` pertama diberikan manual lewat SQL (lihat README). Setelah itu owner mengelola staf lewat CMS (`StaffService`, sejak M5.6).

**Setelan project Supabase:** Data API dimatikan (lihat §9), signing key aktif ECC P-256 (ES256). Menjelang go-live: pindah ke API key baru (`sb_publishable_…` untuk browser, `sb_secret_…` untuk server), lalu revoke secret HS256 lama. Kunci anon/service_role lama ikut mati saat itu.

---

## 9. Model data

Semua tabel milik tenant punya `tenant_id uuid not null` dan **selalu** di-scope di repository. Uang disimpan sebagai `bigint` **rupiah**. Berat bahan dalam gram (atau ml/pcs sesuai `base_unit`).

### 9.1 Integritas lintas sistem

```sql
webhook_events ( id, provider text, event_id text,
                 received_at timestamptz, processed_at timestamptz null,
                 unique (provider, event_id) )
outbox ( id, seq bigint identity unique,      -- seq: urutan tulis (M2.7a)
         tenant_id, aggregate text, event_type text, payload jsonb,
         created_at timestamptz, published_at timestamptz null )
river.*  -- tabel antrean River di schema sendiri (migrasi 00009), bukan milik tenant
tenants ( id, name, created_at )
staff_roles ( id, tenant_id, auth_user_id uuid, role text )   -- 'owner' | 'kitchen'; satu-satunya yang dibaca otorisasi
staff_members ( tenant_id, auth_user_id, email text, created_at,   -- M5.6: yang dilihat owner tentang staf
                primary key (tenant_id, auth_user_id) )          -- setiap peran wajib punya member (FK, on delete cascade)
staff_invites ( id, tenant_id, email text, role text, token_hash bytea unique,   -- M5.6: hanya SHA-256 token
                invited_by, created_at, expires_at, accepted_by, accepted_at, revoked_at )
                -- satu undangan terbuka per email (unique parsial)
audit_log ( id, tenant_id, actor_id uuid, action text, entity text, entity_id uuid,
            before jsonb, after jsonb, reason text not null, created_at timestamptz )
            -- append-only: trigger menolak UPDATE dan DELETE
```

### 9.2 Identitas

```sql
customers ( id, tenant_id, auth_user_id uuid null, name, email, phone,
            unique (tenant_id, id) )
customer_addresses ( id, tenant_id, customer_id, label, address text,     -- M6, untuk delivery
                     postal_code text, lat numeric, lng numeric, notes text )
```

Nomor HP pelanggan selalu terverifikasi lewat OTP (§8): satu baris per akun per tenant. Email opsional dan hanya dipakai untuk arsip.

### 9.3 Katalog: produk → varian → komponen → bahan

Resep dua tingkat. **Varian** adalah barang yang dibeli pelanggan. **Komponen** adalah
setengah jadi yang dibuat dalam satu adonan dan bisa dipakai bersama oleh banyak varian.
Rumus non-linear menempel di **komponen**, karena yang dibuat bersamaan adalah adonannya.

```sql
products ( id, tenant_id, name, slug, description, image_path, is_active )

product_variants (
  id, tenant_id, product_id, sku text,   -- unik per tenant
  name text,                         -- "Donut Coklat", "Lapis Legit 20x20"
  options jsonb,                     -- {"rasa":"coklat"} / {"ukuran":"20x20"}
  price_idr bigint,
  production_minutes int check (production_minutes between 1 and 240),
  min_notice_hours int,              -- jarak minimal pesan → ambil (termasuk waktu belanja)
  is_active bool
)

components (                         -- adonan / isian / topping / kemasan
  id, tenant_id, name,               -- "Adonan donut", "Topping coklat", "Adonan lapis legit"
  unit_label text                    -- "porsi", "loyang", "pcs"
)

variant_components (                 -- linear per unit varian
  id, tenant_id, variant_id, component_id,
  units_per_item numeric,            -- 1 donut coklat = 1 porsi adonan donut + 1 porsi topping coklat
  unique (variant_id, component_id)  -- lapis 20x20 = 2 loyang-unit adonan lapis (atau komponen sendiri)
)

component_ingredients (              -- TEMPAT RUMUS NON-LINEAR
  id, tenant_id, component_id, ingredient_id,
  model_type text,                   -- 'affine' | 'power' | 'piecewise' | 'formula'
  params jsonb, measured_points jsonb default '[]',
  waste_factor numeric default 1.0,
  version int default 1,
  unique (component_id, ingredient_id)
)

ingredients (
  id, tenant_id, name, base_unit text,          -- 'g' | 'ml' | 'pcs'
  is_perishable bool,                           -- butter, keju, susu, telur: true
  shelf_life_days int null,                     -- umur simpan setelah diterima
  leftover_policy text default 'auto'           -- 'auto' | 'confirm' | 'never'
)
suppliers ( id, tenant_id, name, whatsapp_phone, adapter_key text default 'manual' )
ingredient_suppliers ( id, tenant_id, ingredient_id, supplier_id, supplier_sku,
                       pack_size numeric, pack_unit text,
                       price_idr bigint null, is_default bool )
```

Aturan skema (migrasi `00003_catalog.sql`):
- **Unik per tenant, bukan global:** `sku` varian, `slug` produk, serta nama komponen, bahan, dan supplier (tanpa membedakan huruf besar/kecil). Toko lain boleh memakai kode yang sama.
- **Resep tidak bisa menyeberang tenant:** tabel induk punya `unique (tenant_id, id)` dan tabel anak memakai foreign key komposit `(tenant_id, …_id)`. Database menolak varian toko A yang memakai komponen toko B, bahan atau supplier tenant lain, dan seterusnya.
- **Constraint:** `production_minutes` 1..240, `min_notice_hours` >= 0, `price_idr` >= 0, `units_per_item` > 0, `waste_factor` >= 1 (sama dengan `recipe.Quantity`), `model_type` salah satu dari empat model, `params` objek JSON, `measured_points` array JSON, `options` objek JSON, `slug` kebab-case, `base_unit` `g`/`ml`/`pcs`, `whatsapp_phone` format E.164 dan wajib untuk supplier `whatsapp`, `pack_size` > 0. Isi `params` divalidasi `recipe.Build` + `recipe.Validate` di service katalog.
- **Bahan mudah rusak tidak boleh `leftover_policy = auto`** (§12: kalau ragu, jangan dihitung). `is_perishable` dan `leftover_policy` tidak bisa saling bertentangan.
- **`pack_size` dalam satuan dasar bahan** (1000 untuk sak tepung 1 kg dalam gram, 10 untuk tray telur), jadi pembulatan ke kemasan tidak pernah mencampur satuan. `pack_unit` hanya label tampilan ("sak 1 kg", "tray"). `price_idr` di `ingredient_suppliers` adalah harga per kemasan.
- **Paling banyak satu kemasan default per bahan** (indeks unik parsial `where is_default`): itulah kemasan yang dipakai pembulatan daftar belanja.
- Setiap tabel katalog punya `created_at` dan `updated_at`.
- Storefront (`ShopCatalog`, `ShopProduct`) membaca produk dan variannya dengan satu `join`, jadi keduanya berasal dari snapshot yang sama. Tidak mungkin tampil produk yang variannya baru saja dimatikan di antara dua query.
- Query baca untuk agregasi (`ComponentsOfVariants`, `IngredientsOfComponents`, `DefaultPacks`) selalu di-scope `tenant_id` dan berurutan deterministik. Varian yang dinonaktifkan tetap ikut, karena order yang masuk sebelumnya tetap harus diproduksi.
- **Profil toko** (sejak M5.5, migrasi `00016`): `shop_profiles (tenant_id primary key, story, address, maps_url, whatsapp_phone, created_at, updated_at)`, satu baris per tenant.
  - Diisi owner di CMS dan ditampilkan storefront (`GetShopProfile`): cerita di beranda; alamat, tautan peta, dan tombol "Hubungi toko" di halaman pesanan.
  - Toko yang belum mengisinya mendapat profil kosong, bukan `NotFound`. Simpan ulang menimpa semuanya.
  - Normalisasi: setiap field di-trim, dan karakter NUL di cerita dan alamat dibuang (Postgres `text` tidak bisa menyimpannya; field lain: §7).
  - Batas: cerita 1000 karakter, alamat 300, tautan peta 500 dan wajib `https://` dengan nama host dan tanpa nama pengguna (supaya tidak menyamar sebagai situs lain), nomor WhatsApp E.164 (ditulis "0812-…", dinormalkan seperti nomor supplier).
  - Database memeriksa batas yang sama sebagai pengaman terakhir. Storefront mendapat tautan `https://wa.me/62…` siap pakai, jadi browser tidak merakitnya sendiri.
  - Jam ambil tidak ada di sini; tempatnya `ShopScheduleService` (§15).

Aturan menyimpan resep (M1.5):
- **Baris resep hanya tersimpan setelah lolos `recipe.Build` + `recipe.Validate`.** Bisa diisi dari model langsung (`model_type` + `params`) atau dari titik ukur (`model_type` + titik; di-fit oleh engine, titik mentah ikut tersimpan di `measured_points`). Titik ukur paling banyak 100, termasuk yang disimpan hanya sebagai referensi di samping `params`. `params` disimpan dalam bentuk kanonik `recipe.Params`.
- **`version` naik hanya pada perubahan nyata.** Perbandingan memakai `jsonb` dan `numeric`, jadi menyimpan resep yang sama dengan penulisan berbeda (urutan kunci, `100` vs `100.0`) tidak dihitung perubahan.
- **Komposisi varian diganti utuh dalam satu transaksi** (`SetVariantComponents`); kalau satu komponen gagal, semua batal, termasuk penghapusan.
- **Setiap perubahan resep menulis event `catalog.recipe_changed` ke `outbox` di transaksi yang sama**: aggregate `variant` untuk komposisi varian, `component` untuk baris resep (termasuk penghapusan). Simpan ulang tanpa perubahan tidak menulis event. Penulisan resep mengunci baris varian atau komponennya, jadi dua edit resep yang sama berjalan bergantian.
- `catalog.Reader` merakit baris resep menjadi `recipe.Model` lengkap dengan `waste_factor` dan aturan pembulatan satuannya. Baris yang tidak bisa dirakit menghasilkan `ErrBrokenRecipe` yang menyebut komponen dan bahannya (§11: sistem tidak menebak).

### 9.4 Stok (ledger)

```sql
stock_lots (
  id, tenant_id, ingredient_id,
  received_at timestamptz, expires_at timestamptz null,   -- null kalau umur simpan tidak diketahui
  status text,                       -- 'available' | 'exhausted' | 'discarded' | 'expired'
  source text,                       -- 'manual' (belanja masuk) | 'procurement' (M4) | 'adjustment' (opname)
  procurement_item_id uuid null,     -- wajib tepat untuk source 'procurement': item pesanan asalnya
  batch_date date null,              -- wajib tepat untuk source 'procurement': tanggal batch pesanannya (#92)
  note text null, created_by uuid, created_at, updated_at
)
stock_movements (                    -- APPEND-ONLY (trigger menolak UPDATE/DELETE). Saldo = SUM(qty)
  id, tenant_id, lot_id, ingredient_id,   -- FK (lot_id, ingredient_id): bahan pergerakan = bahan lot-nya
  kind text,                         -- 'receive' (>0) | 'consume' (<0, M3.3) | 'waste' (<0) | 'adjust'
  qty bigint,                        -- satuan dasar bahan (g, ml, pcs); positif masuk, negatif keluar
  batch_id uuid null,                -- consume: batch-nya
  reason text null,                  -- wajib untuk waste dan adjust, mis. 'bau: ...', 'Stok opname'
  actor_id uuid, created_at timestamptz
)
stock_checks (                       -- hasil "cek stok" oleh ibu
  id, tenant_id, lot_id, result text,     -- 'ok' | 'discard'
  reason text null,                  -- discard: 'smell' | 'mold' | 'expired' | 'other' (other wajib note)
  checked_by uuid, checked_at timestamptz, note text
)
inventory_requests (                 -- M5.1: kiriman ulang antrean offline PWA tidak berefek dua kali
  tenant_id, rpc text,               -- 'receive' | 'count'
  idempotency_key uuid,              -- PK (tenant_id, rpc, idempotency_key); diklaim di transaksi efeknya
  request text,                      -- field kiriman pertama (JSON kanonik); kunci sama + isi lain = ditolak
  result_id uuid,                    -- receive: lot baru; count: bahannya
  created_by uuid, created_at timestamptz
)
```

### 9.5 Jadwal

```sql
schedule_settings ( tenant_id primary key,
                    shopping_buffer_hours int,     -- 0..168; waktu belanja sebelum produksi
                    daily_capacity_minutes int null,   -- 1..1440; null = tidak dibatasi
                    pickup_window_start time, pickup_window_end time,   -- jam dinding WIB, start < end
                    reschedule_answer_hours int,   -- 1..72; jam untuk menjawab jadwal ulang (#99, §16)
                    updated_at timestamptz )
closed_dates ( id, tenant_id, date date, reason text, created_at,   -- ibu libur / hari raya
               unique (tenant_id, date) )
```

Tenant tanpa baris `schedule_settings` memakai `scheduling.DefaultSettings()`. Default hanya ada di Go, tidak di SQL. Perubahan pertama di CMS menyisipkan barisnya (upsert).

### 9.6 Order dan jadwal ulang

```sql
channels ( id, tenant_id, key text, name, is_active bool )

orders (
  id, tenant_id, customer_id, channel_id, external_order_ref text null,
  status text,                        -- lihat §13
  payment_status text,                -- lihat §14
  fulfillment_type text,              -- 'pickup' | 'delivery' (delivery dan address_id di M6)
  -- jadwal dikunci saat checkout (scheduling.Plan, §15)
  pickup_at, production_start_at, production_date date,   -- production_date: kunci batch (WIB)
  shopping_cutoff_at,                 -- cutoff milik order ini; cutoff batch = yang paling awal
  dp_due_at, balance_due_at,
  -- uang dikunci saat checkout (§14); pajak 0 sampai kebijakan pajak ditetapkan (§27)
  subtotal_idr, tax_idr, shipping_idr bigint,
  total_idr bigint,                   -- check: subtotal + tax + shipping
  dp_required_idr bigint,             -- check: 1..total; = total kalau wajib lunas
  full_payment_required bool,
  terms_version text, terms_accepted_at timestamptz,
  idempotency_key uuid,               -- unique per pelanggan: checkout ganda = satu order
  code text,                          -- 6 karakter acak tanpa huruf mirip (0 1 I L O), unique per tenant
  notes text,                         -- catatan pelanggan, maks 500, mis. tulisan di kue
  customer_name, customer_phone,      -- salinan saat checkout; nomor dari token (E.164)
  customer_email text null,
  unique (channel_id, external_order_ref)
)
order_items ( id, tenant_id, order_id, variant_id,
              product_name, variant_name,            -- disalin saat checkout
              quantity int check (1..1000), unit_price_idr bigint,
              production_minutes, min_notice_hours,  -- disalin saat checkout
              unique (order_id, variant_id) )

reschedule_requests (                 -- satu aksi massal oleh owner (M6.1, §16)
  id, tenant_id,
  idempotency_key uuid,               -- unique per tenant: klik ganda = satu pemindahan
  request text,                       -- isi permintaan (JSON kanonik); kunci sama + isi lain = ditolak
  shift_days int null,                -- 1..60; tepat satu dari shift_days dan new_date
  new_date date null,                 -- jam ambil setiap order tetap
  reason_code text,                   -- 'shop_closed' | 'ingredients' | 'equipment' | 'illness' | 'other'
  reason_text text,                   -- kata-kata owner, maks 300; wajib untuk 'other'
  created_by uuid, created_at timestamptz
)
order_reschedules (
  id, tenant_id, request_id, order_id,
  old_pickup_at timestamptz, new_pickup_at timestamptz,             -- check: hanya lebih lambat
  old_production_date date, new_production_date date,
  customer_response text,             -- 'pending' | 'accepted' | 'declined' | 'auto_accepted' | 'superseded'
  respond_by timestamptz null,        -- lewat itu dianggap setuju; null sampai pelanggan diberi tahu
  notified_at timestamptz null,       -- pesan pertama dibuat (M6.3); check: terisi bersama respond_by
  responded_at timestamptz null,
  unique (request_id, order_id)       -- dan paling banyak satu 'pending' per order
)
```

### 9.7 Produksi dan procurement

```sql
production_batches ( id, tenant_id, batch_date date,
                     status text default 'open',   -- 'open' → 'locked' (cutoff) → 'in_production' → 'done' (produksi selesai)
                     computed_at timestamptz null, -- hitungan terakhir yang berhasil
                     error text null,              -- alasan hitungan terakhir gagal; null setelah berhasil
                     unique (tenant_id, batch_date) )
batch_variant_totals ( tenant_id, batch_id, variant_id, quantity bigint,
                       primary key (batch_id, variant_id) )  -- jumlah per varian yang dibuat (M5.3); dari hitungan yang sama dengan U_c
batch_component_totals ( tenant_id, batch_id, component_id, units numeric,
                         primary key (batch_id, component_id) )  -- jejak audit: U_c per batch
batch_requirements ( tenant_id, batch_id, ingredient_id,     -- jumlah dalam satuan dasar (g, ml, pcs)
                     qty_needed bigint, qty_usable_stock bigint,
                     qty_ordered bigint,                       -- dipesan tapi belum datang (M4); hitungan tidak mengubahnya
                     qty_received bigint,                      -- sudah datang untuk baris ini (M4); sudah masuk stok
                     qty_to_buy bigint,                        -- needed - usable - ordered, minimal 0
                     supplier_id, pack_size numeric, pack_unit, pack_price_idr bigint,  -- kemasan default saat dihitung
                     packs_to_buy bigint,                      -- to_buy dibulatkan ke atas per kemasan
                     status text default 'needed',             -- 'needed' | 'ordered' | 'received'; diubah procurement
                     primary key (batch_id, ingredient_id) )
procurement_orders ( id, tenant_id, batch_id, batch_date date,
                     supplier_id null,                         -- null: "Belanja sendiri"
                     adapter_key text,                         -- 'manual' | 'whatsapp' (M4.2)
                     external_ref text null,                   -- mis. id pesan WhatsApp (M4.2)
                     status text,                              -- 'ordered' | 'received' | 'cancelled'
                     note, created_by, sent_at null, created_at, updated_at )
procurement_order_items ( id, tenant_id, order_id, ingredient_id,
                          qty bigint,                           -- dipesan, satuan dasar
                          packs, pack_size, pack_unit, pack_price_idr,   -- kemasannya; null tanpa kemasan
                          status text,                          -- 'ordered' | 'received' | 'cancelled'
                          qty_received bigint null, received_at null,
                          unique (order_id, ingredient_id) )
```

### 9.8 Pembayaran (ledger)

```sql
payment_policies ( tenant_id primary key,          -- tanpa baris: payments.DefaultPolicy()
                   dp_min_percent int,              -- 1..100, default 50
                   dp_covers_ingredient_cost bool,  -- default true
                   balance_due_hours_before int,    -- 0..168, default 12 (dari mulai produksi)
                   dp_invoice_valid_minutes int,    -- 30..10080, default 180
                   dp_min_total_idr bigint,         -- default 150000; di bawahnya wajib lunas (0 = DP untuk semua)
                   min_order_idr bigint,            -- default 0 = tanpa minimum
                   updated_at )                     -- default SQL sama dengan payments.DefaultPolicy (diuji)
payment_method_fees ( tenant_id, method,            -- tanpa baris: payments.DefaultFeeRules()
                      fixed_idr bigint, rate_bps int, vat_included bool, enabled bool,
                      updated_at, primary key (tenant_id, method) )
payments (
  id, tenant_id, order_id,
  kind text,                          -- 'dp' | 'balance' | 'full' | 'refund'
  provider text,                      -- 'midtrans' (M2.6b) | 'manual' | 'dev' (provider palsu, hanya development)
  method text null,                   -- 'qris' | 'bank_transfer' | 'ewallet' | 'minimarket'; kosong untuk manual dan refund
  external_id text,                   -- unique per provider
  checkout_url text,                  -- link bayar dari provider; kosong sampai tagihannya ada
  amount_idr bigint,                  -- bagian untuk order; refund bernilai negatif
  fee_idr bigint,                     -- "Biaya admin" yang dibayar pelanggan di atasnya; check: 0 untuk QRIS
  status text,                        -- 'pending' | 'paid' | 'expired' | 'failed'
  expires_at, paid_at,                -- check: paid_at terisi tepat saat status 'paid'
  raw jsonb,                          -- manual: bukti {reference, note, recorded_by}; provider: datanya sendiri (M2.6b)
  created_at, updated_at
)
-- Refund 'pending' = uang yang masih harus ditransfer balik (ADR 0004); paling banyak satu per order.
-- Terbayar = SUM(amount_idr) WHERE status='paid'. fee_idr tidak pernah dihitung sebagai terbayar.
-- Tidak ada kolom "sisa" yang di-update.
```

### 9.9 Pengiriman

```sql
shipments (
  id, tenant_id, order_id unique,
  biteship_draft_id text null, biteship_order_id text null, waybill_id text null,
  courier_company text, courier_type text,
  quoted_price_idr bigint, final_price_idr bigint null,
  status text,                        -- 'drafted' | 'booked' | 'picked' | 'delivered' | 'cancelled' | ...
  tracking_url text null, updated_at timestamptz
)
```

### 9.10 Foto (Storage)

Sejak M5.7 (ADR 0002). Foto disimpan di **Supabase Storage**, dan selalu di-upload **lewat API Go**, tidak pernah langsung dari browser ke Storage:

```sql
uploads (
  tenant_id, purpose,                  -- 'product_photo' | 'payment_proof'
  path,                                -- <tenant_id>/<uuid>.<jpg|png|webp>, dibuat server
  content_type,                        -- dibaca dari isi file: image/jpeg | image/png | image/webp
  size_bytes,                          -- 1 sampai 5 MiB
  uploaded_by, created_at,
  unreferenced_since,                  -- #96: job pembersihan pertama yang tidak menemukan rujukan; null selama dirujuk
  deleted_at,                          -- #96: sudah dihapus, path ditolak; objeknya menunggu dihapus dari Storage
  purged_at,                           -- #96: objeknya sudah hilang dari Storage
  primary key (tenant_id, purpose, path)
)
```

- **Dua bucket**, keduanya dibuat sekali di dashboard (README "Storage"):
  - `products`: publik. Storefront menampilkan foto dari `<SUPABASE_URL>/storage/v1/object/public/products/<image_path>`.
  - `payment-proofs`: privat. Staf membukanya lewat `OrderAdminService.GetPaymentProofUrl`, yang membuat signed URL berlaku 5 menit.
- **Upload** (`MediaService.UploadImage`, hanya owner, karena C2 dan C3 milik owner):
  - Jenis file dibaca dari isinya (`http.DetectContentType`), bukan dari nama atau header. Hanya JPEG, PNG, dan WebP yang diterima. SVG ditolak karena bisa membawa script.
  - Ukuran paling besar 5 MiB, lewat codec binary maupun JSON. Batas pesan `MediaService` dibuat cukup untuk foto 5 MiB dalam base64, dan foto yang lebih besar ditolak service dengan pesan per field.
  - CMS memperkecil dan meng-encode ulang foto di browser sebelum upload (sekitar 1600 piksel di sisi terpanjang). Encode ulang juga membuang metadata kamera, misalnya lokasi foto, yang tidak boleh ikut di foto produk publik. Server menyimpan byte apa adanya.
  - **Sebelum body dibaca:**
    - token dan izin `photos.create` (owner) diperiksa di lapisan HTTP (`AuthInterceptor.RequirePermission`);
    - paling banyak 4 upload berjalan bersamaan (`httpserver.LimitConcurrent`); yang kelima mendapat `Unavailable` ("coba lagi sebentar lagi").

    Connect membaca seluruh pesan sebelum interceptor berjalan. Tanpa dua pengaman ini, siapa pun bisa membuat server membaca pesan besar dulu baru ditolak. Kalau peran baru dicek di service, setelah body dibaca, satu pelanggan yang login dengan beberapa koneksi lambat bisa memenuhi semua slot. `ResourceExhausted` hanya berarti pesannya terlalu besar.
  - Path dibuat server dan selalu baru (`x-upsert: false`), jadi foto tidak pernah ditimpa. Foto produk boleh di-cache setahun.
  - **Foto bukti tidak boleh tertinggal di cache browser**, karena bisa memuat data rekening dan dibuka di perangkat dapur bersama. Objeknya disimpan dengan `no-store`, tetapi itu tidak cukup: untuk GET lewat signed URL, Supabase tidak mengirim `Cache-Control`, hanya `Expires` yang sama dengan habisnya tautan (diuji ke Storage asli 2026-12-17). Karena itu **CMS wajib mengambilnya dengan `fetch(url, { cache: "no-store" })`** dan menampilkannya dari blob, tidak pernah memasang tautannya di `src` atau membukanya di tab, dan service worker tidak menyimpannya (ADR 0003).
  - Urutannya: simpan di Storage dulu, lalu catat di `uploads`. Kalau pencatatan gagal, yang tersisa hanya file yatim, bukan path tercatat tanpa foto.
  - **Tidak lewat `outbox`.** Byte foto datang bersama request, dan hasil upload adalah jawaban request itu sendiri. Tidak ada efek yang perlu diulang nanti. Kalau Storage gagal, owner langsung diminta mencoba lagi, dan tidak ada perubahan data yang perlu dibatalkan.
- **Path hanya diterima kalau tercatat di `uploads`** untuk tenant dan tujuan yang sama:
  - `image_path` produk (`CreateProduct`, `UpdateProduct`; kosong berarti tanpa foto);
  - `proof_path` pembayaran manual (`RecordManualPayment`, opsional, §14).

  Path lain ditolak dengan pesan per field. Dengan begitu tidak ada yang bisa menunjuk foto toko lain atau path yang tidak pernah di-upload. Database ikut menjaga: path wajib diawali `tenant_id` pemiliknya, dan ekstensinya harus cocok dengan jenis file.
- **Kunci Storage:** `SUPABASE_SECRET_KEY` (§28) hanya ada di server. Kunci ini melewati RLS Storage, jadi browser tidak pernah memegangnya. Kunci `sb_secret_…` dikirim di header `apikey` saja; kunci service_role lama juga dikirim di `Authorization`. Tanpa kunci, upload dan tautan bukti mendapat `Unavailable`. Di production kunci ini wajib.
- **Pembersihan foto yang tidak terpakai** (sejak #96, ADR 0005):
  - **Yang dihapus:** upload yang tidak dirujuk `image_path` produk mana pun (aktif atau tidak) maupun `proof_path` pembayaran manual atau refund mana pun, **selama 7 hari** (`media.UnusedFor`). Ini mencakup upload yang tidak pernah dipakai dan foto produk lama setelah diganti.
  - **Masa tenggang dihitung sejak tidak dirujuk, bukan sejak upload.** Job harian `clean-uploads` (03.30 WIB, juga saat worker start) memberi tanda `unreferenced_since` pada upload yang tidak dirujuk, dan menghapus tanda itu kalau upload dirujuk lagi. Memakai path (simpan produk, catat pembayaran) juga menghapus tandanya, jadi foto yang dipasang lalu dilepas di antara dua job mendapat seminggu penuh lagi. Foto produk yang diganti hari ini baru hilang seminggu kemudian, jadi halaman storefront yang masih di-cache tidak langsung rusak.
  - **Rujukan ditanyakan ke modul pemiliknya** lewat port `media.InUse`: `catalog.Reader.ProductPhotosInUse` dan `payments.Proofs.InUse`.
  - **Path yang dirujuk tidak pernah dihapus:**
    - `CheckProductPhoto` dan `CheckPaymentProof` mengunci baris upload (UPDATE yang menghapus tandanya) dan menolak upload yang sudah dihapus. `catalog` (simpan produk) dan `orders` (pembayaran manual, refund) memanggilnya di dalam transaksi yang menulis path itu.
    - Penghapusan mengunci baris yang sama `FOR UPDATE` dan menanyakan rujukan sekali lagi di transaksi itu.
    - Jadi path yang sedang dipakai membuat penghapusan menunggu lalu tetap disimpan. Kalau penghapusan lebih dulu, pemakaiannya ditolak dengan "Foto tidak ditemukan. Upload ulang fotonya."
  - **Objek dihapus lewat outbox.** Transaksi penghapusan mengisi `deleted_at` dan menulis `media.upload.deleted`. Job `purge-upload` menghapus objeknya dari Storage (`DELETE /object/<bucket>` dengan `prefixes`; objek yang sudah tidak ada bukan error), lalu mengisi `purged_at`. Job itu tidak pernah menyentuh upload yang belum ditandai. Retry-nya bawaan River (sekitar tiga minggu); upload yang masih belum terhapus dikirim ulang event-nya oleh job harian berikutnya, misalnya kalau event-nya sampai ke worker tanpa Storage.
  - **Catatannya** adalah baris `uploads` itu sendiri (tidak pernah dihapus), ditambah log INFO berisi bucket dan path.
  - Tanpa `SUPABASE_SECRET_KEY`, worker tidak menjalankan pembersihan.
  - **Belum dibersihkan:** objek yang tersimpan di Storage tetapi pencatatannya gagal, sehingga tidak punya baris `uploads`. Menemukannya butuh daftar isi bucket. Untuk satu toko, jumlahnya sangat kecil.

**Otorisasi:** backend Go memakai satu koneksi DB. Otorisasi ditegakkan di service setiap modul, dan setiap query di-scope dengan `tenant_id` (serta `customer_id` untuk data milik pelanggan).

**Row level security:** setiap tabel di schema `public` (termasuk `goose_db_version`) mengaktifkan RLS **tanpa policy**. Supabase membuka schema `public` lewat Data API dan anon key ikut terkirim ke browser, jadi tanpa RLS siapa pun bisa membaca tabel langsung. Go terhubung sebagai pemilik tabel sehingga tidak terpengaruh. Setiap migrasi yang membuat tabel wajib menyertakan `enable row level security`; integration test skema gagal kalau ada yang lupa. Kalau suatu saat Go memakai role DB terpisah (bukan pemilik tabel), role itu butuh `BYPASSRLS` atau policy eksplisit.

Di project Supabase, **Data API dimatikan** dan "Automatically expose new tables" mati, sementara "automatic RLS" menyala. Frontend tidak pernah mengakses tabel; supabase-js hanya dipakai untuk Auth, yang tidak bergantung pada Data API. Foto di-upload lewat API Go (§9.10), dan storefront hanya membaca bucket publik `products`. Jadi ada tiga lapis: Data API mati, tabel tidak dibuka otomatis, dan RLS aktif.

---

## 10. Recipe engine (murni dan teruji)

```go
package recipe

type ModelType string

const (
    Affine    ModelType = "affine"    // a + b*u
    Power     ModelType = "power"     // a * u^b
    Piecewise ModelType = "piecewise" // interpolasi antar titik ukur
    Formula   ModelType = "formula"   // ekspresi bebas, variabel u
)

// Model menghitung jumlah bahan untuk u unit KOMPONEN (bukan varian),
// SEBELUM waste_factor. u boleh pecahan (mis. 1.5 loyang).
type Model interface {
    Resolve(u float64) (float64, error) // hasil wajib finite dan >= 0
    Type() ModelType
}
```

Bentuk `params` per model:

```jsonc
{ "a": 10, "b": 90 }                      // affine
{ "a": 100, "b": 0.926 }                  // power
{ "points": [[1,100],[2,190],[4,360]] }   // piecewise
{ "expr": "10 + 90*u" }                   // formula
```

Rumus dari user dikompilasi sekali dengan `expr-lang/expr`, hanya variabel `u` yang tersedia, dan hasilnya divalidasi:

```go
prog, err := expr.Compile(spec.Expr,
    expr.Env(map[string]any{"u": 0.0}),
    expr.AsFloat64(),
)
if err != nil {
    return nil, fmt.Errorf("compile formula: %w", err)
}

// di Resolve:
out, err := expr.Run(prog, map[string]any{"u": u})
if err != nil {
    return 0, fmt.Errorf("run formula: %w", err)
}
v := out.(float64)
if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
    return 0, ErrInvalidResult
}
```

`fit.go` menyediakan `FitAffine`, `FitPower` (least squares di ruang log-log), dan `FitPiecewise`. Hasil fit disimpan ke `params` (lewat `recipe.Params`, kebalikan dari `Build`); titik ukur mentah disimpan ke `measured_points`.

Aturan fit:
- Setiap titik ukur: `u` > 0, jumlah >= 0, finite. Selain itu `ErrFit` yang menyebut nomor titiknya.
- Paling banyak 100 titik (`recipe.MaxPoints`), untuk fit maupun model `piecewise`. Dapur biasanya mengukur segelintir titik. Ratusan titik hampir pasti salah input, dan setiap batch mengevaluasinya.
- `FitAffine`: kuadrat terkecil biasa. Kalau garis terbaiknya punya `a` < 0, fit diulang lewat titik nol (`a` = 0). Kalau hanya ada satu nilai `u` yang berbeda, juga lewat titik nol. Kemiringan negatif (jumlah turun saat `u` naik) ditolak.
- `FitPower`: semua jumlah harus > 0 (nol tidak punya logaritma), minimal dua nilai `u` yang berbeda, dan `b` negatif ditolak.
- **Jumlah datar (`FitAffine` dan `FitPower`, #54):** kuadrat terkecil pada jumlah yang tidak berubah meninggalkan kemiringan yang hampir nol, kadang negatif. Kalau perubahan model di sepanjang rentang `u` terukur tidak lebih dari `slack` (toleransi `Validate`) dari rata-rata jumlah, datanya datar: hasilnya `a` = rata-rata jumlah, `b` = 0. Untuk affine perubahannya `|b|`·(u terbesar − u terkecil), untuk power sekitar rata-rata·`|b|`·ln(u terbesar / u terkecil). Penurunan yang lebih besar tetap ditolak.
- `FitPiecewise`: titik diurutkan, jumlah untuk `u` yang sama dirata-rata, dan data yang turun ditolak dengan menyebut di `u` berapa.
- **Fit tidak pernah mengembalikan model yang akan ditolak `Validate`.** Contoh yang ditemukan property test: lonjakan 500× antara 12,5 dan 13 unit menghasilkan `b` ≈ 158, yang meluap sebelum u = 100; hasilnya `ErrFit` ("model tidak layak pakai, periksa titik ukur").
- `FitAll` menjalankan ketiganya untuk dibandingkan di CMS. Setiap hasil membawa model atau alasan gagal, plus laporan kecocokan: R², selisih per titik (untuk grafik), dan selisih terbesar absolut maupun relatif.
- **Kurva grafik fit (`recipe.Curve`, M5.2):** setiap model yang cocok juga membawa titik kurvanya, karena browser tidak boleh menghitung rumus sendiri. Sampelnya u = 0 lalu 200 langkah sama sampai u = 100 (rentang `Validate`). Kalau titik ukur terjauh di atas 100, kurva diteruskan sampai kelipatan 100 terkecil yang tidak kurang dari titik itu, jadi setiap langkah tetap kelipatan 0,5. Jumlah di kurva sebelum `waste_factor` dan tanpa pembulatan, sama dengan titik ukur. Kurva berhenti sebelum u pertama yang tidak bisa dihitung model, jadi bisa berisi kurang dari 201 titik; model hasil fit lolos `Validate`, jadi itu hanya mungkin di atas 100.

**Kontrak bersama semua model** (ditegakkan di satu tempat, `evaluate`, bukan per model):
- `u` harus finite dan `>= 0` (boleh pecahan); selain itu `ErrInvalidUnits`.
- **`Resolve(0) == 0` untuk semua model**, termasuk `affine` yang punya bagian tetap `a`: tidak ada pesanan, tidak ada bahan.
- Hasil selalu finite dan `>= 0`; selain itu `ErrInvalidResult`.

**Detail per model:**
- `affine` dan `power`: `a`, `b` finite dan `>= 0`.
- `piecewise`: 1 sampai 100 titik; `u` > 0 dan naik tegas; jumlah bahan tidak turun. Interpolasi linear dimulai dari titik implisit (0, 0); di atas titik terakhir, kemiringan segmen terakhir diteruskan (batch bisa lebih besar dari yang pernah diukur).
- `formula`: sandbox `expr-lang/expr`. Hanya variabel `u`; fungsi yang tersedia hanya `abs`, `ceil`, `floor`, `round`, `max`, `min`, plus operator pangkat `**`/`^`. Fungsi waktu (`now()`, `date()`) dan fungsi koleksi dimatikan, jadi hasilnya deterministik. Rumus maksimal 500 karakter dan 200 node AST; memori saat berjalan dibatasi VM `expr`.
- `params` dibaca ketat: field tak dikenal, field wajib yang hilang, atau data sisa ditolak (`ErrInvalidParams`).

**Invariant yang diuji (property test dengan `pgregory.net/rapid`, plus fuzz test untuk sandbox rumus):**
- `Resolve(0) == 0`
- hasil selalu finite dan >= 0
- tidak turun ketika `u` naik
- untuk Power dengan `b < 1`: `Resolve(k) <= k * Resolve(1)` untuk `k >= 1` (untuk `k < 1` pertidaksamaannya memang terbalik)

**Validasi saat menyimpan resep (`recipe.Validate`):** CMS menolak resep yang melanggar invariant di rentang u = 0.5..100, diperiksa per langkah 0,5. Kesalahan ditangkap saat input. Keterbatasan: penurunan yang mulai dan selesai di antara dua titik sampel bisa lolos; saat berjalan, rumus seperti itu tetap menghasilkan angka finite dan >= 0.

**Aturan presisi (`recipe.Quantity`):** hitung `float64` per komponen → kali `waste_factor` (harus `>= 1`) → **bulatkan ke satuan bulat** per komponen → jumlahkan lintas komponen sebagai `int64` → bulatkan ke `pack_size` paling akhir. Cara membulatkan per satuan dasar bahan:
- `g`, `ml`: ke terdekat (setengah menjauhi nol).
- `pcs`: **ke atas**, karena satu adonan tidak bisa memakai sebagian telur. Sisa pembulatan float (mis. 3,0000000000000004 butir) tidak dianggap tambahan satu butir.

Jumlah di atas 2^53 ditolak karena tidak lagi presisi di `float64`.

---

## 11. Agregasi batch

Batch = semua order dengan `production_date` yang sama. Karena produksi paling lama 4 jam, `production_date` hampir selalu sama dengan tanggal pengambilan; dihitung dari `pickup_at − production_minutes`.

Dijalankan sebagai **job** dalam **satu transaksi**, deterministik:

```
RecomputeBatch(ctx, tenantID, date):
  tx := begin
  lock baris production_batches (SELECT ... FOR UPDATE)
  items := orders.CommittedItems(tx, tenant, date)
           // status 'confirmed' ke atas, payment_status 'dp_paid' atau 'paid_in_full'
  simpan jumlah per varian ke batch_variant_totals   // untuk dapur: "12 donut coklat, 8 donut keju"

  // Tingkat 1: varian → unit komponen (linear)
  U := map[componentID]float64{}
  for item in items:
    for vc in catalog.ComponentsOf(item.VariantID):
      U[vc.ComponentID] += item.Quantity * vc.UnitsPerItem
  simpan U ke batch_component_totals

  // Tingkat 2: komponen → bahan (NON-LINEAR, diterapkan ke total U_c)
  needed := map[ingredientID]int64{}
  for componentID, u := range U:
    for ci in catalog.IngredientsOf(componentID):
      amt := recipe.Build(ci).Resolve(u) * ci.WasteFactor
      needed[ci.IngredientID] += round(amt)

  // Tingkat 3: kurangi stok yang BOLEH dihitung, bulatkan ke kemasan
  for ingID, total := range needed:
    usable := inventory.UsableStock(tx, ingID, date)     // lihat §12
    net    := max(0, total - usable)
    sup    := catalog.DefaultSupplier(tx, ingID)
    upsert batch_requirements(total, usable, ceilToPack(net, sup.PackSize), ...)
  commit
```

**Contoh:** 6 donut coklat + 6 donut keju. Tingkat 1 menghasilkan 12 porsi adonan donut, 6 porsi topping coklat, dan 6 porsi topping keju. Rumus adonan dihitung sekali untuk `u = 12`, bukan dua kali untuk `u = 6`. Penghematan dari adonan bersama tetap terjaga.

**Invariant kunci (diuji):**
- Rumus diterapkan ke total unit komponen per batch, bukan per order dan bukan per varian.
- Recompute idempoten: dua kali jalan, hasil sama.
- Baris berstatus `ordered` atau `received` tidak ditimpa diam-diam. Kalau kebutuhan naik setelah bahan dipesan, selisihnya muncul sebagai kebutuhan tambahan.
- Kalau resep gagal dievaluasi, batch ditandai `error`, job gagal dengan pesan jelas (komponen dan bahan mana), dan alert dikirim. Sistem tidak menebak.

**Implementasi** (sejak M3.1):
- **Inti hitungan murni**, tanpa database:
  - `aggregation.Totals` menghitung tingkat 1 dan 2.
  - `aggregation.Shop` menghitung tingkat 3: kurangi stok yang boleh dihitung dan yang sudah dipesan, lalu bulatkan ke atas per kemasan default.
  - Urutan input tidak mengubah hasil; ini dibuktikan dengan golden test dan test urutan acak.
- **`aggregation.Engine.Recompute`** menjalankan satu tanggal dalam satu transaksi dengan baris `production_batches` dikunci. Semua data dibaca ulang, lalu seluruh hasil ditulis. Karena itu hitungan idempoten, termasuk kalau dua hitungan berjalan bersamaan: yang kedua menunggu, lalu menulis hasil yang sama.
- **Yang dipesan procurement tidak pernah ditimpa**:
  - Hitungan tidak pernah mengubah `qty_ordered`, `qty_received`, dan `status`. Kolom-kolom itu hanya diubah procurement lewat `aggregation.Purchasing`, yang langsung menghitung ulang batch-nya dalam transaksi yang sama.
  - `qty_ordered` berarti **dipesan tapi belum datang**. Begitu barang datang, jumlahnya pindah ke stok (dihitung lewat `qty_usable_stock`), sehingga barang yang sama tidak pernah terhitung dua kali.
  - Baris yang sudah `ordered` atau `received` tetap ada walaupun bahannya tidak dibutuhkan lagi.
  - Kalau kebutuhan naik setelah dipesan, selisihnya menjadi `qty_to_buy`.
  - Hanya baris `needed` yang tidak dibutuhkan lagi yang dihapus.
- **Stok** (sejak M3.2): `inventory.Reader.Usable` memberi stok yang boleh dihitung untuk tanggal batch (§12). Stok yang dihitung dibatasi sebesar kebutuhan.
- **Stok dialokasikan urut tanggal**, supaya satu gram tidak dihitung dua batch:
  - Batch tanggal D hanya mendapat stok dikurangi jatah batch sebelum D yang belum `done` (`ClaimedBefore`, dari `qty_usable_stock` mereka).
  - Karena itu, hitungan ulang batch D selalu diikuti batch-batch sesudahnya, berurutan (`Engine.RecomputeFrom`). Batch yang lebih awal bisa mengambil kembali jatah dari batch yang lebih akhir.
  - Jatah batch sebelumnya dikurangkan utuh, walaupun sebagian berasal dari lot yang sudah tidak berlaku lagi di tanggal D. Akibatnya paling banter batch D membeli sedikit lebih banyak, tidak pernah kurang (§12).
  - **Kecuali barang segar milik satu batch** (sejak #92). Bahan `never` yang datang untuk batch D hanya dihitung untuk D (§12), jadi tidak dibagi urut tanggal: `inventory.Reader.Usable` memisahkan stok bersama (`Shared`) dari stok milik batch itu (`Own`), dan jatah batch sebelumnya hanya dikurangkan dari stok bersama. Jatah batch lain atas bahan `never` selalu berasal dari lot milik batch itu sendiri, jadi tidak pernah menyentuh lot D. Tanpa ini, dua hari berturut-turut yang sama-sama menerima krim segar membuat hari kedua membeli lagi.
- **Hitungan batch satu toko bergantian** (sejak M6.1), karena semua batch berbagi satu stok:
  - Setiap transaksi yang mengunci batch mengambil advisory lock per tenant dulu (`EnsureBatch` dan `LockBatch` di repo), baru baris batch-nya. **Urutan kunci selalu sama**, supaya dua transaksi tidak saling menunggu: pesanan pembelian → kunci tenant → baris batch → stok bahan. Karena itu "barang datang" mengunci batch-nya sebelum menyentuh stok, sama seperti "Produksi selesai".
  - Hitungan berantai menanyakan batch berikutnya setelah setiap batch, bukan membaca daftarnya sekali di awal. Batch yang ditambahkan hitungan lain di tengah jalan jadi ikut dihitung ulang.
  - Tanpa keduanya, dua hari yang pindah bersamaan bisa sama-sama menghitung stok yang sama, dan bahannya kurang tanpa peringatan (temuan review #79).
- **Kalau resep rusak**:
  - Daftar belanja terakhir yang benar tetap disimpan.
  - Batch mendapat `error` berbahasa Indonesia yang menyebut nama komponen dan bahannya.
  - Job-nya dibatalkan (tidak diulang) dengan alert ERROR, karena tidak akan sembuh sampai resepnya diperbaiki. Perbaikan resep sendiri akan memicu hitungan ulang.
- **Pemicu hitungan ulang**:
  - event `order.confirmed` dan `order.cancelled` → batch tanggal produksi order itu, lalu semua batch sesudahnya;
  - event `order.rescheduled` (M6.1) → satu job untuk tanggal yang ditinggalkan, tanggal tujuan (walaupun batch-nya belum ada), dan semua batch sesudahnya, urut tanggal. Dua job terpisah bisa membuat batch tujuan menghitung stok yang masih tercatat dijatah batch lama. Order yang masih menunggu DP tidak ada di batch mana pun, jadi tidak memicu hitungan;
  - `catalog.recipe_changed` dan `inventory.stock_changed` → semua batch dari hari ini yang belum `done`;
  - tombol "Hitung ulang" di CMS, misalnya setelah harga kemasan diubah (perubahan kemasan belum memicu event).
- **Job hitungan ulang sengaja tidak dibuat unik.** River akan menolak job baru selama job yang sama masih berjalan, dan job yang sedang berjalan itu bisa belum melihat order terbaru. Hitungan tambahan hanya makan waktu, tidak mengubah hasil.
- **Tampilan CMS** (`BatchService`): nama bahan dan komponen, kemasan dan supplier-nya, dan perkiraan biaya (jumlah kemasan × harga kemasan). Baris diurutkan per supplier lalu nama bahan, supaya ibu bisa belanja per toko. Bahan tanpa harga kemasan dihitung terpisah (`unpriced`).
- **Jumlah per varian** (`variant_totals`, sejak M5.3) untuk layar produksi dapur, urut nama produk lalu nama varian:
  - Disimpan oleh hitungan yang sama dengan `batch_component_totals`, dalam transaksi yang sama, dan diganti utuh setiap hitungan. Dengan begitu "12 coklat + 8 keju" selalu cocok dengan "20 porsi adonan".
  - Tidak dibaca langsung dari order. Kalau dibaca langsung, angkanya bisa berbeda dengan total komponen sebelum worker menghitung ulang, saat resep rusak (keduanya tetap hasil terakhir yang benar), dan setelah batch `done` (tetap tercatat apa yang dibuat hari itu).
  - Varian yang belum punya komponen tetap dihitung; ia hanya tidak menambah bahan.
  - Nama produk dan varian diambil dari katalog saat dibaca, seperti nama komponen.
  - Tampilan membaca batch, jumlah per varian, total komponen, dan daftar belanja dalam satu transaksi, dengan baris batch dikunci `FOR SHARE`. Hitungan ulang tidak bisa commit di antaranya, jadi yang tampil selalu hasil satu hitungan.

**Status batch dan produksi** (sejak M3.3):

| Status | Kapan | Oleh |
|---|---|---|
| `open` | Batch dibuat saat order pertama untuk tanggal itu terkonfirmasi | Worker |
| `locked` | Cutoff belanja batch lewat (cutoff paling awal di antara order-nya, §15) | Job `lock-batches`, tiap menit. Batch tanpa order yang dihitung tidak punya cutoff dan tetap `open` |
| `in_production` | Order pertama hari itu ditandai "diproduksi" (event `order.status_changed`) | Worker. Tidak ada tombol terpisah (diputuskan 2026-09-29) |
| `done` | Ibu menekan **"Produksi selesai"** (`CompleteBatch`) | Ibu atau owner |

- Perpindahan status hanya maju dan dijaga di database (`SetBatchStatus` hanya dari status asal yang disebut), jadi langkah yang sudah terjadi tidak mengubah apa pun.
- `locked` adalah tanda untuk ibu bahwa daftar belanja sudah final. Checkout sudah menolak order baru untuk tanggal itu sejak cutoff (§15); jadwal ulang dari toko bisa menambah order kalau order lama hari itu ikut pindah (§16). Hitungan ulang tetap berjalan, misalnya untuk DP yang masuk dalam masa jeda, dan selisihnya muncul sebagai tambahan belanja.
- **"Produksi selesai"** berjalan dalam satu transaksi dengan baris batch dikunci, hanya pada hari produksi atau sesudahnya, dan hanya sekali:
  1. Kebutuhan resep setiap bahan (`qty_needed`) diambil dari stok (§12). Untuk bahan `never`, lot yang dibeli untuk batch itu diambil dulu, lalu lot yang tidak dihitung batch mana pun, dan lot untuk batch berikutnya paling akhir, supaya krim batch berikutnya yang datang lebih awal tidak terpakai.
  2. Batch menjadi `done`, sehingga jatah stoknya dilepas dan batch berikutnya dihitung ulang dengan sisanya.
  3. Tercatat di audit (`aggregation.batch.completed`) dan event `batch.completed`.
- **Tidak ada "batalkan selesai".** Kesalahan diperbaiki lewat stok opname, supaya ledger tetap jujur.
- **Batch `done` tidak dihitung ulang** (sejak M5.3). Isinya catatan apa yang dibuat hari itu, dan stoknya sudah diambil. Order yang batal atau di-refund sesudah "Produksi selesai" tidak mengubahnya; tombol "Hitung ulang" mengembalikannya apa adanya.

---

## 12. Stok dan bahan rusak

Sisa produksi boleh dihitung untuk pesanan berikutnya, **tapi** kenyataannya bisa rusak (bau, berjamur). Aturannya: **kalau ragu, jangan dihitung.** Kekurangan bahan di hari produksi jauh lebih mahal daripada kelebihan belanja sedikit.

**Stok yang boleh dihitung (`UsableStock`)** untuk batch tanggal D:

| Kondisi lot | Dihitung? |
|---|---|
| Bahan awet (`leftover_policy = auto`), belum lewat `expires_at` pada tanggal D | Ya |
| Bahan mudah rusak (`leftover_policy = confirm`), sudah dicek "masih bagus" dalam 24 jam terakhir | Ya |
| Bahan mudah rusak, **belum dicek** | **Tidak** |
| Sudah lewat `expires_at` pada tanggal D | Tidak |
| `leftover_policy = never` (mis. bahan yang ibu selalu beli baru), barang yang datang dari pesanan pembelian **untuk batch tanggal D** (sejak #92), sudah dicek "masih bagus" dalam 24 jam terakhir (dianggap dicek saat diterima) | Ya, hanya untuk batch D |
| `leftover_policy = never`, belum dicek dalam 24 jam, sisa batch lain, barang untuk tanggal lain, atau belanja masuk manual | Tidak |

**Alur cek stok di PWA ibu:**
1. Sebelum cutoff belanja, PWA menampilkan daftar "Cek sisa bahan": semua lot mudah rusak yang masih ada.
2. Ibu mencium atau melihat, lalu menekan **Masih bagus** atau **Buang** (dengan alasan: bau, berjamur, kedaluwarsa, lainnya).
3. **Buang** mencatat pergerakan `waste` di ledger. Lot jadi `discarded`. Batch dihitung ulang, dan kekurangannya otomatis masuk daftar belanja.
4. Lot yang tidak dicek sampai cutoff dianggap tidak ada. Daftar belanja tetap aman.

**Pergerakan stok:**
- Bahan dari supplier diterima (checklist `received`) → `receive` dan lot baru dengan `expires_at = received_at + shelf_life_days`.
- Batch selesai → `consume` sesuai hasil agregasi, diambil dari lot tertua dulu (FIFO); bahan `never` dari lot yang dibeli untuk batch itu dulu, lot batch berikutnya paling akhir (#92). Sejak M3.3 (`inventory.Consumer`):
  - Hanya lot `available` yang dipakai; lot kedaluwarsa tidak dianggap terpakai.
  - Lot yang habis ditandai `exhausted`.
  - Stok tidak pernah negatif. Kebutuhan yang tidak ada di ledger, misalnya belanjaan yang lupa dicatat, dilaporkan sebagai **tidak tercatat** (`missing`), supaya ibu membetulkannya lewat opname.
  - Bahan dikunci urut ID, supaya dua pemakaian tidak saling menunggu.
  - Satu event `inventory.stock_changed` ditulis untuk semua bahan yang berkurang.
- Stok opname sewaktu-waktu → `adjust` dengan alasan.

Semua perubahan lewat ledger, jadi selalu bisa dijawab "kenapa stok tepung sekarang 300 g". Data `waste` juga berguna untuk melihat bahan mana yang sering terbuang, misalnya supaya butter dibeli dalam kemasan lebih kecil.

**Implementasi** (sejak M3.2; modul `inventory`, `InventoryService`):
- **Aturan tabel di atas** ada di satu fungsi murni, `inventory.Countable`, dengan test untuk setiap baris dan batasnya:
  - Lot dihitung hanya kalau `available` dan masih ada isinya.
  - "Belum lewat `expires_at` pada tanggal D" berarti lot masih berlaku sampai **akhir** hari D (00.00 WIB hari berikutnya).
  - Cek "masih bagus" berlaku 24 jam dihitung dari saat batch dihitung. Kalau jendela 24 jam itu lewat, hitungan berikutnya berhenti menghitung lot itu, dan daftar belanja naik. Itu arah yang aman.
  - **Bahan `never`** (sejak #92): lot dari pesanan pembelian menyimpan tanggal batch pesanannya (`stock_lots.batch_date`), dan dihitung hanya untuk batch bertanggal sama, selama masih `available`, ada isinya, belum kedaluwarsa pada hari itu, dan **sudah dicek "masih bagus" dalam 24 jam**, sama seperti bahan `confirm`: barangnya dianggap dicek saat diterima, dan setelah 24 jam ibu harus mengeceknya lagi supaya tetap dihitung. Sisanya tetap tidak pernah dihitung untuk hari lain. Sebelumnya lot `never` tidak pernah dihitung, sehingga setelah barangnya datang daftar belanja meminta membelinya lagi. Belanja segar untuk satu batch dicatat lewat procurement ("Belanja sendiri" kalau tanpa supplier); belanja masuk manual tidak terikat ke batch, jadi bahan `never`-nya tidak dihitung.
- **Belanja masuk** (sebelum M4, diisi ibu dari PWA):
  - Setiap belanjaan menjadi lot baru dan pergerakan `receive`.
  - **Barang segar dianggap sudah dicek "masih bagus" saat diterima** (diputuskan 2026-09-29), sehingga langsung dihitung. Setelah 24 jam, aturan cek ulang tetap berlaku. Ini juga berlaku untuk barang yang diterima dari pesanan pembelian (§19).
  - `expires_at` = tanggal belanja + umur simpan bahan, atau diisi manual. Tanggal belanja paling lama 30 hari ke belakang.
- **Cek sisa bahan**:
  - Daftarnya berisi lot bahan `confirm` yang belum dicek "masih bagus" dalam 24 jam, lot bahan `never` untuk batch hari ini atau sesudahnya yang belum dicek dalam 24 jam (sisa bahan `never` tidak pernah dihitung, jadi tidak perlu dicek), ditambah lot yang sudah kedaluwarsa.
  - **Masih bagus** menambah catatan cek. Lot yang sudah kedaluwarsa tidak bisa dinyatakan masih bagus.
  - **Buang** mencatat pergerakan `waste` sebesar semua sisa, dengan alasan (bau, berjamur, kedaluwarsa, atau lainnya dengan catatan), lalu menandai lot `discarded`.
- **Stok opname per bahan** (diputuskan 2026-09-29). Ibu mengisi jumlah yang ada sekarang, dengan alasan wajib:
  - Kalau lebih sedikit dari catatan, selisihnya dikurangi dari lot tertua dulu, dan lot yang habis ditandai `exhausted`.
  - Kalau lebih banyak, selisihnya ditambahkan ke lot `available` terbaru, atau ke lot `adjustment` baru kalau tidak ada. Untuk bahan `never`, lot yang dipesan untuk satu batch dilewati (#92): kelebihan itu sisa, bukan bagian barang segar milik batch itu.
  - Jumlah yang sama dengan catatan tidak mengubah apa pun.
- **Kunci per bahan**: setiap perubahan stok memakai advisory lock per bahan dalam satu transaksi, jadi saldo yang dibaca tetap benar selama dipakai. Setiap perubahan diaudit (§22) dan menulis event `inventory.stock_changed`, sehingga daftar belanja mendatang dihitung ulang.
- **Lot kedaluwarsa**: job `expire-lots` berjalan setiap hari pukul 00.05 WIB (juga saat worker start) dan menandai lot `expired`. Stoknya tetap di ledger sampai ibu menekan "Buang". Penandaan ini tidak mengubah daftar belanja, karena lot itu memang sudah tidak dihitung untuk batch sesudah tanggal kedaluwarsanya.
- **Invariant yang diuji**:
  - Saldo = jumlah ledger. Property test menjalankan belanja masuk, opname, cek, dan waktu yang maju secara acak.
  - Lot tidak pernah negatif.
  - Opname selalu menyisakan tepat jumlah yang dihitung.
  - Ledger menolak UPDATE dan DELETE.
  - Pergerakan tidak bisa mengaku milik bahan lain selain bahan lot-nya.

---

## 13. Lifecycle order

Status order dan status pembayaran dipisah. Order punya aturan transisi; pembayaran punya ledger.

```mermaid
stateDiagram-v2
  [*] --> awaiting_dp
  awaiting_dp --> confirmed: DP terbayar
  awaiting_dp --> expired: invoice DP kedaluwarsa
  confirmed --> in_production: lunas + batch mulai
  confirmed --> cancelled: tidak lunas sampai tenggat (DP hangus)
  confirmed --> cancelled: pelanggan tolak jadwal ulang (refund)
  in_production --> ready
  ready --> out_for_delivery: kurir Biteship dikonfirmasi
  ready --> completed: diambil sendiri
  out_for_delivery --> completed: webhook delivered
```

**Aturan penjaga** (di fungsi domain `orders.Transition`, diuji):
- `confirmed` hanya kalau `payment_status` minimal `dp_paid`. `expired` hanya kalau belum ada pembayaran sama sekali.
- `in_production`, `ready`, `out_for_delivery`, dan `completed` hanya kalau `payment_status = paid_in_full`. `ready` ikut dijaga walaupun letaknya di tengah, supaya order yang di-refund saat produksi berhenti di tempat. Tidak ada jalur untuk menyerahkan kue yang belum lunas.
- `cancelled` hanya dari `confirmed`, dan hanya kalau pembayarannya sudah ditutup (`forfeited` atau `refunded`). Pembatalan dan refund manualnya dicatat dalam satu transaksi.
- `ready → completed` hanya untuk ambil sendiri. `ready → out_for_delivery → completed` hanya untuk delivery.
- **M2 hanya melayani ambil sendiri** (diputuskan 2026-09-25). Pengantaran yang diatur toko dan pelanggan di luar sistem tetap tercatat sebagai ambil sendiri. Delivery lewat Biteship menyusul di M6.
- Order masuk agregasi sejak `confirmed` (setelah DP), sesuai kebiasaan ibu belanja setelah ada pesanan yang pasti (`Status.CountsForProduction`: `confirmed` sampai `completed`).

Test mencoba setiap kombinasi status asal × status tujuan × status pembayaran × cara pengambilan. Property test menjalankan urutan acak (uang masuk, hangus, refund, percobaan transisi) dan memastikan order tidak pernah masuk status serah terima tanpa lunas.

**Operasional order di CMS** (`orders.Admin` lewat `OrderAdminService`, sejak M2.8a; siapa boleh apa di §8):
- **Daftar order** per tanggal produksi, paling panjang 92 hari sekali tampil dan 200 baris, diurutkan menurut jam ambil. Bisa disaring menurut status, dan dicari dengan kode order, nomor HP (boleh ditulis `0812-3456-7890`), atau nama pelanggan.
- **Setiap perubahan berjalan dalam satu transaksi dengan baris order dikunci** (`select … for update`). Dua staf yang bertindak bersamaan jadi bergantian, tidak saling menimpa.
- Setiap perubahan menulis event outbox: `order.status_changed`, `order.payment_received`, `order.confirmed`, `order.cancelled`, atau `order.expired`. Event membawa `production_date`, supaya agregasi (M3) tahu batch mana yang dihitung ulang.
- **Status produksi** (`AdvanceOrder`): `in_production` → `ready` → `completed`, hanya lewat `orders.Transition`, jadi setiap langkah wajib lunas. Meminta status yang sudah berlaku tidak mengubah apa pun, jadi ketukan ganda aman.
- **Pembatalan** (`CancelOrder`): hanya owner, alasan wajib, dan diaudit (§22).

  | Cara | Syarat | Hasil |
  |---|---|---|
  | `unpaid` | Masih `awaiting_dp`, belum ada uang masuk | `expired`, sama seperti tagihan DP yang kedaluwarsa |
  | `forfeit` (DP hangus) | `confirmed`, baru membayar DP, dan **tenggat pelunasan sudah lewat** | `cancelled`, pembayaran `forfeited`. DP tidak dikembalikan |
  | `refund` | `confirmed`, sudah ada uang masuk | `cancelled`, pembayaran `refunded`. Satu baris refund negatif sebesar semua yang sudah dibayar, dengan nomor referensi transfer balik |

  Order yang sudah `in_production` atau lebih jauh tidak bisa dibatalkan dari sini, karena lifecycle hanya mengizinkan `cancelled` dari `confirmed`. Semua tagihan yang masih terbuka ikut ditutup (`expired`).
- Penolakan memakai `FailedPrecondition` dengan detail `Precondition`, dan pesannya berbahasa Indonesia supaya CMS bisa menampilkannya apa adanya: `not_paid_in_full`, `illegal_transition`, `payments_closed`, `nothing_owed`, `order_not_open`, `balance_not_due`, `not_forfeitable`, `nothing_to_refund`, `already_paid`, dan untuk jadwal ulang (§16) `cannot_reschedule`, `order_changed`, `idempotency_key_reused`, `nothing_to_answer`, `already_answered`, `answer_too_late`, `already_in_production`, `no_refund_owed`.
- Property test menjalankan urutan acak aksi staf (pembayaran manual dengan nominal acak, langkah produksi, tiga cara pembatalan, dan waktu yang maju). Test itu memastikan:
  - order tidak pernah diproduksi atau diserahkan tanpa lunas;
  - uang yang tercatat tidak pernah melebihi total;
  - status pembayaran selalu sesuai ledger;
  - `cancelled` selalu berarti pembayarannya sudah ditutup.

---

## 14. DP dan pelunasan (SOP ketat)

Tidak ada bayar-setelah-terima (COD atau tempo). Ini ditegakkan oleh sistem, bukan hanya aturan tertulis.

**Besaran DP** dihitung dan dikunci saat checkout:

```
dp_required = min( total,
                   max( ceil(total × dp_min_percent / 100),
                        estimasi_biaya_bahan(order) ) )   // kalau dp_covers_ingredient_cost
```

`dp_min_percent` bernilai 1–100: DP selalu ada. DP tidak pernah melebihi total, termasuk untuk kue yang dijual di bawah biaya bahannya. Semua hitungan memakai `int64` rupiah dan pembulatan ke atas dengan bilangan bulat (`payments.DPRequired`). Total order dibatasi `payments.MaxOrderTotalIDR` (2^40) agar tidak pernah mendekati overflow.

Estimasi biaya bahan memakai biaya per unit pada `u = 1` (batas atas, karena efek skala hanya bisa menurunkan biaya). Artinya, kalau pelanggan menghilang, DP sudah menutup bahan yang terlanjur dibeli.
- Cara menghitungnya (`catalog.Reader.IngredientCosts`): setiap resep di `u = 1` dikali waste factor, lalu dihargai dengan kemasan default (harga kemasan ÷ isi kemasan). Hasilnya dibulatkan ke atas ke rupiah per buah. Jumlah bahan tidak dibulatkan ke unit utuh, karena yang dihitung adalah bagian satu buah.
- Bahan tanpa kemasan default, atau kemasan tanpa harga, dilewati dan dicatat WARN, supaya owner tahu harga mana yang belum diisi. DP tetap minimal persentasenya.
- **DP hanya untuk pesanan besar** (diputuskan 2026-09-27). Di bawah `dp_min_total_idr` (default Rp150.000), pesanan wajib lunas sekali bayar, karena DP berarti dua kali transaksi dan dua kali biaya. `QuoteOrder` menyebut alasannya (`FullPaymentReason`): pesanan kecil (`small_order`) atau jadwal terlalu mepet (`schedule`).
- **Minimum order** (`min_order_idr`) disiapkan tapi tidak dipakai (default 0). Kalau diisi, keranjang di bawahnya ditolak dengan pesan "Minimal pesanan Rp…".
- **Metode bayar dipilih di checkout** (pendekatan B, diputuskan 2026-09-27), dari empat kelompok: **QRIS**, **transfer bank (VA)**, **e-wallet** (GoPay, ShopeePay), dan **minimarket** (Indomaret, Alfamart). Kartu kredit tidak disertakan. `QuoteOrder` menampilkan setiap metode yang aktif beserta "Biaya admin"-nya untuk DP dan untuk bayar penuh. `PlaceOrder` wajib menyebut metodenya, lalu tagihannya hanya menawarkan metode itu.
- **Biaya transaksi ditanggung pelanggan** sebagai **"Biaya admin"**, di atas total order (`payments.fee_idr`), dan tidak pernah dihitung sebagai pembayaran order. **QRIS selalu Rp0**: Bank Indonesia melarang biaya QRIS dibebankan ke pelanggan dengan nama apa pun. Aturan ini dikunci di kode dan di database (check constraint). Biaya QRIS menjadi beban toko (0,7%, atau 0% sampai Rp100.000 mulai 1 Oktober 2026).
- **Cara menghitung biaya** (`payments.FeeRule.Fee`):
  - Tarif tetap ditambah PPN 11%: VA Rp4.000 → **Rp4.440**, minimarket Rp5.000 → **Rp5.550**.
  - Tarif persen **dihitung ke atas**. Provider memotong persen dari seluruh yang dibayar, termasuk biaya admin itu sendiri. Biayanya adalah angka terkecil yang membuat toko tetap menerima jumlah pesanan secara utuh, dengan pembulatan provider yang paling merugikan. Contoh: e-wallet 2% atas Rp100.000 → **Rp2.041**.
  - Semua hitungan memakai bilangan bulat (`math/big` untuk hasil kali besar), tanpa float. Property test memastikan toko tidak pernah menerima kurang, dan biayanya tidak pernah lebih 1 rupiah pun dari yang perlu.
- **Tarif per metode** disimpan per tenant (`payment_method_fees`). Tanpa baris, dipakai tarif Midtrans yang tercantum (`payments.DefaultFeeRules`, dicek 27 September 2026). Metode bisa dimatikan. Tarif diubah lewat CMS kalau Midtrans mengubah harga (lihat "Setelan pembayaran" di bawah).
- Sebelum membayar, pelanggan melihat semua angka ini lewat `QuoteOrder`: harga dari server, pajak (0), total, DP, tenggat DP, tenggat pelunasan, dan apakah harus lunas.

**Setelan pembayaran** (`payments.Settings` lewat `PaymentSettingsService`, sejak M2.8b). Owner mengubahnya dari CMS tanpa deploy; ibu hanya melihat (§8):
- **Aturan DP** (`payment_policies`): persen DP minimal, DP menutup biaya bahan, tenggat pelunasan, masa berlaku tagihan DP, ambang DP, dan minimum order. Batasnya sama dengan check di database (`Policy.Validate`).
- **Tarif per metode** (`payment_method_fees`): biaya tetap, biaya persen, PPN sudah termasuk atau belum, dan nyala/mati. **Reset** menghapus baris milik toko, sehingga tarif Midtrans yang tercantum di kode berlaku lagi dan metodenya menyala.
- **Berlaku untuk order baru saja.** Order yang sudah dipesan tetap memakai DP dan tenggat yang dikunci saat checkout, dan tagihan yang sudah dibuat tetap memakai biaya admin-nya. E2E test di `cmd/api` membuktikan keduanya.
- **Minimal satu metode tetap aktif** (`FailedPrecondition` `last_method`), supaya checkout selalu punya cara bayar.
- **QRIS tetap Rp0 untuk pelanggan**, apa pun tarif yang diisi. Tarif QRIS hanya mencatat beban toko.
- **Contoh biaya admin dihitung di server** untuk Rp50.000, Rp150.000, dan Rp500.000 (`payments.ExampleAmounts`). Tujuannya supaya salah ketik tarif langsung terlihat, tanpa CMS menghitung biaya sendiri.
- **Setiap perubahan wajib alasan dan diaudit** (§22), dengan nilai sebelum dan sesudah. Menyimpan nilai yang sama tidak mengubah apa pun dan tidak dicatat.
- **Perubahan dikunci per tenant** (advisory lock di transaksi). Audit selalu melihat nilai sebelum yang benar, dan dua owner tidak bisa mematikan dua metode terakhir bersamaan.

**Tenggat pelunasan** dikunci saat checkout: default sebelum produksi dimulai (`balance_due_hours_before` dari jam mulai produksi). Pelanggan melihat tanggal dan jam pastinya sebelum membayar.

**Status pembayaran:**

```mermaid
stateDiagram-v2
  [*] --> unpaid
  unpaid --> dp_paid: DP masuk
  unpaid --> paid_in_full: bayar penuh di awal
  dp_paid --> paid_in_full: pelunasan masuk
  dp_paid --> forfeited: lewat tenggat (DP hangus sesuai S&K)
  dp_paid --> refunded: jadwal ulang ditolak pelanggan
  paid_in_full --> refunded: pembatalan dari pihak toko
```

- `unpaid`, `dp_paid`, dan `paid_in_full` diturunkan dari ledger (`payments.Settle`) dan **tidak pernah mundur**. Entri refund tidak mengubah `paid_in_full` menjadi `dp_paid`; refund menutup pembayaran lewat `payments.Close`.
- `forfeited` hanya dari `dp_paid`. `refunded` dari `dp_paid` atau `paid_in_full`.
- `refunded` berarti pembayaran ditutup dan uangnya kembali, **atau terutang**: baris refund yang masih `pending` adalah uang yang harus ditransfer owner (ADR 0004).
- **Uang yang masuk setelah pembayaran ditutup** (misalnya pelunasan terlambat setelah DP hangus) tidak membuka order lagi. Statusnya tetap, dan `ErrClosed` dikembalikan ke pemanggil. Pemanggil me-log ERROR (menjadi alert Sentry), karena orang yang harus memutuskan: uangnya dikembalikan atau ordernya dibuat ulang.

**Memasang order** (`orders.Checkout.Place`, sejak M2.4):
- Pelanggan harus masuk dengan WhatsApp (§8). Data pelanggannya dibuat atau diperbarui otomatis (`identity.EnsureCustomer`), dengan nomor HP dari token, bukan dari form.
- Semuanya dihitung ulang lewat `Quote`. Kalau jam ambil sudah tidak bisa, jawabannya `InvalidArgument` pada `pickup_at`. Versi S&K yang disetujui harus sama dengan `orders.TermsVersion`; teksnya masih ditulis pemilik (§27), dan versinya naik setiap kali teksnya berubah.
- Pembayaran pertama adalah DP, atau total penuh kalau pelanggan memilihnya atau jadwalnya mewajibkan lunas.
- Satu transaksi (`db.Tx`) menulis: order `awaiting_dp`, itemnya, pembayaran pertama (`pending`, berakhir di tenggat DP), dan event outbox `order.placed`. Kode order acak diambil ulang kalau bentrok, tanpa membatalkan transaksi.
- **Klik ganda aman.** Idempotency key dari client dicek dua kali: sebelum menghitung dan di dalam transaksi, setelah lock per pelanggan. Checkout yang terkirim dua kali mengembalikan order yang sama.
- **Paling banyak 2 order menunggu DP per pelanggan** (§27). Order ketiga ditolak dengan `FailedPrecondition` `too_many_unpaid`. Lock per pelanggan menjaga batas ini dari dua checkout yang bersamaan.
- **Tagihan dibuat setelah transaksi selesai**, lewat port `payments.Provider`. Kalau provider gagal, order tetap ada, kegagalannya dicatat ERROR, dan link bayar dibuat lagi saat pelanggan membuka ordernya (`GetMyOrder`). Provider wajib idempoten per pembayaran, jadi percobaan ulang tidak menagih dua kali. Sampai adapter Midtrans hadir (M2.6b), `api` hanya bisa jalan dengan `APP_ENV=development` dan provider palsu (`dev`). Tagihan membawa metode dan biaya admin-nya (`InvoiceRequest.Method`, `FeeIDR`), supaya provider hanya menawarkan metode itu dan menampilkan biayanya sebagai baris terpisah.
- **Kasus tepi untuk M2.6.** Cutoff batch bisa maju setelah tagihan DP dibuat, kalau order lain untuk hari yang sama terkonfirmasi dengan cutoff lebih awal. DP yang masuk setelah ibu berbelanja untuk hari itu harus ditangani saat DP dikonfirmasi.

**Alur:**
1. Checkout → pelanggan memilih **bayar DP** atau **bayar penuh**. Syarat dan ketentuan DP (termasuk DP hangus) wajib dicentang; versi S&K disimpan di order.
2. DP masuk → order `confirmed` → invoice pelunasan dibuat otomatis dengan tenggat yang sudah dikunci (worker, sejak M2.7a).
3. Pengingat pelunasan: H-2, H-1, dan 3 jam sebelum tenggat (WA + email, dengan link bayar). Menyusul di M2.7b. Teks semua template WhatsApp ada di `docs/whatsapp-templates.md`.
4. Lewat tenggat tanpa pelunasan → order `cancelled`, pembayaran `forfeited`, batch dihitung ulang. Bahan yang sudah dibeli masuk stok.
5. Kalau pembatalan atau jadwal ulang berasal dari **pihak toko**, pelanggan berhak refund penuh (lihat §16).

**Yang dikerjakan worker sendiri** (`orders.Automation`, sejak M2.7a; job di §21):
- **Order kedaluwarsa.** Order `awaiting_dp` yang belum membayar apa pun menjadi `expired` setelah tenggat DP. Tagihannya ikut ditutup.
- **DP hangus.** Order `confirmed` yang baru membayar DP menjadi `cancelled` dengan pembayaran `forfeited` setelah tenggat pelunasan. Yang sudah dibayar tetap ditahan. Order yang sudah lunas tidak pernah disentuh.
- **Jeda 30 menit** (`orders.Grace`) sebelum kedua langkah di atas. Tagihan online sendiri tutup tepat di tenggat, jadi tidak ada pembayaran baru yang bisa dimulai. Jeda ini hanya memberi waktu bagi notifikasi pembayaran yang dilakukan sesaat sebelum tenggat tapi datang terlambat, supaya pelanggan itu tidak kehilangan ordernya.
- **Tagihan pelunasan**, dibuat saat order terkonfirmasi dan setelah pembayaran manual (event `order.confirmed` dan `order.payment_received`):
  - satu pembayaran `balance` sebesar sisa tagihan, berlaku sampai tenggat pelunasan;
  - memakai **metode yang dipilih pelanggan saat checkout** (diputuskan 2026-09-28). Kalau metode itu sudah dimatikan owner, dipakai QRIS; kalau QRIS juga mati, metode pertama yang aktif;
  - biaya admin dihitung dari tarif yang berlaku saat tagihan dibuat;
  - tidak dibuat untuk order yang sudah lunas, sudah berakhir, sudah lewat tenggat pelunasan, atau yang masih punya tagihan pelunasan terbuka;
  - kalau provider gagal, job diulang dengan jeda yang makin panjang, sampai 10 kali (sekitar 7 jam). Idempotensi provider per pembayaran mencegah tagihan ganda.
- **Semua langkah worker memakai kunci yang sama dengan aksi staf**: baris order dikunci, lalu kondisinya dicek ulang. Jadi DP yang dicatat owner bersamaan dengan pengecekan kedaluwarsa tidak bentrok; yang datang kedua melihat status baru dan tidak mengubah apa pun.
- **Tidak ada entri audit** untuk langkah worker, karena tidak ada orang yang bertindak. Event outbox-nya ditandai `"automatic": true`.
- Property test aksi staf (§13) ikut menjalankan langkah-langkah worker secara acak, dan invariantnya tetap berlaku.

**Pembayaran manual** (`RecordManualPayment`, sejak M2.8a, hanya owner). Ini jalur pengecualian, bukan jalur utama, misalnya pelanggan transfer langsung ke rekening toko:
- **Isian wajib**: nominal, **nomor referensi** sebagai bukti (maksimal 100 karakter), dan **catatan** (menjadi alasan audit).
- **Foto bukti** (opsional, sejak M5.7): owner meng-upload fotonya dulu (`UploadImage` dengan tujuan `payment_proof`), lalu mengirim path-nya sebagai `proof_path`. Path yang bukan hasil upload bukti toko itu ditolak (§9.10). Staf membuka fotonya lewat `GetPaymentProofUrl`.
- **Cara dicatat**: masuk ledger dengan `provider = manual`, langsung `paid`, tanpa biaya admin. Buktinya (referensi, catatan, siapa yang mencatat, dan path foto kalau ada) disimpan di kolom `raw` pembayaran itu dan hanya tampil untuk staf. Pelanggan melihat pembayarannya, tapi tidak melihat catatan toko.
- **Nominal yang diterima**:
  - Order `awaiting_dp` wajib menerima **minimal sebesar DP**, lalu otomatis `confirmed`. Jenisnya `dp`, atau `full` kalau langsung lunas.
  - Order `confirmed` menerima pelunasan (`balance`), utuh atau sebagian.
- **Ditolak**:
  - nominal yang melebihi sisa tagihan;
  - order yang sudah lunas (`nothing_owed`);
  - order yang sudah berakhir (`order_not_open`);
  - order yang pembayarannya sudah ditutup (`payments_closed`), misalnya pelunasan terlambat setelah DP hangus.
- **Satu transaksi** menulis semuanya:
  - baris ledger;
  - status order dan status pembayaran (lewat `payments.Settle` dan `orders.Transition`);
  - penutupan tagihan online yang masih terbuka (`expired`), supaya pelanggan tidak membayar dua kali;
  - entri audit dan event outbox.
- **Catatan untuk M2.6b:** tagihan Midtrans yang ditutup di sistem harus dibatalkan juga di Midtrans. Sampai itu ada, pelanggan masih bisa membayar tagihan lama. Webhook harus memperlakukan uang itu sebagai uang yang masuk ke pembayaran yang sudah ditutup: log ERROR, lalu orang yang memutuskan.

---

## 15. Cutoff dan tanggal pengambilan

- Setiap varian punya `production_minutes` (maksimal 240) dan `min_notice_hours` (sudah termasuk waktu belanja).
- Pengambilan paling cepat untuk sebuah keranjang = sekarang + `min_notice_hours` terbesar di keranjang.
- Tanggal di `closed_dates` dan batch yang sudah `locked` tidak bisa dipilih pelanggan. Jadwal ulang dari toko punya satu kelonggaran: cutoff order yang ikut pindah dari tanggal itu tidak dihitung (§16).
- Cutoff belanja sebuah batch = jam mulai produksi paling awal di batch itu dikurangi `shopping_buffer_hours`. Setelah cutoff, batch `locked` dan order baru untuk tanggal itu ditolak.
- `daily_capacity_minutes` bersifat opsional: kalau diisi, checkout menolak tanggal yang total menit produksinya sudah penuh.

**Jadwal satu order** (`scheduling.Settings.Plan`, murni, dikunci saat checkout; diputuskan 2026-09-25):
- **Mulai produksi** = jam ambil − `production_minutes` **terlama** di order, karena beberapa kue dikerjakan bersamaan. **Tanggal produksi** = tanggal WIB dari jam mulai itu, dan itulah kunci batch.
- Jam ambil harus di dalam jam pengambilan (batas awal dan akhir ikut), paling cepat sekarang + `min_notice_hours` terbesar, paling jauh 365 hari ke depan, dan tanggal ambil maupun tanggal produksi bukan tanggal libur.
- **Cutoff** = mulai produksi − `shopping_buffer_hours`, atau cutoff batch yang sudah ada kalau lebih awal. Order ditolak kalau cutoff kurang dari 30 menit lagi, supaya pelanggan masih sempat membayar DP.
- **Tenggat DP** = sekarang + masa berlaku invoice DP (minimal 30 menit), tapi **tidak pernah setelah cutoff**. Dengan begitu tidak ada order yang terkonfirmasi ke batch yang sudah dibelanjakan.
- **Tenggat pelunasan** = mulai produksi − `balance_due_hours_before` (§14). Kalau tenggat pelunasan tidak lebih lambat dari tenggat DP, pembayaran pertama harus lunas (`FullPaymentRequired`).
- Selalu berlaku: sekarang < tenggat DP ≤ cutoff ≤ mulai produksi ≤ jam ambil, dan tenggat pelunasan ≤ mulai produksi (property test).
- Penolakan membawa alasan (`ErrTooSoon`, `ErrOutsideWindow`, `ErrClosed`, `ErrCutoffPassed`, `ErrFull`, `ErrTooFar`) dan pesan untuk pelanggan, misalnya "Paling cepat bisa diambil Selasa, 6 Oktober 2026 pukul 10.00 WIB."
- **Tanggal libur tidak ditolak, tapi "on hold"** (diputuskan 2026-09-26). Tanggal yang diliburkan langsung berhenti menerima order baru. Kalau masih ada order aktif di tanggal itu, CMS menampilkannya sebagai "On hold: N order perlu dipindah", dan status itu dihitung dari jumlah order aktif, tidak disimpan. Setelah order-order itu selesai, tanggal itu menjadi "Libur". Sebelum M6, order diselesaikan manual (M2.8); setelah M6, on hold memicu jadwal ulang massal.
- **Order baru untuk tanggal yang tidak bisa tidak ditolak mentah-mentah, tapi ditawari tanggal lain** (`Settings.Suggest`). Tawarannya: jam yang sama (dijaga di dalam jam pengambilan) pada hari itu atau hari-hari berikutnya, paling cepat sesuai `min_notice_hours`, dibulatkan ke 15 menit, paling jauh 60 hari. **Pelanggan yang memilih;** tanggal tidak pernah dipindah diam-diam, karena kue sering dipesan untuk acara tertentu.
- **Kapasitas harian belum diterapkan.** `daily_capacity_minutes` tersimpan tapi tidak dicek checkout. Penggantinya adalah model loyang dan oven, yang dirancang setelah M3 (§27).
- **Kalender storefront** (`ShopScheduleService.GetShopSchedule`, publik, sejak M5.4): jam pengambilan, tanggal hari ini (WIB), dan hari dalam rentang (paling panjang 92 hari) yang tidak bisa dipesan apa pun isi keranjangnya, dengan alasan dan label untuk pelanggan:
  - **libur** (`closed_dates`, label = alasannya);
  - **pesanan ditutup** (tanggal sudah lewat, atau cutoff belanjanya sudah lewat atau kurang dari 30 menit lagi);
  - **terlalu jauh** (lebih dari 365 hari).
  - Keputusannya diambil oleh `Settings.Plan` sendiri (`Settings.Calendar`): setiap hari diuji dengan keranjang yang paling mudah diterima, yaitu satu item dengan produksi 1 menit dan tanpa pemberitahuan, pada jam ambil paling akhir yang mungkin (akhir menit jam tutup, karena `Plan` membaca jam per menit). Kalau keranjang itu ditolak, semua keranjang ditolak. Jadi kalender tidak pernah meredupkan hari yang diterima checkout. Hari yang tidak diredupkan tetap bisa ditolak `QuoteOrder` karena isi keranjang, dan `QuoteOrder` menawarkan waktu lain.
  - Jaminan itu berlaku selama jam ambil mulai pukul 04.00 atau lebih siang, karena produksi paling lama 240 menit sehingga selalu dimulai di hari ambil.
  - Boleh di-cache CDN 1 menit. Kalender hanya petunjuk; checkout tetap memeriksa ulang.

Semua perhitungan waktu memakai `platform/clock` dan zona `Asia/Jakarta`, dan diuji dengan jam palsu.

---

## 16. Jadwal ulang massal + permintaan maaf

Kebutuhan: memilih beberapa order sekaligus (misalnya 5 order dengan 5 produk berbeda), lalu memundurkan pengambilan, misalnya +2 hari, dalam satu aksi.

**Alur di CMS / PWA:**
1. Filter order (tanggal, produk, status) → centang beberapa order.
2. Pilih **Mundurkan N hari** atau **Set tanggal baru**, lalu alasan (pilihan + teks bebas; pelanggan membacanya).
3. **Pratinjau dampak** sebelum konfirmasi:
   - batch lama dan batch baru (kebutuhan bahan berubah),
   - bahan mudah rusak yang sudah dibeli dan mungkin tidak tahan sampai tanggal baru,
   - order yang sudah punya draft kurir Biteship,
   - tanggal baru yang bentrok dengan `closed_dates` (kapasitas menyusul bersama model loyang dan oven, §15).
4. Konfirmasi → **satu transaksi**: buat `reschedule_requests`, satu `order_reschedules` per order, ubah `pickup_at` dan `production_date`, tulis outbox `order.rescheduled`.

**Yang sudah ada** (sejak M6.1, `orders.Admin` lewat `OrderAdminService`, hanya owner; memindahkan butuh faktor kedua, §8):
- **Pratinjau** (`PreviewReschedule`) tidak menyimpan apa pun. Isinya:
  - per order: jam ambil dan tanggal produksi baru, uang yang sudah masuk, dan alasan kalau tidak bisa dipindah;
  - jumlah order yang keluar dan masuk per batch, jumlah pelanggan, dan total uang masuk;
  - bahan mudah rusak yang mungkin tidak tahan sampai tanggal baru (`perishables`, sejak M6.4, lihat di bawah).

  Draft kurir menyusul bersama Biteship.
- **Bahan mudah rusak di pratinjau** (sejak M6.4, `aggregation.Perishables` lewat port `orders.Perishables`). Hanya peringatan: pemindahan tidak pernah ditolak karenanya.
  - **Batch mana:** setiap batch yang ditinggalkan order yang bisa pindah dan sudah masuk produksi (order yang menunggu DP belum ada di batch mana pun). Batch itu dibandingkan dengan tanggal produksi baru **paling akhir** dari order-order itu, karena yang tahan sampai tanggal itu tahan untuk semuanya. Batch yang belum dihitung tidak mengandalkan apa pun; batch `done` sudah memakai stoknya.
  - **Bahan mana:** hanya bahan `is_perishable`, dari daftar belanja terakhir batch itu dan lot yang ada sekarang:
    - `expires`: stok yang dihitung batch itu (`qty_usable_stock`) dari lot yang kedaluwarsa sebelum **akhir** tanggal baru. Batasnya sama dengan §12: kedaluwarsa pada hari produksi baru ikut diperingatkan, tepat 00.00 hari berikutnya tidak. Lot ini tidak pernah dihitung lagi;
    - `check_lapses`: stok dari lot yang masih berlaku, tetapi cek "masih bagus"-nya sudah lebih dari 24 jam pada akhir tanggal itu. Lot ini baru dihitung lagi setelah dicek ulang dan ternyata masih bagus;
    - `ordered`: barang yang sudah dipesan untuk batch itu dan belum datang. Bahannya mudah rusak, jadi cek saat diterima habis sebelum tanggal yang lebih lambat;
    - `fresh_only`: stok bahan yang selalu dibeli baru (`never`) yang datang untuk batch itu (sejak #92 dihitung sebagai stoknya, §12). Barang ini tidak dihitung untuk hari lain. Yang sudah dibuang tidak diperingatkan.
  - **Lot mana:** stok batch tidak terikat ke lot tertentu (§11), jadi jumlahnya diambil dari lot yang dihitung untuk batch itu sekarang, mulai dari yang paling cepat berhenti dihitung: yang kedaluwarsa dulu, lalu yang ceknya habis dulu. Ini kasus terburuk, sesuai "kalau ragu" di §12. Peringatan bisa lebih besar dari kenyataan, tidak pernah lebih kecil.
  - **Jumlahnya** dalam satuan dasar bahan dan tidak pernah melebihi kebutuhan batch, dengan waktu berhenti dihitung yang paling awal (`stops_at`, kosong untuk `ordered` dan `fresh_only`). Setiap batch ditimbang terhadap lot yang sama, jadi jumlah satu bahan di beberapa batch bisa menghitung stok yang sama dan tidak boleh dijumlahkan. Jumlah itu milik seluruh batch, bukan hanya bagian order yang pindah. Bagian itu butuh resep dihitung ulang untuk order yang tinggal, dan belum dibuat.
- **Ke mana:** mundur 1–60 hari, atau satu tanggal baru. Jam ambil setiap order tetap.
- **Hanya bisa lebih lambat.** Memajukan pesanan bisa membuat tenggat pelunasan langsung lewat, lalu DP hangus karena ulah toko.
- **Yang tidak bisa dipindah**, dengan alasan stabil untuk CMS:
  - `not_movable`: sudah diproduksi atau sudah berakhir;
  - `not_later`: tanggalnya tidak lebih lambat;
  - `balance_overdue`: tenggat pelunasannya tetap sudah lewat di jadwal baru (hanya mungkin kalau worker sempat mati sehari atau lebih);
  - `closed`, `cutoff_passed`, `outside_window`, `too_far`, dan `too_soon`: aturan §15 lewat `Settings.Plan` yang sama dengan checkout. Minimal pemberitahuan item tidak berlaku, karena yang meminta adalah toko;
  - order yang menunggu DP juga ditolak (`cutoff_passed`) kalau belanja tanggal baru ditutup sebelum tenggat DP-nya, supaya tenggat yang sudah dijanjikan tidak dipercepat.
- **Cutoff batch tujuan tidak menghitung order yang ikut pindah dari tanggal itu.** Dengan begitu "mundurkan semuanya satu hari" bisa dilakukan sekali jalan, walaupun ibu sudah belanja untuk besok. Order yang ternyata tidak bisa pindah tetap menahan cutoff tanggalnya, juga di pratinjau.
- **Semua atau tidak sama sekali**, dalam satu transaksi dengan baris order dikunci menurut urutan kode:
  1. jadwal order: jam ambil, mulai dan tanggal produksi, cutoff;
  2. **tenggat pelunasan** ikut bergeser, dengan jarak ke produksi yang dikunci saat checkout (bukan setelan sekarang). **Tenggat DP tetap**;
  3. tagihan pelunasan yang terbuka ditutup, lalu worker membuat tagihan baru sampai tenggat baru (event `order.rescheduled`). Tagihan DP tetap terbuka;
  4. `reschedule_requests`, satu `order_reschedules` per order (`pending`; batas menjawab dihitung sejak pelanggan diberi tahu), audit per order, dan event.
- **Aman dikirim ulang:**
  - kunci idempotensi yang sama menjawab hasil yang sama tanpa memindahkan lagi;
  - setiap order membawa jam ambil yang dilihat owner di pratinjau. Kalau sudah berubah, semuanya ditolak (`order_changed`), jadi dua orang tidak memundurkan order yang sama dua kali.
- Order yang dipindah lagi sebelum pelanggan menjawab: jawaban yang lama menjadi `superseded`, dan hanya yang terakhir ditunggu.

**Jawaban pelanggan** (sejak M6.2, ADR 0004). Pelanggan menjawab sendiri (`AnswerReschedule`), atau owner mencatat jawaban yang datang lewat WhatsApp (`RecordRescheduleAnswer`, catatan wajib, diaudit). Efeknya sama:
- **Terima:** hanya jawabannya yang tercatat.
- **Batal:** pesanan langsung berakhir, dalam satu transaksi dengan baris order dikunci.
  - Sudah membayar → `cancelled` dan `refunded`, semua uangnya menjadi refund terutang, tagihan terbuka ditutup, batch dihitung ulang (`order.cancelled`).
  - Masih menunggu DP → `expired`, tanpa refund.
- **Refund terutang** tampil di `ListRefundsOwed`. Owner mentransfer dulu, lalu mencatat nomor referensinya (`RecordRefund`).
- **Jawaban menyebut tanggal baru yang dilihat pelanggan** (`new_pickup_at`). Kalau toko sudah memindah lagi, jawabannya ditolak (`order_changed`), supaya "Terima" tidak menyetujui tanggal yang belum pernah dilihat.
- **Ditolak** kalau: tidak ada jadwal ulang yang menunggu (`nothing_to_answer`), sudah dijawab lain (`already_answered`), batas waktunya lewat (`answer_too_late`), atau kuenya sudah diproduksi (`already_in_production`). Jawaban yang sama dua kali tidak mengubah apa pun.
- Jadwal ulang terakhir (tanggal lama dan baru, alasan, jawaban) ikut di detail pesanan, untuk pelanggan dan staf (`Order.reschedule`).

**Pesan dan setuju otomatis** (sejak M6.3):
- `GetRescheduleMessages` (owner) memberi teks permintaan maaf dan tautan `wa.me` per pesanan, untuk dikirim owner dari aplikasi WhatsApp sampai Cloud API siap.
- **Waktu menjawab** adalah setelan toko `reschedule_answer_hours` (default 12 jam, 1–72; `ScheduleAdminService`, sejak #99), dibaca saat pesan pertama dibuat. Setelan yang diubah sesudahnya tidak mengubah batas yang sudah dibuat. Setelannya paling sedikit 1 jam, supaya pelanggan sempat membaca dan menjawab, dan paling lama 3 hari, supaya dapur cepat tahu siapa yang datang di tanggal baru. Waktu menjawab yang sebenarnya bisa lebih pendek dari setelan, karena dibatasi mulai produksi dan tenggat pelunasan (butir di bawah).
- **Waktu itu dihitung sejak pesan pertama dibuat**, bukan sejak pesanannya dipindah (`notified_at`, `respond_by`), dibulatkan ke menit seperti di teksnya. Pelanggan yang belum diberi tahu tidak pernah dianggap setuju. Pesan yang diminta lagi memakai batas waktu yang sama.
- **Batas menjawab tidak pernah lewat dari tenggat pelunasan** pesanan yang baru membayar DP. Kalau lewat, DP bisa hangus padahal pesannya masih menjanjikan refund penuh. **Untuk semua pesanan, batas itu juga tidak pernah lewat dari mulai produksi tanggal baru** (sejak #100), karena setelah itu BATAL ditolak. Pesan ditolak (`not_waiting`) kalau tenggat pelunasan sudah lewat, kalau produksi tanggal baru sudah mulai, kalau batas menjawab sudah lewat, atau kalau kuenya sudah diproduksi.
- Job `reschedule-auto-accept` tiap menit mencatat `auto_accepted` untuk jadwal ulang yang lewat batas tanpa jawaban, kecuali pesanannya sudah berakhir. Jawaban setelah batas ditolak (`answer_too_late`).

**Setelah konfirmasi** (job, idempoten per `request_id` + `order_id`):
- Hitung ulang batch lama **dan** batch baru.
- Kirim permintaan maaf ke setiap pelanggan lewat WA dan email.
- Perbarui tanggal draft order Biteship.

**Hak pelanggan:** jadwal ulang dari pihak toko adalah perubahan sepihak, jadi pelanggan diberi pilihan di pesan itu:
- **Terima jadwal baru**, atau
- **Batalkan dan refund penuh** (termasuk DP).

Kalau tidak ada jawaban dalam waktu yang diatur owner (`reschedule_answer_hours`, default 12 jam, disebutkan di pesan), dianggap setuju. Tenggat pelunasan ikut bergeser bersama jadwal produksi.

**Template permintaan maaf**: `jadwal_ulang` di `docs/whatsapp-templates.md` (no. 9). Pelanggan membalas SETUJU atau BATAL, karena tombol bertautan butuh domain toko yang belum ada.

Semua aksi tercatat (siapa, kapan, alasan, order mana), jadi riwayat jadwal ulang selalu bisa ditelusuri.

---

## 17. Pengiriman (Biteship)

**Checkout (delivery):**
1. Pelanggan memilih alamat dan menaruh **pin di peta**. Koordinat wajib, karena kurir instan (GoSend, GrabExpress) memerlukannya.
2. Go memanggil Rates API Biteship → pelanggan memilih kurir dan ongkir. Ongkir masuk `total_idr`.

**Setelah DP masuk:**
3. Go membuat **Draft Order** Biteship dengan `delivery_type = scheduled` dan tanggal/jam pengambilan. Draft order belum ditagih sampai dikonfirmasi. `reference_id` = id order (unik), jadi pembuatan ulang tidak menghasilkan duplikat.
4. Jadwal ulang → **Update Draft Order** dengan tanggal baru.

**Hari pengambilan:**
5. Ibu menekan **Siap kirim** di PWA. Penjaga: `paid_in_full` wajib.
6. Go memanggil **Confirm Draft Order** → order kurir terbit, waybill dibuat, status order `out_for_delivery`, pelanggan menerima link tracking.

**Tracking:** webhook `order.status`, `order.price`, dan `order.waybill_id` memperbarui tabel `shipments` dan memicu notifikasi ke pelanggan (kurir menjemput, dalam perjalanan, terkirim).

**Catatan keamanan webhook Biteship:** dokumentasi webhook-nya tidak menyebut mekanisme signature. Mitigasinya:
- URL webhook memakai token rahasia panjang di path.
- Payload tidak dipercaya mentah. Go **mengambil ulang** order dari API Biteship sebelum mengubah status.
- Dedupe lewat `webhook_events`.

**Selisih harga:** kalau `order.price` atau harga saat konfirmasi berbeda dari harga yang dikutip, selisihnya ditanggung toko dan dicatat di `shipments.final_price_idr`. Pelanggan tidak ditagih ulang.

**Ambil sendiri:** `fulfillment_type = pickup`, tanpa Biteship. Order `completed` saat ibu menekan **Sudah diambil**, dengan penjaga yang sama (`paid_in_full`).

---

## 18. Webhook (idempoten)

Setiap webhook (Midtrans, WhatsApp, Biteship, Tokopedia) melewati jalur yang sama:

1. Verifikasi signature atau token. Tolak kalau gagal.
2. `INSERT INTO webhook_events (provider, event_id)`. Kalau bentrok unique, balas 200 dan **berhenti**.
3. Jalankan efeknya dalam transaksi, tulis outbox bila perlu.
4. Isi `processed_at`.

Langkah 2–4 dalam satu transaksi. Untuk provider tanpa signature (Biteship), tambahkan pengambilan ulang data dari API provider sebelum langkah 3. Midtrans punya signature (`signature_key` = SHA512(`order_id` + `status_code` + `gross_amount` + server key)); tetap diikuti pengambilan ulang status lewat Get Status API, sesuai saran Midtrans, sebelum efeknya dijalankan (M2.6b).

Tambahan: job rekonsiliasi harian mencocokkan status tagihan Midtrans dan status pengiriman Biteship dengan data lokal, untuk menangkap webhook yang hilang.

Bagian bersama ada di `platform/webhook`: `StandardVerifier` untuk tanda tangan Standard Webhooks (Supabase Auth, dan nanti Resend) serta `Events` untuk `webhook_events` (`Claim`, `Done`, `Release`). Kalau efek sebuah webhook berada di luar database, misalnya mengirim pesan, catatannya diklaim dulu. Kalau efek itu gagal, catatannya dilepas lagi (`Release`), supaya percobaan ulang provider bisa mengulanginya tanpa efek ganda.

---

## 19. Procurement (port + adapter)

```go
package procurement

type Adapter interface {
    Key() string
    CreateOrder(ctx context.Context, po PurchaseOrder) (SendResult, error)
    HandleInbound(ctx context.Context, raw []byte) (*StatusUpdate, error)
}
```

- **ManualAdapter:** tidak mengirim apa-apa. Ibu belanja sendiri dan checklist manual.
- **WhatsAppSupplierAdapter:** menyusun pesan dari `procurement_order_items`, mengirim lewat WhatsApp API, menyimpan message id ke `external_ref`, status `sent`. `HandleInbound` membaca balasan supplier ("ada", "siap" → `confirmed`; "dikirim", "sampai" → `received`). Checklist manual selalu bisa menimpa status.
- Status `received` otomatis mencatat pergerakan `receive` dan membuat lot stok baru (§12).

Pesan pertama ke supplier di luar jendela 24 jam wajib memakai template yang disetujui Meta.

**Implementasi** (M4.1, adapter manual; `ProcurementService`):
- **Pesan**: dari daftar belanja satu tanggal, ibu memilih supplier.
  - Sistem membuat pesanan berisi baris supplier itu yang masih perlu dibeli, dalam kemasan (jumlah kemasan × isi).
  - Tanpa supplier berarti **"Belanja sendiri"**, untuk bahan yang tidak punya kemasan default.
  - Baris daftar belanja menjadi `ordered`, dan sisa yang perlu dibeli langsung turun.
  - Menekan dua kali tidak memesan dua kali: baris batch dikunci, dan setelah pesanan pertama tidak ada lagi yang perlu dibeli (`nothing_to_order`).
  - Batch yang sudah `done` tidak bisa dipesankan.
- **Terima (checklist)**: per item, ibu mengisi jumlah yang datang (boleh kurang, lebih, atau 0).
  - Yang datang masuk stok sebagai lot `procurement` yang tertaut ke item-nya dan ke tanggal batch pesanannya (`inventory.Receiver`). Bahan `never` dihitung hanya untuk batch itu (§12, #92).
  - Item ditutup, dan daftar belanja memindahkan item itu dari "dipesan" ke "diterima". Kekurangannya otomatis menjadi "perlu dibeli" lagi.
  - Item yang tidak dicentang tetap menunggu. Pesanan tertutup (`received`) setelah tidak ada item yang menunggu.
- **Batal**: item yang masih menunggu dikembalikan ke daftar belanja; yang sudah datang tetap. Pesanan menjadi `cancelled` kalau tidak ada yang datang sama sekali, atau `received` kalau ada.
- **Transaksi**: setiap langkah berjalan dalam satu transaksi (pesanan dan stok dan daftar belanja bersama-sama), diaudit (`procurement.order.created`, `.received`, `.cancelled`), dan menulis event outbox.
- **Adapter**: `ManualAdapter` tidak mengirim apa-apa, jadi boleh dipanggil di dalam transaksi. Adapter yang benar-benar mengirim (WhatsApp, M4.2) mengirim setelah commit lewat outbox (`send-procurement-order`), supaya transaksi yang batal tidak meninggalkan pesan terkirim.

```mermaid
stateDiagram-v2
  [*] --> needed
  needed --> ordered: CreateOrder (WA atau manual)
  ordered --> received: balasan supplier atau checklist manual
  ordered --> needed: gagal atau batal
  received --> [*]
```

---

## 20. Channels (order dari banyak sumber)

```go
package channels

type Adapter interface {
    Key() string
    Normalize(ctx context.Context, raw []byte) (NormalizedOrder, error)
}
```

- **web:** order dari checkout sendiri.
- **tokopedia (nanti):** webhook Order API → `Normalize` → disimpan dengan `external_order_ref`. Idempoten lewat `unique(channel_id, external_order_ref)`. Butuh akun developer Tokopedia (kini di bawah TikTok Shop Partner Center). Order marketplace sudah dibayar penuh di sisi marketplace, jadi langsung `paid_in_full`.

---

## 21. Background jobs (River)

| Job | Pemicu | Cara aman diulang |
|---|---|---|
| `recompute-batch` (M3.1) | outbox `order.confirmed`, `order.cancelled`, `order.rescheduled` (M6.1: batch lama dan batch baru) | Batch itu lalu semua batch sesudahnya, urut tanggal (alokasi stok); baris batch dikunci; resep rusak → dibatalkan + alert |
| `recompute-upcoming-batches` (M3.1) | outbox `catalog.recipe_changed`, `inventory.stock_changed` (M3.2) | Semua batch dari hari ini yang belum `done`, urut tanggal |
| `lock-batches` (M3.3) | tiap menit, juga saat start: batch `open` yang cutoff belanjanya lewat | Hanya dari `open`; no-op kalau sudah terkunci |
| `mark-batch-in-production` (M3.3) | outbox `order.status_changed` ke `in_production` | Hanya dari `open`/`locked`; batch yang sudah maju tetap |
| `stock-check-reminder` | beberapa jam sebelum cutoff | Satu pengingat per batch |
| `expire-lots` (M3.2) | harian 00.05 WIB, juga saat start | Tandai lot kedaluwarsa, idempoten |
| `clean-uploads` (#96) | harian 03.30 WIB, juga saat start; hanya dengan `SUPABASE_SECRET_KEY` | Tanda "tidak dirujuk sejak" diisi atau dihapus; penghapusan mengunci baris upload dan memeriksa rujukan ulang; upload terhapus yang belum di-purge dikirim ulang (§9.10) |
| `purge-upload` (#96) | outbox `media.upload.deleted` | Hanya upload yang sudah ditandai terhapus; `purged_at` diisi sekali; hapus di Storage idempoten |
| `expire-unpaid-dp` (M2.7a) | tiap menit: tenggat DP + 30 menit lewat | Baris order dikunci dan status dicek ulang |
| `create-balance-invoice` (M2.7a) | outbox `order.confirmed`, `order.payment_received`, `order.rescheduled` (M6.1) | Tidak dibuat kalau sudah ada tagihan pelunasan terbuka; provider idempoten per pembayaran |
| `balance-reminder` | H-2, H-1, 3 jam sebelum tenggat | Tandai terkirim per (order, tahap) |
| `forfeit-unpaid` (M2.7a) | tiap menit: tenggat pelunasan + 30 menit lewat | Baris order dikunci dan status dicek ulang |
| `reschedule-notify` | outbox `order.rescheduled`; menyusul bersama Cloud API (M2.7b). Sebelum itu owner mengirim lewat `wa.me` (`GetRescheduleMessages`) | Dedupe per (request, order) |
| `reschedule-auto-accept` (M6.3) | tiap menit: batas waktu jawaban lewat | Hanya ubah yang masih `pending`, dan pesanannya belum berakhir |
| `refund` | refund terutang di ledger (ADR 0004); menyusul bersama Midtrans, sebelum itu owner mentransfer sendiri | Satu refund terutang per order |
| `biteship-draft-sync` | order confirmed / jadwal ulang | `reference_id` unik |
| `send-procurement-order` | admin menekan "Pesan via WA" | Cek status `sent` sebelum kirim |
| `process-whatsapp-inbound` | webhook WA | Dedupe lewat `webhook_events` |
| `reconcile-payments` / `reconcile-shipments` | harian | Hanya memperbaiki yang tidak cocok |
| `publish-outbox` (M2.7a) | terus-menerus | Tandai `published_at` dalam transaksi yang sama |

Retry berbatas dengan backoff. Job yang gagal permanen masuk antrean gagal River dan mengirim alert ke Sentry. Semua jadwal memakai `Asia/Jakarta`.

**Cara kerjanya** (sejak M2.7a; `platform/jobs`, `platform/outbox`, `cmd/worker`):
- **River v0.47** berjalan di database yang sama, dengan tabel di schema `river`. Tabelnya dibuat lewat migrasi goose (00009) yang berisi SQL migrasi River 002–007. Migrasi 001 (`river_migration`) sengaja dilewati karena goose yang mencatat versi, dan River mendukung cara ini. Untuk upgrade River, tambahkan migrasi goose baru berisi SQL versi barunya (`river migrate-get --version N --up --schema river`).
- **Pengirim outbox** (`outbox.Publisher`, bukan job River):
  - Loop di worker membaca event yang belum terkirim sesuai urutan `seq`, maksimal 100 sekaligus, dan mencari event baru setiap 2 detik.
  - Untuk setiap event, job pelanggannya dibuat dan event ditandai terkirim, **dalam satu transaksi**. Karena itu setiap event menghasilkan jobnya tepat satu kali.
  - Hanya satu pengirim yang bekerja pada satu waktu, walaupun worker-nya lebih dari satu (advisory lock), jadi urutannya terjaga.
  - Kalau pembuatan job gagal, satu batch itu dibatalkan dan dicoba lagi, dan kegagalannya dicatat ERROR.
  - Pelanggan yang tidak bisa membaca event-nya adalah bug yang tidak akan sembuh dengan dicoba ulang. Kasus itu dicatat ERROR dan dilewati, supaya satu event rusak tidak menahan antrean.
- **Pelanggan event** didaftarkan per modul (`orders/worker.Subscriptions`). Worker River modul hanya lapisan tipis di atas service domain (`orders.Automation`).
- **Pengecekan tenggat** memakai periodic job River tiap menit (juga saat start), bukan satu job terjadwal per order. Cara ini tetap benar walaupun tenggat order berubah (jadwal ulang M6). Pengecekan yang gagal tidak diulang, karena menit berikutnya ada pengecekan baru; pengecekan yang masih antre tidak dimasukkan dua kali.
- **Observability:**
  - setiap job punya correlation id `job-<id>` dan span `job <kind>`;
  - River sendiri mencatat kegagalan job di level INFO; error handler kita mencatat WARN selama job masih akan diulang, dan ERROR (alert) saat River menyerah.
- **Shutdown**: job yang sedang berjalan diberi waktu 20 detik. Sisanya dikembalikan ke antrean untuk dikerjakan lagi.

---

## 22. Hal lintas-modul

- **Error:** dibungkus dengan konteks (`fmt.Errorf("recompute batch %s: %w", date, err)`), sentinel error di domain, tidak ada `panic` di jalur normal.
- **Observability:** `slog` JSON; span OpenTelemetry di webhook, job, dan agregasi; Sentry; `/healthz` dan `/readyz`. Setiap request dan job membawa correlation id. Detail (`internal/platform/telemetry`):
  - Tracing dan Sentry **mati kalau env-nya kosong**; tanpa akun apa pun aplikasi tetap jalan.
  - **Tracing:** OTLP/HTTP ke `OTEL_EXPORTER_OTLP_ENDPOINT`. Resource membawa `service.name` (`api`/`worker`), `service.version` (commit git), dan `deployment.environment.name` (`APP_ENV`). Span otomatis: setiap RPC Connect (`otelconnect`, dipasang *sebelum* interceptor auth agar penolakan token ikut tercatat) dan setiap query DB yang berjalan di dalam request atau job yang di-trace (`otelpgx`, sebagai anak span RPC/job; teks SQL dicatat, nilai parameter tidak; query saat startup tidak di-trace). `/healthz` dan `/readyz` tidak di-trace. Propagasi W3C `traceparent` selalu aktif. Setiap job River punya span sendiri sejak M2.7a (§21). Webhook (`otelhttp`) menyusul di M2.6b.
  - **Log ↔ trace:** setiap baris log di dalam span membawa `trace_id` dan `span_id`, di samping `correlation_id`.
  - **Sentry:** setiap log level **ERROR** menjadi event (tag `correlation_id`, `trace_id`, lokasi kode; dikelompokkan per pesan + lokasi kode). Jadi "alert ke Sentry" cukup dengan `logger.ErrorContext(...)`; gangguan yang lumrah (token kedaluwarsa, collector tak terjangkau) di-log di bawah ERROR agar tidak membanjiri Sentry. Semua pengumpulan data otomatis Sentry dimatikan (user, cookie, header, body, query).
  - **Panic:** middleware `Recover` mengubah panic HTTP menjadi 500 dan `ConnectRecover` mengubah panic RPC menjadi `Internal`; keduanya me-log ERROR dengan stack. Kegagalan fatal saat start juga di-log ERROR sebelum proses keluar.
  - Saat shutdown, span dan event yang tertahan dikirim dulu (batas 5 detik).
- **Config dan secret:** dari environment variable atau secret manager. Divalidasi saat start; kalau kurang, aplikasi berhenti dengan pesan jelas.
- **Keamanan:** JWT diverifikasi di batas sistem, otorisasi di service lewat satu registry izin (§8, ADR 0006), validasi input, rate limit di endpoint publik, semua webhook diverifikasi.
  - **Rate limit** (`platform/ratelimit`, sejak M2.3): token bucket per procedure per alamat klien, di memori server. Setiap instance menghitung sendiri, dan itu cukup untuk satu toko. Batasnya longgar karena banyak pengguna seluler Indonesia berbagi satu IP (CGNAT). Saat ini `QuoteOrder` dibatasi rata-rata 1 per detik dengan burst 30, `PlaceOrder` rata-rata 1 per 6 menit dengan burst 10 (cukup untuk satu keluarga yang memesan untuk acara), dan `GetMyOrder` 1 per detik dengan burst 30 karena bisa memanggil provider pembayaran. Kode OTP dibatasi 5 per jam per nomor di hook-nya sendiri (§8). Batas dicek sebelum auth, jadi banjir request tidak memakan biaya verifikasi token. Yang melewati batas mendapat `ResourceExhausted`.
  - **Alamat klien** (`httpserver.ClientIP`) diambil dari header proxy yang disebut `CLIENT_IP_HEADER`, misalnya `CF-Connecting-IP`; untuk `X-Forwarded-For`, entri terakhir. Setelan ini wajib di production, karena tanpa itu semua pelanggan terlihat sebagai IP proxy. Request yang tidak membawa header itu dihitung per alamat koneksinya, sehingga header yang dipalsukan tanpa melewati proxy tidak berguna. Alamat IPv6 dihitung per /64.
  - **Cache** (`httpserver.CacheControl`): semua respons `no-store`, kecuali respons 200 dari GET katalog publik (`ListShopProducts`, `GetShopProduct`), yang boleh disimpan CDN 60 detik. Error tidak pernah di-cache. Data order, pelanggan, dan CMS tidak boleh di-cache.
  - **Batas waktu koneksi** (`httpserver.New`, sejak #105): klien yang sengaja lambat, misalnya mengirim satu byte per detik, tidak bisa menahan koneksi dan goroutine tanpa batas. Nilainya sama untuk semua route:

    | Batas | Nilai | Alasan |
    |---|---|---|
    | Header diterima | 10 detik | Header selalu kecil |
    | Seluruh request diterima | 60 detik | Yang terbesar adalah foto 5 MiB, sekitar 6,7 MiB dalam JSON (§9.10), dan itu muat pada 1 Mbit/detik. Foto dari CMS jauh lebih kecil karena diperkecil dulu di browser |
    | Jawaban selesai dikirim, dihitung sejak header diterima | 2 menit | Harus memuat upload paling lambat (60 detik) ditambah 30 detik batas Storage. RPC terpanjang adalah `RescheduleOrders` dengan 100 order: sekitar 1.000 query berurutan dalam satu transaksi, jadi masih muat selama satu query rata-rata di bawah 0,1 detik |
    | Koneksi menganggur | 2 menit | Keep-alive |

    - Batas terima hanya untuk klien. Setelah body lengkap, handler boleh bekerja lebih lama dari 60 detik.
    - Batas jawaban **tidak menghentikan pekerjaannya**: lewat batas ini jawabannya tidak terkirim dan koneksi ditutup begitu handler selesai, tetapi transaksinya tetap tersimpan, selama klien tidak memutus koneksi lebih dulu (saat itu context request dibatalkan dan transaksi yang belum selesai di-rollback). Klien yang tidak mendapat jawaban tidak boleh menganggapnya gagal: ia mengirim ulang dengan kunci idempotensi yang sama (`PlaceOrder`, `RescheduleOrders`, stok), atau membaca ulang datanya dulu untuk RPC tanpa kunci.
    - RPC yang body-nya diputus dijawab `DeadlineExceeded` tanpa alamat IP server.
    - Request baru yang bisa lebih lama dari ini (misalnya ekspor besar) menjadi job, bukan alasan untuk melonggarkan batas.
  - **Cloudflare menyusul setelah domain dibeli** (diputuskan 2026-09-26). Domain yang sama dipakai untuk website, API (`api.`), dan email Resend (`notif.`). Cloudflare menjadi lapisan luar: DDoS, bot, cache katalog, dan Turnstile di permintaan OTP. Rate limit Go tetap menjadi lapisan dalam untuk batas yang presisi, misalnya OTP per nomor HP. Saat itu `CLIENT_IP_HEADER=CF-Connecting-IP`, dan server asal harus menolak request yang tidak lewat Cloudflare (misalnya dengan Authenticated Origin Pulls atau header rahasia), karena tanpa itu header IP bisa dipalsukan.
- **Waktu:** simpan `timestamptz` (UTC), tampilkan dalam WIB. `production_date` bertipe `date` dan ditafsirkan dalam WIB.
- **Audit:** aksi admin yang mengubah uang, stok, atau jadwal selalu mencatat siapa, kapan, dan alasannya.
  - Tabel `audit_log` bersifat **append-only**: trigger database menolak `UPDATE` dan `DELETE`, jadi entri tidak bisa diubah atau dihapus oleh aplikasi.
  - `platform/audit.Record` wajib dipanggil **di dalam transaksi yang sama** dengan perubahannya, sehingga perubahan dan entrinya tersimpan atau batal bersama. Alasan wajib diisi; `action` berformat titik huruf kecil (`catalog.variant.price_changed`).
  - Yang sudah diaudit:
    - **Perubahan harga varian** (harga yang dibayar pelanggan), dengan harga lama, harga baru, dan alasan. Harga di luar `ChangeVariantPrice` tidak bisa diubah. Menyimpan harga yang sama tidak dicatat. Harga kemasan dari supplier tidak diaudit karena hanya perkiraan biaya belanja.
    - **Pembayaran manual** (`orders.payment.recorded_manually`, sejak M2.8a): status sebelum dan sesudah, jumlah terbayar, jenis, nominal, nomor referensi, dan path foto bukti (sejak M5.7). Alasannya adalah catatan pembayaran.
    - **Pembatalan order** (`orders.order.cancelled`, sejak M2.8a): caranya (`unpaid`, `forfeit`, atau `refund`), status sebelum dan sesudah, serta nominal dan referensi refund.
    - **Stok** (sejak M3.2):
      - belanja masuk (`inventory.stock.received`, alasannya catatan atau "Belanja masuk");
      - bahan dibuang (`inventory.stock.discarded`, dengan alasannya);
      - stok opname (`inventory.stock.counted`, total sebelum dan sesudah, alasan wajib).

      Cek "masih bagus" tidak diaudit karena tidak mengubah stok; siapa yang mengecek tercatat di `stock_checks`.
    - **Pesanan pembelian** (sejak M4.1): dibuat (`procurement.order.created`, supplier, jumlah item, biaya), diterima (`procurement.order.received`, per item: dipesan dan datang), dibatalkan (`procurement.order.cancelled`, alasan wajib). Barang yang datang juga tercatat sebagai `inventory.stock.received`.
    - **Produksi selesai** (`aggregation.batch.completed`, sejak M3.3): status sebelum dan sesudah, jumlah bahan, total yang dipakai, dan total yang tidak tercatat. Setiap pergerakan `consume` membawa ID batch dan pelakunya.
    - **Staf** (sejak M5.6):
      - `identity.staff.invited`, dengan undangan yang digantikan;
      - `identity.staff.invite_revoked`;
      - `identity.staff.joined`, dengan pelaku orang yang bergabung;
      - `identity.staff.role_changed`, dengan peran sebelum dan sesudah;
      - `identity.staff.removed`.

      CMS tidak meminta alasan, jadi alasannya kalimat tetap ("Owner mencabut akses staf"). Token undangan tidak pernah masuk audit.
    - **Setelan pembayaran** (sejak M2.8b): aturan DP (`payments.policy.changed`), tarif metode (`payments.method_fee.changed`), dan reset ke tarif Midtrans (`payments.method_fee.reset`), dengan nilai sebelum dan sesudah serta penanda apakah nilainya bawaan.
  - Jadwal (M6) menyusul memakai helper yang sama. Langkah produksi tidak diaudit karena tidak mengubah uang, stok, atau jadwal; pelakunya tetap tercatat di event `order.status_changed`.

---

## 23. Strategi testing

| Lapisan | Cara | Target |
|---|---|---|
| `recipe` | Table-driven + property test (invariant §10) | Coverage mendekati 100% |
| `aggregation` | Skenario deterministik: varian berbagi komponen, multi-channel, pembatalan, perubahan setelah `ordered`, stok dibuang | Setiap invariant §11 punya test |
| `inventory` | Aturan `UsableStock` per kondisi lot (§12), FIFO, saldo = jumlah ledger | Semua baris tabel §12 diuji |
| `payments` | Besaran DP, tenggat, hangus, refund, penjaga `paid_in_full` | Tidak ada jalur serah terima tanpa lunas |
| `scheduling` | Cutoff, hari libur, kapasitas dengan jam palsu | Batas waktu tepat di menit yang benar |
| Jadwal ulang | Aksi massal 5 order → 2 batch dihitung ulang, 5 notifikasi, idempoten saat diulang | Wajib |
| Repository | Integration test (`-tags=integration`) dengan testcontainers Postgres 17 dan migrasi asli. Satu container per paket; migrasi sekali ke database template, lalu setiap test mendapat salinan sendiri (`internal/platform/db/dbtest`) | Query terbukti benar |
| Skema | Setiap tabel milik tenant punya `tenant_id uuid not null` + FK ke `tenants`; setiap tabel mengaktifkan RLS; migrasi bisa naik-turun-naik | Invariant §9 dan §25 |
| Webhook | Event yang sama dua kali → satu efek | Semua provider |
| Handler RPC | Integration test lewat HTTP sungguhan: interceptor auth asli, token dari issuer lokal, Postgres asli, client hasil generate. Setiap RPC minimal satu round trip; pemetaan error termasuk detail `FieldErrors` yang terbaca client. RPC yang merangkai beberapa modul (misalnya `QuoteOrder` membaca katalog, jadwal, dan pembayaran) diuji e2e di `cmd/api` lewat `wire`, satu-satunya tempat yang boleh merakit repo milik modul lain; di dalam modulnya, ia diuji dengan fake | Setiap RPC |
| Otorisasi | Tabel semua RPC di `cmd/api/permissions_test.go`, dibandingkan dengan descriptor hasil generate dan registry izin (§8). Lewat HTTP, setiap RPC admin dicoba tanpa login, tanpa peran, dan dengan setiap peran, masing-masing dengan dan tanpa faktor kedua, dan izin yang diminta service dicocokkan dari log | Setiap RPC |
| Kontrak | `buf lint`, `buf format`, `buf breaking` terhadap branch tujuan PR, hasil `buf generate` sudah ter-commit, client TS lolos `tsc` strict (`api/`, sampai `web/` ada) | Setiap PR |
| Konkurensi | `go test -race`; recompute paralel batch yang sama | Setiap PR |

**Aturan menulis test** (dari lesson):
- **Property test untuk aturan batas** (cutoff, tenggat, jam tutup) punya mode yang sengaja menggambar nilai di sekitar batas itu, karena rapid jarang mengenainya sendiri. Batas yang lebih sempit dari itu (misalnya satu menit) diberi contoh tetap (#61).
- **Test konkurensi memaksa tabrakannya**, tidak hanya menjalankan goroutine bersamaan. Pegang kuncinya dari test, tunggu sampai semua pemanggil terlihat menunggu di `pg_locks`, baru lepaskan. Tanpa itu, kode yang kuncinya dihapus tetap lolos (#67). Query `pg_locks` dijalankan di transaksi yang memegang kunci, supaya tidak butuh koneksi tambahan. Dengan pool 4 koneksi, paling banyak 3 pemanggil bisa menunggu.
- **Pool test berisi 4 koneksi** (`dbtest`), sama seperti server 4 CPU dan runner CI. Kehabisan koneksi jadi terlihat di laptop juga, bukan baru di CI (#80, #82).
- **Buktikan test bisa gagal:** rusak kodenya sebentar (mutasi) dan pastikan test yang dimaksud merah. Commit dulu sebelum mutasi.

**Golden test:** kasus lapis legit, donut 6 (coklat dan keju), roti daging 2 + roti blueberry cheesecake 3, dengan daftar belanja yang diharapkan disimpan sebagai file.

---

## 24. Migrasi, deploy, dan backup

- Migrasi forward-only lewat goose. File di `db/migrations` ditanam ke binary (`embed`) dan dijalankan lewat `platform/db.Migrate`, sehingga test dan deploy memakai file yang persis sama. CI memastikan hasil `sqlc generate` sudah ter-commit. Seed awal: satu tenant default (id tetap `00000000-0000-0000-0000-000000000001`), lalu channel `web` dan kebijakan pembayaran default menyusul di migrasi yang membuat tabelnya (M2).
- **CI** (`.github/workflows/ci.yml`) berjalan di setiap PR dan push ke `main`, dengan tiga job paralel:
  - `go`: `go mod tidy -diff`, `go vet`, `govulncheck`, golangci-lint, `go test -race -tags=integration` (Postgres 17 lewat testcontainers).
  - `codegen`: `sqlc diff`, `buf lint`/`format`/`breaking`, hasil `buf generate` tanpa perbedaan, actionlint.
  - `ts`: `npm ci --ignore-scripts`, `npm audit signatures`, `tsc` strict atas client TS hasil generate.

  Merge ke `main` hanya lewat PR dengan ketiga job hijau, dipaksa branch protection sejak 2026-11-17 (repo publik, jadi tersedia di GitHub Free): PR wajib, ketiga job wajib, tanpa force push, berlaku juga untuk admin. PR di-merge otomatis lewat auto-merge GitHub setelah review-pr di konteks bersih (`docs/sdlc.md` langkah 7–9). Kalau repo dijadikan private lagi di GitHub Free, proteksi ini tidak berlaku: matikan auto-merge dulu.
- **Supply chain:**
  - Action dikunci ke commit SHA; token CI hanya-baca, tanpa secret, kredensial checkout tidak disimpan.
  - Dependabot memperbarui Go, npm, dan Actions tiap minggu secara berkelompok, dengan **cooldown 7 hari** (14 untuk versi mayor) agar rilis dari akun maintainer yang dibajak sempat ketahuan dan ditarik. PR Dependabot tidak pernah di-auto-merge, juga sejak PR lain di-merge otomatis: Lead yang me-merge setelah changelog dan diff lock file-nya dibaca.
  - `api/.npmrc` mematikan lifecycle scripts npm (`ignore-scripts=true`) di laptop dan CI.
  - Versi tool di `ci.yml` dan plugin `protoc-gen-es` diperbarui manual.
- Dua binary (`api`, `worker`) dari satu image Docker, di Fly.io / Railway / Render / Cloud Run region Singapura.
- Next.js di Vercel.
- Migrasi dijalankan sebagai langkah terpisah sebelum deploy aplikasi.
- Backup Postgres harian + point-in-time recovery dari Supabase. Uji restore minimal sekali sebelum go-live.

---

## 25. Kesiapan multi-tenant (disiapkan, belum dibangun)

Sudah ada dari awal: tabel `tenants`, `tenant_id` di semua tabel, scoping di setiap query, kebijakan per tenant (`payment_policies`, `schedule_settings`).

Belum dibangun: resolusi tenant dari login atau domain, onboarding mandiri, billing langganan, template resep.

---

## 26. Roadmap (single-tenant dulu)

| Milestone | Isi | Selesai kalau |
|---|---|---|
| **M0 Fondasi** | Skeleton repo, `platform`, verifikasi JWT Supabase, migrasi awal, CI | `/healthz` hijau, pipeline CI lengkap |
| **M1 Engine** | `catalog` (varian + komponen) + `recipe` | Property test lulus, coverage tinggi |
| **M2 Order + pembayaran** | Lifecycle, `scheduling`, DP + pelunasan + hangus, Midtrans, outbox. Potongan: M2.1 aturan order dan pembayaran, M2.2 jadwal, M2.3 penawaran order, M2.4 checkout, M2.5 login OTP WhatsApp, M2.6a metode bayar dan biaya, M2.8a operasional order (daftar, status produksi, pembayaran manual, pembatalan), M2.8b setelan pembayaran di CMS, M2.7a worker (outbox, kedaluwarsa, DP hangus, tagihan pelunasan), M2.6b adapter Midtrans dan deploy (setelah akun siap), M2.7b notifikasi WA dan email serta pengingat pelunasan (setelah template WA disetujui Meta dan API key Resend ada), M2.7c rekonsiliasi Midtrans (setelah M2.6b) | Tidak ada jalur serah terima tanpa lunas; webhook ulang aman |
| **M3 Agregasi + stok** | Batch 2 tingkat, `inventory` + cek stok + bahan dibuang. Potongan: M3.1 agregasi dan daftar belanja, M3.2 stok (lot, ledger, cek stok, belanja masuk manual), M3.3 produksi (kunci batch di cutoff, "produksi selesai" → pemakaian stok FIFO) | Golden test dan test stok lulus |
| **M4 Procurement** | Adapter manual + WhatsApp, penerimaan → lot stok. Potongan: M4.1 adapter manual (pesan, terima, batal); M4.2 adapter WhatsApp (setelah template Meta siap); M4.3 bahan `never` yang datang dihitung untuk batch pesanannya (#92) | State machine lengkap |
| **M5 Frontend** | **Prasyarat: lihat §26.1.** Storefront, CMS (editor resep + grafik fit), PWA ibu (cek stok, belanja, siap kirim). Celah API yang ditemukan saat merencanakan layar (`docs/screens.md`, bagian "Celah API") dikerjakan sebagai potongan backend sebelum layar yang membutuhkannya | Ibu memakai dari HP untuk order sungguhan |
| **M6 Jadwal ulang + Biteship** | Aksi massal, permintaan maaf, pilihan pelanggan, refund, pengiriman. Potongan: M6.1 pratinjau dan pemindahan (tanpa akun baru); M6.2 jawaban pelanggan dan refund; M6.3 pesan lewat `wa.me` dan setuju otomatis; M6.4 bahan mudah rusak di pratinjau; Biteship setelah akunnya siap | Uji ujung ke ujung dengan kurir sungguhan |
| **M7 Channels** | Integrasi Tokopedia | Order Tokopedia ikut batch yang sama |
| **Nanti** | Resolusi tenant + billing → SaaS | Setelah divalidasi 2–3 design partner yang bayar |

### 26.1 Prasyarat M5: desain dulu, baru kode frontend

Sebelum menulis kode apa pun di `web/`, agent wajib berhenti dan mengingatkan pengguna
bahwa langkah desain berikut harus selesai dan disetujui:

0. **Brief dan rencana layar** (ditambahkan 2026-10-08): `docs/design/brief.md` (untuk siapa, arah gaya,
   takaran per area, batasan) dan `docs/screens.md` (isi setiap layar, RPC-nya, dan celah API).
1. **Design System toko** (tipe artifact *Design System* di Claude): warna, tipografi, spasi,
   radius, komponen dasar, logo kalau ada.
2. **Mockup Design** (tipe artifact *Design* di Claude, atau claude.ai/design) untuk tiga area:
   - PWA ibu: cek sisa bahan, daftar belanja, daftar produksi, siap kirim (prioritas utama)
   - Storefront: katalog varian, masuk dengan OTP WhatsApp, checkout dengan pilihan DP/lunas dan pin peta, lacak pesanan
   - CMS: editor resep + grafik fit, jadwal ulang massal dengan pratinjau dampak
3. **Uji dengan ibu**: mockup PWA dibuka di HP ibu, dengan tiga tugas tanpa diajari (catatan di kanvasnya).
4. **Tautan artifact** Design System dan mockup yang disetujui dicatat di bagian ini.

Gambar raster (banner, ilustrasi) boleh dibuat dengan model gambar lain. Foto produk wajib
foto kue asli, bukan buatan AI.

Tautan desain (draf 2026-10-08, **belum disetujui**; menunggu review pemilik dan uji dengan ibu):
- Design System: https://claude.ai/artifact/Sw9b6VQvWkMfeMTt4L7gpn
- Mockup PWA ibu: https://claude.ai/artifact/QyLJCTL5KHgJLFLsyAc8Jk
- Mockup storefront: https://claude.ai/artifact/T3SQBwLkqGhrJxM2okuhmp
- Mockup CMS: https://claude.ai/artifact/VCAJyPPBVTAhgjDGKfcN2Q

Alternatif 2026-12, **belum dipilih**: lima arah desain sebagai prototipe yang bisa diklik, masing-masing berisi storefront, PWA ibu, dan CMS dengan data contoh yang sama. Pemilik memilih satu arah (atau mencampur per area); setelah itu langkah 1–4 di atas dikerjakan dari arah yang dipilih. Arah 1 memoles suasana yang sama dengan draf Oktober; draf itu tetap sebagai rujukan, bukan kandidat tersendiri. Takaran per area di §27 berlaku untuk kelima arah.
- Perbandingan kelima arah: https://claude.ai/artifact/C9ABjvvnjGSPYdm5XLJtRR
- Arah 1, Buku cerita (suasana brief, dipoles): https://claude.ai/artifact/XJJZr5PF4eb1NJkb7qvbWy
- Arah 2, Edisi pagi (editorial kinetik): https://claude.ai/artifact/J1ERNDqihH5p5naRWbLX1A
- Arah 3, Etalase (patisserie mewah yang tenang): https://claude.ai/artifact/6c9nb51C11SNk1B8ovAMWW
- Arah 4, Meses (ilustrasi ceria): https://claude.ai/artifact/X6MMmTHEuGQXYbTe8wryet
- Arah 5, Lapis (imersif, lapis legit 3D): https://claude.ai/artifact/9jorJpZqGbAX7ak4EEHswU

Artifact di atas privat milik pemilik; orang lain (termasuk ibu) baru bisa membukanya setelah dibagikan lewat menu Share.

---

## 27. Keputusan

### Sudah ditetapkan

| Topik | Keputusan |
|---|---|
| Kontrak API | ConnectRPC + buf |
| Database, Auth, Storage | Supabase |
| Auth di Go | Verifikasi JWT Supabase via JWKS |
| Repo | Monorepo Go + Next.js |
| Varian | Ada varian ukuran dan rasa → model varian + komponen bersama (§9.3) |
| Stok | Sisa dihitung, dengan cek manual untuk bahan mudah rusak dan pencatatan bahan dibuang (§12) |
| Pembayaran | DP boleh, SOP ketat; tanpa COD / tempo; serah terima wajib lunas (§14) |
| Cutoff | Berbeda per varian; produksi maks. 4 jam; jadwal ulang massal + permintaan maaf (§15, §16) |
| Pengiriman | Biteship, draft order saat DP, konfirmasi di hari pengambilan (§17). Sampai M6 hanya ambil sendiri (§13) |
| Refund | Manual: admin mentransfer lalu mencatatnya dengan bukti; tercatat di ledger dengan nama admin (sama seperti pelunasan manual, §14) |
| Payment gateway | **Midtrans**, menggantikan Xendit (diputuskan 2026-09-27, §27.2) |
| Biaya transaksi | Dibebankan ke pelanggan sebagai "Biaya admin" sesuai tarif provider plus PPN, dihitung ke atas; **QRIS selalu Rp0** (aturan BI). Pelanggan memilih metode dulu (§14) |
| DP | Hanya untuk pesanan mulai Rp150.000; di bawahnya wajib lunas sekali bayar |
| Minimum order | Belum dipakai, tapi setelannya disiapkan (`min_order_idr`) |
| Pembulatan bahan | Per komponen: `g`/`ml` ke terdekat, `pcs` ke atas (§10) |
| Email transaksional | Resend (paket gratis) di balik port `Notifier`; WhatsApp tetap kanal utama (§27.1) |
| Izin admin | Satu registry modul, aksi, dan peran di kode Go (`internal/identity`), ditanyakan lewat `Can`/`Authorize`; yang tidak terdaftar ditolak (2026-12-24, ADR 0006, §8) |
| Login staf | Email dan kata sandi Supabase; staf ditambah lewat tautan undangan yang dikirim owner (2026-12-02, ADR 0001, §8) |
| Faktor kedua | Owner wajib TOTP Supabase (`aal2`) untuk mengubah uang, staf, produk dan varian, jadwal order, dan profil toko; kitchen tidak (2026-12-31, ADR 0007 sampai 0009, §8) |
| Foto | Di-upload lewat API Go ke Supabase Storage dengan secret key server; bucket `products` publik dan `payment-proofs` privat; path dicatat di `uploads` (2026-12-03, ADR 0002, §9.10) |

### Default yang dipakai (bisa diubah di CMS)

| Setting | Default |
|---|---|
| `dp_min_percent` | 50%, dan minimal menutup estimasi biaya bahan |
| Tenggat pelunasan | 12 jam sebelum produksi dimulai |
| Masa berlaku tagihan DP | 3 jam, dan tidak pernah setelah cutoff belanja (§15) |
| Jawaban jadwal ulang | Otomatis setuju setelah 12 jam tanpa balasan (`reschedule_answer_hours`, 1–72 jam, sejak #99) |
| Selisih ongkir | Ditanggung toko |
| Cek stok | Hasil cek berlaku 24 jam |
| Kapasitas harian ibu | Tidak dibatasi; model loyang dan oven dirancang setelah M3 (lihat "Masih terbuka") |
| Waktu belanja (`shopping_buffer_hours`) | 12 jam sebelum produksi |
| Jam pengambilan | 09.00–17.00 WIB |
| Yang boleh meliburkan tanggal | Owner dan ibu (§8) |

Diputuskan 2026-09-26:

| Topik | Keputusan |
|---|---|
| Identitas pelanggan | Masuk dengan OTP WhatsApp tanpa password, lewat Supabase (Send SMS Hook), dengan OTP buatan sendiri sebagai cadangan kalau fitur itu hilang; tidak ada checkout tanpa nomor terverifikasi (§8) |
| Pajak | Kolom pajak di order disiapkan dengan nilai 0. Aturannya (tanpa pajak, termasuk dalam harga, atau ditambahkan) ditetapkan setelah perusahaan berdiri dan ada arahan akuntan |
| Tanggal libur yang sudah ada ordernya | On hold, bukan ditolak; order baru ditawari tanggal lain (§15) |
| Perlindungan endpoint publik | Rate limit di Go sekarang; Cloudflare dan Turnstile setelah domain dibeli (§22) |
| Order menunggu DP per pelanggan | Paling banyak 2 sekaligus (§14) |
| Catatan order | Satu catatan bebas per order, maksimal 500 karakter, misalnya tulisan di kue |
| Kode order | 6 karakter acak tanpa huruf yang mirip angka, misalnya `K7M3QX`; tidak membocorkan jumlah order |
| Penyerahan kode OTP | Hook HTTP Supabase ke `api`; kode tidak pernah disimpan (§8) |
| Kode OTP | Berlaku 5 menit; maksimal 5 kode per jam per nomor; template dengan kalimat keamanan dan masa berlaku |

Diputuskan 2026-09-28:

| Topik | Keputusan |
|---|---|
| Operasional order | Ibu (`kitchen`) melihat order dan mengubah status produksi. Urusan uang (pembayaran manual, pembatalan, DP hangus, refund) hanya owner (§8, §13) |
| Bukti pembayaran manual | Nomor referensi dan catatan wajib; foto bukti opsional sejak M5.7 (ADR 0002, §14) |
| DP hangus | Hanya setelah tenggat pelunasan lewat. Pembatalan sebelum tenggat, termasuk atas permintaan pelanggan, berarti refund penuh (§13, §14) |
| Cara bayar pelunasan | Otomatis sama dengan metode yang dipilih saat checkout; QRIS kalau metode itu sudah dimatikan. Tombol "ganti cara bayar" menyusul (M2.6b atau M5) (§14) |
| Pemecahan M2.7 | M2.7a mesin worker dan tenggat; M2.7b notifikasi dan pengingat; M2.7c rekonsiliasi Midtrans (§26) |

Diputuskan 2026-09-29:

| Topik | Keputusan |
|---|---|
| Pemecahan M3 | M3.1 agregasi dan daftar belanja; M3.2 stok; M3.3 produksi dan pemakaian stok (§26) |
| Belanjaan sebelum M4 | Ibu mencatat manual "Belanja masuk" (bahan, jumlah, tanggal) di PWA, supaya stok sudah ada sebelum procurement lewat WA (M3.2) |
| Kapan stok terpakai | Saat ibu menekan "Produksi selesai" untuk batch hari itu; pemakaian dihitung dari hasil agregasi, selisih nyata lewat stok opname (M3.3) |
| Biaya belanja | Daftar belanja menampilkan perkiraan biaya dari harga kemasan (§11) |
| Stok opname | Per bahan, bukan per lot: kurang diambil dari lot tertua dulu, lebih ditambahkan ke lot terbaru; untuk bahan `never`, lot yang dipesan untuk satu batch dilewati (#92, §12) |
| Status "diproduksi" batch | Otomatis saat order pertama hari itu ditandai diproduksi; tidak ada tombol "Mulai produksi" (§11) |
| "Produksi selesai" | Hanya pada hari produksi atau sesudahnya, sekali, tanpa pembatalan; kesalahan dibetulkan lewat opname (§11) |
| Barang segar | Dianggap sudah dicek "masih bagus" saat diterima, baik lewat belanja masuk maupun pesanan; 24 jam kemudian perlu cek ulang (§12) |
| Pesanan pembelian | Satu per supplier dari daftar belanja, dalam kemasan; "Belanja sendiri" untuk bahan tanpa supplier; barang yang datang kurang otomatis masuk daftar belanja lagi (§19) |

Diputuskan 2026-10-08 (desain M5, §26.1):

| Topik | Keputusan |
|---|---|
| Alur desain | Brief → rencana layar (`docs/screens.md`) → Design System → mockup → uji dengan ibu → revisi, baru kode `web/` |
| Arah gaya | Suasana buku cerita klasik bergaya ilustrasi lama Winnie-the-Pooh (bukan Disney): kertas krem, garis tinta coklat, sapuan cat air, warna madu. Hanya suasananya: tanpa karakter, nama, atau gambar dari buku itu, karena hak cipta ilustrasi masih berlaku di Indonesia sampai 2046 (`docs/design/brief.md`). Sedang ditinjau ulang lewat alternatif 2026-12 (§26.1); baris ini dan brief diperbarui setelah pemilik memilih |
| Takaran per area | Storefront penuh, PWA ibu sedikit (palet dan huruf saja), CMS netral dengan tema gelap |
| Nama toko | Zielfan Cake & Bakery, sesuai tulisan di logo |
| Asumsi perangkat | HP ibu Android kelas menengah (tetap diuji di iPhone); CMS dirancang untuk laptop, tetap bisa di HP |
| Warna grafik | Grafik data (misalnya grafik fit) memakai palet grafik tervalidasi (biru, oranye, aqua), bukan palet buku cerita, supaya tetap terbedakan oleh pembaca buta warna |

Diputuskan 2026-10-19:

| Topik | Keputusan |
|---|---|
| WhatsApp tanpa NIB | Pemilik belum mengurus NIB, jadi **WhatsApp Cloud API dipakai tanpa verifikasi bisnis** dengan batas sekitar 250 percakapan yang dimulai toko per 24 jam (cukup untuk skala sekarang). Desain OTP dan notifikasi (§8, M2.7b) tidak berubah. NIB dan verifikasi menyusul kalau batas itu mulai sempit |
| Jembatan sebelum Cloud API siap | Notifikasi pesanan dikirim **manual lewat tautan `wa.me`**: CMS dan PWA menampilkan tombol "Kirim lewat WhatsApp" berisi pesan yang sudah terisi dari teks template (`docs/whatsapp-templates.md`), lalu ibu atau owner menekan Kirim dari aplikasi WhatsApp Business. Teks tetap dibuat di Go; frontend hanya membuka tautannya. Tidak bisa untuk OTP |
| Cadangan login | Kalau template Authentication tidak disetujui untuk akun yang belum terverifikasi, pelanggan masuk dengan **OTP email** (Supabase + Resend) sampai WhatsApp siap. Konsekuensinya, nomor HP pelanggan belum terverifikasi selama masa itu |
| Gateway WA tidak resmi | **Tidak dipakai** (Fonnte, Wablas, dan sejenisnya): melanggar ketentuan WhatsApp dan nomor toko bisa diblokir permanen |

### Masih terbuka

1. **Model kapasitas produksi berbasis loyang dan oven**, dirancang setelah M3, karena total adonan per hari baru dihitung di sana. Yang sudah disepakati:
   - Satu resep adonan (komponen) menghasilkan sejumlah buah, misalnya 40 donut.
   - Satu loyang hanya berisi **satu jenis** adonan dan menampung sejumlah buah, misalnya 20 donut. Jadi 40 donut = 2 loyang.
   - Oven: sekali panggang muat sejumlah loyang dengan ukuran tertentu, dan jumlah ovennya bisa lebih dari satu.
   - Adonan dengan **suhu sama boleh dipanggang bersamaan**.

   Dari sana: total adonan per hari → jumlah loyang → putaran panggang per oven → muat atau tidak. `daily_capacity_minutes` diganti model ini.
2. **Teks Syarat & Ketentuan DP**, termasuk aturan DP hangus. Isinya ditulis pemilik sebelum go-live; sistem menyimpan versi yang disetujui pelanggan di setiap order. Teksnya harus sesuai dengan aturan yang sudah diputuskan: DP hangus hanya setelah tenggat pelunasan, dan pembatalan sebelum tenggat berarti refund penuh.
3. **Akun Midtrans atas nama siapa** (ibu atau Zefan). Rekening pencairan harus atas nama yang sama dengan KTP. Rencananya didaftarkan pemilik pada 30 September 2026, bersama domain dan Cloudflare; per 8 Oktober 2026 belum didaftarkan.
4. **Template WhatsApp dan nomor toko** (untuk M2.7b): domain untuk tombol bayar, kontak toko di pesan pembatalan, dan apakah nomor WhatsApp toko memakai *coexistence* (aplikasi WhatsApp Business dan Cloud API di nomor yang sama). Lihat "Yang masih perlu diputuskan" di `docs/whatsapp-templates.md`.
5. **Cara masuk staf** (M5, `docs/screens.md` celah 4). Usul: email dan kata sandi Supabase, supaya PWA ibu dan CMS tidak bergantung pada template WhatsApp; owner mengundang staf dari CMS.

### 27.1 Pertimbangan: email transaksional

**Peran email.** Kanal utama pelanggan adalah WhatsApp. Email hanya cadangan dan arsip:
konfirmasi order, tagihan DP/pelunasan, permintaan maaf jadwal ulang. Provider pembayaran bisa
mengirim email tagihan sendiri. Perkiraan volume single-tenant: 3–6 email per order, ±300–600 email per
bulan untuk 100 order.

**Perbandingan (per September 2026):**

| Layanan | Gratis | Paket awal | Kelebihan | Kekurangan |
|---|---|---|---|---|
| Resend | 3.000/bulan, maks. 100/hari, 3 domain | $20/bulan untuk 50.000 | API sederhana, SDK Go resmi, webhook bounce | Pemain baru; batas 100/hari di paket gratis |
| Postmark | 100/bulan (hanya tes) | $15/bulan untuk 10.000 | Deliverability transaksional terkuat; stream terpisah | Tanpa paket gratis yang berguna |
| Amazon SES | Tidak ada (hanya kredit awal AWS) | $0,10 per 1.000 | Termurah di volume besar | Setup rumit: sandbox, SNS untuk bounce |
| Brevo | 300/hari | Paket bulanan | Paket gratis besar | Fokus ke email marketing |
| SendGrid | Tidak ada (trial 60 hari sejak Mei 2025) | $19,95/bulan untuk 50.000 | Mapan | Paket gratis dihapus |

**Keputusan.** Resend untuk fase single-tenant: gratis cukup, integrasi paling sederhana,
webhook bounce tersedia.

**Pemicu evaluasi ulang:**
- Menjadi SaaS multi-tenant dengan volume puluhan ribu email per bulan → pertimbangkan Amazon SES.
- Email sering masuk spam walaupun SPF/DKIM/DMARC benar → pertimbangkan Postmark.
- Penggantian cukup dengan adapter `Notifier` baru; domain logic tidak berubah.

**Aturan implementasi:**
- Job email menangani error batas kiriman (429 / limit harian) dengan retry terjadwal, bukan gagal permanen.
- Webhook bounce/complaint menandai email pelanggan tidak valid; notifikasi berikutnya hanya lewat WhatsApp.
- Domain wajib SPF, DKIM, dan DMARC; kirim dari subdomain khusus (mis. `notif.<domain>`).

### 27.2 Pertimbangan: biaya payment gateway dan pesanan kecil

**Masalah.** Biaya **tetap** per transaksi membuat pesanan kecil tidak masuk akal. Pada pesanan
Rp10.000, potongan tetap Rp4.000 sudah 40% dari harga kue.

**Tarif yang tercantum di halaman harga (dicek 27 September 2026):**

| Metode | Xendit | Midtrans |
|---|---|---|
| QRIS | 0,7% + biaya proses Rp4.000 | 0,7% |
| Virtual Account | Rp9.000 + biaya proses Rp4.000 | Rp4.000 |
| E-wallet (GoPay/OVO, non-digital) | 3% + biaya proses Rp4.000 | 1,5–2% |
| Minimarket | Rp9.000 + biaya proses Rp4.000 | Rp5.000 |

Tarif Xendit ini lebih tinggi dari tarif lama yang banyak dikutip (VA ±Rp4.500). Konfirmasi tarif
yang berlaku untuk akun sebelum M2.6.

**Simulasi potongan:**

| Pesanan | Xendit QRIS | Xendit VA | Midtrans QRIS | Midtrans VA |
|---|---|---|---|---|
| Rp10.000 | Rp4.070 (41%) | Rp13.000 (lebih dari harga kue) | Rp70 (0,7%) | Rp4.000 (40%) |
| Rp150.000 | Rp5.050 (3,4%) | Rp13.000 (8,7%) | Rp1.050 (0,7%) | Rp4.000 (2,7%) |

**Regulasi QRIS (Bank Indonesia):**
- MDR QRIS **tidak boleh dibebankan ke konsumen** dalam bentuk biaya tambahan, biaya administrasi,
  atau istilah lain (PADG 21/18/PADG/2019; PADG 32/2025). Akibatnya `payments.fee_idr` wajib 0
  untuk pembayaran QRIS.
- Mulai 1 Oktober 2026: MDR 0% untuk transaksi QRIS sampai Rp100.000 (semua merchant) dan sampai
  Rp500.000 (usaha mikro). Di atas ambang, seluruh nilai transaksi kena tarif (0,7% atau 0,3% untuk
  usaha mikro). Perlu dikonfirmasi ke provider apakah ini juga berlaku untuk QRIS dinamis online.

**Pertimbangan Midtrans selain tarif:**

| Aspek | Midtrans | Dampak ke sistem |
|---|---|---|
| Pendaftaran perorangan | Wajib KTP pemilik **dan NPWP** | NPWP atas nama pemilik usaha (ibu atau Zefan) harus ada sebelum go-live |
| SDK Go | Resmi: `github.com/midtrans/midtrans-go` (Snap, Core API, Iris), lisensi MIT. Rilis yang tercantum di pkg.go.dev: v1.3.8 (Maret 2024) | Rilisnya jarang. Adapter cukup memakai klien HTTP tipis sendiri untuk beberapa endpoint yang dipakai, supaya tidak bergantung pada SDK |
| Checkout | **Snap** (halaman atau popup Midtrans) atau **Core API** (UI sendiri) | Mulai dengan Snap: paling cepat, dan data pembayaran tidak lewat server kita. URL Snap disimpan di `payments.checkout_url` |
| Webhook | Notifikasi HTTP dengan `signature_key` = SHA512(`order_id` + `status_code` + `gross_amount` + server key). Midtrans menyarankan cek ulang status lewat Get Status API | Sama dengan pola §18: verifikasi signature, ambil ulang status dari API, dedupe lewat `webhook_events` |
| `order_id` | Satu `order_id` hanya untuk satu transaksi | Pakai ID baris `payments`, bukan ID order, karena satu order bisa punya tagihan DP dan pelunasan |
| Refund | Bisa lewat Midtrans untuk kartu, e-wallet, QRIS, ShopeePay, Akulaku. VA dan minimarket harus direfund sendiri oleh merchant | Sejalan dengan keputusan refund manual (§27). Refund otomatis untuk QRIS bisa jadi peningkatan nanti |
| Ekosistem | Bagian dari GoTo (Gojek); QRIS dan GoPay dari ekosistem yang sama | Tidak ada dampak teknis khusus |

**Hasil pengecekan (27 September 2026):**
- **Biaya proses Xendit terkonfirmasi.** Dokumentasi Xendit menyebut biaya proses tetap per transaksi mulai **1 Oktober 2026**, berlaku untuk penerimaan pembayaran, payout, dan refund. Nominal Rp4.000 dari halaman harga.
- **Tarif Midtrans terkonfirmasi** dari halaman harga resmi:
  - QRIS 0,7%; GoPay 2%; ShopeePay 2%; DANA dan OVO 1,5%
  - VA semua bank Rp4.000; Indomaret dan Alfamart Rp5.000
  - Kartu kredit 2,9% + Rp2.000
  - Tarif QRIS, GoPay, dan ShopeePay **sudah termasuk PPN**; tarif lainnya belum.
  - Tanpa biaya pendaftaran atau bulanan.
- **Larangan biaya QRIS ke pelanggan terkonfirmasi** (penegasan BI: tidak boleh ada surcharge, biaya layanan, atau biaya administrasi QRIS kepada pembeli).
- **MDR QRIS 0% mulai 1 Oktober 2026 terkonfirmasi** (diumumkan BI 17 Agustus 2026): sampai Rp100.000 untuk semua merchant, sampai Rp500.000 untuk usaha mikro. Masih perlu dikonfirmasi ke Midtrans bahwa ini berlaku untuk QRIS dinamis online.
- **Midtrans mengizinkan biaya dibebankan ke pelanggan** untuk metode selain QRIS, dengan memasukkannya ke `gross_amount` sebagai item terpisah.
- **Pencairan dana Midtrans**: bisa ditarik setelah 2–3 hari kerja, tanpa biaya penarikan.
- **Syarat daftar perorangan**:
  - Midtrans: KTP dan halaman depan buku tabungan dengan nama yang sama; NPWP disebut untuk kartu kredit. Siapkan NPWP juga.
  - Xendit: KTP, swafoto, dan nomor NPWP.

**Keputusan (27 September 2026):**
1. **Provider: Midtrans**, di balik port `payments.Provider`. Biaya proses baru Xendit membuat pesanan kecil tidak masuk akal. Xendit tetap bisa ditambahkan lewat adapter lain kalau suatu hari perlu.
2. **Pelanggan memilih jenis pembayaran dulu** (§14), dengan biaya admin sesuai tarif provider plus PPN, dihitung ke atas. **QRIS selalu Rp0.**
3. **DP hanya untuk pesanan mulai Rp150.000** (`dp_min_total_idr`).
4. **Minimum order belum dipakai**, tapi setelannya disiapkan (`min_order_idr`).
5. **VA dan minimarket tidak disembunyikan untuk pesanan kecil.** Usulan `min_total_for_va_idr` tidak dipakai, karena biayanya ditanggung pelanggan yang memilihnya. QRIS ditampilkan paling atas sebagai pilihan tanpa biaya admin.

**Sumber:** [Midtrans pricing](https://midtrans.com/pricing), [Midtrans: membebankan biaya ke konsumen](https://docs.midtrans.com/docs/apakah-saya-dapat-membebankan-biaya-layanan-ke-konsumen-saya), [Midtrans: webhook](https://docs.midtrans.com/docs/https-notification-webhooks), [Midtrans: pencairan dana](https://docs.midtrans.com/docs/kapan-saya-menerima-dana-transaksi-dari-midtrans), [Midtrans: dokumen registrasi](https://docs.midtrans.com/docs/apa-saja-dokumen-legalitas-yang-diperlukan-untuk-registrasi-akun-midtrans), [Xendit: biaya & PPN](https://docs.xendit.co/id/fees-and-vat), [BI: MDR QRIS](https://www.bi.go.id/id/publikasi/ruang-media/cerita-bi/Pages/mdr-qris.aspx), [MDR 0% mulai 1 Oktober 2026](https://infobanknews.com/bi-bebaskan-tarif-mdr-qris-transaksi-rp100-ribu-mulai-1-oktober-2026), [biaya QRIS tidak boleh dibebankan ke konsumen](https://sulteng.antaranews.com/berita/391111/bank-indonesia-biaya-jasa-qris-tidak-boleh-dibebankan-kepada-konsumen).

---

## 28. Environment variables

```
DATABASE_URL=                    # Supabase: session pooler / direct (5432), bukan transaction pooler
APP_ENV=                         # development | staging | production
PORT=                            # opsional, default 8080
SUPABASE_URL=                    # wajib; issuer token = <SUPABASE_URL>/auth/v1
SUPABASE_JWKS_URL=               # opsional; default <SUPABASE_URL>/auth/v1/.well-known/jwks.json
SUPABASE_SECRET_KEY=             # wajib di production; hanya server, untuk Storage (§9.10). sb_secret_…, atau kunci service_role lama
CLIENT_IP_HEADER=                # wajib di production: header IP klien dari proxy, mis. CF-Connecting-IP (§22)
MIDTRANS_SERVER_KEY=             # M2.6b; hanya server. Juga kunci verifikasi signature webhook
MIDTRANS_ENVIRONMENT=            # M2.6b; sandbox | production
BITESHIP_API_KEY=
BITESHIP_WEBHOOK_PATH_TOKEN=     # token rahasia di URL webhook
SUPABASE_SEND_SMS_HOOK_SECRET=   # wajib di production: "v1,whsec_..." dari Supabase Auth → Hooks (§8)
WHATSAPP_API_TOKEN=              # wajib di production, bersama dua di bawah; token permanen system user Meta
WHATSAPP_PHONE_NUMBER_ID=        # ID nomor pengirim (angka), bukan nomor HP-nya
WHATSAPP_OTP_TEMPLATE=           # nama template Authentication untuk kode masuk
WHATSAPP_WEBHOOK_VERIFY_TOKEN=
WHATSAPP_APP_SECRET=             # verifikasi signature webhook
RESEND_API_KEY=
SENTRY_DSN=                      # opsional; kosong = Sentry mati
OTEL_EXPORTER_OTLP_ENDPOINT=     # opsional; kosong = tracing mati. https, atau http ke loopback
OTEL_EXPORTER_OTLP_HEADERS=      # opsional; autentikasi ke backend trace, mis. Authorization=Basic ...
OTEL_SERVICE_NAME=               # opsional; default api / worker
TZ=Asia/Jakarta
```
