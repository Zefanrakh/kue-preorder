# 0002. Foto di-upload lewat API Go ke Supabase Storage, dan path-nya hanya diterima kalau tercatat

- **Status:** diterima
- **Tanggal:** 2026-12-03
- **Pemutus:** [Operator]
- **Relasi:** §9.10, §14, §28 architecture.md; `docs/screens.md` C2, C3, dan "Celah API" no. 5; issue #68

## Konteks

- **Belum ada tempat untuk foto.** Owner butuh foto produk untuk storefront (C3) dan foto bukti untuk pembayaran manual (C2, §14).
  - `image_path` sudah ada di produk, tetapi isinya teks bebas: belum ada bucket, belum ada aturan siapa boleh meng-upload, dan nilai apa pun diterima.
- **Supabase Storage sudah dipilih** (§3, §27). §28 sudah menyiapkan kunci server untuk Storage. Yang belum diputuskan adalah jalur upload-nya.
- **Satu otak (aturan proyek):** semua logika bisnis di Go, dan `web/` hanya menampilkan dan memanggil Go. Keputusan "siapa boleh meng-upload apa, dan path mana yang sah" adalah logika bisnis.
- **Test hanya punya Postgres.** Schema `storage` milik Supabase tidak ada di testcontainers, jadi aturan yang ditulis sebagai policy Storage tidak bisa diuji di CI.
- **Foto dari HP besar**, 3–8 MB. Request Connect lain dibatasi 1 MiB (§7).

## Keputusan

1. **Upload lewat API Go.** `MediaService.UploadImage(purpose, content)`, hanya untuk owner.
   - Go memeriksa jenis file dari isinya: JPEG, PNG, atau WebP.
   - Ukurannya dibatasi 5 MiB, lewat codec binary maupun JSON. Hanya service ini yang boleh menerima pesan lebih dari 1 MiB, sampai sekitar 6,7 MiB supaya foto 5 MiB muat dalam base64.
   - Sebelum body dibaca, token dan peran owner diperiksa di lapisan HTTP, dan paling banyak 4 upload berjalan bersamaan. Connect membaca seluruh pesan sebelum interceptor auth berjalan. Kalau peran baru dicek di service, setelah body dibaca, pelanggan yang mengirim body sangat lambat bisa memenuhi semua slot.
   - Go membuat path baru `<tenant_id>/<uuid>.<ext>`, lalu menyimpan foto ke Storage dengan secret key server.
   - Browser tidak pernah menulis ke Storage, dan tidak memegang kunci apa pun untuk Storage.
2. **Dua bucket:**
   - `products`: publik, dibaca storefront langsung dari URL publiknya;
   - `payment-proofs`: privat, dibuka staf lewat signed URL 5 menit (`OrderAdminService.GetPaymentProofUrl`).
3. **Setiap upload dicatat di tabel `uploads`.**
   - `image_path` produk dan `proof_path` pembayaran manual hanya diterima kalau path itu tercatat untuk tenant dan tujuan yang sama. Selain itu ditolak dengan pesan per field.
   - Pemeriksaannya lewat port: `catalog.Photos` dan `orders.Proofs`, yang diimplementasikan `media.Service`.
4. **Simpan dulu, catat kemudian.** Kalau Storage gagal, tidak ada yang dicatat. Kalau pencatatan gagal, yang tersisa hanya file yatim di Storage.
5. **Foto tidak pernah ditimpa** (`x-upsert: false`, path selalu baru), jadi foto produk boleh di-cache setahun. Foto bukti disimpan dengan `no-store`, dan CMS mengambilnya dengan `cache: "no-store"` (lihat "Perlu dijaga").
6. **Upload ke Storage tidak lewat `outbox`.** Aturan proyek meminta efek lintas sistem ditulis ke `outbox` dalam transaksi yang sama. Upload tidak termasuk, karena byte foto datang bersama request dan hasilnya adalah jawaban request itu. Tidak ada efek yang perlu diulang nanti, dan kalau Storage gagal tidak ada data yang perlu dibatalkan.
7. **Metadata kamera dibuang di browser.** CMS meng-encode ulang foto sebelum upload, dan server menyimpan byte apa adanya.
8. **Nama env menjadi `SUPABASE_SECRET_KEY`.** Sebelumnya nama yang direncanakan `SUPABASE_SERVICE_ROLE_KEY`; nama baru sesuai rencana pindah ke kunci baru `sb_secret_…` menjelang go-live (§8).
   - Kunci service_role lama tetap diterima sampai saat itu.
   - Kunci `sb_secret_…` dikirim di header `apikey` saja. Sebagai bearer token, gateway akan menolaknya karena bukan JWT.
   - Kunci publishable dan anon ditolak saat start.
   - Wajib di production.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Browser meng-upload langsung ke Storage, diatur policy RLS di `storage.objects` | Aturan siapa boleh meng-upload, path, dan tenant pindah ke SQL policy di luar Go, padahal semua logika bisnis harus di Go. Policy perlu fungsi `security definer` untuk membaca `staff_roles`. Policy juga tidak bisa diuji di CI karena schema `storage` tidak ada di testcontainers. Jenis file hanya dicek dari header yang dikirim browser. |
| Go membuat signed upload URL, lalu browser meng-upload sendiri ke URL itu | Jenis dan isi file tidak pernah dilihat Go. Path tercatat saat URL dibuat, padahal upload-nya mungkin tidak pernah terjadi, sehingga Go harus menanyakan Storage setiap kali path dipakai. Hematnya hanya bandwidth server, dan untuk satu toko jumlahnya kecil. |
| `image_path` tetap teks bebas, cukup dicek formatnya (diawali `tenant_id`) | Path yang tidak pernah di-upload tetap diterima, sehingga storefront menampilkan gambar rusak. Format juga tidak membedakan foto produk dari foto bukti, padahal foto bukti tidak boleh tampil di storefront. |
| Foto bukti dikirim bersama `RecordManualPayment` dalam satu request | Request pembayaran menjadi besar dan mencampur dua urusan. Foto juga sudah tersimpan sebelum pembayaran ditolak, misalnya karena nominal kelebihan, sehingga tetap ada file yatim. Upload terpisah bisa dicoba ulang sendiri. |
| Upload foto produk terikat ke produk (`SetProductPhoto(product_id, bytes)`) | Foto tidak bisa dipilih di form produk baru sebelum produknya dibuat. Jalur foto produk dan foto bukti juga menjadi berbeda. |

## Konsekuensi

- **Lebih mudah:**
  - Semua aturan foto ada di Go dan teruji dengan Postgres. Client Storage diuji terhadap server palsu.
  - Tidak ada kunci Storage di browser.
  - Foto toko lain dan path yang tidak pernah di-upload tidak bisa dipakai, karena database ikut menjaga tenant di path.
- **Perlu dijaga:**
  - **Bucket dibuat sekali di dashboard Supabase** (README "Storage"), dengan jenis file yang sama dan batas ukuran 6 MB. Batas itu hanya pengaman: Go sudah membatasi 5 MiB, sekitar 5,24 MB, jadi foto yang lolos Go tidak ditolak Storage.
  - **Cache browser untuk foto bukti** (ditambahkan 2026-12-17, setelah diuji ke Storage asli): GET lewat signed URL tidak membawa `Cache-Control` walaupun objeknya disimpan dengan `no-store`. Jadi client yang harus meminta `cache: "no-store"` saat mengambil foto, dan tidak memasang tautannya di `src`.
  - **Client lain selain CMS** wajib membuang metadata kamera sendiri sebelum upload foto produk. Server tidak melakukannya.
  - Production wajib punya `SUPABASE_SECRET_KEY`.
  - **Foto yang tidak terpakai** (di-upload lalu batal, atau diganti) tetap ada di Storage. Pembersihannya menyusul sebagai job worker.
  - **`image_path` lama** yang diisi teks bebas sebelum migrasi `00018` tidak tercatat di `uploads`. Menyimpan produk itu lagi meminta fotonya di-upload ulang. Toko belum live, jadi belum ada data seperti itu.
  - **Bandwidth foto lewat server Go.** Kalau suatu saat terasa, alternatif signed upload URL bisa dipakai tanpa mengubah tabel `uploads`.
- **Dokumen yang diperbarui:**
  - architecture.md §3, §5, §6, §7 (termasuk baris `Unavailable` dan `Canceled` di tabel error), §9.9, §9.10, §14, §22, §27, §28;
  - `docs/screens.md` C2, C3, dan celah 5;
  - README "Storage";
  - `docs/features/media.md`, `catalog.md`, `orders.md`, `payments.md`, dan `identity.md`;
  - `.env.example`.
