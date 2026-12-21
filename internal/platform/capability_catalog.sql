-- tenant-isolation: cross-tenant-by-design
-- name: GetBuiltinCapabilityManifest :one
SELECT kind, manifest
  FROM cp.capabilities
 WHERE name = $1 AND version = $2;
