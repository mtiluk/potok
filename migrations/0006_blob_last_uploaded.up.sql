-- When a blob was last uploaded (or re-uploaded), as Unix seconds. Pruning
-- leaves recently uploaded blobs alone, because a push from another device
-- may have uploaded them for a manifest it has not committed yet.
ALTER TABLE blobs ADD COLUMN last_uploaded_at INTEGER NOT NULL DEFAULT 0;
UPDATE blobs SET last_uploaded_at = CAST(strftime('%s', created_at) AS INTEGER);
