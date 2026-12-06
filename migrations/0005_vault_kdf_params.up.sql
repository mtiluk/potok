-- Argon2id parameters are now stored per vault. Vaults created before this
-- migration were keyed with t=1, m=2 GiB, p=4, so existing rows default to
-- those values and keep decrypting. New vaults get lighter defaults from the store.
ALTER TABLE vaults ADD COLUMN kdf_time INTEGER NOT NULL DEFAULT 1;
ALTER TABLE vaults ADD COLUMN kdf_memory_kib INTEGER NOT NULL DEFAULT 2097152;
ALTER TABLE vaults ADD COLUMN kdf_threads INTEGER NOT NULL DEFAULT 4;
