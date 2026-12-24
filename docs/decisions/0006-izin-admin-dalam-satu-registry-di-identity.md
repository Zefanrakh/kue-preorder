# 0006. Izin admin ada di satu registry di `identity`, dan setiap service menanyakannya lewat satu fungsi

- **Status:** diterima
- **Tanggal:** 2026-12-24
- **Pemutus:** Lead (prinsip CMS bersama juga berlaku di repo ini); [Operator] untuk bentuk dan letaknya
- **Relasi:** §5, §8, §9.10, §22, §23 architecture.md; issue #102; kerangka CMS `zefan-sdlc` 0.3.0 (`references/cms.md`, bagian 2)

## Konteks

- **Pemeriksaan peran tersebar.** Fungsi `authorize` disalin di tujuh modul, masing-masing dengan daftar perannya sendiri. `StaffService` dan `media` memeriksa owner dengan cara lain, dan route upload punya `RequireRole`. Untuk tahu siapa boleh apa, semua tempat itu harus dibaca.
- **Tidak ada test yang mencakup semua RPC.** RPC baru yang lupa memeriksa peran bisa lolos tanpa ada yang merah.
- **Layar CMS segera dibuat** (M5), dan akan bertanya hal yang sama: tombol mana yang ditampilkan ke siapa. Kalau aturannya masih tersebar, layar akan menulis versi ketiganya.
- **Batasannya:** siapa boleh apa hari ini (§8) tidak boleh berubah, otorisasi tetap di service, dan `aggregation` hanya boleh mengimpor paket akar modul lain.

## Keputusan

1. **Satu registry di kode Go**, `internal/identity/permissions.go`: setiap modul admin, aksinya, dan peran yang memegangnya.
   - Modul adalah satu jenis data atau satu topik setelan, misalnya `variants` atau `schedule_settings`, bukan paket Go.
   - Aksi umum: `read`, `create`, `update`, `delete`, `publish`. Aksi bisnis yang tidak cocok punya nama sendiri, misalnya `orders.cancel`.
2. **Satu fungsi yang memutuskan**, `identity.Can(principal, modul, aksi)`. Service memakainya lewat `identity.Authorize`, dan route upload lewat `RequirePermission`.
3. **Yang tidak terdaftar ditolak, juga untuk owner.** Peran baru mulai tanpa izin apa pun, karena registry menyebut nama perannya satu per satu.
4. **Pemegang aksi apa pun di sebuah modul juga bisa membaca modul itu.** Karena itu jadwal ulang dan refund menjadi modul sendiri: kitchen membaca order, tetapi tidak membaca keduanya. Satu-satunya pengecualian `photos`, yang tidak punya `read`: foto dilihat lewat produk atau pesanannya.
5. **Aturannya dijaga test, bukan ingatan:**
   - `cmd/api/permissions_test.go` mendaftar setiap RPC dari descriptor hasil generate. RPC yang belum didaftarkan membuat test merah.
   - Setiap RPC dicoba lewat HTTP dengan setiap jenis pemanggil. Penolakannya dicatat di log beserta nama izinnya, sehingga test juga tahu izin mana yang benar-benar diminta service.
   - Peran per RPC ditulis lagi di tabel test, tidak dibaca dari registry. Mengubah siapa boleh apa harus terlihat di dua tempat, dan tidak bisa terjadi tanpa sengaja.
   - `internal/archtest` menolak pemeriksaan peran di luar `internal/identity`.
6. **`publish` disediakan tetapi belum dipakai.** Hari ini menayangkan produk adalah bagian dari `products.update`. Memisahkannya adalah keputusan Lead.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Setiap modul mendaftarkan izinnya sendiri ke registry bersama saat start | Siapa boleh apa tetap tersebar di sembilan tempat, dan isinya baru lengkap setelah program berjalan. |
| Paket baru `internal/authz` atau `internal/platform/authz` | Registry butuh `Role` dan `Principal` milik `identity`. `platform` tidak boleh bergantung ke modul, dan paket modul tambahan hanya memindahkan import yang sudah ada. |
| Interceptor Connect yang memetakan RPC ke izin dan menolak sebelum handler | Aturan proyek: otorisasi di service. Service yang dipanggil dari jalan lain, misalnya worker atau modul lain, tidak akan terlindungi. Perubahan staf juga harus memeriksa ulang di dalam transaksi. |
| Opsi izin di file `.proto` | Mengubah kontrak dan membuat aturan akses ikut terkirim ke client. Perubahan `.proto` di luar cakupan. |
| Registry di database, dengan layar pengaturannya | Butuh migrasi dan layar, dan baru berguna kalau ada peran ketiga. Bentuk `Can` tidak perlu berubah kalau nanti dipindah. |
| Test membaca perannya dari registry | Selalu cocok dengan registry, jadi perubahan yang tidak disengaja tidak terlihat. |

## Konsekuensi

- **Lebih mudah:**
  - Siapa boleh apa terbaca di satu file, dan sama dengan tabel §8.
  - Layar CMS bisa menampilkan tombol dari jawaban `Can`. Cara mengirimnya ke `web/` diputuskan saat layarnya dibuat, karena butuh perubahan `.proto`.
  - "Kenapa saya ditolak?" terjawab dari log.
- **Perlu dijaga:**
  - RPC baru butuh tiga baris: registry, `Authorize` di service, dan tabel test. Test merah sampai ketiganya cocok.
  - Tabel §8 tidak dibaca test. Perbarui di PR yang sama dengan registry.
- **Dokumen yang diperbarui:** architecture.md §5, §6, §7, §8, §9.10, §22, §23, §27; `docs/features/identity.md`, `media.md`, dan Changelog modul lain; `.agents/rules/go-backend.md`.
