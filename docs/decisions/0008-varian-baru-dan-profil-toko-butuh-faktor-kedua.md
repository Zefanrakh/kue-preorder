# 0008. Membuat varian dan mengubah profil toko juga butuh faktor kedua

- **Status:** diterima
- **Tanggal:** 2026-12-30
- **Pemutus:** Lead
- **Relasi:** menambah daftar di keputusan 1 ADR 0007, yang selebihnya tetap berlaku; §8 architecture.md; issue #117

## Konteks

ADR 0007 mewajibkan faktor kedua untuk mengubah uang dan staf, dan menyerahkan dua aksi lain ke Lead karena tidak ada di daftar #106. Dengan kata sandi owner yang bocor saja, orang masih bisa:

- **memasang harga lewat varian baru** (`variants.create`): matikan varian lama, buat varian baru bernama sama dengan harga lain. Hasilnya sama dengan `variants.change_price`, yang sudah butuh kode;
- **mengganti kontak toko** (`shop_profile.update`): nomor WhatsApp yang dilihat pelanggan diganti nomor penipu, lalu pelanggan yang bertanya cara membayar diarahkan ke rekening lain.

## Keputusan

1. `variants.create` dan `shop_profile.update` ditandai `ownerWithMFA` di registry izin. Aturan lain di ADR 0007 berlaku untuk keduanya, termasuk alasan penolakan `mfa_required`.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Biarkan cukup dengan kata sandi | Tanda di `variants.change_price` bisa dilewati, dan penipuan lewat nomor WhatsApp tidak meninggalkan jejak pembayaran di sistem. |
| Meminta kode hanya kalau nomor WhatsApp-nya yang berubah | Aturan izin jadi bergantung pada isi request, padahal registry menjawab per aksi. Alamat dan tautan peta juga bisa dipakai menipu, dan profil jarang diubah. |

## Konsekuensi

- **Hampir tidak menambah beban:** kode diminta sekali setiap kali masuk, bukan setiap aksi.
- **Yang masih cukup dengan kata sandi, dan dekat dengan uang** (menggantikan daftar di ADR 0007). Tiga yang pertama belum ditandai karena Lead baru menyetujui dua aksi di keputusan 1; hasilnya bisa sama dengan aksi yang sudah ditandai, jadi ketiganya diajukan ke Lead bersama-sama:
  - `variants.update`: harganya tidak berubah, tetapi varian murah bisa diberi nama varian yang mahal, dan varian lama yang harganya lebih rendah bisa dinyalakan lagi;
  - `products.update`: sama seperti varian, produk murah bisa diberi nama dan foto produk yang mahal, dan produk lama yang lebih murah bisa dinyalakan lagi. Teks dan fotonya juga dilihat pelanggan, jadi bisa disisipi nomor atau rekening palsu;
  - `reschedules.create`: alasan bebasnya (sampai 300 karakter) tampil di halaman order pelanggan dan masuk ke pesan WhatsApp dari toko, jadi bisa berisi nomor atau rekening palsu. Setiap pelanggan yang ordernya dipindah juga boleh membatalkannya dengan uang kembali penuh (§16);
  - `closed_dates.create`: alasan libur (sampai 200 karakter) tampil di kalender storefront, jadi bisa berisi nomor palsu. Tidak bisa ditutup dengan tanda ini: kitchen juga memegang izinnya, dan izin kitchen tidak ditandai (keputusan 5 ADR 0007);
  - `suppliers.update`: nomor WhatsApp supplier bisa diganti. Belum dipakai untuk mengirim pesanan; ditinjau lagi saat pengiriman lewat WhatsApp dibangun (M4.2);
  - sesi `aal2` yang dicuri, seperti di ADR 0007.
- **Dokumen dan test yang diperbarui:** architecture.md §8 dan §27, README, `docs/features/identity.md` dan `catalog.md`, `.agents/rules/go-backend.md`, `cmd/api/permissions_test.go`.
