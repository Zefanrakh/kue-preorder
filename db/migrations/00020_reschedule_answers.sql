-- +goose Up
-- The customer's answer to a move, and money the shop owes back
-- (docs/architecture.md §9.8, §16, ADR 0004).

-- The time to answer runs from when the customer is told, not from the move:
-- null until then, and nobody's silence counts before.
alter table order_reschedules alter column respond_by drop not null;

-- A declined move leaves one refund to transfer: a pending payment of kind
-- refund, paid once the owner has sent the money.
create unique index payments_refund_owed_key on payments (tenant_id, order_id) where kind = 'refund' and status = 'pending';

-- +goose Down
drop index payments_refund_owed_key;
update order_reschedules r
set respond_by = q.created_at + interval '12 hours'
from reschedule_requests q
where q.tenant_id = r.tenant_id and q.id = r.request_id and r.respond_by is null;
alter table order_reschedules alter column respond_by set not null;
