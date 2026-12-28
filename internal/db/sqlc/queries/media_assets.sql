-- name: CreateMediaAsset :one
INSERT INTO media_assets (id, trip_id, kind, storage_path, external_url, content_type, width, height, source_url, credit, license, created_at)
VALUES (sqlc.arg(id), sqlc.arg(trip_id), sqlc.arg(kind), sqlc.arg(storage_path), sqlc.arg(external_url), sqlc.arg(content_type), sqlc.arg(width), sqlc.arg(height), sqlc.arg(source_url), sqlc.arg(credit), sqlc.arg(license), sqlc.arg(created_at))
RETURNING *;

-- name: GetMediaAssetByID :one
SELECT * FROM media_assets WHERE id = sqlc.arg(id);

-- Removes an image unless a location or a trip cover still shows it. The
-- trips column has no foreign key, so nothing else would protect the cover.
-- name: DeleteUnusedMediaAsset :many
DELETE FROM media_assets
WHERE media_assets.id = sqlc.arg(id)
  AND NOT EXISTS (SELECT 1 FROM locations l WHERE l.image_id = media_assets.id)
  AND NOT EXISTS (SELECT 1 FROM trips t WHERE t.preview_image_id = media_assets.id)
RETURNING storage_path;
