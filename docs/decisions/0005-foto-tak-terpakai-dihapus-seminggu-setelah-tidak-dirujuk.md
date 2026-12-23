# 0005. Foto yang tidak terpakai dihapus seminggu setelah tidak dirujuk, lewat outbox, dan path yang dipakai dijaga kunci baris

- **Status:** diterima
- **Tanggal:** 2026-12-23
- **Pemutus:** [Operator]
- **Relasi:** §9.10, §21 architecture.md; ADR 0002 ("Perlu dijaga": foto yang tidak terpakai); issue #96

## Konteks

- **Foto menumpuk di Storage.** ADR 0002 menyimpan setiap upload dan mencatatnya di `uploads`, tetapi tidak pernah menghapusnya. Ada tiga jenis foto yang tidak terpakai:
  - upload yang tidak pernah dipakai, misalnya form produk ditinggal atau pembayaran batal dicatat;
  - foto produk lama setelah diganti;
  - objek yang tersimpan tetapi pencatatannya gagal.
- **Rujukan ada di modul lain.** `image_path` milik `catalog` (tabel `products`), dan `proof_path` milik `payments` (di `raw` pembayaran manual dan refund). `media` tidak boleh membaca tabel modul lain.
- **Path yang dirujuk tidak boleh hilang.** Kalau terhapus, storefront menampilkan gambar rusak, atau bukti bayar hilang dari ledger yang append-only. Pemeriksaan path di `catalog` dan `orders` dulu berjalan di luar transaksi tulisnya, jadi ada celah antara "path sah" dan "path tersimpan".
- **Menghapus di Storage adalah efek lintas sistem.** Aturan proyek: efek seperti ini ditulis ke `outbox` dalam transaksi yang sama.
- **Storefront di-cache.** Halaman produk bisa masih menampilkan foto lama beberapa saat setelah diganti.

## Keputusan

1. **Masa tenggang dihitung sejak tidak dirujuk, bukan sejak upload.** Job harian `clean-uploads` (03.30 WIB, juga saat start) memberi tanda `unreferenced_since` pada upload yang tidak dirujuk, dan menghapus tanda itu kalau upload dirujuk lagi. Upload dihapus setelah tandanya berumur `media.UnusedFor` (7 hari). Memakai path juga menghapus tandanya (keputusan 3). Foto yang diganti hari ini hilang seminggu kemudian, walaupun di-upload jauh sebelumnya.
2. **Rujukan ditanyakan lewat port.** `media.InUse` diimplementasikan `catalog.Reader.ProductPhotosInUse` (produk aktif maupun nonaktif) dan `payments.Proofs.InUse` (pembayaran manual dan refund), dan dirangkai di `cmd/worker`.
3. **Path yang dipakai dijaga kunci baris `uploads`.**
   - `CheckProductPhoto` dan `CheckPaymentProof` mengunci baris upload dengan UPDATE yang menghapus tanda "tidak dirujuk", dan menolak upload yang sudah ditandai terhapus.
   - Keduanya sekarang dipanggil di dalam transaksi yang menulis path itu: `catalog` Create/UpdateProduct, serta pembayaran manual dan refund di `orders`.
   - Penghapusan mengunci baris yang sama `FOR UPDATE`, lalu menanyakan rujukan sekali lagi di transaksi yang sama.
   - Akibatnya hanya ada dua kemungkinan. Path yang sedang dipakai membuat penghapusan menunggu commit-nya, lalu path itu terlihat dirujuk. Atau penghapusan selesai lebih dulu, lalu pemakaiannya ditolak dengan "Foto tidak ditemukan. Upload ulang fotonya."
4. **Menghapus = tandai, lalu objeknya dihapus lewat outbox.**
   - Transaksi penghapusan mengisi `deleted_at` dan menulis event `media.upload.deleted`. Job `purge-upload` menghapus objeknya dari Storage (`storage.Client.Delete`, idempoten), lalu mengisi `purged_at`.
   - Job itu menolak upload yang belum ditandai (`ErrNotDeleted`, job dibatalkan).
   - Retry-nya bawaan River. Job harian juga mengirim ulang event untuk upload yang sudah ditandai terhapus tetapi belum di-purge: retry bisa habis, dan worker tanpa Storage membuang event yang tidak punya pelanggan.
   - Baris `uploads` tidak pernah dihapus; baris itulah catatan apa yang dihapus dan kapan. Log INFO juga mencatat bucket dan path.
5. **Tanpa `SUPABASE_SECRET_KEY`, pembersihan tidak didaftarkan** di worker. Agent tidak pernah menjalankannya ke project Supabase hosted; pengujian memakai Storage palsu.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Hapus upload yang tidak dirujuk dan berumur lebih dari 7 hari sejak upload | Foto produk lama di-upload jauh sebelum diganti, jadi langsung terhapus. Halaman storefront yang masih di-cache menampilkan gambar rusak. |
| `media` membaca `products` dan `payments` dengan join SQL di query-nya sendiri | Melanggar batas modul: tabel modul lain hanya dibaca lewat interface service. |
| Hitungan rujukan: `catalog` dan `orders` memberi tahu `media` setiap kali path dipasang atau dilepas | Setiap penulis path harus ingat memanggilnya. Satu panggilan yang terlewat membuat foto yang dipakai terhapus, dan tidak ada yang memeriksa ulang. |
| Foreign key dari `products.image_path` dan `proof_path` pembayaran ke `uploads` | `proof_path` ada di dalam `raw` (jsonb), jadi butuh kolom generated di ledger. Foreign key juga hanya melindungi kalau baris `uploads` dihapus, padahal baris itu justru catatan penghapusannya. |
| Langsung menghapus objek di Storage dari job harian, tanpa outbox | Efek lintas sistem harus lewat outbox (aturan proyek). Kalau Storage gagal setelah baris ditandai, tidak ada antrean yang mencobanya lagi. |
| Mendaftar isi bucket untuk menemukan objek tanpa baris `uploads` | Objek seperti itu hanya muncul kalau pencatatan gagal setelah simpan, dan jumlahnya sangat kecil untuk satu toko. Mendaftar bucket butuh endpoint list dan paging. Dicatat sebagai celah. |

## Konsekuensi

- **Lebih mudah:**
  - Storage tidak tumbuh tanpa batas.
  - Path yang dirujuk tidak bisa terhapus, juga saat owner memakainya tepat ketika job berjalan. Ini diuji dengan Postgres (`TestCleaner_NeverDeletesAPathPutToUse`).
- **Perlu dijaga:**
  - Penulis path baru (misalnya foto untuk modul lain) harus memanggil `Check…` di dalam transaksi tulisnya, dan menambah port `InUse`. Tanpa itu, path-nya dianggap tidak dirujuk dan terhapus seminggu kemudian.
  - Objek yang tersimpan tanpa baris `uploads` tetap tertinggal (celah).
- **Dokumen yang diperbarui:**
  - architecture.md §9.10, §21, §27 (baris "Stok opname" juga dibetulkan, janji di #93);
  - `docs/features/media.md`, `catalog.md`, `payments.md`, `orders.md`;
  - Status ADR 0002 merujuk ke sini.
