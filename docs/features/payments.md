# payments

## Handoff

- **Posisi:**
  - Kebijakan DP, metode bayar, dan biaya admin (M2.6a), diatur owner di CMS (M2.8b).
  - Ledger pembayaran: tagihan provider dan pembayaran manual.
  - `payments.Settle` untuk status bayar.
  - Bukti pembayaran manual bisa membawa path foto (`ManualProof.ProofPath`, M5.7, #69).
- **Berikutnya:** adapter Midtrans di balik `Provider`, webhook, dan pembatalan tagihan di provider (M2.6b, §14).
- **Jebakan:** bukti manual hanya disimpan di `raw` baris `provider = manual` (Traps 1).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Uang yang masuk dan keluar untuk sebuah order, sebagai ledger:
- tagihan online lewat provider;
- pembayaran dan refund manual dengan buktinya, dan refund yang masih harus ditransfer;
- aturan DP dan biaya admin per metode.

Status bayar order dihitung dari ledger, bukan disimpan terpisah. Desain: §9.8, §14, §27.2 `docs/architecture.md`.

## Data

Tabel di §9.8. Yang perlu diingat saat mengubah kode:

- Uang selalu `int64` rupiah. Refund bernilai negatif. Biaya admin tidak pernah dihitung sebagai terbayar (`Paid`).
- `raw`:
  - di baris `provider = manual`, isinya `ManualProof` (JSON): referensi, catatan, pencatat, dan `proof_path` kalau ada;
  - di baris provider, isinya data provider sendiri.

## Alur

1. **Checkout dan worker** memanggil:
   - `Ledger.AddPending` → `Provider.CreateInvoice` → `AttachInvoice`;
   - `ExpirePending` saat order dibayar dengan cara lain atau berakhir.
2. **Owner** mencatat pembayaran atau refund manual lewat `orders.Admin`, yang memanggil `Ledger.AddManual`.
3. **`Settings`** (CMS): kebijakan DP dan metode. Setiap perubahan diaudit dengan alasan.

## Akses

- `PaymentSettingsService`: owner mengubah setelan, staf membaca.
- `Ledger` dan `Reader` hanya dipakai in-process oleh `orders`.

## Peta kode

| File | Isi |
|---|---|
| `internal/payments/ledger.go` | `Payment`, `ManualProof`, `Provider`, `DevProvider`, `Ledger` |
| `internal/payments/status.go` | `Settle` dan status bayar |
| `internal/payments/dp.go`, `methods.go` | `Policy` (DP), `Method`, `FeeRule.Fee` |
| `internal/payments/settings.go`, `reader.go` | `Settings` (CMS), `Reader` (kebijakan dan tarif untuk checkout), `Proofs` (foto bukti yang disimpan ledger, untuk pembersihan foto) |
| `internal/payments/postgres/` | repository (sqlc); `raw` ↔ `ManualProof` |
| `internal/payments/connect/settings.go` | `PaymentSettingsService` |

**Dipakai oleh:** `orders` (`Ledger`, `Reader`, `Settle`, `Provider`); `cmd/internal/app` memilih provider; `cmd/worker` memberi `Proofs.InUse` (`reader.go`) ke pembersihan foto `media` (#96).

## Verifikasi

```bash
go test -race -tags=integration ./internal/payments/...   # butuh Docker
```

- `ledger_test.go`, `payments_test.go`, `methods_test.go`, `settings_test.go`: aturan uang, biaya, dan setelan.
- `postgres/repo_integration_test.go`: ledger lewat Postgres, termasuk bukti manual dengan `proof_path` yang kembali utuh.

## Celah

- Belum ada provider sungguhan (M2.6b). `DevProvider` membuat tautan palsu.

## Traps

1. **Bukti manual hanya dibaca dari baris `provider = manual`.** `raw` di baris provider adalah data provider. Jangan membacanya sebagai `ManualProof`, dan jangan menulis bukti ke baris provider.

## Changelog

- 2026-12-24 · #PRNUM · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #97 · `Proofs.InUse` (`ProofsInUse` di repo): foto bukti yang disimpan pembayaran manual dan refund, untuk pembersihan foto di `media` (#96, ADR 0005).
- 2026-12-17 · #86 · Refund terutang: `Ledger.OweRefund`, `SettleRefund`, `RefundsOwed`, dan `OwedRefund`; `ExpirePending` melewatinya (M6.2, ADR 0004).
- 2026-12-03 · #69 · `ManualProof.ProofPath` untuk foto bukti (celah API 5). Dokumen modul ini dibuat.
- 2026-09-28 · d3db271 · Setelan pembayaran di CMS (M2.8b).
- 2026-09-28 · e7edd68 · Pembayaran dan refund manual di ledger (M2.8a).
- 2026-09-28 · 67292c8 · Metode bayar, biaya admin, batas DP (M2.6a).
- 2026-09-25 · 4aa3db6 · Aturan pembayaran (M2.1).
