# media

## Handoff

- **Posisi:** owner meng-upload foto lewat `MediaService.UploadImage`, dan Go menyimpannya di Supabase Storage dengan secret key server. Setiap upload dicatat di `uploads`. `catalog` dan `orders` hanya menerima path yang tercatat. Staf membuka foto bukti lewat signed URL 5 menit (M5.7, #69, ADR 0002). Jalurnya sudah diuji ke Storage asli (#76).
- **Berikutnya:**
  - layar C2 dan C3 di `web/` (M5, menunggu desain disetujui);
  - job worker yang membersihkan foto yang tidak terpakai.
- **Jebakan:**
  - Bucket dibuat di dashboard, bukan oleh kode (Traps 1).
  - Kunci `sb_secret_…` tidak boleh menjadi bearer token (Traps 2).
  - Hanya `MediaService` yang boleh menerima request lebih dari 1 MiB, dengan batas yang dihitung untuk JSON (Traps 3).
  - Token, peran owner, dan jumlah upload dicek sebelum body dibaca, dalam urutan itu (Traps 4).
  - Signed URL tidak membawa `no-store`: client yang harus mengambil foto bukti tanpa cache (Traps 5, ADR 0003).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Menyimpan foto toko di Supabase Storage tanpa memberi browser akses tulis ke Storage:
- foto produk untuk storefront;
- foto bukti pembayaran manual, yang hanya dibuka staf.

Modul ini juga memastikan path yang dipakai modul lain memang hasil upload toko itu, dengan tujuan yang benar. Desain: §9.10 `docs/architecture.md`; keputusan: ADR 0002.

## Data

Tabel `uploads` (migrasi `00018_uploads.sql`, §9.10). Yang perlu diingat saat mengubah kode:

- **Kunci utama** `(tenant_id, purpose, path)`. Satu path hanya untuk satu tujuan, jadi foto bukti tidak bisa menjadi foto produk.
- **Database ikut menjaga:**
  - `path` wajib berbentuk `<tenant_id>/<uuid>.<jpg|png|webp>`, dengan `tenant_id` milik baris itu;
  - ekstensinya cocok dengan `content_type`;
  - ukuran 1 byte sampai 5 MiB.
- **Baris tidak pernah diubah atau dihapus.** Belum ada pembersihan (Celah).

## Alur

1. **Upload** (`Service.Upload`):
   1. Cek owner.
   2. Baca jenis file dari isinya (`http.DetectContentType`) dan cek ukurannya. Kesalahan input dilaporkan lebih dulu, sebelum Storage dicek.
   3. Tanpa Storage → `ErrNotConfigured`.
   4. Buat path baru dan simpan ke bucket sesuai tujuan (`Store.Put`, `x-upsert: false`). Gagal → `apperr.ErrUnavailable`.
   5. Catat di `uploads`.
2. **Memakai path** (dipanggil `catalog` dan `orders` setelah mereka mengotorisasi pemanggil):
   - `CheckProductPhoto` dan `CheckPaymentProof` mengembalikan nil atau `ErrNotFound`;
   - pemanggil mengubah `ErrNotFound` menjadi pesan per field.
3. **Membuka bukti** (`PaymentProofURL`): `orders.Admin.PaymentProofURL` mengambil path dari pembayaran, lalu modul ini membuat signed URL 5 menit. Path di luar tenant ditolak tanpa menghubungi Storage. CMS mengambil fotonya dengan `cache: "no-store"` (Traps 5).

## Akses

- `kuepreorder.media.v1.MediaService.UploadImage`:
  - owner saja;
  - kitchen dan pelanggan mendapat `PermissionDenied`, tanpa login `Unauthenticated`;
  - pesan maksimal `MaxRequestBytes` di `internal/media/connect`: foto 5 MiB dalam base64 ditambah 64 KiB, sekitar 6,7 MiB;
  - sebelum body dibaca: token sah dan peran owner (`RequireRole`), lalu paling banyak 4 upload berjalan bersamaan (`LimitConcurrent`; yang lain `Unavailable`).
- `CheckProductPhoto`, `CheckPaymentProof`, dan `PaymentProofURL` hanya dipanggil in-process oleh modul lain. Otorisasinya di modul pemanggil.

## Peta kode

| File | Isi |
|---|---|
| `internal/media/media.go` | `Purpose`, bucket, `MaxImageBytes`, `ProofURLTTL`, port `Store` dan `Repository`, `Service` |
| `internal/media/postgres/` | `Repository` (sqlc, `db/queries/media.sql`), ikut transaksi lewat `db.Conn` |
| `internal/media/connect/handler.go` | `Handler` (`UploadImage`), `MaxRequestBytes`, `purposeFromProto` |
| `internal/platform/storage/storage.go` | client Storage API: `Put`, `SignedURL`, header kunci, `APIError` |
| `cmd/api/main.go` | `photoStore` (client hanya kalau `SUPABASE_SECRET_KEY` ada), batas request `MediaService`, `RequireRole` (owner) dan `LimitConcurrent` di route-nya |
| `internal/identity/connect/interceptor.go` | `AuthInterceptor.RequireRole`: token dan peran diperiksa di lapisan HTTP |
| `internal/platform/httpserver/limit.go` | `LimitConcurrent`: batas request bersamaan per route |

**Dipakai oleh:**
- `catalog`: port `Photos` (`CheckProductPhoto`);
- `orders`: port `Proofs` (`CheckPaymentProof`, `PaymentProofURL`).

## Verifikasi

```bash
go test -race -tags=integration ./internal/media/... ./internal/platform/storage/   # butuh Docker
go test -race -tags=integration ./cmd/api/ -run 'TestMedia|PaymentProof'
```

- `media_integration_test.go` (service, Postgres, Storage palsu):
  - tiga jenis file dan bucket masing-masing;
  - path baru setiap upload;
  - semua penolakan: peran, tujuan, kosong, 5 MiB + 1, GIF, SVG, HTML, PDF;
  - Storage mati atau belum disetel: tidak ada yang dicatat;
  - `Check…` per tenant dan per tujuan;
  - signed URL hanya untuk path di tenant itu.
- `postgres/repo_integration_test.go`: constraint `uploads`.
- `internal/platform/storage/storage_test.go` (server palsu):
  - URL dan header upload;
  - kunci baru vs kunci lama;
  - signed URL;
  - error Storage tanpa membocorkan kunci;
  - jawaban yang tidak terduga ditolak.
- `cmd/api/media_integration_test.go` (lewat HTTP):
  - upload lalu `image_path`;
  - foto bukti tidak bisa menjadi foto produk;
  - 5 MiB lolos dan 5 MiB + 1 ditolak per field, lewat binary maupun JSON; 8 MiB `ResourceExhausted`;
  - tanpa token atau dengan token rusak `Unauthenticated`, pelanggan dan kitchen `PermissionDenied`, bahkan untuk 8 MiB, karena token dan peran diperiksa sebelum body;
  - upload ke-5 saat 4 sedang berjalan `Unavailable` (`TestMedia_UploadsInFlightAreCapped`);
  - pelanggan yang body-nya tidak pernah tiba ditolak dari header saja, jadi upload owner tetap jalan (`TestMedia_SlowCustomersTakeNoUploadSlot`);
  - request katalog 2 MiB tetap `ResourceExhausted`;
  - Storage mati → `Unavailable`;
  - foto bukti di pembayaran manual dan `GetPaymentProofUrl`.

## Celah

- **Foto yang tidak terpakai tetap di Storage:** upload yang tidak pernah dipakai, foto produk lama setelah diganti, dan foto yang tersimpan saat pencatatannya gagal. Pembersihannya menyusul sebagai job worker yang menghapus upload tanpa rujukan setelah beberapa hari.
- **Foto tidak diperkecil dan metadatanya tidak dibuang di server.** CMS meng-encode ulang foto sebelum upload, dan itu juga membuang lokasi dan data kamera. Client lain wajib melakukannya sendiri. Server hanya membatasi 5 MiB.
- **Upload tidak dibatasi rate limit.** Hanya owner yang bisa memanggilnya.
- **Refund (`CancelOrder` dengan `REFUND`) belum punya foto bukti.**

## Traps

1. **Bucket tidak dibuat oleh kode.**
   - Bucket `products` (publik) dan `payment-proofs` (privat) dibuat sekali di dashboard Supabase (README "Storage").
   - Bucket yang belum ada membuat setiap upload `Unavailable`, dan detailnya ("Bucket not found") hanya ada di log ERROR.
2. **Kunci `sb_secret_…` hanya di header `apikey`.**
   - Kunci itu bukan JWT. Kalau ikut dikirim sebagai `Authorization: Bearer`, gateway Supabase menolaknya sebagai JWT tidak sah.
   - Kunci service_role lama justru JWT dan dikirim di keduanya, seperti client Supabase sendiri.
   - `storage.Client.do` memilih berdasarkan awalan kunci.
3. **Batas request besar hanya untuk `MediaService`.**
   - `cmd/api` memberi handler ini `connect.WithReadMaxBytes(MaxRequestBytes)` di atas opsi bersama, yang batasnya 1 MiB.
   - Opsi bersama di-`slices.Clip` dulu supaya `append` tidak menimpa slice milik handler lain.
   - Batasnya dihitung untuk JSON, karena `connect-web` memakai JSON secara default dan bytes menjadi base64 (4/3). Batas `MaxImageBytes + sedikit` membuat foto di atas sekitar 3,75 MiB ditolak sebagai `ResourceExhausted` untuk client JSON.
4. **Connect membaca seluruh pesan sebelum interceptor berjalan.**
   - Interceptor auth baru menolak setelah pesan 6,7 MiB dibaca dan di-decode. Karena itu route ini dibungkus `RequireRole` (owner) lalu `LimitConcurrent` di lapisan HTTP.
   - Peran harus dicek sebelum body dibaca, bukan hanya di service. Kalau tidak, pelanggan yang login dan mengirim body sangat lambat menahan slot sampai koneksinya putus, karena server tidak punya read deadline. Beberapa koneksi seperti itu memenuhi semua slot.
   - Jangan memasang handler `MediaService` langsung ke mux.
5. **`no-store` di objek tidak sampai ke browser lewat signed URL.**
   - Storage menyimpan `cache_control: no-store`, tetapi GET signed URL hanya membawa `Expires` (habisnya tautan), tanpa `Cache-Control`. GET dengan kunci server membawa `private, no-store`, jadi jangan menyimpulkan dari situ.
   - Yang mencegah foto bukti tertinggal di perangkat adalah client: `fetch(url, { cache: "no-store" })`, lalu blob. Service worker juga tidak boleh menyimpannya (ADR 0003).

## Changelog

- 2026-12-17 · #76 · Diuji ke Supabase Storage asli. Signed URL ternyata tidak membawa `no-store`, jadi aturannya pindah ke client (Traps 5).
- 2026-12-03 · #69 · Modul dibuat: `MediaService.UploadImage`, tabel `uploads`, client `platform/storage`, `SUPABASE_SECRET_KEY` (celah API 5, ADR 0002).
