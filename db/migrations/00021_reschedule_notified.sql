-- +goose Up
-- When the customer was told of a move (docs/architecture.md §16). Their
-- 12 hours to answer start then; respond_by is set with it.
alter table order_reschedules add column notified_at timestamptz;
-- Deadlines written before 00020 (M6.1) were never told to anyone.
update order_reschedules set respond_by = null where notified_at is null;
alter table order_reschedules add constraint order_reschedules_told_check
    check ((notified_at is null) = (respond_by is null));

-- +goose Down
alter table order_reschedules drop constraint order_reschedules_told_check;
alter table order_reschedules drop column notified_at;
