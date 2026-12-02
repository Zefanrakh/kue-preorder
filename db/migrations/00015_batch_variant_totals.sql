-- +goose Up
-- How many of each variant a batch's orders make (M5.3, docs/screens.md
-- "Celah API" 1): the kitchen reads it as "12 donut coklat, 8 donut keju"
-- (A6). It is the input of level 1 of §11, written by the same computation
-- and transaction as batch_component_totals, so the two always agree: both
-- stay the last good result when a computation fails, and both stay what
-- the day made once the batch is done.

create table batch_variant_totals (
    tenant_id  uuid not null references tenants (id),
    batch_id   uuid not null,
    variant_id uuid not null,
    quantity   bigint not null check (quantity > 0),
    primary key (batch_id, variant_id),
    foreign key (tenant_id, batch_id) references production_batches (tenant_id, id) on delete cascade,
    foreign key (tenant_id, variant_id) references product_variants (tenant_id, id)
);

alter table batch_variant_totals enable row level security;

-- +goose Down
drop table batch_variant_totals;
