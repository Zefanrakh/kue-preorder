-- name: AddUpload :exec
-- Records a photo the owner uploaded (internal/media).
insert into uploads (tenant_id, purpose, path, content_type, size_bytes, uploaded_by, created_at)
values (sqlc.arg(tenant_id), sqlc.arg(purpose), sqlc.arg(path), sqlc.arg(content_type),
        sqlc.arg(size_bytes), sqlc.arg(uploaded_by), sqlc.arg(created_at));

-- name: UseLiveUpload :one
-- An upload being put to use, if it is not deleted: its row is held until
-- the transaction ends, so the cleanup cannot delete it meanwhile, and once
-- the cleanup has, the row no longer matches (#96). Its mark is cleared:
-- in use now, its week starts again when it is let go.
update uploads set unreferenced_since = null
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = sqlc.arg(path)
  and deleted_at is null
returning path;

-- name: LiveUploads :many
-- The uploads not deleted, oldest first.
select purpose, path, created_at, unreferenced_since from uploads
where tenant_id = sqlc.arg(tenant_id) and deleted_at is null
order by created_at, path;

-- name: MarkUnreferenced :execrows
update uploads set unreferenced_since = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = any(sqlc.arg(paths)::text[])
  and deleted_at is null and unreferenced_since is null;

-- name: MarkReferenced :execrows
update uploads set unreferenced_since = null
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = any(sqlc.arg(paths)::text[])
  and deleted_at is null and unreferenced_since is not null;

-- name: LockUnreferenced :one
-- An upload unreferenced since before cutoff, held until the transaction
-- ends, for the cleanup to check once more and delete.
select path from uploads
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = sqlc.arg(path)
  and deleted_at is null and unreferenced_since <= sqlc.arg(cutoff)
for update;

-- name: MarkDeleted :execrows
update uploads set deleted_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = sqlc.arg(path)
  and deleted_at is null and unreferenced_since is not null;

-- name: PendingPurges :many
-- The uploads deleted before before whose objects are not purged yet.
select purpose, path from uploads
where tenant_id = sqlc.arg(tenant_id) and deleted_at < sqlc.arg(before) and purged_at is null
order by deleted_at, path;

-- name: DeletedUpload :one
-- Whether an upload is marked deleted, and when its object was purged.
select deleted_at, purged_at from uploads
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = sqlc.arg(path);

-- name: MarkPurged :exec
update uploads set purged_at = sqlc.arg(now)
where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = sqlc.arg(path)
  and deleted_at is not null and purged_at is null;
