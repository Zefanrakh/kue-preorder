-- +goose Up
-- Photos in Supabase Storage (M5.7, docs/architecture.md §9.10; ADR 0002).
-- The owner uploads through the API, which stores the bytes and records the
-- upload here. A product's image_path and a manual payment's proof_path are
-- accepted only when they name an upload of this tenant with the fitting
-- purpose, so nobody can point them at another shop's photo or at a path
-- that was never uploaded.

create table uploads (
    tenant_id    uuid not null references tenants (id),
    -- product_photo lives in the public bucket "products"; payment_proof in
    -- the private bucket "payment-proofs".
    purpose      text not null check (purpose in ('product_photo', 'payment_proof')),
    -- The object's path in its bucket: <tenant_id>/<uuid>.<ext>, made by the
    -- server and never reused.
    path         text not null,
    -- Read from the bytes, never from the client.
    content_type text not null check (content_type in ('image/jpeg', 'image/png', 'image/webp')),
    size_bytes   integer not null check (size_bytes between 1 and 5242880),
    uploaded_by  uuid not null,
    created_at   timestamptz not null,
    primary key (tenant_id, purpose, path),
    constraint uploads_path_check check (
        path ~ ('^' || tenant_id::text || '/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(jpg|png|webp)$')
        and substring(path from '\.([a-z]+)$') = case content_type
            when 'image/jpeg' then 'jpg'
            when 'image/png' then 'png'
            else 'webp'
        end
    )
);

alter table uploads enable row level security;

-- +goose Down
drop table uploads;
