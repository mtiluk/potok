-- API keys are now stored as a SHA-256 hash. Existing plaintext keys are
-- hashed into api_key_hash and cleared by Store.Migrate after this runs.
ALTER TABLE users ADD COLUMN api_key_hash TEXT;
CREATE UNIQUE INDEX users_api_key_hash_idx ON users (api_key_hash);
