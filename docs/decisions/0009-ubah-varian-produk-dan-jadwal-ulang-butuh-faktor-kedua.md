# 0009. Mengubah varian, mengubah produk, dan membuat jadwal ulang juga butuh faktor kedua

- **Status:** diterima
- **Tanggal:** 2026-12-31
- **Pemutus:** Lead
- **Relasi:** menambah daftar di ADR 0007 dan 0008, yang selebihnya tetap berlaku; §8 dan §16 architecture.md; issue #119

## Konteks

ADR 0008 mencatat tiga aksi yang masih cukup dengan kata sandi, padahal hasilnya bisa sama dengan aksi yang sudah ditandai:

- **mengubah varian** (`variants.update`): varian murah diberi nama dan pilihan varian yang mahal, atau varian lama yang lebih murah dinyalakan lagi. Pembeli membayar harga yang salah tanpa `variants.change_price` pernah dipanggil;
- **mengubah produk** (`products.update`): hal yang sama lewat nama dan foto produk. Teks dan fotonya juga dilihat pelanggan, jadi bisa disisipi nomor atau rekening palsu;
- **membuat jadwal ulang** (`reschedules.create`): alasan bebasnya tampil di halaman order pelanggan dan masuk ke pesan WhatsApp dari toko, jadi bisa berisi nomor atau rekening palsu. Setiap pelanggan yang ordernya dipindah juga boleh membatalkannya dengan uang kembali penuh (§16).

## Keputusan

1. `variants.update`, `products.update`, dan `reschedules.create` ditandai `ownerWithMFA` di registry izin. Aturan lain di ADR 0007 berlaku untuk ketiganya, termasuk alasan penolakan `mfa_required`.
2. `reschedules.read` tidak ditandai. Pratinjau (`PreviewReschedule`) tidak menyimpan apa pun. Membuka teks pesan (`GetRescheduleMessages`) memakai izin yang sama dan **memulai waktu pelanggan untuk menjawab** (§16); itu di luar tiga aksi yang disetujui Lead, jadi dicatat di Konsekuensi dan diajukan ke Lead.
3. `products.create` tidak ditandai: produk tanpa varian aktif tidak tampil di toko, dan membuat varian sudah butuh kode (ADR 0008).

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Biarkan cukup dengan kata sandi | Tanda di `variants.change_price`, `variants.create`, dan `shop_profile.update` bisa dilewati. |
| Meminta kode hanya kalau nama, foto, atau status aktifnya berubah | Aturan izin jadi bergantung pada isi request, padahal registry menjawab per aksi. Field itu ada di form yang sama dengan field lainnya, jadi bebannya hampir tidak berkurang. |
| Menghapus alasan bebas dari jadwal ulang | Toko butuh menjelaskan kejadian yang tidak ada di daftar alasan, dan uang kembali penuh tetap bisa dipicu tanpa alasan bebas. |

## Konsekuensi

- **Tanpa aplikasi autentikator, owner tidak bisa mengubah produk dan varian atau memindahkan order**, juga saat libur mendadak. Karena itu perangkat cadangan didaftarkan bersama yang pertama (§8, README). Menutup tanggal (`closed_dates.create`) tetap bisa tanpa kode, jadi order baru tetap bisa dihentikan.
- **Hampir tidak menambah beban sehari-hari:** kode diminta sekali setiap kali masuk, bukan setiap aksi. Dapur tidak pernah diminta kode.
- **Yang masih cukup dengan kata sandi, dan dekat dengan uang** (menggantikan daftar di ADR 0008):
  - `reschedules.read` lewat `GetRescheduleMessages`: pesan pertama memulai batas waktu menjawab. Kalau dibuka orang lain dan pesannya tidak pernah dikirim, pelanggan dianggap setuju tanpa pernah diberi tahu dan kehilangan hak batal dengan uang kembali penuh, dan owner tidak bisa lagi mengambil pesannya (`not_waiting`). Hanya berlaku untuk order yang sudah dipindah owner dengan kode. Diajukan ke Lead;
  - `schedule_settings.update`: waktu menjawab itu bisa dipendekkan sampai 1 jam. Diajukan ke Lead bersama yang di atas;
  - `orders.advance`: order lunas bisa ditandai `in_production` jauh sebelum harinya. Setelah itu pelanggan tidak bisa menolak jadwal ulang, dan owner tidak bisa membatalkannya dengan refund. Kitchen memegang izinnya, jadi tidak bisa ditutup dengan tanda ini;
  - `closed_dates.create`: alasan libur (sampai 200 karakter) tampil di kalender storefront dan di penolakan checkout, jadi bisa berisi nomor palsu. Tidak bisa ditutup dengan tanda ini: kitchen juga memegang izinnya, dan izin kitchen tidak ditandai (keputusan 5 ADR 0007);
  - `suppliers.update`, atau `suppliers.create` bersama `packs.create`/`packs.update`: nomor WhatsApp supplier bisa diganti, atau pesanan dialihkan ke supplier baru lewat kemasan bawaan. Belum dipakai untuk mengirim pesanan; keempatnya ditinjau bersama saat pengiriman lewat WhatsApp dibangun (M4.2), karena menandai satu saja bisa dilewati;
  - sesi `aal2` yang dicuri, seperti di ADR 0007.
- **Dokumen dan test yang diperbarui:** architecture.md §8, §16, dan §27, README, `docs/features/identity.md`, `catalog.md`, `orders.md`, dan `procurement.md`, `.agents/rules/go-backend.md`, `cmd/api/permissions_test.go`.
