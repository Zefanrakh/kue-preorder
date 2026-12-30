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
- **Yang masih cukup dengan kata sandi, dan dekat dengan uang** (menggantikan daftar di ADR 0007):
  - `variants.update`: harganya tidak berubah, tetapi varian murah bisa diberi nama varian yang mahal, dan varian lama yang harganya lebih rendah bisa dinyalakan lagi;
  - `products.update`: teks produk dibaca pelanggan, jadi bisa disisipi nomor atau rekening palsu;
  - `reschedules.create`: setiap pelanggan yang ordernya dipindah boleh membatalkannya dengan uang kembali penuh (§16);
  - sesi `aal2` yang dicuri, seperti di ADR 0007.
- **Dokumen dan test yang diperbarui:** architecture.md §8 dan §27, README, `docs/features/identity.md` dan `catalog.md`, `.agents/rules/go-backend.md`, `cmd/api/permissions_test.go`.
