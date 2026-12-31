# catalog

## Handoff

- **Posisi:** skema, service, dan API admin + storefront selesai (M1.3–M1.7); `Reader` dipakai `aggregation`, `orders`, `inventory`, `procurement`. `FitPreview` mengembalikan titik kurva untuk grafik fit (M5.2, #53). Profil toko: owner mengisinya di CMS, storefront membacanya (M5.5, #63). `image_path` produk hanya menerima foto yang di-upload toko itu lewat `media` (M5.7, #69, ADR 0002); cek fotonya berjalan di transaksi yang menyimpan produk, dan `Reader.ProductPhotosInUse` memberi tahu pembersihan foto mana yang dipakai (#96, ADR 0005).
- **Berikutnya:** layar CMS C2–C4 (M5, menunggu desain disetujui).
- **Jebakan:** `version` resep hanya naik pada perubahan nyata (Traps 1). Varian nonaktif tetap dibaca agregasi (Traps 2). `FitPreview` tidak gagal hanya karena tidak ada model yang cocok (Traps 3). Tautan peta di profil harus lolos aturan Go dan database (Traps 4). `image_path` bukan teks bebas (Traps 5).
- **Menunggu keputusan:** tidak ada.

## Tujuan

Mengelola apa yang dijual toko dan bahan pembuatnya: produk → varian → komponen → bahan, beserta supplier dan kemasan. Resep dua tingkat: varian ke komponen linear (`units_per_item`), komponen ke bahan lewat model non-linear dari engine `recipe`. Desain: §6 dan §9.3 `docs/architecture.md`; aturan model: §10.

## Data

Tabel dan aturan skema di §9.3 (migrasi `00003_catalog.sql`). Yang perlu diingat saat mengubah kode:

- Unik per tenant (bukan global), dan foreign key komposit `(tenant_id, …_id)` sehingga resep tidak bisa menyeberang tenant.
- `component_ingredients.params` selalu bentuk kanonik dari `recipe.Params`; `measured_points` maksimal `recipe.MaxPoints`.
- Perubahan harga varian dicatat di `audit_log` (`catalog.variant.price_changed`, alasan wajib, §22).
- Setiap perubahan resep menulis `catalog.recipe_changed` ke `outbox` di transaksi yang sama (§9.3, "Aturan menyimpan resep").
- `shop_profiles` (migrasi `00016_shop_profiles.sql`): satu baris per tenant, string kosong untuk field yang belum diisi; tidak ada baris = profil kosong.
- `products.image_path`: kosong, atau path foto produk yang tercatat di `uploads` milik tenant yang sama (§9.10). Dicek lewat port `Photos` (`media.Service.CheckProductPhoto`) saat `CreateProduct` dan `UpdateProduct`.

## Alur

1. **CMS** → `connect.Handler` (terjemahan proto saja) → `catalog.Service` (otorisasi, normalisasi, validasi dengan pesan berbahasa Indonesia) → `catalog.Repository` (`postgres.Repository`, sqlc).
2. **Simpan baris resep** (`SetRecipeLine`): `RecipeLineInput.resolve` memakai `recipe.Build` + `recipe.Validate`, atau fit dari titik ukur. Yang gagal tidak tersimpan; pesannya dari `ExplainRecipeError`.
3. **Pratinjau fit** (`FitPreview`): `recipe.FitAll` untuk ketiga model, tanpa menyimpan. Setiap hasil membawa parameter, R², selisih per titik, dan kurva (`recipe.Curve`) untuk digambar CMS tanpa menghitung rumus di browser.
4. **Storefront** (`catalog.Storefront`): produk aktif dan variannya, dibaca dengan satu `join`; profil toko (`Profile`), kosong sebelum owner menyimpannya.
5. **Profil toko** (`Service.ShopProfile`, `UpdateShopProfile`): normalisasi (trim, NUL dibuang, nomor ke E.164), validasi, lalu upsert utuh; `created_at` hanya diisi saat simpan pertama.
6. **Modul lain** membaca lewat `catalog.Reader`, tidak lewat paket `postgres`.

## Akses

- `kuepreorder.catalog.v1.CatalogAdminService` (staf, §8): owner mengelola produk, varian, harga, supplier, kemasan, dan profil toko (`UpdateShopProfileSettings`). Mengubah produk, membuat dan mengubah varian, mengubah harga, dan mengubah profil toko butuh faktor kedua (ADR 0007 sampai 0009); owner dan kitchen mengelola komponen, bahan, dan resep (termasuk `FitPreview`); semua staf boleh membaca.
- `kuepreorder.catalog.v1.StorefrontService` (publik): `ListShopProducts`, `GetShopProduct`, `GetShopProfile`, tanpa login dan boleh di-cache CDN 1 menit (`cacheable` di `cmd/api/main.go`).

## Peta kode

| File | Isi |
|---|---|
| `internal/catalog/domain.go` | tipe katalog dan `…Input` beserta validasinya, `BaseUnit.Rounding`, `LeftoverPolicy`, `PriceChange` |
| `internal/catalog/service.go` | `Service` (izin lewat `identity.Authorize`, §8), CRUD produk sampai kemasan, `ChangeVariantPrice`, port `Photos` dan `checkPhoto` |
| `internal/catalog/recipes.go` | `VariantComponent`, `RecipeLine`, `RecipeLineInput.resolve`, `ExplainRecipeError` |
| `internal/catalog/service_recipes.go` | komposisi varian, baris resep, `FitPreview` |
| `internal/catalog/reader.go` | `Reader` untuk modul lain: `ComponentUses`, `RecipeModels`, `DefaultPacks`, `Labels`, `Variants`, `IngredientCosts`; `BrokenRecipeError` |
| `internal/catalog/storefront.go` | `Storefront`: `Products`, `Product` |
| `internal/catalog/profile.go` | `ShopProfile` (`WhatsAppURL`), `ShopProfileInput`, `Service.ShopProfile`/`UpdateShopProfile`, `Storefront.Profile` |
| `internal/catalog/repo.go` | interface `Repository` |
| `internal/catalog/postgres/` | `Repository` (sqlc), outbox dan audit di transaksi yang sama |
| `internal/catalog/connect/` | `Handler`, `StorefrontHandler`, `profile.go` (RPC profil toko), `convert.go` (proto ↔ domain), `errors.go` (`params` → `params_json` di `FieldErrors`) |

**Dipakai oleh:**
- `aggregation`: `Reader` (`ComponentUses`, `RecipeModels`, `DefaultPacks`, `Labels`, `Variants` untuk nama di jumlah per varian), `BrokenRecipeError`, `BaseUnit`.
- `orders` (checkout, DP): `Reader.Variants`, `Reader.IngredientCosts` (§14).
- `inventory`: `Reader.Labels`, `Ingredient`, `LeftoverPolicy`, `BaseUnit`.
- `procurement`: `Reader.Labels`, `DefaultPack`, `Supplier`.

## Verifikasi

```bash
go test -race -tags=integration ./internal/catalog/...   # butuh Docker
```

- `domain_test.go`: validasi input dan pesan per field.
- `service_integration_test.go`: tabel peran §8, data tenant lain tidak terlihat, harga yang diaudit, `image_path` yang bukan foto produk toko itu ditolak (`TestService_ProductPhotoMustBeUploaded`, dengan `media` palsu; `media` menguji pencatatan aslinya).
- `recipes_integration_test.go`: versi resep hanya naik pada perubahan nyata (dan event `outbox`-nya), resep tidak menyeberang tenant, `FitPreview`, `Reader` (termasuk `BrokenRecipeError` dan `IngredientCosts`).
- `postgres/catalog_integration_test.go`: constraint skema dan query baca agregasi.
- `storefront_integration_test.go` dan `connect/storefront_integration_test.go`: hanya yang aktif tampil, lewat service dan lewat API.
- `profile_test.go`: normalisasi dan batas profil (karakter, bukan byte, untuk cerita dan alamat; NUL dibuang; tautan `http`, `javascript:`, `https://x@y`, `https://:443`, huruf besar). `profile_integration_test.go`, `connect/profile_integration_test.go`: peran, profil kosong sebelum disimpan, simpan ulang menimpa utuh dan mencatat waktunya, tenant lain, `FieldErrors`, tautan `wa.me`. `postgres/catalog_integration_test.go`: constraint `shop_profiles`.
- `connect/handler_integration_test.go`: API ujung ke ujung, `FieldErrors`, kurva `FitPreview`; `connect/errors_test.go`: nama field di `FieldErrors` (`params` → `params_json`).
- Kurva dan fit sendiri diuji di `internal/recipe` (`curve_test.go`, `fit_property_test.go`).

## Celah

- `ListRecipeLines` tidak membawa kurva untuk baris yang sudah tersimpan; belum ada layar yang memintanya. Kalau dibutuhkan, panggil `recipe.Curve` dengan model hasil `Build` di sana juga.
- Perubahan profil toko tidak diaudit (seperti setelan jadwal); hanya `updated_at` yang tercatat.

## Traps

1. **`version` resep hanya naik pada perubahan nyata.** Perbandingannya memakai `jsonb` dan `numeric` di SQL, jadi `100` vs `100.0` atau urutan kunci yang berbeda bukan perubahan, dan tidak menulis event `outbox`. Membandingkan teks JSON di Go akan menaikkan versi dan memicu recompute batch tanpa alasan.
2. **Varian nonaktif tetap ikut query agregasi** (`ComponentUses`, `RecipeModels`). Order yang masuk sebelum varian dimatikan tetap harus diproduksi; jangan menambah filter `is_active` di sana. Storefront yang menyaring.
3. **`FitPreview` tidak gagal hanya karena tidak ada model yang cocok.** Alasan gagal ada per model (`FitResult.error`, berbahasa Indonesia); error RPC hanya untuk otorisasi. Kurva kosong pada model yang gagal.
4. **Tautan peta diperiksa dua kali, dan aturannya harus sama.** Go menerima hanya teks yang diawali `https://` persis (huruf kecil), punya nama host (`u.Hostname()`, bukan `u.Host`, yang berisi `:443` untuk `https://:443`), dan tanpa nama pengguna. Database memeriksa `like 'https://%'`. `url.Parse` menerima `HTTPS://` (skemanya dikecilkan), jadi kalau Go memakai `u.Scheme`, tautan huruf besar lolos service lalu ditolak database sebagai error internal.

5. **`image_path` bukan teks bebas lagi** (sejak `00018`). Nilai yang diisi sebelum migrasi itu tidak tercatat di `uploads`, jadi `UpdateProduct` produk itu ditolak sampai fotonya di-upload ulang atau dikosongkan. Test yang menyimpan foto memakai path di bawah `tenant_id` dengan port `Photos` palsu.

## Changelog

- 2026-12-31 · #120 · `UpdateProduct` dan `UpdateVariant` butuh faktor kedua, lewat registry izin (#119, ADR 0009).
- 2026-12-30 · #118 · `CreateVariant` dan `UpdateShopProfile` butuh faktor kedua, lewat registry izin (#117, ADR 0008).
- 2026-12-24 · #103 · Otorisasi lewat `identity.Authorize` dan registry izin, menggantikan `authorize` milik modul ini; siapa boleh apa tidak berubah (M5.11, #102, ADR 0006).
- 2026-12-23 · #97 · `CreateProduct`/`UpdateProduct` memeriksa foto dan menyimpan produk dalam satu transaksi (`NewService` menerima `Transactor`), supaya pembersihan foto tidak menghapus foto yang sedang dipasang; `Reader.ProductPhotosInUse` untuk `media.InUse` (#96, ADR 0005).
- 2026-12-17 · #81 · Repo memakai `db.Conn(ctx)`, jadi ikut transaksi pemanggil dan tidak mengambil koneksi kedua (#80).
- 2026-12-17 · #78 · NUL di semua teks katalog dibuang sebelum handler (`platform/rpctext`, §7), jadi tidak lagi menjadi error internal.
- 2026-12-03 · #69 · `image_path` hanya menerima foto produk yang di-upload toko itu (port `Photos`, celah API 5, ADR 0002).
- 2026-12-02 · #63 · Profil toko: `CatalogAdminService.Get/UpdateShopProfileSettings`, `StorefrontService.GetShopProfile`, tabel `shop_profiles` (celah API 3).
- 2026-12-02 · #58 · `Reader.Variants` juga dipakai `aggregation` untuk nama di jumlah per varian.
- 2026-11-26 · #53 · `FitResult.curve`: titik kurva setiap model yang cocok, dihitung `recipe.Curve` (celah API 7). Dokumen modul ini dibuat.
- 2026-09-29 · #23 · `Reader.Labels` untuk daftar belanja (M3.1).
- 2026-09-26 · #15 · `Reader.IngredientCosts` untuk penawaran order dan DP (M2.3).
- 2026-09-25 · #12 · Storefront API publik (M1.7).
- 2026-09-25 · #11 · Connect API admin (M1.6).
- 2026-09-25 · #10 · Service resep, event outbox, `Reader` (`ComponentUses`, `RecipeModels`, `DefaultPacks`, `Variants`) (M1.5).
- 2026-09-25 · #9 · Service katalog dengan cek peran dan harga yang diaudit (M1.4).
- 2026-09-25 · #8 · Skema katalog dan query baca agregasi (M1.3).
