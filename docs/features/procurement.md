# procurement

## Handoff

- **Posisi:** adapter manual (M4.1, #26): pesan dari daftar belanja satu tanggal, terima per item, batal. Lot yang diterima membawa tanggal batch pesanannya, sehingga bahan `never` dihitung untuk batch itu (M4.3, #93).
- **Berikutnya:** adapter WhatsApp (M4.2), menunggu template Meta disetujui. Saat itu tinjau lagi apakah `suppliers.create`, `suppliers.update`, `packs.create`, dan `packs.update` butuh faktor kedua, keempatnya bersama: nomor supplier mulai dipakai untuk mengirim, dan kemasan bawaan menentukan supplier yang dituju (ADR 0009). Layar PWA belanja (M5, menunggu desain disetujui).
- **Jebakan:** urutan kunci pesanan → kunci tenant → baris batch → stok bahan (Traps 1). Adapter yang benar-benar mengirim hanya lewat outbox (Traps 2).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Mengubah daftar belanja batch menjadi pesanan pembelian per supplier, lalu mencatat apa yang datang ke stok dan kembali ke daftar belanja. Desain: §19 `docs/architecture.md`; tabel §9.7.

## Data

`procurement_orders` dan `procurement_order_items` (§9.7, migrasi `00013_procurement.sql`). `batch_date` pesanan disalin dari batch-nya, supaya bisa dibaca tanpa `aggregation`, dan dibawa ke lot stok yang diterima (`stock_lots.batch_date`, #92).

## Alur

1. **Pesan** (`Service.Create`): `aggregation.Purchasing.LockShoppingList` mengunci batch → baris supplier itu yang masih `to_buy` → pesanan + item dalam kemasan → `Purchasing.Record` (`Ordered`) menghitung ulang batch di transaksi yang sama → audit + outbox.
2. **Terima** (`Service.Receive`): kunci pesanan → kunci batch → per item `inventory.Receiver.ReceiveOrdered` (lot `procurement` dengan item dan `BatchDate`) → item `received` → `Purchasing.Record` (`Ordered` turun, `Received` naik) → pesanan tertutup kalau tidak ada item menunggu.
3. **Batal** (`Service.Cancel`): item yang menunggu kembali ke daftar belanja; pesanan `cancelled` atau `received`.

## Akses

`kuepreorder.procurement.v1.ProcurementService`, peran `owner` dan `kitchen` (§8); selain itu `PermissionDenied`.

## Peta kode

| File | Isi |
|---|---|
| `internal/procurement/domain.go` | Status pesanan dan item, `Order`, `Item`, `Adapter`, `ManualAdapter`, error domain |
| `internal/procurement/service.go` | `Service` (`Create`, `Receive`, `Cancel`, `List`, `Get`), port `Repository`, `ShoppingLists`, `Stock`, `Catalog` |
| `internal/procurement/postgres/` | `Repository` (sqlc, `db/queries/procurement.sql`) |
| `internal/procurement/connect/` | Handler Connect |

**Dipakai oleh:** `cmd/api` (wiring). Memakai `aggregation.Purchasing` dan `inventory.Receiver`.

## Verifikasi

- `go test ./internal/procurement/`: pesan, tolak (tidak ada yang dibeli, batch `done`), terima (kurang, lebih, 0; delivery membawa tanggal batch), batal, peran.
- `make test` (integrasi): `cmd/api/procurement_integration_test.go` (`TestProcurement_ShoppingListToStock`, `TestProcurement_FreshDeliveryCountsForItsBatch`).

## Celah

- Adapter WhatsApp (M4.2) belum ada; `ManualAdapter` tidak mengirim apa pun.

## Traps

1. **Urutan kunci.** "Terima" mengunci batch (`LockShoppingList`) sebelum stok bahan, sama seperti "Produksi selesai". Kalau dibalik, keduanya bisa saling menunggu (§11).
2. **Kirim setelah commit.** `ManualAdapter` boleh dipanggil di dalam transaksi karena tidak mengirim apa pun. Adapter yang mengirim (M4.2) harus lewat outbox (`send-procurement-order`), supaya transaksi yang batal tidak meninggalkan pesan terkirim.

## Changelog

<!-- Terbaru di atas. Satu baris per PR: tanggal · PR/commit · apa yang berubah. -->

- 2026-12-24 · #103 · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #93 · `inventory.Delivery` membawa `batch_date` pesanan, sehingga bahan `never` yang datang dihitung untuk batch itu (M4.3, #92). Dokumen modul ini dibuat.
- 2026-10-22 · #26 · Adapter manual: pesan, terima, batal (M4.1).
