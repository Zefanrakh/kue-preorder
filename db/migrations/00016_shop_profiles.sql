-- +goose Up
-- The shop's profile for the storefront (M5.5, docs/screens.md "Celah API"
-- 3): its story on the home page, where customers pick up, a map link, and
-- the WhatsApp number they reach it at. One row per tenant, written by the
-- owner in the CMS; a shop without one shows an empty profile. The catalog
-- service validates every field; these checks are the last guard.

create table shop_profiles (
    tenant_id      uuid primary key references tenants (id),
    story          text not null default '' check (char_length(story) <= 1000),
    address        text not null default '' check (char_length(address) <= 300),
    maps_url       text not null default ''
                   check (maps_url = '' or (maps_url like 'https://%' and char_length(maps_url) <= 500)),
    whatsapp_phone text not null default ''
                   check (whatsapp_phone = '' or whatsapp_phone ~ '^\+[1-9][0-9]{6,14}$'), -- E.164
    created_at     timestamptz not null,
    updated_at     timestamptz not null
);

alter table shop_profiles enable row level security;

-- +goose Down
drop table shop_profiles;
