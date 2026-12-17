-- Batch aggregation (M3.1). Every statement is scoped by tenant_id.

-- name: EnsureBatch :exec
insert into production_batches (tenant_id, batch_date, created_at, updated_at)
values (sqlc.arg(tenant_id), sqlc.arg(batch_date), sqlc.arg(now), sqlc.arg(now))
on conflict (tenant_id, batch_date) do nothing;

-- name: LockTenantBatches :exec
-- Batches share one stock: computing one reads what the earlier ones claim.
-- Held until the transaction ends, this lets one computation of a tenant run
-- at a time, so none reads claims another is about to change (§11). Lock in
-- this order, always: purchase order, this, the batch's row, an ingredient's
-- stock.
select pg_advisory_xact_lock(hashtextextended('aggregation:' || sqlc.arg(tenant_id)::text, 0));

-- name: LockBatch :one
-- A computation holds its batch's row until the transaction ends, so two
-- computations of one batch take turns and the last one wins whole.
select * from production_batches
where tenant_id = sqlc.arg(tenant_id) and batch_date = sqlc.arg(batch_date)
for update;

-- name: GetBatch :one
-- Read in a transaction, the share lock keeps a computation of the batch
-- (LockBatch) from committing until it ends, so the totals and lines read
-- with it come from one computation.
select * from production_batches
where tenant_id = sqlc.arg(tenant_id) and batch_date = sqlc.arg(batch_date)
for share;

-- name: ListBatches :many
select b.id, b.batch_date, b.status, b.computed_at, b.error,
       (select count(*) from batch_requirements r where r.batch_id = b.id and r.qty_to_buy > 0)::int as items_to_buy,
       (select coalesce(sum(r.packs_to_buy * r.pack_price_idr), 0) from batch_requirements r where r.batch_id = b.id)::bigint as cost_idr
from production_batches b
where b.tenant_id = sqlc.arg(tenant_id) and b.batch_date between sqlc.arg(from_date) and sqlc.arg(to_date)
order by b.batch_date;

-- name: UpcomingBatchDates :many
-- The batches still to be made from a date on: what a recipe change affects.
select batch_date from production_batches
where tenant_id = sqlc.arg(tenant_id) and batch_date >= sqlc.arg(from_date) and status <> 'done'
order by batch_date;

-- name: MarkBatchComputed :exec
update production_batches
set computed_at = sqlc.arg(now), error = null, updated_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id);

-- name: MarkBatchFailed :exec
-- Runs after the failed computation rolled back, so the batch may not exist yet.
insert into production_batches (tenant_id, batch_date, error, created_at, updated_at)
values (sqlc.arg(tenant_id), sqlc.arg(batch_date), sqlc.arg(error), sqlc.arg(now), sqlc.arg(now))
on conflict (tenant_id, batch_date) do update set error = excluded.error, updated_at = excluded.updated_at;

-- name: DeleteVariantTotals :exec
delete from batch_variant_totals
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id);

-- name: InsertVariantTotal :exec
insert into batch_variant_totals (tenant_id, batch_id, variant_id, quantity)
values (sqlc.arg(tenant_id), sqlc.arg(batch_id), sqlc.arg(variant_id), sqlc.arg(quantity));

-- name: BatchVariantTotals :many
select * from batch_variant_totals
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id)
order by variant_id;

-- name: DeleteComponentTotals :exec
delete from batch_component_totals
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id);

-- name: InsertComponentTotal :exec
insert into batch_component_totals (tenant_id, batch_id, component_id, units)
values (sqlc.arg(tenant_id), sqlc.arg(batch_id), sqlc.arg(component_id), sqlc.arg(units));

-- name: BatchComponentTotals :many
select * from batch_component_totals
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id)
order by component_id;

-- name: BatchRequirements :many
select * from batch_requirements
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id)
order by ingredient_id;

-- name: UpsertRequirement :exec
-- A computation sets what is needed and what to buy; what was ordered and
-- the row's status belong to procurement (M4) and are left as they are.
insert into batch_requirements (tenant_id, batch_id, ingredient_id, qty_needed, qty_usable_stock, qty_to_buy,
                                supplier_id, pack_size, pack_unit, pack_price_idr, packs_to_buy, updated_at)
values (sqlc.arg(tenant_id), sqlc.arg(batch_id), sqlc.arg(ingredient_id), sqlc.arg(qty_needed), sqlc.arg(qty_usable_stock),
        sqlc.arg(qty_to_buy), sqlc.narg(supplier_id), sqlc.narg(pack_size), sqlc.narg(pack_unit), sqlc.narg(pack_price_idr),
        sqlc.narg(packs_to_buy), sqlc.arg(now))
on conflict (batch_id, ingredient_id) do update
set qty_needed = excluded.qty_needed, qty_usable_stock = excluded.qty_usable_stock, qty_to_buy = excluded.qty_to_buy,
    supplier_id = excluded.supplier_id, pack_size = excluded.pack_size, pack_unit = excluded.pack_unit,
    pack_price_idr = excluded.pack_price_idr, packs_to_buy = excluded.packs_to_buy, updated_at = excluded.updated_at;

-- name: DeleteStaleRequirements :exec
-- Drops the ingredients no longer needed that nobody has ordered yet.
delete from batch_requirements
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id) and status = 'needed'
  and not (ingredient_id = any(sqlc.arg(keep)::uuid[]));

-- name: ClaimedBefore :many
-- The stock the batches before a date count on, per ingredient: a batch
-- only gets what they left (§11, allocated by date). Done batches have
-- consumed theirs (M3.3) and claim nothing.
select r.ingredient_id, sum(r.qty_usable_stock)::bigint as claimed
from batch_requirements r
join production_batches b on b.tenant_id = r.tenant_id and b.id = r.batch_id
where r.tenant_id = sqlc.arg(tenant_id) and b.batch_date < sqlc.arg(batch_date) and b.status <> 'done'
  and r.ingredient_id = any(sqlc.arg(ingredient_ids)::uuid[]) and r.qty_usable_stock > 0
group by r.ingredient_id;

-- name: SetBatchStatus :execrows
-- Moves a batch on, only from one of the statuses given: a step already
-- taken, or one out of order, changes nothing.
update production_batches set status = sqlc.arg(status), updated_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and batch_date = sqlc.arg(batch_date)
  and status = any(sqlc.arg(from_statuses)::text[]);

-- name: OpenBatchDates :many
select batch_date from production_batches
where tenant_id = sqlc.arg(tenant_id) and status = 'open'
order by batch_date;

-- name: AddProcured :execrows
-- Procurement's side of a line (M4): what was ordered and has not arrived
-- yet, and what arrived; the status follows from them.
update batch_requirements
set qty_ordered = qty_ordered + sqlc.arg(ordered), qty_received = qty_received + sqlc.arg(received),
    status = case when qty_ordered + sqlc.arg(ordered) > 0 then 'ordered'
                  when qty_received + sqlc.arg(received) > 0 then 'received'
                  else 'needed' end,
    updated_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and batch_id = sqlc.arg(batch_id) and ingredient_id = sqlc.arg(ingredient_id);
