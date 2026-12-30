# 0007. Mengubah uang dan staf butuh faktor kedua, ditandai di registry izin

- **Status:** diterima
- **Tanggal:** 2026-12-30
- **Pemutus:** Lead (faktor kedua wajib sebelum go-live, dan daftar minimal aksinya di #106); [Operator] untuk bentuknya di kode
- **Relasi:** melengkapi 0006 (keputusan 1 dan 2 tetap berlaku); §7, §8 architecture.md; issue #106; OWASP A07:2025; `zefan-sdlc` `references/cms.md` bagian 10

## Konteks

- **Owner masuk dengan email dan kata sandi saja.** Kata sandi yang bocor, ditebak, atau dipakai ulang dari situs lain cukup untuk mencatat pembayaran palsu, membatalkan order, mengubah harga, atau menjadikan orang lain owner.
- **Supabase sudah menyediakan TOTP** (kode 6 digit dari aplikasi autentikator), gratis, dan menulis tingkat sesi di klaim `aal` token: `aal1` untuk satu faktor, `aal2` setelah kode diverifikasi.
- **Go hanya melihat token.** Server tidak memegang kunci admin Supabase (ADR 0001), jadi tidak bisa menanyakan apakah seseorang sudah punya faktor.
- **Batasannya:** ibu memakai PWA setiap hari di dapur dan tidak boleh diminta kode, dan yang tidak ada di registry tetap ditolak untuk semua orang (ADR 0006).

## Keputusan

1. **Aksi yang wajib faktor kedua ditandai di registry izin**, di baris yang sama dengan pemegangnya (`ownerWithMFA` di `internal/identity/permissions.go`). Daftarnya:
   - `orders.record_payment`, `orders.cancel`, `refunds.record`;
   - `reschedules.record_answer`, karena mencatat "pelanggan menolak" membatalkan order dan membuat refund terutang, sama seperti `orders.cancel`. Ini tidak ada di daftar minimal #106. Ditemukan saat review: tanpa tanda ini, kata sandi saja cukup untuk menjadwal ulang order lalu membatalkannya;
   - `payment_settings.update`, `variants.change_price`;
   - semua aksi `staff`, termasuk melihat daftarnya.
2. **Hanya `aal2` yang dihitung.** Token tanpa klaim `aal`, atau dengan nilai yang tidak dikenal, dianggap satu faktor.
3. **`Can` dan `Authorize` menjawab untuk sesi yang sedang dipakai**, bukan hanya untuk perannya. Kode baru yang memakai salah satunya otomatis mengikuti aturan ini. Pertanyaan tentang nilai sebuah peran (apakah peran baru masih boleh mengundang) memakai `roleHolds`.
4. **Penolakannya `PermissionDenied` dengan detail `Precondition`, `reason` `mfa_required`.** Hanya orang yang perannya boleh yang menerimanya. Peran lain mendapat `PermissionDenied` biasa, supaya tidak disuruh memasukkan kode yang tidak akan menolong.
5. **Tidak ada izin kitchen yang ditandai.** Test registry gagal kalau ada.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Semua yang dilakukan owner wajib `aal2` | Lebih sederhana, tetapi melihat order dan stok juga meminta kode. Kalau HP autentikator tertinggal, toko tidak bisa dijalankan sama sekali. |
| Memeriksa `aal` di interceptor Connect atau di Next.js | Otorisasi ada di service (ADR 0006). Service yang dipanggil dari jalan lain tidak terlindungi, dan `web/` bukan batas keamanan. |
| Daftar terpisah di luar registry | Dua tempat menjawab satu pertanyaan, dan izin baru mudah lupa didaftarkan di salah satunya. |
| Kode Connect `FailedPrecondition`, seperti `phone_required` | Yang kurang adalah hak pemanggil, bukan keadaan datanya. Kode `PermissionDenied` juga membuat penolakan ini tercatat bersama penolakan izin lain. |
| Meminta kode lagi untuk setiap aksi, atau kalau verifikasinya sudah lama (klaim `amr`) | Melindungi juga dari sesi yang dicuri, tetapi mengganggu pekerjaan harian. Bisa ditambahkan nanti tanpa mengubah registry. |
| Kode lewat SMS atau WhatsApp | Berbayar di Supabase, dan nomor HP bisa diambil alih. |

## Konsekuensi

- **Lebih aman:** kata sandi owner yang bocor tidak lagi cukup untuk mengubah uang atau staf.
- **Berlaku hanya kalau owner sudah mendaftarkan faktornya.** Supabase mengizinkan akun yang belum punya faktor mendaftarkan faktor pertamanya dengan kata sandi saja. Pencuri kata sandi yang lebih cepat dari owner bisa mendaftarkan HP-nya sendiri. Karena itu owner mendaftar sebelum go-live, setiap owner yang diundang segera setelah menerima undangannya, dan staf yang dinaikkan menjadi owner sebelum perannya diubah (§8). Setelah ada satu faktor terverifikasi, menambah atau menghapus faktor butuh `aal2`.
- **Yang belum tertutup:**
  - sesi `aal2` yang dicuri tetap `aal2` sampai keluar atau dicabut;
  - aksi owner di luar daftar masih cukup dengan kata sandi. Menandainya cukup mengganti satu kata di registry dan di tabel test. Yang paling dekat dengan uang:
    - `variants.create`: varian lama bisa dimatikan dan diganti varian baru dengan harga lain, jadi hasilnya sama dengan `variants.change_price`;
    - `shop_profile.update`: nomor WhatsApp toko yang dilihat pelanggan;
    - `reschedules.create`: memindahkan order tidak mengubah uang secara langsung, tetapi mengacaukan jadwal, dan setiap pelanggan yang ordernya dipindah boleh membatalkannya dengan uang kembali penuh (§16).
- **Menunggu layar:** CMS harus menampilkan pendaftaran faktor dan meminta kode saat menerima `mfa_required` (M5, `docs/screens.md`).
- **Dokumen yang diperbarui:** architecture.md §7, §8, §27; `docs/features/identity.md`; `docs/screens.md`; README "Staf pertama"; `.agents/rules/go-backend.md`.
