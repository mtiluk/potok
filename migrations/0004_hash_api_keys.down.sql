-- Hashed keys cannot be turned back into plaintext: users migrated past
-- 0004 will need new API keys after rolling back.
DROP INDEX users_api_key_hash_idx;
ALTER TABLE users DROP COLUMN api_key_hash;
