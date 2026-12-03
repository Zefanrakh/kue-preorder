-- name: AddUpload :exec
-- Records a photo the owner uploaded (internal/media).
insert into uploads (tenant_id, purpose, path, content_type, size_bytes, uploaded_by, created_at)
values (sqlc.arg(tenant_id), sqlc.arg(purpose), sqlc.arg(path), sqlc.arg(content_type),
        sqlc.arg(size_bytes), sqlc.arg(uploaded_by), sqlc.arg(created_at));

-- name: UploadExists :one
select exists (
    select 1 from uploads
    where tenant_id = sqlc.arg(tenant_id) and purpose = sqlc.arg(purpose) and path = sqlc.arg(path)
);
