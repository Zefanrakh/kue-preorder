# aggregation

## Handoff

- **Posisi:** hitungan batch (M3.1), stok per tanggal (M3.2), status batch dan "Produksi selesai" (M3.3), jalur procurement (M4.1) sudah di-merge. `BatchDetail` sekarang membawa jumlah per varian (`variant_totals`, M5.3, #58). `Perishables` memberi pratinjau jadwal ulang bahan mudah rusak yang mungkin tidak tahan sampai tanggal baru (M6.4, #91). Bahan `never` yang datang untuk batch dihitung sebagai stok milik batch itu, tidak dibagi urut tanggal (M4.3, #93).
- **Berikutnya:** layar A6 dan C5 di `web/` (M5, menunggu desain disetujui). Tidak ada issue terbuka untuk modul ini.
- **Jebakan:** jumlah per varian disimpan, bukan dibaca langsung dari order, dan tampilan dibaca dalam satu transaksi (Traps 1). Batch `done` tidak dihitung ulang (Traps 3). Stok dialokasikan urut tanggal, jadi hitungan ulang satu tanggal harus diikuti tanggal sesudahnya (Traps 2). Stok batch tidak terikat ke lot, jadi peringatan bahan mudah rusak memakai kasus terburuk (Traps 4). Stok milik batch (`Own`) tidak dikurangi jatah batch lain (Traps 5).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Mengubah order satu tanggal produksi menjadi batch: apa yang dibuat (jumlah per varian, total unit komponen) dan apa yang dibeli (bahan setelah stok dan yang sudah dipesan, dibulatkan ke kemasan). Juga menutup produksi hari itu ("Produksi selesai") dan menjadi pintu procurement ke daftar belanja. Desain: §11 `docs/architecture.md`; stok §12; status batch §11 "Status batch dan produksi".

## Data

Tabel di §9.7 (migrasi `00011_aggregation.sql`, `00015_batch_variant_totals.sql`). Yang perlu diingat saat mengubah kode:

- `batch_variant_totals` dan `batch_component_totals` diganti utuh oleh setiap hitungan yang berhasil; keduanya hasil hitungan yang sama.
- `batch_requirements`: kolom `qty_ordered`, `qty_received`, dan `status` hanya diubah procurement (`AddProcured`); `SaveResult` tidak menyentuhnya.
- Tidak ada kolom saldo stok di sini; jatah stok batch adalah `qty_usable_stock`, dibaca batch sesudahnya lewat `ClaimedBefore`.

## Alur

1. **Pemicu** (worker, `aggregation/worker`): `order.confirmed`/`order.cancelled` → `Engine.RecomputeFrom` tanggal itu; `order.rescheduled` (M6.1) → satu job `RecomputeFrom(lama, tujuan)`, kecuali order yang masih menunggu DP; `catalog.recipe_changed`/`inventory.stock_changed` → `Engine.RecomputeUpcoming`. Tombol "Hitung ulang" → `Service.Recompute`.
2. **`Engine.Recompute`** dalam satu transaksi dengan baris batch dikunci (batch `done` dilewati, tidak diubah):
   - `orders.CommittedItems` → `VariantTotals` (jumlah per varian);
   - `catalog.ComponentUses` + `RecipeModels` → `Totals` (tingkat 1 dan 2);
   - stok `inventory.Usable` (bersama dikurangi `ClaimedBefore`, ditambah milik batch) + `DefaultPacks` → `Shop` (tingkat 3);
   - `SaveResult` menulis semuanya (`Result`).
3. **Resep rusak**: transaksi batal, `MarkFailed` menulis alasan berbahasa Indonesia; hasil terakhir yang benar tetap.
4. **CMS/PWA** membaca lewat `Service.Get`/`List`. Batch, jumlah per varian, total komponen, dan daftar belanja dibaca dalam satu transaksi dengan `GetBatch` (`FOR SHARE`); nama dari katalog sesudahnya (`Labels`, `Variants`).
5. **Produksi selesai** (`Service.Complete`): kebutuhan dikurangkan dari stok (`inventory`), batch `done`, audit + event `batch.completed`.
6. **Procurement** memakai `Purchasing` (`LockShoppingList`, `Record`), yang langsung menghitung ulang batch dalam transaksi yang sama.

## Akses

- `kuepreorder.aggregation.v1.BatchService`: owner dan kitchen (§8) untuk `ListBatches`, `GetBatch`, `RecomputeBatch`, `CompleteBatch`; selain itu `PermissionDenied`.
- Job River di worker, tanpa peran: `recompute-batch`, `recompute-upcoming-batches`, `lock-batches`, `mark-batch-in-production`.

## Peta kode

| File | Isi |
|---|---|
| `internal/aggregation/compute.go` | hitungan murni: `VariantTotals`, `Totals` (tingkat 1–2), `Shop` (tingkat 3), `Line`, `RecipeError` |
| `internal/aggregation/engine.go` | `Engine` (`Recompute`, `RecomputeFrom`, `RecomputeUpcoming`), `Result`, interface `Repository`, `Orders`, `Catalog`, `Stock` |
| `internal/aggregation/service.go` | `Service` untuk CMS/PWA: `List`, `Get`, `Recompute`, `View` dengan nama |
| `internal/aggregation/production.go` | `LockDue`, `MarkInProduction`, `Service.Complete` |
| `internal/aggregation/purchasing.go` | `Purchasing` untuk procurement |
| `internal/aggregation/perishables.go` | `Perishables` (memenuhi `orders.Perishables`), aturan murni `AtRisk` dan `drawStock`, port `Lots` |
| `internal/aggregation/postgres/` | `Repository` (sqlc) |
| `internal/aggregation/connect/handler.go` | `BatchService` (proto ↔ domain) |
| `internal/aggregation/worker/` | job River `recompute-batch` dan pemicunya |

**Dipakai oleh:**
- `procurement`: `Purchasing` (`LockShoppingList`, `Record`), `Batch`, `Line`, `Procured`.
- `orders`: `Perishables` sebagai port `orders.Perishables` di pratinjau jadwal ulang.
- `cmd/api` dan `cmd/worker`: wiring.

## Verifikasi

```bash
go test -race -tags=integration ./internal/aggregation/... ./cmd/api/   # butuh Docker
```

- `compute_test.go`: contoh §11 (rumus pada total unit), pembulatan per komponen, urutan input tidak mengubah hasil (rapid), `VariantTotals`.
- `engine_test.go`: idempoten, mengikuti order (termasuk jumlah per varian), resep rusak menyimpan hasil terakhir, varian tanpa komponen, batch `done` tidak berubah, alokasi stok per tanggal, stok milik batch tidak dibagi (`TestEngine_OwnStockIsNotShared`), `View` (urutan, nama, dibaca dalam satu transaksi).
- `production_test.go`: lock per cutoff, `in_production`, "Produksi selesai".
- `perishables_test.go`: `AtRisk` (urutan ambil stok, batas kedaluwarsa sehari sebelum, pada hari itu, dan tepat tengah malam sesudahnya, tidak pernah melebihi kebutuhan, `fresh_only` dari stok milik batch dan bukan dari lot hari lain atau yang sudah dibuang, bahan tidak mudah rusak diam), `Perishables` (batch belum ada dan `done` dilewati, lot dibaca sekali).
- `postgres/repo_integration_test.go`: simpan dan baca, procurement tidak ditimpa, isolasi tenant (`GetBatch`, `Variants`), `GetBatch` menahan hitungan sampai transaksinya selesai.
- `cmd/api/batches_integration_test.go`: API ujung ke ujung dari order sungguhan. `cmd/api/procurement_integration_test.go` `TestProcurement_FreshDeliveryCountsForItsBatch`: bahan `never` yang datang dihitung untuk batch pesanannya saja (#92).

## Celah

- Batch yang dihitung sebelum migrasi `00015` baru punya jumlah per varian setelah dihitung ulang. Belum ada data produksi, jadi tidak di-backfill.
- `ListBatches` tidak membawa jumlah per varian; belum ada layar yang memintanya.
- Mengubah `leftover_policy` bahan tidak memicu hitungan ulang (tidak ada event katalog untuk itu); daftar belanja mengikutinya pada hitungan berikutnya atau lewat tombol "Hitung ulang". Sejak #93 dampaknya lebih besar, karena `auto` ↔ `never` mengubah stok yang dihitung batch.

## Traps

1. **Jumlah per varian disimpan, bukan dibaca langsung dari order.** Kalau dibaca langsung, angkanya bisa tidak cocok dengan total komponen: sebelum worker menghitung ulang, saat resep rusak (komponen tetap hasil terakhir), dan setelah batch `done`. Karena itu `VariantTotals` ikut `SaveResult`, dan varian tanpa komponen tetap disimpan. Membacanya pun harus dalam satu transaksi bersama batch-nya (`Service.view`, `GetBatch` `FOR SHARE`). Kalau dibaca dengan query lepas, hitungan yang commit di antara dua query membuat "12 + 8" tampil di samping "24 porsi".
2. **Stok dialokasikan urut tanggal.** Batch D hanya mendapat stok dikurangi jatah batch sebelum D yang belum `done`. Hitungan ulang D harus diikuti batch sesudahnya (`RecomputeFrom`), bukan hanya D.
3. **Batch `done` tidak dihitung ulang** (sejak #58). `RecomputeFrom` tetap memanggil tanggal yang diminta walaupun `UpcomingDates` melewatinya. Sebelum #58, order yang dibatalkan (misalnya DP hangus) sesudah "Produksi selesai" atau tombol "Hitung ulang" menulis ulang batch yang sudah selesai: jumlah yang dibuat dan daftar belanjanya berubah, padahal stoknya sudah diambil. `Engine.Recompute` sekarang melewati batch `done`, dan `RecomputeBatch` mengembalikannya apa adanya. Procurement yang menerima atau membatalkan pesanan lama untuk batch `done` (`Purchasing.Record`) hanya mengubah `qty_ordered`, `qty_received`, dan status barisnya; `qty_to_buy` tetap, karena batch itu tidak dibelanjakan lagi.

4. **Peringatan bahan mudah rusak memakai kasus terburuk.** `qty_usable_stock` adalah jumlah, bukan lot tertentu, dan jatah batch sebelumnya juga tidak terikat lot (Traps 2). Karena itu `drawStock` menganggap batch memakai lot yang paling cepat berhenti dihitung: yang kedaluwarsa dulu, lalu yang ceknya habis dulu. Peringatan bisa lebih besar dari kenyataan, tidak pernah lebih kecil. Cek "masih bagus" bahan `confirm` selalu habis dalam 24 jam, jadi stok bahan itu hampir selalu muncul sebagai `check_lapses`. Memang begitu maksudnya: ibu harus mengeceknya lagi sebelum tanggal baru.

5. **Stok milik batch tidak dibagi urut tanggal** (sejak #92). Bahan `never` yang datang untuk batch D dihitung hanya untuk D (`inventory.Count.Own`). `available` mengurangkan `ClaimedBefore` dari stok bersama saja: jatah batch sebelumnya atas bahan `never` adalah lot milik batch itu sendiri, jadi kalau dikurangkan dari stok D, hari kedua dari dua hari yang sama-sama menerima krim segar membeli lagi. `ClaimedBefore` sendiri tetap menjumlahkan semua `qty_usable_stock`; satu bahan tidak pernah punya stok bersama dan stok milik batch sekaligus, karena aturannya mengikuti satu `leftover_policy`.

## Changelog

- 2026-12-24 · #PRNUM · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #93 · Bahan `never` yang datang lewat procurement dihitung sebagai stok batch pesanannya (`Own`, tidak dikurangi `ClaimedBefore`); `fresh_only` M6.4 diambil dari stok itu; "Produksi selesai" memberi tanggal batch ke `Consume` (M4.3, #92).
- 2026-12-23 · #91 · `Perishables` dan `AtRisk`: bahan mudah rusak yang dihitung batch dari stok, dipesan, atau dibeli baru, yang mungkin tidak tahan sampai tanggal baru order yang pindah (M6.4, §16).
- 2026-12-17 · #79 · `RecomputeFrom` menerima tanggal tambahan, dan satu job menghitung batch lama lalu batch tujuan untuk `order.rescheduled` (M6.1). Hitungan batch satu toko bergantian (advisory lock per tenant), dan rantainya membaca batch berikutnya setiap langkah.
- 2026-12-17 · #81 · Hitungan ulang batch berjalan di satu koneksi: katalog dibaca di transaksi yang sama (#80).
- 2026-12-02 · #58 · `variant_totals` di `BatchDetail`: jumlah per varian disimpan bersama total komponen (celah API 1); tampilan dibaca dalam satu transaksi; batch `done` tidak dihitung ulang. Dokumen modul ini dibuat.
- 2026-10-22 · #26 · `Purchasing` untuk procurement: `qty_ordered`/`qty_received` (M4.1).
- 2026-09-29 · #25 · Status batch, lock per cutoff, "Produksi selesai" (M3.3).
- 2026-09-29 · #24 · Stok yang boleh dihitung, dialokasikan urut tanggal (M3.2).
- 2026-09-29 · #23 · Hitungan batch dan daftar belanja (M3.1).
