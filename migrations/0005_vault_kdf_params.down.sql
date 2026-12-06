-- Vaults created after 0005 use different parameters and will not decrypt
-- with the old hard-coded ones after rolling back.
ALTER TABLE vaults DROP COLUMN kdf_threads;
ALTER TABLE vaults DROP COLUMN kdf_memory_kib;
ALTER TABLE vaults DROP COLUMN kdf_time;
