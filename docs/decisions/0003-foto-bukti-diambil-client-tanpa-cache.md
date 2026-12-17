# 0003. Foto bukti pembayaran diambil client tanpa cache, bukan mengandalkan header Storage

- **Status:** diterima
- **Tanggal:** 2026-12-17
- **Pemutus:** [Operator]
- **Relasi:** menggantikan kalimat tentang `no-store` di butir 5 ADR 0002 (butir lainnya tetap berlaku); §9.10 architecture.md; `docs/screens.md` C2; issue #71

## Konteks

- Foto bukti pembayaran bisa memuat data rekening, dan dibuka di perangkat dapur yang dipakai bersama. Foto itu tidak boleh tertinggal di perangkat.
- ADR 0002 menyimpan objeknya dengan `no-store` dan menganggap browser akan menerimanya.
- Uji ke Supabase Storage yang asli (2026-12-17) menunjukkan anggapan itu salah:
  - objeknya memang tersimpan dengan `cache_control: no-store`, dan GET dengan kunci server membawa `private, no-store`;
  - GET lewat **signed URL** hanya membawa `Expires`, yang sama dengan habisnya tautan, tanpa `Cache-Control`. Browser boleh menyimpannya.
- CMS belum dibuat, jadi belum ada yang terdampak.

## Keputusan

1. **Client yang mencegah foto tersimpan.** CMS mengambil foto dengan `fetch(url, { cache: "no-store" })`, menampilkannya dari blob, dan melepas blob itu saat ditutup.
2. Tautan dari `GetPaymentProofUrl` tidak pernah dipasang di `src` dan tidak dibuka di tab. Keduanya membuat browser menyimpan fotonya.
3. Service worker tidak boleh menyimpan respons dari `<SUPABASE_URL>/storage/v1/object/sign/`. `cache: "no-store"` tidak mencegah Cache Storage.
4. Objeknya tetap disimpan dengan `no-store`, untuk jalur yang memang meneruskannya.

## Alternatif yang ditolak

| Alternatif | Alasan ditolak |
|---|---|
| Go mengirim byte fotonya lewat RPC baru; semua respons API sudah `no-store` | Menambah RPC dan cara kedua untuk membuka bukti, dan setiap foto lewat bandwidth server. Manfaatnya hanya kalau client lupa aturannya, sedangkan satu-satunya client adalah CMS kita sendiri. Tetap bisa dipilih nanti tanpa mengubah data. |
| Tautan dipasang di `<img src>` dan umurnya dipersingkat | `Expires` yang singkat hanya mencegah foto dipakai lagi dari cache. Salinannya tetap ada di disk. |
| Dibiarkan | Melanggar alasan semula: data rekening di perangkat bersama. |

## Konsekuensi

- Aturannya ada di client dan tidak bisa ditegakkan server, jadi ditulis di semua tempat yang dibaca saat membuat layar C2: `docs/screens.md`, komentar RPC (ikut ke client TS), dan contoh di `api/tscheck/order_admin.ts`.
- Storage mengizinkan `fetch` itu dari domain mana pun (`Access-Control-Allow-Origin: *`).
- Dokumen yang diperbarui: architecture.md §9.10, `docs/screens.md` C2, `docs/features/media.md`, README "Quality gate".
