# orders

## Handoff

- **Posisi:**
  - Penawaran dan checkout untuk pelanggan (`Checkout`, M2.3–M2.4).
  - Operasi staf (`Admin`, M2.8a): daftar, langkah produksi, pembayaran manual, pembatalan.
  - Tenggat otomatis (`Automation`, M2.7a).
  - Pembayaran manual bisa membawa foto bukti, dan staf membukanya lewat signed URL (M5.7, #69, ADR 0002).
- **Berikutnya:**
  - adapter Midtrans dan pembatalan tagihan di provider (M2.6b, §14);
  - layar C1 dan C2 di `web/` (M5, menunggu desain disetujui).
- **Jebakan:**
  - Transisi status hanya lewat `Transition` (Traps 1).
  - `proof_path` dicek lewat `media`, bukan dari format (Traps 2).
- **Menunggu keputusan:** tidak ada.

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
3. **Bukti:** `Admin.PaymentProofURL`:
   1. staf;
   2. baca order dan pembayarannya;
   3. ambil `proof_path` dari pembayaran manual itu;
   4. `Proofs.PaymentProofURL`.
4. **Worker** (`Automation`): kedaluwarsa DP, DP hangus, dan tagihan pelunasan, dengan kunci yang sama dengan aksi staf (§14).

## Akses

- `CheckoutService.QuoteOrder`: publik, dengan rate limit.
- `CustomerOrderService`: pelanggan yang masuk dengan WhatsApp.
- `OrderAdminService`:
  - semua staf: daftar, detail, langkah produksi, `GetPaymentProofUrl`;
  - hanya owner: pembayaran manual dan pembatalan (§8).

## Peta kode

| File | Isi |
|---|---|
| `internal/orders/order.go`, `status.go` | `Order`, status, `Transition` |
| `internal/orders/checkout.go`, `place.go` | `Checkout`: penawaran, pesan, pesanan pelanggan; port ke modul lain |
| `internal/orders/admin.go` | `Admin` (staf), port `Proofs`, `PaymentProofURL` |
| `internal/orders/automation.go`, `worker/` | `Automation` dan job River-nya |
| `internal/orders/postgres/` | `Repository` (sqlc) |
| `internal/orders/connect/` | `CheckoutHandler`, `CustomerOrderHandler`, `AdminHandler` (`staffOrderToProto` membawa bukti untuk staf) |

**Dipakai oleh:**
- `aggregation`: `Reader` (item yang sudah berkomitmen per tanggal);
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
- `cmd/api/order_admin_integration_test.go` dan `media_integration_test.go`: alur lewat HTTP, termasuk `GetPaymentProofUrl` untuk pelanggan (`PermissionDenied`), order lain, dan ID rusak.

## Celah

- Refund (`CancelOrder` dengan `REFUND`) belum punya foto bukti, hanya nomor referensi.
- Tagihan Midtrans yang ditutup di sistem belum dibatalkan di Midtrans (M2.6b, §14).

## Traps

1. **Transisi status hanya lewat `Transition`.** Fungsi itu menolak transisi ilegal dan langkah yang butuh lunas. Mengubah status langsung lewat repository melewati aturan §13.
2. **`proof_path` dicek ke `uploads`, bukan dari bentuknya.** Path yang diawali `tenant_id` belum tentu pernah di-upload, dan foto produk bukan foto bukti. Pemeriksaannya di luar transaksi, karena baris `uploads` tidak pernah berubah.

## Changelog

- 2026-12-03 · #69 · `RecordManualPayment.proof_path` dan `GetPaymentProofUrl` (port `Proofs`, celah API 5, ADR 0002). Dokumen modul ini dibuat.
- 2026-09-28 · e7edd68 · Operasi staf: daftar, produksi, pembayaran manual, pembatalan (M2.8a).
- 2026-09-28 · 0f1cd39 · Tenggat otomatis lewat worker (M2.7a).
- 2026-09-26 · 71e102e · Checkout dengan pelanggan terverifikasi dan tagihan (M2.4).
- 2026-09-26 · 04d4375 · Penawaran dengan saran jam ambil dan rate limit (M2.3).
- 2026-09-25 · 4aa3db6 · Lifecycle order dan aturan pembayaran (M2.1).
