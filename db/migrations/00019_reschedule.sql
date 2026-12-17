-- +goose Up
-- Moving orders to a later day at the shop's request (docs/architecture.md
-- §9.6, §16): one reschedule_requests row per action of the owner, one
-- order_reschedules row per order it moved, with the customer's answer.

create table reschedule_requests (
    id              uuid primary key,
    tenant_id       uuid not null references tenants (id),
    -- A repeated request with the same key moves nothing twice; it must be
    -- the same request, kept here as canonical JSON.
    idempotency_key uuid not null,
    request         text not null,
    -- Either every order moves by some days, or all of them to one date.
    -- Each keeps its time of day.
    shift_days      int check (shift_days between 1 and 60),
    new_date        date,
    reason_code     text not null check (reason_code in ('shop_closed', 'ingredients', 'equipment', 'illness', 'other')),
    reason_text     text not null default '' check (char_length(reason_text) <= 300),
    created_by      uuid not null,                   -- Supabase Auth user id
    created_at      timestamptz not null,
    unique (tenant_id, id),
    unique (tenant_id, idempotency_key),
    check ((shift_days is null) <> (new_date is null)),
    check (reason_code <> 'other' or btrim(reason_text) <> '')
);

create table order_reschedules (
    id                  uuid primary key default gen_random_uuid(),
    tenant_id           uuid not null references tenants (id),
    request_id          uuid not null,
    order_id            uuid not null,
    old_pickup_at       timestamptz not null,
    new_pickup_at       timestamptz not null,
    old_production_date date not null,               -- Asia/Jakarta
    new_production_date date not null,
    -- superseded: the shop moved the order again before the customer answered.
    customer_response   text not null default 'pending'
                        check (customer_response in ('pending', 'accepted', 'declined', 'auto_accepted', 'superseded')),
    -- No answer by then counts as accepted.
    respond_by          timestamptz not null,
    responded_at        timestamptz,
    unique (request_id, order_id),
    -- Only later: an earlier day could put the balance deadline in the past.
    check (new_pickup_at > old_pickup_at and new_production_date > old_production_date),
    check ((customer_response = 'pending') = (responded_at is null)),
    foreign key (tenant_id, request_id) references reschedule_requests (tenant_id, id),
    foreign key (tenant_id, order_id) references orders (tenant_id, id)
);

-- An order waits for at most one answer, and the worker looks for the
-- answers that are due.
create unique index order_reschedules_pending_key on order_reschedules (tenant_id, order_id) where customer_response = 'pending';
create index order_reschedules_respond_by_idx on order_reschedules (tenant_id, respond_by) where customer_response = 'pending';

alter table reschedule_requests enable row level security;
alter table order_reschedules enable row level security;

-- +goose Down
drop table order_reschedules;
drop table reschedule_requests;
