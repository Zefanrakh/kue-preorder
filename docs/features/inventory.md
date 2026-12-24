# inventory

## Handoff

- **Posisi:** stok berbasis ledger (M3.2), pemakaian FIFO saat produksi selesai (M3.3), penerimaan dari procurement (M4.1). `ReceiveStock` dan `CountStock` punya `idempotency_key` untuk antrean offline PWA (M5.1, #46). `LapseBy` dan `Reader.AvailableLots` untuk peringatan bahan mudah rusak di pratinjau jadwal ulang (M6.4, #91). Lot procurement menyimpan `batch_date`; bahan `never` dihitung untuk batch itu saja (`Count.Own`) dan dipakai dulu oleh batch itu (M4.3, #93).
- **Berikutnya:** tidak ada potongan terjadwal. Layar PWA A4/A5 (M5, menunggu desain disetujui) harus membuat satu kunci per isian dan mengirim ulang kunci yang sama.
- **Jebakan:** kunci diklaim sebelum kunci bahan dan bergantung pada Read Committed (Traps 1). Body kiriman dibandingkan sebelum default diisi (Traps 2). Kiriman ulang dicari sebelum validasi (Traps 3). Stok `never` milik satu batch (Traps 4).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Mencatat stok dapur: lot per bahan, ledger pergerakan yang append-only, dan cek "masih bagus" untuk bahan mudah rusak. Stok selalu jumlah `stock_movements`; tidak ada kolom saldo. Desain: §9.4 dan §12 `docs/architecture.md`.

## Data

Tabel di §9.4 (migrasi `00012_inventory.sql`, `00013_procurement.sql` untuk `procurement_item_id`, `00014_inventory_requests.sql`, `00022_lot_batch_date.sql` untuk `batch_date`, diisi dari `procurement_orders` untuk lot lama; constraint: ada tepat untuk lot procurement).

`inventory_requests` (M5.1): satu baris per `(tenant_id, rpc, idempotency_key)`. `rpc` adalah `receive` atau `count`. `request` adalah field kiriman pertama sebagai JSON kanonik, dan `result_id` adalah lot baru (receive) atau bahannya (count).

## Alur

1. **Belanja masuk** (`Service.Receive`): cari kiriman ulang → validasi → transaksi: klaim kunci → kunci bahan → lot + movement `receive` + (bahan `confirm`) cek ok saat tiba + audit + outbox `inventory.stock_changed`.
2. **Cek stok** (`Service.Check`): "Masih bagus" mencatat cek; "Buang" menulis movement `waste` dan lot menjadi `discarded`.
3. **Stok opname** (`Service.Count`): cari kiriman ulang → validasi → transaksi: klaim kunci → kunci bahan → selisih keluar dari lot tertua atau masuk ke lot terbaru (atau lot `adjustment` baru) → audit + outbox. Selisih nol tidak menulis apa pun selain klaim.
4. **Kiriman ulang**: kunci yang sudah diklaim dengan body dan orang yang sama tidak menimbulkan efek; `Receive` mengembalikan lot pertama, `Count` mengembalikan stok saat ini. Body atau orang berbeda → `ErrKeyReused` (FailedPrecondition `idempotency_key_reused`). Pencarian awal (`retried`) menjawab kiriman ulang yang datang telat; klaim di transaksi (`claim`) menjawab dua kiriman yang datang bersamaan.
5. **Produksi selesai** (`Consumer.Consume`, dipanggil `aggregation` dengan tanggal batch): FIFO, kecuali bahan `never` yang mengambil lot untuk tanggal itu dulu; kunci bahan urut id; yang kurang dilaporkan sebagai `Missing`.
6. **Procurement** (`Receiver.ReceiveOrdered`): seperti belanja masuk, di transaksi procurement, tanpa kunci idempotensi (procurement menjaga state item-nya sendiri). Lot-nya menyimpan tanggal batch pesanan (`Delivery.BatchDate`).

## Akses

`kuepreorder.inventory.v1.InventoryService`, peran `owner` dan `kitchen` (§8). `Reader`, `Consumer`, dan `Receiver` dipakai in-process tanpa cek peran; pemanggilnya yang sudah mengotorisasi.

## Peta kode

| File | Isi |
|---|---|
| `internal/inventory/domain.go` | Tipe lot, status, sumber, `Request`, error domain, `Countable`, `LapseBy`, `Count` dan `Usable` (§12) |
| `internal/inventory/service.go` | `Service` (RPC staf), `Receiver`, `Consumer`, `Reader`, port `Repository` |
| `internal/inventory/postgres/repo.go` | `Repository` di atas query sqlc (`db/queries/inventory.sql`) |
| `internal/inventory/connect/handler.go` | Handler Connect |
| `internal/inventory/worker/worker.go` | Job `expire-lots` |

**Dipakai oleh:** `aggregation` (`Reader.Usable` sebagai `aggregation.Stock`, `Reader.AvailableLots` sebagai `aggregation.Lots`, `LapseBy`, `Consumer.Consume`), `procurement` (`Receiver.ReceiveOrdered`), `cmd/worker` (`Reader.ExpireLots`).

## Verifikasi

- `go test ./internal/inventory/`: `TestCountable` (setiap baris §12, termasuk `never` untuk batch sendiri, hari sebelum dan sesudah, tanpa pesanan), `TestUsable_SumsPerIngredient` (`Shared` dan `Own`), `TestLapseBy` (batas kedaluwarsa, cek 24 jam, dan `FreshOnly`, sama dengan `Countable`), `TestConsumer_FreshForTheBatchFirst`, `TestLotsToCheck_FreshForUpcomingBatches`, `TestCount_FreshSurplusIsALeftover`, ledger = stok (property test), FIFO, opname, cek, kiriman ulang (`TestRetry_*`, termasuk yang datang setelah kedaluwarsa, lewat 30 hari, atau setelah bahannya dihapus).
- `make test` (integrasi): `db/migrations` `TestMigration22_LotsRememberTheirBatch` (backfill dan constraint), `internal/inventory/postgres` (append-only, `TestClaimRequest`), `cmd/api` (`TestInventory_*`, termasuk empat `ReceiveStock` bersamaan dengan kunci sama → satu lot, dan empat `CountStock` bersamaan → satu penyesuaian).

## Celah

- `CheckLot` tidak punya kunci: "Buang" yang terkirim ulang ditolak `lot_empty`, dan "Masih bagus" dua kali tidak mengubah stok.
- Klaim tidak pernah dihapus; jumlahnya sebanding dengan isian staf, jadi kecil.
- Belanja masuk manual tidak terikat ke batch, jadi bahan `never` yang dicatat di sana tidak pernah dihitung. Belanja segar untuk satu batch lewat procurement ("Belanja sendiri"). `ListStock` belum menampilkan `batch_date` lot; belum ada layar yang memintanya.

## Traps

1. **Urutan kunci.** Klaim (`ClaimRequest`, insert `on conflict do nothing`) dijalankan sebelum `LockIngredient`. Kiriman kedua menunggu di primary key sampai transaksi pertama selesai, lalu membaca klaimnya. Kalau urutannya dibalik di satu jalur saja, dua jalur bisa saling menunggu. Membaca klaim setelah menunggu hanya bekerja di Read Committed (bawaan `db.Tx`); di Repeatable Read kiriman kedua gagal dengan serialization error.
2. **Body kiriman, bukan hasil default.** `Receive` menyusun body sebelum `received_at` diisi `now`. Kalau body memakai nilai yang sudah di-default, kiriman ulang beberapa menit kemudian akan dianggap berbeda dan ditolak `idempotency_key_reused`.
3. **Kiriman ulang sebelum validasi.** Validasi `received_at` (paling lama 30 hari), `expires_at` setelah `now`, dan bahan yang dikenal bergantung pada jam dan katalog saat itu. Kiriman ulang dicari lebih dulu (`retried`), supaya yang datang berhari-hari kemudian tetap mendapat hasil pertama, bukan error yang membuat antrean macet.

4. **Stok `never` milik satu batch** (#92). `Countable` menghitung lot `never` hanya kalau `batch_date`-nya sama dengan tanggal batch dan cek "masih bagus"-nya belum lewat 24 jam (dicatat saat diterima, seperti `confirm`; `NeedsCheck`), dan `Usable` memisahkannya sebagai `Own`, supaya `aggregation` tidak mengurangkan jatah batch lain darinya. Kalau `Own` digabung ke `Shared`, hari kedua dari dua hari berturut-turut yang sama-sama menerima krim segar membeli lagi. `Consume` mengambil lot `never` untuk tanggal batch dulu, lalu yang tidak dihitung batch mana pun, lalu lot batch sesudahnya; untuk bahan lain FIFO tetap murni, supaya lot lama tidak tertinggal sampai kedaluwarsa. Kelebihan opname bahan `never` tidak pernah masuk ke lot milik batch (`newestAvailable`), karena itu akan menjadikan sisa sebagai stok batch itu.

## Changelog

<!-- Terbaru di atas. Satu baris per PR: tanggal · PR/commit · apa yang berubah. -->

- 2026-12-24 · #PRNUM · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #93 · `stock_lots.batch_date` (migrasi `00022`), `Countable` menghitung bahan `never` untuk batch pesanannya dengan cek 24 jam (dicek saat diterima), `Count{Shared, Own}` dari `Usable`, `LapseBy.FreshOnly`, `Consume` menerima tanggal batch dan mengambil lot `never`-nya dulu, `LotsToCheck` memuat lot `never` untuk batch mendatang, kelebihan opname `never` tidak masuk lot milik batch (M4.3, #92).
- 2026-12-23 · #91 · `LapseBy` (kapan dan kenapa lot berhenti dihitung sebelum akhir suatu tanggal) dan `Reader.AvailableLots`, untuk pratinjau jadwal ulang (M6.4).
- 2026-10-28 · #46 · `idempotency_key` di `ReceiveStock` dan `CountStock`, tabel `inventory_requests`; dokumen ini dibuat.
