# Kue Preorder

Platform preorder kue dengan perhitungan bahan otomatis dari pesanan.

- Desain lengkap: [`docs/architecture.md`](docs/architecture.md)
- Aturan untuk AI agent (Antigravity dan Claude Code): [`.agents/rules/`](.agents/rules/) dan [`CLAUDE.md`](CLAUDE.md)
- Alur kerja agent: [`.agents/workflows/`](.agents/workflows/)

Status: **M0 (fondasi) selesai**: skeleton + `platform`, migrasi awal + sqlc, kontrak buf + ConnectRPC + verifikasi JWT Supabase, CI, dan observability (OpenTelemetry + Sentry). Berikutnya M1 (engine: `catalog` + `recipe`).

## Kebutuhan

| Tool | Versi | Untuk |
|---|---|---|
| Go | 1.26 (`go.mod` memasang toolchain go1.26.12 otomatis; Go lokal yang lebih baru juga boleh; kalau 1.27.x, minimal go1.27.5 supaya govulncheck lolos) | build dan test |
| golangci-lint | v2.15.0 (v2.13.x tidak bisa membaca paket Go 1.27.3) | lint |
| goose | v3.28.0 | migrasi |
| buf | v1.73.0 | kontrak API (mulai M0.3) |
| sqlc | v1.31.1 | query bertipe (butuh gcc untuk dipasang) |
| gcc | apa saja | `go test -race` dan sqlc (keduanya butuh cgo) |
| Docker | apa saja | integration test (testcontainers) |
| Node.js | 22 | pengecekan client TS (`api/`) |

Pasang tool Go dengan versi yang sama seperti CI:

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
go install github.com/pressly/goose/v3/cmd/goose@v3.28.0
go install github.com/bufbuild/buf/cmd/buf@v1.73.0
go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
```

### Windows

- **gcc di folder bernama spasi gagal saat linking** (mis. `C:\Users\Nama Anda\...`). Salin folder `mingw64` WinLibs ke path tanpa spasi, lalu arahkan Go ke sana:
  ```powershell
  go env -w CC=C:\winlibs\mingw64\bin\gcc.exe CGO_ENABLED=1
  ```
- **Docker Desktop** butuh WSL2 dan fitur *Virtual Machine Platform*: `wsl --install --no-distribution` di terminal admin, lalu **Restart** (bukan *Shut down*, karena Fast Startup tidak benar-benar me-reboot).

## Menjalankan

Salin `.env.example` menjadi `.env`, isi nilainya, lalu set variabelnya di shell (Go tidak membaca `.env` sendiri).

```powershell
# PowerShell
$env:APP_ENV = "development"
$env:DATABASE_URL = "postgres://..."
$env:SUPABASE_URL = "https://<project-ref>.supabase.co"
go run ./cmd/api      # http://localhost:8080/healthz
go run ./cmd/worker
```

`/healthz` hanya mengecek proses hidup. `/readyz` juga mengecek database dan menjawab 503 selama database belum bisa dihubungi. `api` menolak start kalau migrasi belum dijalankan (tenant default belum ada).

## Observability

Tracing dan Sentry mati selama env-nya kosong, jadi tidak perlu akun untuk development.

- **Tracing:** isi `OTEL_EXPORTER_OTLP_ENDPOINT` (dan `OTEL_EXPORTER_OTLP_HEADERS` untuk autentikasi) ke backend OTLP mana pun, misalnya Grafana Cloud atau Honeycomb. Setiap RPC dan query DB menjadi span; log di dalam span membawa `trace_id`.
- **Sentry:** isi `SENTRY_DSN`. Setiap log **ERROR** menjadi event Sentry, termasuk panic yang tertangkap. Karena itu, pakai level ERROR hanya untuk hal yang perlu ditindaklanjuti.

## Kontrak API

```sh
buf lint
buf generate                                  # api/gen/go + api/gen/ts, lalu commit hasilnya
buf breaking --against '.git#branch=main'
```

Coba `WhoAmI` dengan token user sungguhan. Ambil token lewat endpoint Auth memakai publishable key (`sb_publishable_…`, aman dibagikan):

```sh
TOKEN=$(curl -s "$SUPABASE_URL/auth/v1/token?grant_type=password" \
  -H "apikey: $SUPABASE_PUBLISHABLE_KEY" -H "Content-Type: application/json" \
  -d '{"email":"...","password":"..."}' | jq -r .access_token)

curl -s http://localhost:8080/kuepreorder.identity.v1.IdentityService/WhoAmI \
  -H "Content-Type: application/json" -H "Authorization: Bearer $TOKEN" -d '{}'
```

## Staf pertama

Staf masuk dengan email dan kata sandi Supabase (§8 `docs/architecture.md`, juga langkah setelan Supabase-nya). Owner pertama dibuat lewat Supabase SQL editor, setelah orangnya mendaftar di Supabase Auth. Setiap peran butuh baris `staff_members` lebih dulu:

```sql
insert into staff_members (tenant_id, auth_user_id, email, created_at)
select '00000000-0000-0000-0000-000000000001', id, lower(email), now()
from auth.users
where email = 'email-owner@example.com';

insert into staff_roles (tenant_id, auth_user_id, role)
select '00000000-0000-0000-0000-000000000001', id, 'owner'
from auth.users
where email = 'email-owner@example.com';
```

Staf berikutnya diundang owner dari CMS (Setelan → Staf) dengan tautan undangan.

Owner yang dibuat sebelum migrasi `00017` mendapat baris `staff_members` tanpa email. Isi emailnya supaya tampil di daftar staf:

```sql
update staff_members m
set email = lower(u.email)
from auth.users u
where u.id = m.auth_user_id and m.email = '';
```

### Faktor kedua untuk owner

Mengubah uang, staf, produk, varian, jadwal order, dan profil toko butuh kode dari aplikasi autentikator (§8 `docs/architecture.md`, ADR 0007 sampai 0009). Lakukan **segera setelah akun owner dibuat, sebelum go-live**: selama akun itu belum punya faktor, siapa pun yang tahu kata sandinya bisa mendaftarkan HP-nya sendiri.

1. Di dashboard Supabase, Authentication → Multi-Factor, pastikan TOTP menyala. Kerjakan langkah berikutnya **sebelum** CAPTCHA dinyalakan di Supabase (#107), karena perintah di bawah tidak bisa mengirim token CAPTCHA.
2. Siapkan aplikasi autentikator di HP owner, misalnya Google Authenticator.
3. Sampai layar CMS-nya ada, daftarkan lewat PowerShell. Tempel blok ini dulu. Kunci API yang dipakai adalah kunci publik (`sb_publishable_…` atau anon), bukan secret key:

```powershell
$url = 'https://<ref-project>.supabase.co/auth/v1'
$api = @{ apikey = '<kunci publik>' }

function Send-Auth($path, $body, $headers) {
    $ErrorActionPreference = 'Stop'
    Invoke-RestMethod "$url/$path" -Method Post -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ($body | ConvertTo-Json)
}

function Connect-Owner {
    $ErrorActionPreference = 'Stop'
    $owner = Get-Credential -Message 'Email dan kata sandi owner'
    $session = Send-Auth 'token?grant_type=password' @{ email = $owner.UserName; password = $owner.GetNetworkCredential().Password } $api
    $api + @{ Authorization = "Bearer $($session.access_token)" }
}

function Add-OwnerFactor($auth, $name) {
    $ErrorActionPreference = 'Stop'
    $factor = Send-Auth 'factors' @{ factor_type = 'totp'; friendly_name = $name } $auth
    Write-Host "Masukkan kunci ini di aplikasi autentikator: $($factor.totp.secret)"
    $session = $null
    while (-not $session) {
        $challenge = Send-Auth "factors/$($factor.id)/challenge" @{} $auth
        $code = Read-Host 'Kode 6 digit'
        try { $session = Send-Auth "factors/$($factor.id)/verify" @{ challenge_id = $challenge.id; code = $code } $auth }
        catch { Write-Host "BELUM terdaftar: $_ Coba lagi dengan kode yang baru, atau Ctrl+C untuk berhenti." }
    }
    Write-Host "Terdaftar: $name"
    $api + @{ Authorization = "Bearer $($session.access_token)" }
}
```

4. Masuk, lalu daftarkan HP owner. Jalankan satu per satu. Selesai kalau tertulis `Terdaftar: HP owner`:

```powershell
$auth = Connect-Owner
```

```powershell
$auth = Add-OwnerFactor $auth 'HP owner'
```

   Kalau berhenti di tengah jalan (Ctrl+C), ulangi dengan nama lain, misalnya `'HP owner 2'`. Supabase masih menyimpan nama yang belum selesai dan menolaknya.

5. Daftarkan juga perangkat cadangan, karena Supabase tidak punya kode pemulihan:

```powershell
$auth = Add-OwnerFactor $auth 'Perangkat cadangan'
```

6. Tutup jendela PowerShell itu, karena kuncinya tampil di layar.

Kalau semua perangkat hilang: di dashboard, Authentication → Users, buka akunnya, **Remove MFA factors**, lalu daftarkan lagi saat itu juga.

## Storage

Foto produk dan foto bukti pembayaran disimpan di Supabase Storage lewat API Go (§9.10 `docs/architecture.md`, ADR 0002). Siapkan sekali per project, di dashboard Supabase:

1. **Storage → New bucket `products`**, dengan setelan:
   - Public bucket: **on**;
   - file size limit **6 MB**: hanya pengaman di atas batas Go (5 MiB, sekitar 5,24 MB), supaya foto yang lolos Go tidak ditolak Storage;
   - allowed MIME types `image/jpeg, image/png, image/webp`.
2. **Bucket `payment-proofs`**: setelan sama, tetapi Public bucket **off**.
3. **Project Settings → API Keys**: salin secret key (`sb_secret_…`) ke env `SUPABASE_SECRET_KEY` di server.
   - Kunci ini wajib di production.
   - Kunci ini tidak boleh sampai ke browser atau ke `web/`.
   - Selama project masih memakai kunci lama, kunci `service_role` juga diterima.

Tanpa bucket, setiap upload gagal dengan `Unavailable`, dan log ERROR menyebut "Bucket not found". Tanpa kunci, upload juga `Unavailable`. Selain foto, semua fitur lain tetap jalan.

## Database

```sh
goose -dir db/migrations postgres "$DATABASE_URL" up   # terapkan migrasi
sqlc generate                                         # setelah mengubah migrasi atau db/queries
```

Migrasi yang sudah di-merge tidak boleh diedit; tambahkan file baru. Setiap tabel baru wajib punya `tenant_id` (kecuali tabel global) dan `enable row level security`, dan integration test skema akan gagal kalau lupa.

## Quality gate

```sh
golangci-lint run
go vet -tags=integration ./...
go test -race ./...                      # unit test
go test -race -tags=integration ./...    # + integration test (butuh Docker)
sqlc diff                                # hasil sqlc sudah ter-commit
buf lint && buf format --diff --exit-code && buf breaking --against '.git#branch=main'
go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 ./...          # celah keamanan yang sudah dikenal
(cd api && npm ci && npm audit signatures && npm run typecheck)  # client TS lolos tsc strict
```

Di Windows, jalankan integration test tanpa `make` dengan `TESTCONTAINERS_RYUK_DISABLED=true` di depannya di Git Bash, atau `$env:TESTCONTAINERS_RYUK_DISABLED = 'true'` dulu di PowerShell (`make` sudah menyetelnya). Pembersih container testcontainers (Ryuk) tidak bisa menyala di Docker Desktop Windows, dan test-nya gagal setelah beberapa menit dengan pesan `reaper: … wait until ready`.

## CI

`.github/workflows/ci.yml` menjalankan semua perintah di atas pada setiap PR dan push ke `main`, dengan tiga job: `go`, `codegen`, dan `ts`. Kalau CI merah, jalankan perintah yang sama di lokal.

**Aturan merge (sejak 2026-11-17):** repo ini publik, jadi `main` dilindungi branch protection yang gratis untuk repo publik: wajib lewat PR, ketiga job wajib hijau (*Go (tidy, vet, lint, test)*, *Codegen (sqlc, buf, workflows)*, *TypeScript client*), tanpa force push dan tanpa hapus branch, dan berlaku juga untuk admin. Auto-merge menyala: PR yang auto-merge-nya dinyalakan di-merge GitHub (merge commit) begitu ketiga job hijau, lalu branch-nya dihapus. Agent menyalakannya hanya setelah review-pr di konteks bersih diposting di PR, temuan wajibnya diperbaiki, dan saran yang tidak diambil dibalas, dan hanya untuk PR yang base-nya `main` dengan ketiga check wajib terlihat di PR (`docs/sdlc.md` langkah 6–9).

**Kalau repo dijadikan private lagi:** di paket GitHub Free proteksi branch tidak berlaku untuk repo private, sehingga auto-merge akan me-merge tanpa menunggu CI. Sebelum mengubah visibilitas, matikan auto-merge di PR yang terbuka (`gh pr merge <N> --disable-auto`) dan kembali merge manual setelah ketiga job hijau, atau pindah ke paket berbayar.

Repo publik memakai runner standar GitHub Actions tanpa kuota menit. Semua budget billing tetap di-set $0, jadi pemakaian berbayar dihentikan, bukan ditagih.

## Dependency dan supply chain

Pengaman yang sudah terpasang:
- **Dependabot** membuka PR tiap Senin pagi (Go, npm, Actions; masing-masing dikelompokkan) dengan **cooldown 7 hari** (14 hari untuk versi mayor): versi baru baru diusulkan setelah berumur seminggu. Rilis dari akun maintainer yang dibajak biasanya ketahuan dan ditarik dalam hitungan jam atau hari. Update keamanan tidak ikut ditunda.
- **`api/.npmrc`** mematikan *lifecycle scripts* (`preinstall`/`postinstall`), jalur utama worm npm berjalan saat install, di laptop maupun di CI.
- **CI** memeriksa tanda tangan registry dan provenance npm (`npm audit signatures`), celah yang dikenal di kode Go (`govulncheck`), dan menjalankan action yang dikunci ke commit SHA dengan token hanya-baca dan tanpa secret.
- Modul Go tidak punya script install, dan setiap versi dikunci `go.sum` serta dicocokkan dengan checksum database publik Go.

Aturan untuk PR Dependabot:
1. **Jangan pernah aktifkan auto-merge**, juga sejak PR lain di-merge otomatis (`docs/sdlc.md` langkah 9). Agent mengerjakan langkah 3–4 di bawah dan menjalankan review-pr; Lead yang me-merge.
2. Merge hanya kalau CI hijau (dipaksa branch protection `main`).
3. Baca changelog atau release notes versi barunya.
4. Periksa diff `package-lock.json` / `go.sum`: curigai dependency baru yang tidak dijelaskan di changelog, dan paket dengan `"hasInstallScript": true`.
5. Jangan mencoba PR yang mencurigakan dengan `npm install` di laptop.

Pakai `npm ci` untuk memasang dependency; `npm install <paket>` hanya saat memang menambah dependency, dan sebutkan alasannya di PR.

**Kalau ada kabar paket yang kita pakai disusupi:** jangan merge PR-nya (atau revert kalau sudah), lalu ganti semua kredensial di mesin yang sempat memasang versi itu: token GitHub, SSH key, npm token, dan key Supabase.

Versi tool di `ci.yml` (golangci-lint, sqlc, buf, actionlint, govulncheck) dan plugin `protoc-gen-es` di `buf.gen.yaml` tidak diurus Dependabot; perbarui manual bersama tabel di atas.

Batas modul (§5) ditegakkan oleh `depguard`/`forbidigo` di `.golangci.yml` dan oleh `internal/archtest`.
