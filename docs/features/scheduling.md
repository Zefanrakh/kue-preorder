# scheduling

## Handoff

- **Posisi:** aturan jam ambil, cutoff belanja, dan jadwal satu order (`Settings.Plan`, M2.2), tawaran tanggal lain (`Suggest`, M2.3), setelan dan tanggal libur di CMS. Kalender publik storefront (`ShopScheduleService.GetShopSchedule`, M5.4, #60) memakai `Plan` yang sama. Setelan juga memuat jam untuk menjawab jadwal ulang (`RescheduleAnswerHours`, 1–72, default 12; #100), yang dipakai `orders`.
- **Berikutnya:** kalender di `web/` (M5, menunggu desain disetujui). Model kapasitas loyang dan oven menggantikan `daily_capacity_minutes` (§27), belum ada issue.
- **Jebakan:** kalender memutuskan lewat `Plan`, bukan aturan sendiri (Traps 1), dan harus mencoba akhir menit jam tutup karena `Plan` membaca jam per menit (Traps 2). Jam ambil sebelum 04.00 melemahkan jaminan kalender (Traps 3).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Menentukan kapan sebuah order bisa diambil dan kapan dapur harus belanja, produksi, dan dibayar: jam pengambilan, cutoff belanja batch, tenggat DP dan pelunasan, tanggal libur. Desain: §9.5 dan §15 `docs/architecture.md`.

## Data

Tabel di §9.5 (migrasi `00005_scheduling.sql`, `00024_reschedule_answer_hours.sql`). Yang perlu diingat saat mengubah kode:

- Tenant tanpa baris `schedule_settings` memakai `DefaultSettings()`; default hanya ada di Go. Migrasi `00024` memakai default 12 hanya untuk mengisi baris lama, lalu membuangnya.
- `closed_dates.reason` wajib diisi dan tampil ke pelanggan apa adanya (label kalender, pesan penolakan `Plan`).
- Cutoff batch tidak disimpan di modul ini; dibaca dari `orders` (`BatchCutoffs`, order yang dihitung produksi).

## Alur

1. **Checkout** (`orders.Checkout.Quote`/`Place`) membaca `Reader.Settings` dan `Reader.ClosedDates`, cutoff batch dari repo orders, lalu memanggil `Settings.Plan`. Kalau ditolak, `Settings.Suggest` menawarkan waktu lain.
2. **CMS** (`Service`): owner mengubah setelan; owner dan kitchen meliburkan dan membuka tanggal; staf membaca. `ClosedDates` menghitung order aktif per tanggal (on hold) lewat `OrderCounter`.
3. **Kalender storefront** (`Shop.Schedule`): setelan, tanggal libur, dan cutoff batch untuk `from-1..to`, lalu `Settings.Calendar`. Setiap hari diuji dengan `Plan` untuk keranjang yang paling mudah diterima (satu item, produksi 1 menit, tanpa pemberitahuan) pada jam ambil paling akhir yang mungkin, yaitu akhir menit jam tutup (17.00.59,999…), karena `Plan` membaca jam per menit. Hari yang ditolak didaftar dengan alasan dan label.

## Akses

- `kuepreorder.scheduling.v1.ScheduleAdminService` (staf, §8): owner mengubah setelan; owner dan kitchen meliburkan tanggal; semua staf membaca.
- `kuepreorder.scheduling.v1.ShopScheduleService` (publik): `GetShopSchedule`, tanpa login, tenant dari request, boleh di-cache CDN 1 menit (`cacheable` di `cmd/api/main.go`). Tidak ada rate limit, sama seperti katalog storefront. Sengaja tidak ditaruh di `StorefrontService` katalog (usulan awal celah 2), supaya katalog tidak bergantung pada scheduling dan orders.
- `Reader` untuk checkout, tanpa peran.

## Peta kode

| File | Isi |
|---|---|
| `internal/scheduling/settings.go` | `Settings`, `DefaultSettings`, `TimeOfDay`, `ClosedDate`, format tanggal Indonesia |
| `internal/scheduling/plan.go` | `Plan`: aturan §15, `Rejection` dan alasannya |
| `internal/scheduling/suggest.go` | `Suggest`: waktu ambil terdekat yang bisa |
| `internal/scheduling/calendar.go` | `Calendar`: hari yang tidak bisa dipesan apa pun keranjangnya |
| `internal/scheduling/shop.go` | `Shop` (publik), `CutoffSource` |
| `internal/scheduling/service.go` | `Service` untuk CMS, `Repository`, `OrderCounter` |
| `internal/scheduling/reader.go` | `Reader` untuk checkout |
| `internal/scheduling/postgres/` | `Repository` (sqlc) |
| `internal/scheduling/connect/` | `Handler` (CMS), `ShopHandler` (storefront) |

**Dipakai oleh:**
- `orders` (checkout): `Reader`, `Settings.Plan`, `Settings.Suggest`, `Rejection`.
- `orders` (jadwal ulang, M6.1): `Settings.Plan` dengan `MinNoticeHours` 0, karena yang meminta adalah toko, dan cutoff batch tanpa order yang ikut pindah.
- `orders` (pesan jadwal ulang, #100): `Settings.RescheduleAnswerWithin` untuk batas menjawab.
- `cmd/api`: wiring; `orders.Reader` memberi `ActiveOrders` dan `BatchCutoffs`.

## Verifikasi

```bash
go test -race -tags=integration ./internal/scheduling/... ./cmd/api/   # butuh Docker
```

- `plan_test.go`: batas setiap aturan dengan jam palsu, pesan untuk pelanggan, property "tenggat selalu berurutan".
- `suggest_test.go`: tawaran waktu lain.
- `calendar_test.go`: contoh seminggu, batas 30 menit, 365 hari (tepat sampai menitnya), dan detik di menit jam tutup; property "kalender sepakat dengan `Plan`" (hari yang didaftar ditolak untuk keranjang dan jam mana pun; hari yang tidak didaftar menerima keranjang tercepat), dengan `now` dan jam ambil berdetik dan `now` di sekitar cutoff.
- `service_integration_test.go`, `connect/handler_integration_test.go`: peran, setelan, tanggal libur, kalender publik (`TestShopScheduleAPI`).
- `cmd/api/shop_schedule_integration_test.go`: kalender lewat wiring sungguhan dengan jam ambil default; batch order yang terkonfirmasi menutup harinya, dan header cache.

## Celah

- Harga Traps 2: selama satu menit jam tutup setiap hari, sebuah hari bisa tampil terbuka padahal satu-satunya jam yang masih diterima adalah 17.00 lebih beberapa detik. Storefront mengirim menit utuh, jadi `QuoteOrder` menolak 17.00.00 lalu menawarkan waktu lain. Kesalahan ke arah ini aman (tampil terbuka tapi ditolak, bukan diredupkan padahal diterima), dan jendelanya lebih kecil daripada cache CDN 60 detik.

- `daily_capacity_minutes` tersimpan tapi tidak diterapkan (§15, §27). Kalender belum punya alasan "penuh"; alasan baru bisa ditambahkan ke enum tanpa merusak kontrak.
- Kalender tidak tahu isi keranjang. Hari yang tidak diredupkan bisa tetap ditolak `QuoteOrder` karena minimal pemberitahuan atau waktu produksi item; `QuoteOrder` lalu menawarkan waktu lain.

## Traps

1. **Kalender memutuskan lewat `Plan`, bukan aturan sendiri.** Kalau kalender punya rumus sendiri (cutoff, 30 menit, 365 hari), dua aturan itu akan berbeda begitu salah satunya berubah, dan pelanggan memilih hari yang lalu ditolak checkout. `Calendar` memanggil `Plan` dengan keranjang yang paling mudah diterima; property test membandingkannya dengan `Plan` untuk keranjang acak. Generator rapid jarang mengenai batas cutoff, jadi test itu punya mode `now` di sekitar cutoff. Tanpa mode itu, mutasi "produksi 60 menit" lolos.
2. **`Plan` membaca jam ambil per menit.** Pukul 17.00.30 dihitung 17.00, jadi masih di dalam jam ambil, dan cutoff-nya 30 detik lebih lambat daripada 17.00.00. Kalau kalender hanya mencoba 17.00.00, ada satu menit setiap hari ketika hari yang diredupkan masih diterima checkout (temuan review #60). Karena itu `Calendar` mencoba saat terakhir menit itu, dan property test memakai `now` dan jam ambil dengan detik.
3. **Jam ambil sebelum 04.00.** Produksi paling lama 240 menit, jadi dengan jam ambil mulai 04.00 produksi selalu di hari ambil. Dengan jam lebih awal, produksi panjang bisa jatuh di hari sebelumnya, di bawah batch hari itu. Hari yang diredupkan karena cutoff-nya sendiri mungkin masih bisa menerima keranjang seperti itu. Tidak realistis untuk toko kue rumahan, jadi dibiarkan dan ditulis di komentar `Calendar`.

## Changelog

- 2026-12-24 · #PRNUM · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #100 · `Settings.RescheduleAnswerHours` (migrasi `00024`, 1–72, default 12 di Go) dan field proto aditif; `UpdateScheduleSettings` tanpa field itu mempertahankan nilai yang tersimpan (#99).
- 2026-12-18 · #89 · `FormatInstant` diekspor untuk pesan jadwal ulang.
- 2026-12-17 · #79 · `Plan` juga dipakai jadwal ulang massal (M6.1); tidak ada perubahan kode di modul ini.
- 2026-12-17 · #81 · Repo memakai `db.Conn(ctx)`, jadi ikut transaksi pemanggil dan tidak mengambil koneksi kedua (#80).
- 2026-12-02 · #60 · `ShopScheduleService.GetShopSchedule`: kalender publik storefront (celah API 2). Dokumen modul ini dibuat.
- 2026-09-26 · #16 · Checkout memakai `Plan` saat order dibuat (M2.4).
- 2026-09-26 · #15 · `Suggest`: tawaran waktu ambil lain (M2.3).
- 2026-09-26 · #14 · Aturan jam ambil, cutoff, setelan dan tanggal libur (M2.2).
