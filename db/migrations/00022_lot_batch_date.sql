-- +goose Up
-- A lot received from a purchase order remembers the production date it was
-- ordered for (#92). An ingredient always bought fresh (leftover_policy
-- never) counts for that batch alone, and for no other day (§12).
alter table stock_lots add column batch_date date;

update stock_lots l
set batch_date = o.batch_date
from procurement_order_items i
join procurement_orders o on o.tenant_id = i.tenant_id and o.id = i.order_id
where i.tenant_id = l.tenant_id and i.id = l.procurement_item_id;

alter table stock_lots
    add constraint stock_lots_batch_date_procurement check ((batch_date is not null) = (procurement_item_id is not null));

-- +goose Down
alter table stock_lots
    drop constraint stock_lots_batch_date_procurement,
    drop column batch_date;
