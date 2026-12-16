-- tenant-isolation: cross-tenant-by-design
-- name: CheckSchedulerSchema :one
SELECT scheduler_current_weight FROM cp.tenants LIMIT 0;

-- tenant-isolation: cross-tenant-by-design
-- name: ListActiveSchedulerTenants :many
SELECT tenant_id::text, scheduler_weight, scheduler_current_weight
FROM cp.tenants
WHERE status = 'active'
ORDER BY tenant_id
FOR UPDATE;

-- name: SaveTenantSchedulerWeight :exec
UPDATE cp.tenants
SET scheduler_current_weight = $1
WHERE tenant_id = $2::uuid AND status = 'active';
