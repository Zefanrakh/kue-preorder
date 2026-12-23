-- +goose Up
-- Unused photos are deleted from Storage (#96, docs/architecture.md §9.10,
-- ADR 0005). An upload nothing points at any more is marked when the daily
-- cleanup first finds it so, and deleted once it has stayed so for a week:
-- an upload never used, or a product photo after it was replaced.
alter table uploads
    -- The first cleanup that found no product image_path and no payment
    -- proof_path naming it; null while something does.
    add column unreferenced_since timestamptz,
    -- No longer usable: other modules refuse the path, and its object is to
    -- be deleted from Storage (outbox media.upload.deleted).
    add column deleted_at timestamptz,
    -- The object is gone from Storage.
    add column purged_at timestamptz,
    add constraint uploads_deleted_check check (deleted_at is null or unreferenced_since is not null),
    add constraint uploads_purged_check check (purged_at is null or deleted_at is not null);

-- +goose Down
alter table uploads
    drop constraint uploads_purged_check,
    drop constraint uploads_deleted_check,
    drop column purged_at,
    drop column deleted_at,
    drop column unreferenced_since;
