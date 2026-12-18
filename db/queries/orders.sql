-- Orders (M2.3). Every statement is scoped by tenant_id.

-- name: BatchCutoffs :many
-- The shopping cutoff of each production date from..to: the earliest own
-- cutoff among the orders counting for production (§15). The statuses come
-- from orders.Status.CountsForProduction, so the rule lives in one place.
-- The orders in except do not count: they are about to leave their day (§16).
select production_date, min(shopping_cutoff_at)::timestamptz as cutoff
from orders
where tenant_id = sqlc.arg(tenant_id)
  and production_date between sqlc.arg(from_date) and sqlc.arg(to_date)
  and status = any(sqlc.arg(statuses)::text[])
  and id <> all(sqlc.arg(except_ids)::uuid[])
group by production_date
order by production_date;

-- name: LockCustomerOrders :exec
-- Serializes one customer's checkouts until the transaction ends, so the
-- limit on unpaid orders and the idempotency check cannot race.
select pg_advisory_xact_lock(hashtextextended('orders:' || sqlc.arg(customer_id)::text, 0));

-- name: FindOrderByIdempotencyKey :one
select id from orders
where tenant_id = sqlc.arg(tenant_id) and customer_id = sqlc.arg(customer_id)
  and idempotency_key = sqlc.arg(idempotency_key);

-- name: CountCustomerOrders :one
select count(*)::int from orders
where tenant_id = sqlc.arg(tenant_id) and customer_id = sqlc.arg(customer_id) and status = sqlc.arg(status);

-- name: InsertOrder :one
-- Returns no row when the random code is already taken: the caller draws
-- another, and the transaction goes on.
insert into orders (id, tenant_id, customer_id, channel_id, code, status, payment_status, fulfillment_type,
                    pickup_at, production_start_at, production_date, shopping_cutoff_at, dp_due_at, balance_due_at,
                    subtotal_idr, tax_idr, shipping_idr, total_idr, dp_required_idr, full_payment_required,
                    terms_version, terms_accepted_at, idempotency_key, notes,
                    customer_name, customer_phone, customer_email, created_at, updated_at)
select sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(customer_id), c.id, sqlc.arg(code), sqlc.arg(status),
       sqlc.arg(payment_status), sqlc.arg(fulfillment_type), sqlc.arg(pickup_at), sqlc.arg(production_start_at),
       sqlc.arg(production_date), sqlc.arg(shopping_cutoff_at), sqlc.arg(dp_due_at), sqlc.arg(balance_due_at),
       sqlc.arg(subtotal_idr), sqlc.arg(tax_idr), sqlc.arg(shipping_idr), sqlc.arg(total_idr),
       sqlc.arg(dp_required_idr), sqlc.arg(full_payment_required), sqlc.arg(terms_version), sqlc.arg(now),
       sqlc.arg(idempotency_key), sqlc.arg(notes), sqlc.arg(customer_name), sqlc.arg(customer_phone),
       sqlc.narg(customer_email), sqlc.arg(now), sqlc.arg(now)
from channels c
where c.tenant_id = sqlc.arg(tenant_id) and c.key = sqlc.arg(channel_key)
on conflict (tenant_id, code) do nothing
returning id;

-- name: InsertOrderItem :exec
insert into order_items (tenant_id, order_id, variant_id, product_name, variant_name, quantity,
                         unit_price_idr, production_minutes, min_notice_hours)
values (sqlc.arg(tenant_id), sqlc.arg(order_id), sqlc.arg(variant_id), sqlc.arg(product_name),
        sqlc.arg(variant_name), sqlc.arg(quantity), sqlc.arg(unit_price_idr), sqlc.arg(production_minutes),
        sqlc.arg(min_notice_hours));

-- name: GetOrder :one
select * from orders
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id);

-- name: GetCustomerOrderByCode :one
select * from orders
where tenant_id = sqlc.arg(tenant_id) and customer_id = sqlc.arg(customer_id) and code = sqlc.arg(code);

-- name: OrderItems :many
select * from order_items
where tenant_id = sqlc.arg(tenant_id) and order_id = sqlc.arg(order_id)
order by product_name, variant_name, id;

-- name: ListCustomerOrders :many
-- A customer's orders, newest first, with what the list shows of the items.
select o.id, o.code, o.status, o.payment_status, o.pickup_at, o.total_idr, o.created_at,
       (select count(*) from order_items i where i.order_id = o.id)::int as item_count,
       coalesce((select i.product_name || ' ' || i.variant_name from order_items i
                 where i.order_id = o.id order by i.product_name, i.variant_name, i.id limit 1), '')::text as first_item
from orders o
where o.tenant_id = sqlc.arg(tenant_id) and o.customer_id = sqlc.arg(customer_id)
order by o.created_at desc, o.id
limit sqlc.arg(max_rows);

-- name: ActiveOrderDays :many
-- The production and pickup days (Asia/Jakarta) of the orders in statuses
-- that touch from..to: what keeps a closed day on hold (§15).
select id, production_date, (pickup_at at time zone 'Asia/Jakarta')::date as pickup_date
from orders
where tenant_id = sqlc.arg(tenant_id)
  and status = any(sqlc.arg(statuses)::text[])
  and (production_date between sqlc.arg(from_date) and sqlc.arg(to_date)
       or (pickup_at at time zone 'Asia/Jakarta')::date between sqlc.arg(from_date) and sqlc.arg(to_date));

-- name: LockOrderByCode :one
-- Staff actions on an order hold its row until the transaction ends, so two
-- people acting on it at once take turns.
select * from orders
where tenant_id = sqlc.arg(tenant_id) and code = sqlc.arg(code)
for update;

-- name: GetOrderByCode :one
select * from orders
where tenant_id = sqlc.arg(tenant_id) and code = sqlc.arg(code);

-- name: UpdateOrderStatus :exec
update orders
set status = sqlc.arg(status), payment_status = sqlc.arg(payment_status), updated_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id);

-- name: ListStaffOrders :many
-- The kitchen's and the owner's list: orders produced from..to, in any of
-- statuses (all when empty), matching query by code, phone, or name.
select o.id, o.code, o.status, o.payment_status, o.pickup_at, o.production_date, o.total_idr,
       o.customer_name, o.customer_phone, o.created_at,
       (select count(*) from order_items i where i.order_id = o.id)::int as item_count,
       coalesce((select i.product_name || ' ' || i.variant_name from order_items i
                 where i.order_id = o.id order by i.product_name, i.variant_name, i.id limit 1), '')::text as first_item
from orders o
where o.tenant_id = sqlc.arg(tenant_id)
  and o.production_date between sqlc.arg(from_date) and sqlc.arg(to_date)
  and (cardinality(sqlc.arg(statuses)::text[]) = 0 or o.status = any(sqlc.arg(statuses)::text[]))
  and (sqlc.arg(query)::text = ''
       or o.code = upper(sqlc.arg(query)::text)
       or o.customer_phone like '%' || sqlc.arg(query)::text || '%'
       or o.customer_name ilike '%' || sqlc.arg(query)::text || '%')
order by o.pickup_at, o.code
limit sqlc.arg(max_rows);

-- name: LockOrder :one
select * from orders
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id)
for update;

-- name: OrdersPastDPDue :many
-- Orders still in status with payment_status whose DP deadline is at or
-- before `before`, oldest deadline first: what the worker expires (§14).
select id from orders
where tenant_id = sqlc.arg(tenant_id) and status = sqlc.arg(status) and payment_status = sqlc.arg(payment_status)
  and dp_due_at <= sqlc.arg(before)
order by dp_due_at, id
limit sqlc.arg(max_rows);

-- name: OrdersPastBalanceDue :many
-- The same for the balance deadline: what the worker forfeits (§14).
select id from orders
where tenant_id = sqlc.arg(tenant_id) and status = sqlc.arg(status) and payment_status = sqlc.arg(payment_status)
  and balance_due_at <= sqlc.arg(before)
order by balance_due_at, id
limit sqlc.arg(max_rows);

-- name: CommittedItems :many
-- What a batch makes (§11): the variants and summed quantities of the orders
-- produced on a date whose status and payment status count for production.
select i.variant_id, sum(i.quantity)::bigint as quantity
from order_items i
join orders o on o.tenant_id = i.tenant_id and o.id = i.order_id
where o.tenant_id = sqlc.arg(tenant_id) and o.production_date = sqlc.arg(production_date)
  and o.status = any(sqlc.arg(statuses)::text[]) and o.payment_status = any(sqlc.arg(payment_statuses)::text[])
group by i.variant_id
order by i.variant_id;

-- name: InsertRescheduleRequest :one
-- Returns no row when the key was used before: the caller reads what that
-- request did.
insert into reschedule_requests (id, tenant_id, idempotency_key, request, shift_days, new_date, reason_code, reason_text, created_by, created_at)
values (sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(idempotency_key), sqlc.arg(request), sqlc.narg(shift_days), sqlc.narg(new_date),
        sqlc.arg(reason_code), sqlc.arg(reason_text), sqlc.arg(created_by), sqlc.arg(now))
on conflict (tenant_id, idempotency_key) do nothing
returning id;

-- name: GetRescheduleRequest :one
select id, request from reschedule_requests
where tenant_id = sqlc.arg(tenant_id) and idempotency_key = sqlc.arg(idempotency_key);

-- name: ListOrderReschedules :many
-- What a request moved, by the old pickup time.
select o.id, o.code, o.customer_id, o.customer_name, o.customer_phone, o.status, r.old_pickup_at, r.new_pickup_at,
       r.old_production_date, r.new_production_date
from order_reschedules r
join orders o on o.tenant_id = r.tenant_id and o.id = r.order_id
where r.tenant_id = sqlc.arg(tenant_id) and r.request_id = sqlc.arg(request_id)
order by r.old_pickup_at, o.code;

-- name: UpdateOrderSchedule :exec
-- The schedule locked at checkout changes only when the shop moves the
-- order (§16). The DP deadline stays.
update orders
set pickup_at = sqlc.arg(pickup_at), production_start_at = sqlc.arg(production_start_at),
    production_date = sqlc.arg(production_date), shopping_cutoff_at = sqlc.arg(shopping_cutoff_at),
    balance_due_at = sqlc.arg(balance_due_at), updated_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id);

-- name: SupersedeOrderReschedules :exec
-- A new move asks the customer again; the unanswered one no longer counts.
update order_reschedules
set customer_response = 'superseded', responded_at = sqlc.arg(now)::timestamptz
where tenant_id = sqlc.arg(tenant_id) and order_id = sqlc.arg(order_id) and customer_response = 'pending';

-- name: InsertOrderReschedule :exec
insert into order_reschedules (tenant_id, request_id, order_id, old_pickup_at, new_pickup_at, old_production_date, new_production_date)
values (sqlc.arg(tenant_id), sqlc.arg(request_id), sqlc.arg(order_id), sqlc.arg(old_pickup_at), sqlc.arg(new_pickup_at),
        sqlc.arg(old_production_date), sqlc.arg(new_production_date));

-- name: LatestOrderReschedule :one
-- The move that counts for an order: the last one, whose answer the shop
-- waits for or has.
select r.id, r.old_pickup_at, r.new_pickup_at, r.customer_response, r.respond_by, r.responded_at, q.reason_code, q.reason_text
from order_reschedules r
join reschedule_requests q on q.tenant_id = r.tenant_id and q.id = r.request_id
where r.tenant_id = sqlc.arg(tenant_id) and r.order_id = sqlc.arg(order_id) and r.customer_response <> 'superseded'
order by q.created_at desc, r.id desc
limit 1;

-- name: AnswerOrderReschedule :execrows
update order_reschedules
set customer_response = sqlc.arg(customer_response), responded_at = sqlc.arg(now)::timestamptz
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id) and customer_response = 'pending';

-- name: NotifyOrderReschedule :one
-- The first time the customer is told, their time to answer starts; told
-- again, it stays.
update order_reschedules
set notified_at = coalesce(notified_at, sqlc.arg(now)::timestamptz),
    respond_by = coalesce(respond_by, sqlc.arg(respond_by)::timestamptz)
where tenant_id = sqlc.arg(tenant_id) and id = sqlc.arg(id) and customer_response = 'pending'
returning respond_by::timestamptz;

-- name: AcceptUnanswered :many
-- Moves nobody answered in time count as accepted (§16), unless the order
-- ended meanwhile. Oldest deadline first. The order's row is locked as every
-- change to an order locks it; one held by someone else right now is left
-- for the next sweep.
with due as (
    select r.id
    from order_reschedules r
    join orders o on o.tenant_id = r.tenant_id and o.id = r.order_id
    where r.tenant_id = sqlc.arg(tenant_id) and r.customer_response = 'pending'
      and r.respond_by <= sqlc.arg(now)::timestamptz and o.status = any(sqlc.arg(statuses)::text[])
    order by r.respond_by, r.id
    limit sqlc.arg(max_rows)
    for update of o, r skip locked
)
update order_reschedules r
set customer_response = 'auto_accepted', responded_at = sqlc.arg(now)::timestamptz
from due
where r.id = due.id
returning r.order_id;
