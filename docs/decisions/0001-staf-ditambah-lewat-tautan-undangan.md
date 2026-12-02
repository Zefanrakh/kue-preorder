# 0001. Staf masuk dengan email dan kata sandi, dan ditambah lewat tautan undangan

- **Status:** diterima
- **Tanggal:** 2026-12-02
- **Pemutus:**
  - Cara masuk staf: Lead (2026-12-02).
  - Cara menambah staf: [Operator].
- **Relasi:** §8 dan §9.1 architecture.md, `docs/screens.md` A1, C8, dan "Celah API" no. 4, issue #65

## Konteks

- **Belum ada cara menambah staf.** Owner pertama diberikan lewat SQL (README). Staf berikutnya juga hanya bisa ditambah lewat SQL, karena belum ada RPC untuk mengelola staf.
- **Cara masuk pelanggan tidak cocok untuk staf.** Pelanggan masuk dengan OTP WhatsApp (§8), yang bergantung pada template Meta dan berbayar per kode. Staf masuk setiap hari dari HP yang sama, jadi email dan kata sandi lebih cocok.
- **Akun Supabase dibuat dengan salah satu cara:**
  - orangnya mendaftar sendiri dari browser;
  - server memanggil Admin API Supabase dengan kunci service role (`SUPABASE_SERVICE_ROLE_KEY`, §28). Kunci itu sekarang hanya direncanakan untuk Storage.
- **Email dari Supabase belum bisa sampai ke staf.** SMTP bawaan Supabase hanya mengirim ke anggota tim project, dengan batas kecil per jam. SMTP sendiri (Resend) baru disiapkan menjelang go-live. Jadi undangan dan konfirmasi lewat email Supabase belum bisa dipakai.

## Keputusan

1. **Cara masuk.** Staf masuk dengan email dan kata sandi Supabase (`signInWithPassword`), lalu memanggil `WhoAmI` untuk melihat perannya.
2. **Tautan undangan.** Owner menambah staf dengan tautan undangan buatan aplikasi, bukan undangan Supabase:
   - `InviteStaff` menerima email dan peran, lalu mengembalikan token acak 128 bit yang hanya tampil sekali. Server hanya menyimpan SHA-256-nya.
   - Owner sendiri yang mengirim tautannya ke staf, misalnya lewat WhatsApp.
   - Undangan berlaku 7 hari dan hanya bisa dipakai sekali. Undangan baru untuk email yang sama menggantikan undangan lama.
3. **Menerima undangan.** Penerima membuka tautan, mendaftar atau masuk dengan email yang diundang, lalu memanggil `AcceptStaffInvite`. Email di token harus sama dengan email undangan; huruf besar-kecil tidak dibedakan.
4. **Server tidak memegang kunci service role** untuk urusan staf, dan sistem tidak mengirim email.
5. **Data staf:**
   - Peran tetap dibaca hanya dari `staff_roles`.
   - `staff_members` menyimpan email dan sejak kapan, dan setiap peran wajib punya member (foreign key, on delete cascade).
6. **Owner yang dicabut atau diturunkan kehilangan undangannya.** Undangan terbuka yang dibuatnya ikut dibatalkan, supaya ia tidak bisa kembali lewat tautan yang ia kirim sendiri.
7. **Owner terakhir tetap ada.** Owner terakhir tidak bisa dicabut atau diturunkan. Semua perubahan staf memakai advisory lock per tenant, dan peran owner pemanggil diperiksa ulang setelah kunci diambil.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Undangan Supabase (`inviteUserByEmail` atau `generate_link` tipe invite) lewat Admin API | Server harus memegang kunci service role, yang bisa membaca, mengubah, dan masuk sebagai akun mana pun. Email undangan juga belum bisa terkirim tanpa SMTP sendiri. `generate_link` tanpa email membuat tautan masuk untuk akun yang sudah ada, sehingga owner bisa masuk sebagai orang lain. |
| Owner membuat akun staf dengan kata sandi sementara (Admin API `create user`) | Tetap butuh kunci service role. Owner jadi tahu kata sandi staf. Email yang sudah punya akun (misalnya staf yang pernah dicabut) tidak bisa ditambah lagi tanpa mencari akunnya. |
| Owner menambah staf dengan mencari email di `auth.users` | Bergantung pada skema internal Supabase yang tidak ada di test. Tanpa bukti dari orangnya, email itu belum tentu dimiliki orang yang dimaksud. |
| Undangan tanpa email, cukup tautan | Tautan yang bocor bisa dipakai siapa saja. Mengikat undangan ke email membuat tautan bocor tidak berguna bagi orang lain, terutama setelah konfirmasi email menyala. |
| Staf masuk dengan OTP WhatsApp seperti pelanggan | Bergantung pada template Meta dan berbayar per kode. Ditolak Lead (`docs/screens.md` celah 4). |

## Konsekuensi

- **Lebih mudah:**
  - Tidak ada secret baru di server.
  - Seluruh alur bisa diuji dengan Postgres saja.
  - Mencabut akses langsung berlaku di request berikutnya, karena peran dibaca dari `staff_roles` setiap request.
- **Setelan Supabase yang harus dijaga:**
  - Sampai SMTP sendiri terpasang, **Confirm email** di Supabase dimatikan supaya staf bisa langsung masuk setelah mendaftar.
  - Selama itu, siapa pun bisa mendaftar dengan email apa pun. Akun seperti itu tidak punya peran dan tidak bisa membuka CMS. Dengan begitu, pengaman undangan hanya rahasia tautannya: email undangan belum terbukti dimiliki orangnya. Setelah SMTP terpasang, Confirm email dinyalakan.
- **Lupa kata sandi:** belum bisa lewat email sampai SMTP sendiri terpasang, dan SMTP itu wajib sebelum go-live. Sementara itu, owner mencabut akses staf yang lupa kata sandinya, lalu mengundangnya lagi dengan email lain.
- **Akun Supabase yang dicabut tetap ada.** Orangnya masih bisa masuk, tetapi tanpa peran dan melihat "Akun ini bukan akun staf toko." Akun itu bisa diundang lagi dengan email yang sama.
- **Dokumen yang diperbarui:** §7, §8, §9.1, §22, dan §27 architecture.md; `docs/screens.md` A1, C8, dan celah 4; README "Staf pertama"; `docs/features/identity.md`.
