-- +goose Up
-- Staff management (M5.6, docs/architecture.md §8; docs/screens.md "Celah API"
-- 4). Staff sign in with Supabase email and password. The owner adds them
-- with an invite link, and changes or removes them in the CMS.
--
-- staff_roles stays the only thing authorization reads. staff_members is
-- what the owner sees about each staff member, and every role belongs to a
-- member, so removing the member removes their roles with it.

create table staff_members (
    tenant_id    uuid not null references tenants (id),
    auth_user_id uuid not null,
    -- The email they joined with; empty for staff added by SQL (README).
    email        text not null default '' check (email = lower(email) and char_length(email) <= 254),
    created_at   timestamptz not null,
    primary key (tenant_id, auth_user_id)
);

-- Roles granted before this table existed (the first owner, by SQL) get
-- their member, with the email left empty.
insert into staff_members (tenant_id, auth_user_id, created_at)
select tenant_id, auth_user_id, min(created_at)
from staff_roles
group by tenant_id, auth_user_id;

alter table staff_roles
    add constraint staff_roles_member_fkey foreign key (tenant_id, auth_user_id)
        references staff_members (tenant_id, auth_user_id) on delete cascade;

-- An invite is a link the owner sends: whoever signs in with its email and
-- opens it before it expires becomes staff with its role, once. Only the
-- token's SHA-256 is stored; the token itself is shown to the owner once.
create table staff_invites (
    id          uuid primary key default gen_random_uuid(),
    tenant_id   uuid not null references tenants (id),
    email       text not null check (email <> '' and email = lower(email) and char_length(email) <= 254),
    role        text not null check (role in ('owner', 'kitchen')),
    token_hash  bytea not null unique check (octet_length(token_hash) = 32),
    invited_by  uuid not null,
    created_at  timestamptz not null,
    expires_at  timestamptz not null,
    accepted_by uuid,
    accepted_at timestamptz,
    revoked_at  timestamptz,
    check (expires_at > created_at),
    check ((accepted_by is null) = (accepted_at is null)),
    check (accepted_at is null or revoked_at is null)
);

-- One open invite per email: inviting again revokes the old one first.
create unique index staff_invites_open_email_key
    on staff_invites (tenant_id, email)
    where accepted_at is null and revoked_at is null;

alter table staff_members enable row level security;
alter table staff_invites enable row level security;

-- +goose Down
drop table staff_invites;
alter table staff_roles drop constraint staff_roles_member_fkey;
drop table staff_members;
