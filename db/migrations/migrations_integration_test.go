//go:build integration

package migrations_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zefanrakh/kue-preorder/internal/platform/db"
	"github.com/Zefanrakh/kue-preorder/internal/platform/db/dbtest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// Tables that are not owned by a tenant.
var globalTables = []string{
	"goose_db_version", // goose's bookkeeping
	"tenants",          // the tenants themselves
	"webhook_events",   // providers deliver events before the tenant is known (§9.1)
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func TestMigrations_UpDownUp(t *testing.T) {
	migrator, err := db.NewMigrator(dbtest.NewEmptyURL(t))
	if err != nil {
		t.Fatalf("NewMigrator() error = %v", err)
	}
	defer migrator.Close()
	ctx := t.Context()
	sources := migrator.ListSources()
	latest := sources[len(sources)-1].Version

	if _, err := migrator.Up(ctx); err != nil {
		t.Fatalf("first Up() error = %v", err)
	}
	down, err := migrator.DownTo(ctx, 0)
	if err != nil {
		t.Fatalf("DownTo(0) error = %v", err)
	}
	if len(down) != len(sources) {
		t.Errorf("DownTo(0) rolled back %d migrations, want %d", len(down), len(sources))
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatalf("second Up() error = %v", err)
	}
	if got, err := migrator.GetDBVersion(ctx); err != nil || got != latest {
		t.Errorf("GetDBVersion() = %d, %v; want %d", got, err, latest)
	}
}

func TestSchema_EveryTenantTableHasTenantID(t *testing.T) {
	d := dbtest.New(t)
	rows, err := d.Pool().Query(t.Context(), `
		select c.relname,
		       a.attname is not null,
		       coalesce(format_type(a.atttypid, a.atttypmod) = 'uuid', false),
		       coalesce(a.attnotnull, false),
		       exists (
		           select 1 from pg_constraint k
		           where k.conrelid = c.oid
		             and k.contype = 'f'
		             and k.confrelid = 'public.tenants'::regclass
		             and k.conkey = array[a.attnum]
		       )
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_attribute a
		       on a.attrelid = c.oid and a.attname = 'tenant_id' and not a.attisdropped
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		order by c.relname`)
	if err != nil {
		t.Fatalf("query catalog: %v", err)
	}
	defer rows.Close()

	checked := 0
	for rows.Next() {
		var (
			table                                   string
			hasColumn, isUUID, notNull, refsTenants bool
		)
		if err := rows.Scan(&table, &hasColumn, &isUUID, &notNull, &refsTenants); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if slices.Contains(globalTables, table) {
			continue
		}
		checked++
		switch {
		case !hasColumn:
			t.Errorf("%s has no tenant_id column", table)
		case !isUUID || !notNull:
			t.Errorf("%s.tenant_id must be uuid not null", table)
		case !refsTenants:
			t.Errorf("%s.tenant_id has no foreign key to tenants(id)", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if checked == 0 {
		t.Fatal("no tenant-owned tables found; the catalog query is wrong")
	}
}

func TestSchema_EveryTableHasRLSEnabled(t *testing.T) {
	d := dbtest.New(t)
	rows, err := d.Pool().Query(t.Context(), `
		select c.relname, c.relrowsecurity
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		order by c.relname`)
	if err != nil {
		t.Fatalf("query catalog: %v", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var (
			table string
			rls   bool
		)
		if err := rows.Scan(&table, &rls); err != nil {
			t.Fatalf("scan: %v", err)
		}
		tables = append(tables, table)
		if !rls {
			t.Errorf("%s has row level security disabled; the Supabase Data API would expose it", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if !slices.Contains(tables, "goose_db_version") {
		t.Errorf("tables = %v, want goose_db_version included", tables)
	}
}

func TestSeed_DefaultTenantExists(t *testing.T) {
	d := dbtest.New(t)

	var name string
	err := d.Pool().QueryRow(t.Context(), "select name from tenants where id = $1", dbtest.DefaultTenantID).Scan(&name)
	if err != nil {
		t.Fatalf("select default tenant: %v", err)
	}
	if name == "" {
		t.Error("default tenant has an empty name")
	}
}

func TestWebhookEvents_RejectsDuplicateProviderEvent(t *testing.T) {
	d := dbtest.New(t)
	insert := "insert into webhook_events (provider, event_id, received_at) values ($1, $2, $3)"
	at := time.Date(2026, 9, 24, 3, 0, 0, 0, time.UTC)

	if _, err := d.Pool().Exec(t.Context(), insert, "xendit", "evt_1", at); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if _, err := d.Pool().Exec(t.Context(), insert, "biteship", "evt_1", at); err != nil {
		t.Errorf("same event id from another provider: %v, want accepted", err)
	}

	_, err := d.Pool().Exec(t.Context(), insert, "xendit", "evt_1", at.Add(time.Minute))
	if code := pgCode(err); code != "23505" { // unique_violation
		t.Errorf("duplicate delivery error = %v (code %q), want unique_violation", err, code)
	}
}

// 00017 gives each user who already had a role (the first owner, added by
// SQL) a staff member, so the new foreign key holds for existing rows.
func TestMigration17_GivesExistingRolesAMember(t *testing.T) {
	url := dbtest.NewEmptyURL(t)
	migrator, err := db.NewMigrator(url)
	if err != nil {
		t.Fatalf("NewMigrator() error = %v", err)
	}
	defer migrator.Close()
	ctx := t.Context()
	if _, err := migrator.UpTo(ctx, 16); err != nil {
		t.Fatalf("UpTo(16) error = %v", err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	first := time.Date(2026, 9, 24, 3, 0, 0, 0, time.UTC)
	both, kitchen := uuid.New(), uuid.New()
	grants := []struct {
		user uuid.UUID
		role string
		at   time.Time
	}{
		{both, "owner", first.Add(time.Hour)},
		{both, "kitchen", first},
		{kitchen, "kitchen", first.Add(2 * time.Hour)},
	}
	for _, g := range grants {
		if _, err := conn.Exec(ctx, "insert into staff_roles (tenant_id, auth_user_id, role, created_at) values ($1, $2, $3, $4)",
			dbtest.DefaultTenantID, g.user, g.role, g.at); err != nil {
			t.Fatalf("grant %s: %v", g.role, err)
		}
	}

	if _, err := migrator.UpTo(ctx, 17); err != nil {
		t.Fatalf("UpTo(17) error = %v", err)
	}

	for user, since := range map[uuid.UUID]time.Time{both: first, kitchen: first.Add(2 * time.Hour)} {
		var email string
		var got time.Time
		if err := conn.QueryRow(ctx, "select email, created_at from staff_members where tenant_id = $1 and auth_user_id = $2",
			dbtest.DefaultTenantID, user).Scan(&email, &got); err != nil {
			t.Fatalf("member %s: %v", user, err)
		}
		if email != "" || !got.Equal(since) {
			t.Errorf("member %s = %q since %s, want no email, since their first role at %s", user, email, got, since)
		}
	}
	var roles int
	if err := conn.QueryRow(ctx, "select count(*) from staff_roles").Scan(&roles); err != nil || roles != len(grants) {
		t.Errorf("roles after migrating = %d, %v; want all %d kept", roles, err, len(grants))
	}
}

// A lot received from a purchase order before 00022 gets the date of the
// batch its order was for; a manual lot gets none (#92).
func TestMigration22_LotsRememberTheirBatch(t *testing.T) {
	url := dbtest.NewEmptyURL(t)
	migrator, err := db.NewMigrator(url)
	if err != nil {
		t.Fatalf("NewMigrator() error = %v", err)
	}
	defer migrator.Close()
	ctx := t.Context()
	if _, err := migrator.UpTo(ctx, 21); err != nil {
		t.Fatalf("UpTo(21) error = %v", err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	tenant, at, user := dbtest.DefaultTenantID, time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC), uuid.New()
	var ingredient, batch, order, item, ordered, manual uuid.UUID
	steps := []struct {
		sql  string
		args []any
		into *uuid.UUID
	}{
		{"insert into ingredients (tenant_id, name, base_unit, leftover_policy) values ($1, 'Krim segar', 'ml', 'never') returning id", []any{tenant}, &ingredient},
		{"insert into production_batches (tenant_id, batch_date, created_at, updated_at) values ($1, '2026-10-08', $2, $2) returning id", []any{tenant, at}, &batch},
		{"insert into procurement_orders (tenant_id, batch_id, batch_date, adapter_key, created_by, created_at, updated_at) values ($1, $2, '2026-10-08', 'manual', $3, $4, $4) returning id", []any{tenant, &batch, user, at}, &order},
		{"insert into procurement_order_items (tenant_id, order_id, ingredient_id, qty) values ($1, $2, $3, 500) returning id", []any{tenant, &order, &ingredient}, &item},
		{"insert into stock_lots (tenant_id, ingredient_id, received_at, source, procurement_item_id, created_by, created_at, updated_at) values ($1, $2, $3, 'procurement', $4, $5, $3, $3) returning id", []any{tenant, &ingredient, at, &item, user}, &ordered},
		{"insert into stock_lots (tenant_id, ingredient_id, received_at, source, created_by, created_at, updated_at) values ($1, $2, $3, 'manual', $4, $3, $3) returning id", []any{tenant, &ingredient, at, user}, &manual},
	}
	for _, s := range steps {
		args := make([]any, len(s.args))
		for i, a := range s.args {
			if p, ok := a.(*uuid.UUID); ok {
				a = *p
			}
			args[i] = a
		}
		if err := conn.QueryRow(ctx, s.sql, args...).Scan(s.into); err != nil {
			t.Fatalf("%s: %v", s.sql, err)
		}
	}

	if _, err := migrator.UpTo(ctx, 22); err != nil {
		t.Fatalf("UpTo(22) error = %v", err)
	}

	dates := map[uuid.UUID]*string{}
	for _, id := range []uuid.UUID{ordered, manual} {
		var d *string
		if err := conn.QueryRow(ctx, "select batch_date::text from stock_lots where id = $1", id).Scan(&d); err != nil {
			t.Fatal(err)
		}
		dates[id] = d
	}
	if d := dates[ordered]; d == nil || *d != "2026-10-08" {
		t.Errorf("ordered lot's batch_date = %v, want 2026-10-08", d)
	}
	if d := dates[manual]; d != nil {
		t.Errorf("manual lot's batch_date = %s, want none", *d)
	}
	if _, err := conn.Exec(ctx, "update stock_lots set batch_date = '2026-10-09' where id = $1", manual); err == nil {
		t.Error("a manual lot took a batch date")
	}
	if _, err := conn.Exec(ctx, "update stock_lots set batch_date = null where id = $1", ordered); err == nil {
		t.Error("a procurement lot lost its batch date")
	}
}

// An upload is deleted only after it was marked unreferenced, and purged
// only after it was deleted (#96).
func TestMigration23_CleanupMarksInOrder(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	tenant := dbtest.DefaultTenantID
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	insert := func(since, deleted, purged *time.Time) error {
		_, err := d.Pool().Exec(ctx, `insert into uploads (tenant_id, purpose, path, content_type, size_bytes, uploaded_by, created_at,
			unreferenced_since, deleted_at, purged_at) values ($1, 'product_photo', $2, 'image/jpeg', 10, $3, $4, $5, $6, $7)`,
			tenant, tenant.String()+"/"+uuid.NewString()+".jpg", uuid.New(), at, since, deleted, purged)
		return err
	}
	if err := insert(&at, &at, &at); err != nil {
		t.Fatalf("marked, deleted, purged: %v", err)
	}
	if err := insert(nil, &at, nil); err == nil {
		t.Error("an upload was deleted without a mark")
	}
	if err := insert(&at, nil, &at); err == nil {
		t.Error("an upload was purged without being deleted")
	}
}

// A shop that changed its schedule settings before 00024 gets the 12 hours
// to answer a move it had before (#99).
func TestMigration24_KeepsTwelveHoursToAnswer(t *testing.T) {
	url := dbtest.NewEmptyURL(t)
	migrator, err := db.NewMigrator(url)
	if err != nil {
		t.Fatalf("NewMigrator() error = %v", err)
	}
	defer migrator.Close()
	ctx := t.Context()
	if _, err := migrator.UpTo(ctx, 23); err != nil {
		t.Fatalf("UpTo(23) error = %v", err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `insert into schedule_settings (tenant_id, shopping_buffer_hours, pickup_window_start, pickup_window_end, updated_at)
		values ($1, 8, '08:00', '16:00', now())`, dbtest.DefaultTenantID); err != nil {
		t.Fatal(err)
	}

	if _, err := migrator.UpTo(ctx, 24); err != nil {
		t.Fatalf("UpTo(24) error = %v", err)
	}

	var hours int
	if err := conn.QueryRow(ctx, "select reschedule_answer_hours from schedule_settings where tenant_id = $1", dbtest.DefaultTenantID).Scan(&hours); err != nil || hours != 12 {
		t.Errorf("hours to answer = %d, %v; want 12", hours, err)
	}
	for _, bad := range []int{0, 73} {
		if _, err := conn.Exec(ctx, "update schedule_settings set reschedule_answer_hours = $1", bad); err == nil {
			t.Errorf("%d hours to answer were stored", bad)
		}
	}
}
