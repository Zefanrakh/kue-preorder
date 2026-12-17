# identity

## Handoff

- **Posisi:** verifikasi token Supabase (JWKS), tenant tunggal, `Principal` untuk semua modul, dan `WhoAmI` sudah jalan (M1). Pelanggan masuk dengan OTP WhatsApp lewat hook Send SMS (M2.5). Staf masuk dengan email dan kata sandi, dan owner mengelola staf lewat `StaffService` dengan tautan undangan (M5.6, #66, ADR 0001).
- **Berikutnya:** layar A1 dan C8 di `web/` (M5, menunggu desain disetujui). Sebelum go-live: SMTP sendiri (Resend) untuk lupa kata sandi, lalu nyalakan Confirm email (§8).
- **Jebakan:**
  - Setiap baris `staff_roles` wajib punya `staff_members` (Traps 1).
  - Perubahan staf memeriksa ulang peran owner setelah kunci diambil (Traps 2).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Memberi tahu setiap request siapa pemanggilnya bagi toko: user Supabase yang terverifikasi, tenant, peran staf, dan record pelanggan. Juga mengelola siapa yang menjadi staf. Otorisasi tetap dikerjakan service setiap modul lewat `Service.Principal`. Desain: §8 dan §9.1–9.2 `docs/architecture.md`; keputusan staf: ADR 0001.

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

1. **Request**: interceptor `connect.NewAuthInterceptor` memverifikasi token, lalu `identity.WithAuthUser` menaruhnya di context. Service modul memanggil `Service.Principal`.
2. **Undang** (`StaffService.Invite`, owner):
   - normalisasi email (trim, huruf kecil) dan validasi;
   - lalu dalam satu transaksi: kunci staf, cek ulang owner, tolak email yang sudah staf, cabut undangan terbuka untuk email itu, simpan undangan baru, audit.
3. **Terima** (`StaffService.Accept`, siapa pun yang masuk):
   - email di token wajib ada;
   - lalu dalam satu transaksi: kunci staf, cari undangan dari hash token, cek masih berlaku, cek email sama, cek belum staf, lalu tambah member dan peran, tandai undangan terpakai, audit.
4. **Ubah peran dan cabut** (`SetRole`, `Remove`, owner): kunci staf, cek ulang owner, baca member, cek owner terakhir (`CountOtherOwners`), batalkan undangan terbuka buatan owner yang dicabut atau diturunkan (`revokeInvitesBy`), ubah, audit. Peran yang sama tidak mengubah dan tidak mencatat apa pun.
5. **Token yang tidak cocok** dengan undangan mana pun ditolak di `Accept` sebelum kunci staf diambil.
6. **Route dengan request besar** (upload foto, §9.10): `AuthInterceptor.RequireRole` memeriksa token dan peran di lapisan HTTP, sebelum Connect membaca body. Interceptor dan service tetap memeriksa lagi seperti biasa.

## Akses

- `IdentityService.WhoAmI`: siapa pun yang masuk.
- `StaffService`:
  - semua RPC untuk owner;
  - kitchen dan pelanggan mendapat `PermissionDenied`, dan tanpa login `Unauthenticated`;
  - pengecualian: `AcceptStaffInvite`, untuk siapa pun yang masuk dengan email yang diundang.
- `POST /hooks/supabase/send-sms`: Supabase Auth, ditandatangani (§8).

## Peta kode

| File | Isi |
|---|---|
| `internal/identity/domain.go` | `Role`, `AuthUser`, `Principal`, error bersama |
| `internal/identity/service.go` | `Service.Principal`, `EnsureCustomer` |
| `internal/identity/staff.go` | `StaffService`: undang, terima, ubah peran, cabut; `lockAsOwner`, `keepAnOwner` |
| `internal/identity/repo.go` | port `Repository` dan `StaffRepository` |
| `internal/identity/postgres/staff.go` | `StaffRepository` di atas sqlc, ikut transaksi lewat `db.Conn` |
| `internal/identity/connect/staff.go` | `StaffHandler`: proto ↔ domain, error lewat `rpcerr` |
| `internal/identity/token.go`, `jwks.go` | verifikasi JWT Supabase |
| `internal/identity/connect/interceptor.go` | `AuthInterceptor` (setiap RPC) dan `RequireRole` (pengaman HTTP untuk route upload) |
| `internal/identity/otp/` | hook Send SMS untuk OTP WhatsApp |
| `db/queries/identity.sql`, `db/migrations/00017_staff.sql` | query dan skema staf |

**Dipakai oleh:** semua modul lewat `identity.Service.Principal` (port `Principals`). `orders` memakai `EnsureCustomer`. `cmd/api` memasang `StaffService`.

## Verifikasi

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
  - owner yang dicabut atau diturunkan saat menunggu kunci → `ErrForbidden`;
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
2. **`Principal` dibaca sebelum kunci staf.** Owner yang dicabut owner lain di antara `Principal` dan kunci masih terlihat sebagai owner. `lockAsOwner` membaca ulang perannya setelah kunci diambil; jangan memindahkan pemeriksaan owner keluar dari transaksi.

## Changelog

- 2026-12-17 · #81 · Repo memakai `db.Conn(ctx)`, jadi ikut transaksi pemanggil dan tidak mengambil koneksi kedua (#80).
- 2026-12-03 · #69 · `AuthInterceptor.RequireRole`: token dan peran owner diperiksa sebelum body upload foto dibaca (celah API 5, ADR 0002).
- 2026-12-02 · #66 · `StaffService`: staf masuk dengan email dan kata sandi dan ditambah lewat tautan undangan; ubah peran, cabut akses, owner terakhir dijaga, semua diaudit (`staff_members`, `staff_invites`, migrasi `00017`).
