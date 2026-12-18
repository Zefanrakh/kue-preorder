# 0004. Pesanan yang ditolak pelanggan langsung batal, dan refund-nya tercatat terutang sampai ditransfer

- **Status:** diterima
- **Tanggal:** 2026-12-17
- **Pemutus:** [Operator]
- **Relasi:** §9.8, §13, §14, §16 architecture.md; issue #85

## Konteks

- Jadwal ulang dari toko memberi pelanggan dua pilihan: terima, atau batal dengan refund penuh (§16).
- Pelanggan menjawab kapan saja, tetapi uangnya dikembalikan orang: refund otomatis lewat Midtrans baru ada setelah akunnya siap (M2.6b).
- Sampai sekarang refund hanya bisa dicatat **setelah** ditransfer (`CancelOrder` dengan `REFUND`), dalam satu langkah oleh owner.
- Kalau pesanan menunggu transfer dulu baru dibatalkan, kuenya tetap masuk daftar belanja dan bisa diproduksi padahal pelanggan sudah menolak.

## Keputusan

1. **Jawaban "batal" langsung berlaku.** Pesanan yang sudah membayar menjadi `cancelled` dengan pembayaran `refunded`, keluar dari batch saat itu juga, dan tagihan yang terbuka ditutup. Pesanan yang masih menunggu DP menjadi `expired`.
2. **Uang yang harus kembali dicatat sebagai baris ledger `pending`**: `kind = refund`, `provider = manual`, nominal negatif sebesar semua yang sudah dibayar. Paling banyak satu per pesanan (unique index).
3. **Owner mentransfer, lalu mencatatnya** (`RecordRefund`: nomor referensi, catatan, foto opsional). Baris itu menjadi `paid`. Sampai saat itu "terbayar" di ledger tetap jujur: uangnya memang masih di toko.
4. `refunded` berarti pembayaran ditutup dan uangnya kembali **atau terutang**. Yang membedakan adalah baris refund-nya.
5. Refund yang terutang bukan tagihan: tidak pernah dikirim ke provider, dan tidak ikut kedaluwarsa bersama tagihan.
6. Pembatalan oleh owner (`CancelOrder` dengan `REFUND`) tetap satu langkah, setelah uangnya ditransfer.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Pesanan tetap `confirmed` sampai owner mentransfer dan membatalkannya | Kue yang sudah ditolak tetap dibelanjakan dan bisa diproduksi. Owner harus ingat sendiri siapa yang menunggu uang. |
| Status pembayaran baru `refund_pending` | Mengubah enum di database, kontrak, dan semua aturan status, padahal baris ledger sudah bisa menyatakannya. |
| Kolom `refund_owed_idr` di pesanan | Saldo yang di-update, bertentangan dengan ledger yang hanya ditambah (§9.8). |
| Pelanggan menolak, lalu hanya dikirim notifikasi ke owner | Tidak ada catatan utang. Kalau notifikasinya terlewat, uang pelanggan tidak kembali. |

## Konsekuensi

- `ListRefundsOwed` memberi CMS daftar uang yang harus ditransfer, terlama dulu.
- Refund otomatis nanti cukup memproses baris `pending` yang sama, satu per pesanan, dan mengganti `provider`-nya.
- Kode yang membaca pembayaran `pending` wajib mengecualikan `refund`. Saat ini: `invoicer.ensure` dan `ExpirePendingPayments`.
- **Perlu dijaga:** tidak ada batas waktu transfer di sistem. Owner yang memantau daftarnya.
- **Menunggu Lead** (issue #87): apakah "Biaya admin" ikut dikembalikan, janji kapan uang kembali, dan apakah pelanggan boleh membatalkan setelah bahan dibeli. Sampai diputuskan, refund sebesar yang masuk ke pesanan (tanpa biaya admin), sama seperti `CancelOrder` dengan `REFUND`.
- Dokumen yang diperbarui: architecture.md §8, §9.6, §9.8, §13, §14, §16, §21, §26; `docs/screens.md` B7, C1, C2; `docs/features/orders.md` dan `payments.md`.
