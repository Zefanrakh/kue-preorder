# identity

## Handoff

- **Posisi:** verifikasi token Supabase (JWKS), tenant tunggal, `Principal` untuk semua modul, dan `WhoAmI` sudah jalan (M1). Siapa boleh apa di CMS dan PWA ada di satu registry izin, dan semua service menanyakannya lewat `Authorize` (M5.11, #102, ADR 0006). Mengubah uang, staf, produk dan varian, jadwal order, dan profil toko butuh faktor kedua, `aal2` (#106, #117, #119, ADR 0007 sampai 0009). Pelanggan masuk dengan OTP WhatsApp lewat hook Send SMS (M2.5). Staf masuk dengan email dan kata sandi, dan owner mengelola staf lewat `StaffService` dengan tautan undangan (M5.6, #66, ADR 0001).
- **Berikutnya:** layar A1 dan C8 di `web/` (M5, menunggu desain disetujui). Layar pendaftaran faktor kedua dan permintaan kodenya ikut di sana. Sebelum go-live: Turnstile untuk OTP (#107), owner mendaftarkan faktor keduanya, dan SMTP sendiri (Resend) untuk lupa kata sandi, lalu nyalakan Confirm email (§8).
- **Jebakan:**
  - Setiap baris `staff_roles` wajib punya `staff_members` (Traps 1).
  - Perubahan staf memeriksa ulang izin pemanggil setelah kunci diambil (Traps 2).
  - RPC baru membuat test merah sampai didaftarkan (Traps 3).
  - Faktor kedua baru melindungi setelah owner mendaftarkan faktornya sendiri (Traps 5).
- **Menunggu keputusan:** apakah membuka pesan jadwal ulang (`GetRescheduleMessages`, yang memulai waktu pelanggan untuk menjawab) dan `schedule_settings.update` juga wajib faktor kedua (ADR 0009).

## Tujuan

Memberi tahu setiap request siapa pemanggilnya bagi toko: user Supabase yang terverifikasi, tenant, peran staf, dan record pelanggan. Juga mengelola siapa yang menjadi staf, dan memegang registry izin: siapa boleh melakukan apa di modul admin mana. Otorisasi tetap dikerjakan service setiap modul, dengan bertanya ke registry lewat `Authorize`. Desain: §8 dan §9.1–9.2 `docs/architecture.md`; keputusan staf: ADR 0001; registry izin: ADR 0006.

## Data

Skema di §9.1–9.2. Yang perlu diingat saat mengubah kode:

- **`staff_roles`** satu-satunya yang dibaca otorisasi (`ListStaffRoles` di `Principal`), setiap request, jadi pencabutan langsung berlaku.
- **`staff_members`** (migrasi `00017_staff.sql`):
  - Berisi email dan sejak kapan.
  - Foreign key dari `staff_roles` dengan on delete cascade, jadi menghapus member menghapus perannya.
  - Migrasi mengisi member untuk peran yang sudah ada, dengan email kosong.
- **`staff_invites`:**
  - Hanya menyimpan `token_hash` (SHA-256 dari token).
  - Satu undangan terbuka per email lewat unique parsial; undangan yang kedaluwarsa tetap terhitung terbuka sampai digantikan.
  - Email selalu huruf kecil.

## Alur

1. **Request**: interceptor `connect.NewAuthInterceptor` memverifikasi token, lalu `identity.WithAuthUser` menaruhnya di context. Service admin memanggil `Authorize(ctx, principals, modul, aksi)`: pemanggil dari `Service.Principal` (dengan `MFA` dari klaim `aal`), lalu dicocokkan dengan registry. Hasilnya pemanggil itu, `ErrUnauthenticated`, `ErrMFARequired` (perannya boleh, tetapi masuknya tanpa faktor kedua), atau `ErrForbidden`. Dua yang terakhir menyebut izinnya, hanya untuk log. Service pelanggan memanggil `Service.Principal` atau `EnsureCustomer` langsung.
2. **Undang** (`StaffService.Invite`, owner):
   - normalisasi email (trim, huruf kecil) dan validasi;
   - lalu dalam satu transaksi: kunci staf, cek ulang izin, tolak email yang sudah staf, cabut undangan terbuka untuk email itu, simpan undangan baru, audit.
3. **Terima** (`StaffService.Accept`, siapa pun yang masuk):
   - email di token wajib ada;
   - lalu dalam satu transaksi: kunci staf, cari undangan dari hash token, cek masih berlaku, cek email sama, cek belum staf, lalu tambah member dan peran, tandai undangan terpakai, audit.
4. **Ubah peran dan cabut** (`SetRole`, `Remove`, owner): kunci staf, cek ulang izin (`lockFor`), baca member, cek owner terakhir (`CountOtherOwners`), batalkan undangan terbuka buatan orang yang dicabut atau yang peran barunya tidak memegang `staff.invite` (`revokeInvitesBy`), ubah, audit. Peran yang sama tidak mengubah dan tidak mencatat apa pun.
5. **Token yang tidak cocok** dengan undangan mana pun ditolak di `Accept` sebelum kunci staf diambil.
6. **Route dengan request besar** (upload foto, §9.10): `AuthInterceptor.RequirePermission` memeriksa token dan izin di lapisan HTTP, sebelum Connect membaca body. Interceptor dan service tetap memeriksa lagi seperti biasa.

## Akses

- `IdentityService.WhoAmI`: siapa pun yang masuk.
- `StaffService` (izin `staff.read`, `staff.invite`, `staff.update`, `staff.delete`):
  - semua RPC untuk owner yang masuk dengan faktor kedua; tanpa itu `PermissionDenied` dengan `reason` `mfa_required`;
  - kitchen dan pelanggan mendapat `PermissionDenied`, dan tanpa login `Unauthenticated`;
  - pengecualian: `AcceptStaffInvite`, untuk siapa pun yang masuk dengan email yang diundang.
- `POST /hooks/supabase/send-sms`: Supabase Auth, ditandatangani (§8).

## Peta kode

| File | Isi |
|---|---|
| `internal/identity/domain.go` | `Role`, `AuthUser`, `Principal`, error bersama |
| `internal/identity/permissions.go` | registry izin (`Module`, `Action`, `Permission`, `ownerWithMFA`), `Can`, `Authorize`, `roleHolds`, port `Principals` |
| `internal/identity/service.go` | `Service.Principal`, `EnsureCustomer` |
| `internal/identity/staff.go` | `StaffService`: undang, terima, ubah peran, cabut; `lockFor`, `keepAnOwner` |
| `internal/identity/repo.go` | port `Repository` dan `StaffRepository` |
| `internal/identity/postgres/staff.go` | `StaffRepository` di atas sqlc, ikut transaksi lewat `db.Conn` |
| `internal/identity/connect/staff.go` | `StaffHandler`: proto ↔ domain, error lewat `rpcerr` |
| `internal/identity/token.go`, `jwks.go` | verifikasi JWT Supabase |
| `internal/identity/connect/interceptor.go` | `AuthInterceptor` (setiap RPC) dan `RequirePermission` (pengaman HTTP untuk route upload) |
| `cmd/api/permissions_test.go` | tabel semua RPC: izin, peran, dan faktor kedua setiap RPC admin, serta RPC publik dan pelanggan |
| `internal/identity/otp/` | hook Send SMS untuk OTP WhatsApp |
| `db/queries/identity.sql`, `db/migrations/00017_staff.sql` | query dan skema staf |

**Dipakai oleh:** semua modul lewat `identity.Authorize` dan `identity.Service.Principal` (port `Principals`). `orders` memakai `EnsureCustomer`. `cmd/api` memasang `StaffService`.

## Verifikasi

- Izin:
  - `permissions_test.go`: `Can` dan `Authorize`, termasuk yang tidak terdaftar ditolak untuk owner, setiap pemegang aksi bisa membaca modulnya, dan tidak ada izin kitchen yang butuh faktor kedua;
  - `token_test.go`: hanya `aal2` yang dihitung sebagai faktor kedua;
  - `cmd/api/permissions_test.go`: setiap RPC dari descriptor hasil generate terdaftar, dan registry cocok dengan perannya;
  - `cmd/api/permissions_integration_test.go`: setiap RPC lewat HTTP tanpa login, tanpa peran, dan dengan setiap peran (`aal1` dan `aal2`), serta izin yang diminta service;
  - `internal/archtest` `TestArch_OnlyIdentityLooksAtRoles`: tidak ada pemeriksaan peran di luar modul ini.
- `staff_integration_test.go` (service, Postgres):
  - undang dan terima;
  - setiap penolakan, dan undangan tetap bisa dipakai sesudahnya;
  - kedaluwarsa tepat 7 hari;
  - undang ulang menggantikan undangan lama;
  - validasi dan email yang sudah staf;
  - batalkan undangan;
  - ubah peran dan cabut, dengan owner terakhir;
  - hanya owner yang bisa mengelola staf;
  - tenant terpisah, dan perubahan di satu toko tidak menyentuh peran, undangan, atau hitungan owner toko lain (`TestStaff_ChangesStayInTheirShop`);
  - undangan owner yang dicabut atau diturunkan ikut batal;
  - token yang tidak dikenal tidak menunggu kunci.
- Test konkurensi:
  - kunci ditahan test, lalu owner kedua mundur → `last_owner`;
  - owner yang dicabut atau diturunkan saat menunggu kunci → `ErrForbidden`, untuk keempat perubahan staf;
  - dua penerimaan bersamaan → satu berhasil, satu `invite_invalid`.
- `postgres/staff_integration_test.go`: constraint skema (huruf kecil, peran, panjang hash, kedaluwarsa, diterima dan dicabut sekaligus, satu undangan terbuka per email, hash unik, peran tanpa member) dan cascade.
- `db/migrations` `TestMigration17_GivesExistingRolesAMember`; `cmd/api/staff_integration_test.go` (alur lewat HTTP dan kode Connect).
- Jalankan: `go test -race -tags=integration ./internal/identity/... ./cmd/api/` (Docker menyala).

## Celah

- **Lupa kata sandi lewat email** belum bisa sampai SMTP sendiri terpasang. Sementara itu, owner mencabut akses staf itu lalu mengundangnya lagi dengan email lain (ADR 0001).
- **Confirm email mati** sampai SMTP terpasang. Akun bisa dibuat dengan email yang bukan miliknya; pengaman undangan adalah rahasia tautannya.
- **Owner pertama** dari SQL tidak punya email di `staff_members` sampai diisi manual (README).
- **Akun Supabase staf yang dicabut tetap ada.** Server tidak memegang kunci admin untuk menghapusnya.

## Traps

1. **Peran tanpa member ditolak database.** Sejak `00017`, `staff_roles` punya foreign key ke `staff_members`. Test atau SQL yang menulis peran langsung harus membuat member dulu: `dbtest.AddStaff` di Go, langkah README di SQL.
2. **`Principal` dibaca sebelum kunci staf.** Owner yang dicabut owner lain di antara `Principal` dan kunci masih terlihat sebagai owner. `lockFor` membaca ulang perannya setelah kunci diambil dan menanyakan izinnya lagi; jangan memindahkan pemeriksaan itu keluar dari transaksi.
3. **RPC baru wajib masuk tabel di `cmd/api/permissions_test.go`.**
   - RPC admin: tambah aksinya di registry (`permissions.go`), panggil `Authorize` di service, lalu daftarkan izin dan perannya di tabel itu dan di §8.
   - RPC publik atau pelanggan: daftarkan sebagai `public` atau `signedIn`.
   - Handler yang mem-parse tanggal atau enum sebelum service dipanggil menjawab `invalid_argument` lebih dulu. Beri RPC itu isi permintaan (`body`) yang lolos parsing.
4. **`staff.invite` dan `staff.update` setara dengan kuasa owner.** Keduanya bisa memberi peran apa pun, termasuk `owner`, juga ke diri sendiri. Sebelum memberikannya ke peran selain owner, batasi dulu peran yang boleh diberikan. Alasan audit "Pengundang bukan owner lagi" juga hanya benar selama cuma owner yang memegang `staff.invite`.

5. **`aal2` tidak membuktikan siapa pemilik faktornya.** Akun tanpa faktor bisa didaftari faktor pertama hanya dengan kata sandi, dan Go tidak bisa melihat apakah sebuah akun sudah punya faktor. Perlindungannya mulai saat owner mendaftarkan faktornya, jadi itu dilakukan sebelum go-live dan segera setelah owner baru bergabung (§8).
6. **`Can` menjawab untuk sesi, bukan untuk peran.** `Can(Principal{Roles: …})` tanpa `MFA` selalu salah untuk izin yang butuh faktor kedua. Untuk menilai sebuah peran, misalnya apakah peran barunya masih boleh mengundang, pakai `roleHolds`.

## Changelog

- 2026-12-31 · #120 · `variants.update`, `products.update`, dan `reschedules.create` ditandai `ownerWithMFA` (#119, ADR 0009).
- 2026-12-30 · #118 · `variants.create` dan `shop_profile.update` ditandai `ownerWithMFA` (#117, ADR 0008).
- 2026-12-30 · #116 · Faktor kedua untuk uang dan staf: klaim `aal` masuk `Principal.MFA`, `ownerWithMFA` di registry, `ErrMFARequired` dengan detail `mfa_required`; semua RPC diuji dengan `aal1` dan `aal2` (#106, ADR 0007).
- 2026-12-24 · #103 · Registry izin: `permissions.go` (`Can`, `Authorize`) menggantikan `authorize` di tujuh modul dan pemeriksaan owner di `StaffService` dan `media`; `RequireRole` menjadi `RequirePermission`; `Principal.HasRole` dihapus; test untuk semua RPC (M5.11, #102, ADR 0006). Siapa boleh apa tidak berubah.
- 2026-12-17 · #81 · Repo memakai `db.Conn(ctx)`, jadi ikut transaksi pemanggil dan tidak mengambil koneksi kedua (#80).
- 2026-12-03 · #69 · `AuthInterceptor.RequireRole`: token dan peran owner diperiksa sebelum body upload foto dibaca (celah API 5, ADR 0002).
- 2026-12-02 · #66 · `StaffService`: staf masuk dengan email dan kata sandi dan ditambah lewat tautan undangan; ubah peran, cabut akses, owner terakhir dijaga, semua diaudit (`staff_members`, `staff_invites`, migrasi `00017`).
