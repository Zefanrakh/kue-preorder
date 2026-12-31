# orders

## Handoff

- **Posisi:**
  - Penawaran dan checkout untuk pelanggan (`Checkout`, M2.3–M2.4).
  - Operasi staf (`Admin`, M2.8a): daftar, langkah produksi, pembayaran manual, pembatalan.
  - Tenggat otomatis (`Automation`, M2.7a).
  - Pembayaran manual bisa membawa foto bukti, dan staf membukanya lewat signed URL (M5.7, #69, ADR 0002).
  - Jadwal ulang massal: pratinjau dan pemindahan (M6.1, #79, §16).
  - Jawaban pelanggan dan refund terutang (M6.2, #86, ADR 0004).
  - Pesan permintaan maaf lewat `wa.me` dan setuju otomatis setelah waktu menjawab dari setelan jadwal (default 12 jam; M6.3, #89; bisa diatur sejak #100).
  - Pratinjau jadwal ulang memperingatkan bahan mudah rusak yang mungkin tidak tahan sampai tanggal baru (M6.4, #91), lewat port `Perishables` yang dipenuhi `aggregation`.
- **Berikutnya:**
  - draft kurir Biteship di pratinjau jadwal ulang (menunggu akun Biteship);
  - adapter Midtrans dan pembatalan tagihan di provider (M2.6b, §14);
  - layar C1 dan C2 di `web/` (M5, menunggu desain disetujui).
- **Jebakan:**
  - Transisi status hanya lewat `Transition` (Traps 1).
  - `proof_path` dicek lewat `media`, bukan dari format (Traps 2).
  - Jadwal order hanya berubah lewat `Admin.Reschedule`, dan hanya lebih lambat (Traps 3).
  - Pembayaran `pending` tidak selalu tagihan: refund terutang juga `pending` (Traps 4).
- **Menunggu keputusan:** apakah membuka pesan jadwal ulang (`GetRescheduleMessages`) juga wajib faktor kedua, karena pesan pertama memulai waktu pelanggan untuk menjawab (ADR 0009).

## Tujuan

Lifecycle order dari penawaran sampai diambil:
- harga dan DP dihitung ulang di server;
- tenggat DP dan pelunasan dikunci saat checkout;
- setiap perubahan status lewat fungsi domain yang menolak transisi ilegal;
- uang yang masuk di luar provider dicatat owner dengan bukti.

Desain: §9.6, §13, §14, §15 `docs/architecture.md`.

## Data

Tabel di §9.6; pembayaran ada di ledger `payments` (§9.8). Yang perlu diingat saat mengubah kode:

- **Bukti pembayaran manual** (`payments.ManualProof`: referensi, catatan, pencatat, `proof_path`) disimpan di kolom `raw` pembayaran itu, dan hanya `staffOrderToProto` yang mengeluarkannya.
- **`proof_path`** kosong, atau path foto bukti yang tercatat di `uploads` tenant yang sama (§9.10).
- **Jadwal ulang** (migrasi `00019`): `reschedule_requests` per aksi owner, `order_reschedules` per order. Database menolak jadwal yang tidak lebih lambat, dan paling banyak satu baris `pending` per order.

## Alur

1. **Pelanggan:** `Checkout.Quote` → `Checkout.Place`, dalam satu transaksi dengan kunci pelanggan dan kunci idempotensi; lalu tagihan provider.
2. **Staf:**
   - `Admin.Advance` untuk langkah produksi, wajib lunas.
   - `Admin.RecordPayment`:
     1. validasi;
     2. cek `proof_path` lewat port `Proofs`;
     3. kunci order;
     4. `payments.Settle` dan `Transition`;
     5. ledger, tagihan terbuka ditutup, audit, dan outbox.
   - `Admin.Cancel`.
   - `Admin.PreviewReschedule`, lalu `Admin.Reschedule` (`reschedule.go`):
     1. validasi dan klaim kunci idempotensi (`AddReschedule`); kunci lama menjawab hasil lama;
     2. kunci order urut kode, lalu cocokkan jam ambilnya dengan yang dilihat owner;
     3. `planMoves`: aturan §15 lewat `scheduling.Settings.Plan`, tanpa minimal pemberitahuan. Satu order bermasalah membatalkan semuanya;
     4. `MoveOrder`, tagihan pelunasan terbuka ditutup, audit, dan event `order.rescheduled`.

     Pratinjau juga mengirim ke port `Perishables` setiap batch yang ditinggalkan order yang bisa pindah dan sudah masuk produksi, dengan tanggal produksi baru paling akhir dari batch itu (`batchMoves`). Peringatannya diteruskan apa adanya dan tidak pernah menolak pemindahan.
   - **Jawaban jadwal ulang** (`answer.go`): `Checkout.AnswerMove` (pelanggan) dan `Admin.RecordAnswer` (owner) memakai `answerer` yang sama: baris order dikunci, jawaban dicatat sekali, lalu penolakan mengakhiri pesanan dan mencatat refund terutang.
   - **Refund:** `Admin.RefundsOwed`, lalu `Admin.RecordRefund` setelah uangnya ditransfer.
3. **Bukti:** `Admin.PaymentProofURL`:
   1. staf;
   2. baca order dan pembayarannya;
   3. ambil `proof_path` dari pembayaran manual itu;
   4. `Proofs.PaymentProofURL`.
4. **Worker** (`Automation`): kedaluwarsa DP, DP hangus, dan tagihan pelunasan (juga setelah jadwal ulang, sampai tenggat baru), dengan kunci yang sama dengan aksi staf (§14).

## Akses

- `CheckoutService.QuoteOrder`: publik, dengan rate limit.
- `CustomerOrderService`: pelanggan yang masuk dengan WhatsApp.
- `OrderAdminService`:
  - semua staf: daftar, detail, langkah produksi, `GetPaymentProofUrl`;
  - hanya owner: pembayaran manual, pembatalan, dan jadwal ulang (§8). Yang butuh faktor kedua: pembayaran manual, pembatalan, mencatat refund, memindahkan order, dan mencatat jawaban jadwal ulang (ADR 0007, 0009). Pratinjau dan teks pesannya tidak, padahal pesan pertama memulai waktu pelanggan untuk menjawab (ADR 0009, menunggu keputusan).

## Peta kode

| File | Isi |
|---|---|
| `internal/orders/order.go`, `status.go` | `Order`, status, `Transition` |
| `internal/orders/checkout.go`, `place.go` | `Checkout`: penawaran, pesan, pesanan pelanggan; port ke modul lain |
| `internal/orders/admin.go` | `Admin` (staf), port `Proofs`, `PaymentProofURL` |
| `internal/orders/message.go` | pesan permintaan maaf (`moveText`), tautan `wa.me`, `Automation.AcceptUnanswered` |
| `internal/orders/answer.go` | jawaban jadwal ulang (`answerer`), refund terutang |
| `internal/orders/reschedule.go` | `PreviewReschedule`, `Reschedule`, `Move`, aturan per order (`moveRules.plan`), port `Perishables` dengan `BatchMove` dan `PerishableRisk` |
| `internal/orders/automation.go`, `worker/` | `Automation` dan job River-nya |
| `internal/orders/postgres/` | `Repository` (sqlc) |
| `internal/orders/connect/` | `CheckoutHandler`, `CustomerOrderHandler`, `AdminHandler` (`staffOrderToProto` membawa bukti untuk staf) |

**Dipakai oleh:**
- `aggregation`: `Reader` (item yang sudah berkomitmen per tanggal), dan event `order.rescheduled` (dua batch);
- `scheduling`: `Reader` (hari yang punya order).

## Verifikasi

```bash
go test -race ./internal/orders/...                                      # unit, dengan fake
go test -race -tags=integration ./internal/orders/... ./cmd/api/          # butuh Docker
```

- `admin_test.go`:
  - tabel peran untuk setiap aksi, termasuk `PaymentProofURL`;
  - pembayaran manual;
  - foto bukti: path yang tidak tercatat ditolak tanpa menulis apa pun, path tersimpan dan diaudit, tautan untuk kitchen, pembayaran tanpa foto `NotFound`;
  - pembatalan;
  - property test invariant.
- `reschedule_test.go`:
  - jadwal, tenggat, dan tagihan setelah dipindah;
  - setiap alasan penolakan, di pratinjau dan saat memindahkan;
  - kirim ulang, kunci dipakai ulang, dan `order_changed`;
  - property test: hanya lebih lambat, jam ambil tetap, tidak ke hari libur, jarak tenggat pelunasan ke produksi tetap;
  - bahan mudah rusak: batch yang ditanyakan (tanpa order bermasalah dan order yang menunggu DP), peringatan diteruskan, tidak bertanya kalau tidak ada batch, error diteruskan.
- `reschedule_internal_test.go`: order dari satu batch ke beberapa tanggal dibandingkan dengan tanggal paling akhir.
- `postgres/reschedule_integration_test.go`: simpan dan baca, `superseded`, constraint.
- `cmd/worker/reschedule_integration_test.go`: 5 order dari satu tanggal → 2 batch dihitung ulang dan 5 tagihan baru; event yang diulang tidak mengubah apa pun (§23).
- `cmd/api/reschedule_integration_test.go`: lewat HTTP, termasuk permintaan kembar yang bersamaan.
- `cmd/api/perishables_integration_test.go`: peringatan bahan mudah rusak lewat HTTP, sebelum dan sesudah krim pesanan datang.
- `cmd/api/order_admin_integration_test.go` dan `media_integration_test.go`: alur lewat HTTP, termasuk `GetPaymentProofUrl` untuk pelanggan (`PermissionDenied`), order lain, dan ID rusak.

## Celah

- Refund (`CancelOrder` dengan `REFUND`) belum punya foto bukti, hanya nomor referensi.
- Tagihan Midtrans yang ditutup di sistem belum dibatalkan di Midtrans (M2.6b, §14). Ini juga berlaku untuk tagihan pelunasan lama setelah jadwal ulang.
- Jadwal ulang yang pesannya tidak pernah diminta, atau yang pesanannya berakhir sebelum dijawab, tetap `pending` tanpa batas waktu dan tidak pernah disetujui otomatis. Teks pesan dibuat Go, dan template Meta-nya (`jadwal_ulang`) harus diubah bersamaan.
- Tidak ada batas waktu atau pengingat untuk mentransfer refund terutang.
- Jumlah bahan mudah rusak di pratinjau adalah milik seluruh batch, bukan hanya bagian order yang pindah. Bagian itu butuh resep dihitung ulang untuk order yang tinggal.
- Batch tujuan yang sudah `done` hanya terdeteksi lewat cutoff-nya. Dengan `shopping_buffer_hours` sangat kecil, order bisa dipindah ke hari ini setelah "Produksi selesai" kalau semua order hari itu ikut pindah. Checkout punya batas yang sama.
- Batch yang sudah `locked` tetap berlabel `locked` kalau order dengan cutoff paling awal dipindah dari hari itu, walaupun hari itu terbuka lagi untuk order baru. Hanya labelnya yang keliru, dan pembatalan order punya efek yang sama.

## Traps

1. **Transisi status hanya lewat `Transition`.** Fungsi itu menolak transisi ilegal dan langkah yang butuh lunas. Mengubah status langsung lewat repository melewati aturan §13.
2. **`proof_path` dicek ke `uploads`, bukan dari bentuknya.** Path yang diawali `tenant_id` belum tentu pernah di-upload, dan foto produk bukan foto bukti. Pemeriksaannya di luar transaksi, karena baris `uploads` tidak pernah berubah.

3. **Jadwal order hanya berubah lewat `Admin.Reschedule`, dan hanya lebih lambat.**
   - Tenggat pelunasan bergeser dengan jarak yang dikunci saat checkout. Memajukan jadwal bisa membuat tenggat itu langsung lewat, lalu worker menghanguskan DP.
   - Tagihan pelunasan yang terbuka membawa tenggat lama. Tagihan itu harus ditutup di transaksi yang sama, supaya `EnsureBalanceInvoice` membuat yang baru.
   - `BatchCutoffs` dipanggil dengan `except` berisi order yang ikut pindah. Tanpa itu, memundurkan semua order satu hari ditolak karena belanja untuk besok sudah ditutup.
4. **Refund terutang adalah pembayaran `pending`.** Kode yang mencari tagihan terbuka wajib mengecualikan `KindRefund`. Kalau tidak, refund dikirim ke provider sebagai tagihan bernominal negatif, atau ikut kedaluwarsa dan uang pelanggan hilang dari daftar. Property test `TestAdmin_Invariants` menjaganya: `refunded` selalu berarti yang tersimpan sama dengan yang terutang.

## Changelog

- 2026-12-31 · #120 · `RescheduleOrders` butuh faktor kedua, lewat registry izin (#119, ADR 0009).
- 2026-12-30 · #116 · Pembayaran manual, pembatalan, refund, dan jawaban jadwal ulang yang dicatat owner butuh faktor kedua, lewat registry izin (#106, ADR 0007).
- 2026-12-24 · #103 · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #100 · Waktu menjawab jadwal ulang dibaca dari setelan jadwal (`scheduling.Settings.RescheduleAnswerHours`) saat pesan pertama dibuat; konstanta `RescheduleAnswerWithin` dihapus; batas menjawab tidak pernah lewat dari mulai produksi tanggal baru, untuk semua pesanan (#99).
- 2026-12-23 · #97 · Foto bukti pembayaran manual dan refund diperiksa di dalam transaksinya, setelah order dikunci, supaya pembersihan foto tidak menghapusnya di antara cek dan simpan (#96, ADR 0005).
- 2026-12-23 · #91 · `PreviewReschedule.perishables`: bahan mudah rusak per batch yang ditinggalkan yang mungkin tidak tahan sampai tanggal baru, lewat port `Perishables` (M6.4).
- 2026-12-18 · #89 · `GetRescheduleMessages` (teks dan tautan `wa.me`, memulai 12 jam) dan job `reschedule-auto-accept`; migrasi `00021` (M6.3).
- 2026-12-17 · #86 · Jawaban jadwal ulang dan refund terutang: `AnswerReschedule`, `RecordRescheduleAnswer`, `ListRefundsOwed`, `RecordRefund`, `Order.reschedule`, migrasi `00020` (M6.2, ADR 0004).
- 2026-12-17 · #79 · Jadwal ulang massal: `PreviewReschedule`, `RescheduleOrders`, migrasi `00019`, event `order.rescheduled` (M6.1).
- 2026-12-03 · #69 · `RecordManualPayment.proof_path` dan `GetPaymentProofUrl` (port `Proofs`, celah API 5, ADR 0002). Dokumen modul ini dibuat.
- 2026-09-28 · e7edd68 · Operasi staf: daftar, produksi, pembayaran manual, pembatalan (M2.8a).
- 2026-09-28 · 0f1cd39 · Tenggat otomatis lewat worker (M2.7a).
- 2026-09-26 · 71e102e · Checkout dengan pelanggan terverifikasi dan tagihan (M2.4).
- 2026-09-26 · 04d4375 · Penawaran dengan saran jam ambil dan rate limit (M2.3).
- 2026-09-25 · 4aa3db6 · Lifecycle order dan aturan pembayaran (M2.1).
