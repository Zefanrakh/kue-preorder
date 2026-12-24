-- name: ListTenants :many
-- Single-tenant mode resolves its tenant by listing at most a few rows. This is
-- the only identity query not scoped by tenant_id.
select id, name, created_at
from tenants
order by created_at, id
limit sqlc.arg(max_rows);

-- name: ListStaffRoles :many
select role
from staff_roles
where tenant_id = sqlc.arg(tenant_id)
  and auth_user_id = sqlc.arg(auth_user_id)
order by role;

-- name: GrantStaffRole :exec
insert into staff_roles (tenant_id, auth_user_id, role, created_at)
values (sqlc.arg(tenant_id), sqlc.arg(auth_user_id), sqlc.arg(role), sqlc.arg(created_at))
on conflict (tenant_id, auth_user_id, role) do nothing;

-- name: GetCustomerByAuthUser :one
select id, tenant_id, auth_user_id, name, email, phone, created_at
from customers
where tenant_id = sqlc.arg(tenant_id)
  and auth_user_id = sqlc.arg(auth_user_id)::uuid;

-- name: CreateCustomer :one
insert into customers (tenant_id, auth_user_id, name, email, phone, created_at)
values (
    sqlc.arg(tenant_id),
    sqlc.narg(auth_user_id),
    sqlc.arg(name),
    sqlc.narg(email),
    sqlc.narg(phone),
    sqlc.arg(created_at)
)
returning id, tenant_id, auth_user_id, name, email, phone, created_at;

-- name: UpsertCustomer :one
-- A signed-in customer has one record per tenant. The phone comes from the
-- verified token; the name and email from the latest checkout.
insert into customers (tenant_id, auth_user_id, name, email, phone, created_at)
values (sqlc.arg(tenant_id), sqlc.arg(auth_user_id), sqlc.arg(name), sqlc.narg(email), sqlc.arg(phone), sqlc.arg(created_at))
on conflict (tenant_id, auth_user_id) where auth_user_id is not null
do update set name = excluded.name, email = excluded.email, phone = excluded.phone
returning id, name, email, phone;

-- Staff management (M5.6, docs/architecture.md §8). Every change runs in one
-- transaction under LockStaff.

-- name: LockStaff :exec
-- Serializes staff changes in a tenant, so the last-owner check sees every
-- other change: two owners cannot remove each other at once.
select pg_advisory_xact_lock(hashtextextended('staff:' || sqlc.arg(tenant_id)::text, 0));

-- name: AddStaffMember :exec
insert into staff_members (tenant_id, auth_user_id, email, created_at)
values (sqlc.arg(tenant_id), sqlc.arg(auth_user_id), sqlc.arg(email), sqlc.arg(created_at));

-- name: ListStaffMembers :many
select m.auth_user_id, m.email, m.created_at,
       coalesce(array_agg(r.role order by r.role) filter (where r.role is not null), '{}')::text[] as roles
from staff_members m
left join staff_roles r on r.tenant_id = m.tenant_id and r.auth_user_id = m.auth_user_id
where m.tenant_id = sqlc.arg(tenant_id)
group by m.auth_user_id, m.email, m.created_at
order by m.created_at, m.auth_user_id;

-- name: GetStaffMember :one
select m.auth_user_id, m.email, m.created_at,
       coalesce(array_agg(r.role order by r.role) filter (where r.role is not null), '{}')::text[] as roles
from staff_members m
left join staff_roles r on r.tenant_id = m.tenant_id and r.auth_user_id = m.auth_user_id
where m.tenant_id = sqlc.arg(tenant_id)
  and m.auth_user_id = sqlc.arg(auth_user_id)
group by m.auth_user_id, m.email, m.created_at;

-- name: StaffEmailTaken :one
select exists (
    select 1 from staff_members
    where tenant_id = sqlc.arg(tenant_id) and email = sqlc.arg(email)
);

-- name: CountOtherOwners :one
select count(*)
from staff_roles
where tenant_id = sqlc.arg(tenant_id)
  and role = 'owner'
  and auth_user_id <> sqlc.arg(auth_user_id);

-- name: ClearStaffRoles :exec
delete from staff_roles
where tenant_id = sqlc.arg(tenant_id)
  and auth_user_id = sqlc.arg(auth_user_id);

-- name: RemoveStaffMember :execrows
-- Its roles go with it (on delete cascade).
delete from staff_members
where tenant_id = sqlc.arg(tenant_id)
  and auth_user_id = sqlc.arg(auth_user_id);

-- name: CreateStaffInvite :one
insert into staff_invites (tenant_id, email, role, token_hash, invited_by, created_at, expires_at)
values (
    sqlc.arg(tenant_id), sqlc.arg(email), sqlc.arg(role), sqlc.arg(token_hash),
    sqlc.arg(invited_by), sqlc.arg(created_at), sqlc.arg(expires_at)
)
returning *;

-- name: RevokeOpenStaffInvites :many
-- Closes the email's open invites, expired ones too, before a new one.
update staff_invites
set revoked_at = sqlc.arg(revoked_at)
where tenant_id = sqlc.arg(tenant_id)
  and email = sqlc.arg(email)
  and accepted_at is null
  and revoked_at is null
returning *;

-- name: RevokeStaffInvite :one
update staff_invites
set revoked_at = sqlc.arg(revoked_at)
where tenant_id = sqlc.arg(tenant_id)
  and id = sqlc.arg(id)
  and accepted_at is null
  and revoked_at is null
returning *;

-- name: ListOpenStaffInvites :many
select *
from staff_invites
where tenant_id = sqlc.arg(tenant_id)
  and accepted_at is null
  and revoked_at is null
  and expires_at > sqlc.arg(now)
order by created_at, id;

-- name: GetStaffInviteByToken :one
select *
from staff_invites
where tenant_id = sqlc.arg(tenant_id)
  and token_hash = sqlc.arg(token_hash);

-- name: MarkStaffInviteAccepted :execrows
update staff_invites
set accepted_by = sqlc.arg(accepted_by), accepted_at = sqlc.arg(accepted_at)
where tenant_id = sqlc.arg(tenant_id)
  and id = sqlc.arg(id)
  and accepted_at is null
  and revoked_at is null;

-- name: RevokeStaffInvitesBy :many
-- Closes the open invites a staff member made, when they may no longer invite.
update staff_invites
set revoked_at = sqlc.arg(revoked_at)
where tenant_id = sqlc.arg(tenant_id)
  and invited_by = sqlc.arg(invited_by)
  and accepted_at is null
  and revoked_at is null
returning *;
