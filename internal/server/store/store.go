package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mtiluk/potok/internal/server/auth"
	"golang.org/x/crypto/bcrypt"
)

const kdfSaltLen = 16

// Argon2id parameters given to new vaults: the RFC 9106 second recommended
// option (t=3, m=64 MiB, p=4). Vaults keep the parameters they were created
// with, because changing them changes the derived key.
const (
	defaultKDFTime      = 3
	defaultKDFMemoryKiB = 64 * 1024
	defaultKDFThreads   = 4
)

var ErrUserExists = fmt.Errorf("user already exists")
var ErrUsersExist = fmt.Errorf("users already exist")
var ErrUserNotFound = fmt.Errorf("user not found")
var ErrVaultNotFound = fmt.Errorf("vault not found")
var ErrVaultExists = fmt.Errorf("vault already exists")
var ErrManifestNotFound = fmt.Errorf("manifest not found")
var ErrManifestConflict = fmt.Errorf("manifest generation conflict")

type Store struct {
	db *sql.DB
}

type Vault struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	KDFSalt []byte `json:"kdf_salt"`
	// Argon2id parameters the client must use with KDFSalt.
	KDFTime      uint32    `json:"kdf_time"`
	KDFMemoryKiB uint32    `json:"kdf_memory_kib"`
	KDFThreads   uint8     `json:"kdf_threads"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type User struct {
	ID           string `json:"id"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"`
	IsAdmin      bool   `json:"is_admin"`
	// APIKey holds the plaintext key only on the User that CreateUser returns,
	// so it can be shown once. The database stores only its hash.
	APIKey    string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

type Blob struct {
	VaultID   string    `json:"vault_id"`
	ID        string    `json:"id"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

type Manifest struct {
	VaultID    string    `json:"vault_id"`
	Generation int64     `json:"generation"`
	Ciphertext []byte    `json:"-"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}

	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}

	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON; PRAGMA journal_mode = WAL; PRAGMA busy_timeout = 5000;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: set pragmas: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) CreateVault(ctx context.Context, userID, name string) (Vault, error) {
	salt := make([]byte, kdfSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return Vault{}, fmt.Errorf("store: create vault: generate kdf salt: %w", err)
	}

	vault := Vault{
		ID:           uuid.NewString(),
		Name:         name,
		KDFSalt:      salt,
		KDFTime:      defaultKDFTime,
		KDFMemoryKiB: defaultKDFMemoryKiB,
		KDFThreads:   defaultKDFThreads,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}

	err := s.db.QueryRowContext(ctx, `
		INSERT INTO vaults (id, user_id, name, kdf_salt, kdf_time, kdf_memory_kib, kdf_threads, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (user_id, name) DO NOTHING
		RETURNING id`,
		vault.ID, userID, name, vault.KDFSalt, vault.KDFTime, vault.KDFMemoryKiB, vault.KDFThreads, vault.CreatedAt, vault.UpdatedAt,
	).Scan(&vault.ID)

	if err != nil {
		if err == sql.ErrNoRows {
			return Vault{}, ErrVaultExists
		}

		return Vault{}, fmt.Errorf("store: create vault: %w", err)
	}
	return vault, nil
}

func (s *Store) VaultByName(ctx context.Context, userID, name string) (Vault, error) {
	var vault Vault

	err := s.db.QueryRowContext(ctx, "SELECT id, name, kdf_salt, kdf_time, kdf_memory_kib, kdf_threads, created_at, updated_at FROM vaults WHERE user_id = $1 AND name = $2", userID, name).Scan(&vault.ID, &vault.Name, &vault.KDFSalt, &vault.KDFTime, &vault.KDFMemoryKiB, &vault.KDFThreads, &vault.CreatedAt, &vault.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return Vault{}, ErrVaultNotFound
		}

		return Vault{}, fmt.Errorf("store: vault by name: %w", err)
	}

	return vault, nil
}

func (s *Store) ListVaults(ctx context.Context, userID string) ([]Vault, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, kdf_salt, kdf_time, kdf_memory_kib, kdf_threads, created_at, updated_at FROM vaults WHERE user_id = $1", userID)
	if err != nil {
		return []Vault{}, fmt.Errorf("store: list vaults: %w", err)
	}
	defer rows.Close()

	// Not nil, so a user with no vaults gets [] in JSON rather than null.
	vaults := []Vault{}

	for rows.Next() {
		var vault Vault
		if err := rows.Scan(&vault.ID, &vault.Name, &vault.KDFSalt, &vault.KDFTime, &vault.KDFMemoryKiB, &vault.KDFThreads, &vault.CreatedAt, &vault.UpdatedAt); err != nil {
			return []Vault{}, fmt.Errorf("store: list vaults: %w", err)
		}
		vaults = append(vaults, vault)
	}
	if err := rows.Err(); err != nil {
		return []Vault{}, fmt.Errorf("store: list vaults: %w", err)
	}

	return vaults, nil
}

func (s *Store) DeleteVault(ctx context.Context, userID, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM vaults WHERE user_id = $1 AND name = $2", userID, name)
	if err != nil {
		return false, fmt.Errorf("store: delete vault: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: delete vault: %w", err)
	}

	return n > 0, nil
}

// CreateUser creates a regular (non-admin) user.
func (s *Store) CreateUser(ctx context.Context, email, password string) (User, error) {
	return s.createUser(ctx, email, password, false)
}

// CreateFirstAdmin creates an admin user, but only if there are no users yet.
// The check and the insert are one statement, so two concurrent calls cannot
// both succeed. It returns ErrUsersExist if any user already exists.
func (s *Store) CreateFirstAdmin(ctx context.Context, email, password string) (User, error) {
	return s.createUser(ctx, email, password, true)
}

// HasUsers reports whether any user exists.
func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users)`).Scan(&exists); err != nil {
		return false, fmt.Errorf("store: has users: %w", err)
	}
	return exists, nil
}

func (s *Store) createUser(ctx context.Context, email, password string, firstAdmin bool) (User, error) {
	email = strings.ToLower(email)

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, fmt.Errorf("store: create user: %w", err)
	}

	key, err := auth.GenerateAPIKey()
	if err != nil {
		return User{}, fmt.Errorf("store: create user: %w", err)
	}

	user := User{
		ID:           uuid.NewString(),
		Email:        email,
		PasswordHash: string(hash),
		APIKey:       key,
	}

	query := `
		INSERT INTO users (id, email, password_hash, api_key_hash)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (email) DO NOTHING
		RETURNING id, email, is_admin, created_at`
	noRows := ErrUserExists
	if firstAdmin {
		query = `
		INSERT INTO users (id, email, password_hash, api_key_hash, is_admin)
		SELECT ?, ?, ?, ?, 1
		WHERE NOT EXISTS (SELECT 1 FROM users)
		RETURNING id, email, is_admin, created_at`
		noRows = ErrUsersExist
	}

	err = s.db.QueryRowContext(ctx, query,
		user.ID, user.Email, user.PasswordHash, auth.HashAPIKey(key),
	).Scan(&user.ID, &user.Email, &user.IsAdmin, &user.CreatedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			return User{}, noRows
		}

		return User{}, fmt.Errorf("store: create user: %w", err)
	}
	return user, nil
}

func (s *Store) UserByAPIKey(ctx context.Context, apiKey string) (User, error) {
	if apiKey == "" {
		return User{}, ErrUserNotFound
	}

	var user User
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, password_hash, is_admin, created_at
		FROM users
		WHERE api_key_hash = ?`,
		auth.HashAPIKey(apiKey),
	).Scan(&user.ID, &user.Email, &user.PasswordHash, &user.IsAdmin, &user.CreatedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			return User{}, ErrUserNotFound
		}

		return User{}, fmt.Errorf("store: user by api key: %w", err)
	}
	return user, nil
}

func (s *Store) HasBlob(ctx context.Context, vaultID, blobID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM blobs
			WHERE vault_id = ? AND id = ?
		)`,
		vaultID, blobID,
	).Scan(&exists)

	if err != nil {
		return false, fmt.Errorf("store: has blob: %w", err)
	}
	return exists, nil
}

// PutBlob records a stored blob. Recording one that is already recorded is
// not an error: it only refreshes last_uploaded_at, so two uploads of the same
// blob racing each other both succeed.
func (s *Store) PutBlob(ctx context.Context, vaultID, blobID string, sizeBytes int64) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO blobs (vault_id, id, size_bytes, last_uploaded_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (vault_id, id) DO UPDATE SET last_uploaded_at = excluded.last_uploaded_at
	`, vaultID, blobID, sizeBytes, time.Now().Unix())

	if err != nil {
		return fmt.Errorf("store: put blob: %w", err)
	}
	return nil
}

// TouchBlob marks an already-recorded blob as just uploaded, so pruning
// leaves it alone for a while. It reports false if the blob is not recorded.
func (s *Store) TouchBlob(ctx context.Context, vaultID, blobID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE blobs SET last_uploaded_at = ?
		WHERE vault_id = ? AND id = ?
	`, time.Now().Unix(), vaultID, blobID)
	if err != nil {
		return false, fmt.Errorf("store: touch blob: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: touch blob: %w", err)
	}
	return n > 0, nil
}

// PruneBlobs forgets the vault's blobs that are not in keep and were last
// uploaded before cutoff, and returns their IDs so their files can be
// deleted. It does nothing, and returns ErrManifestConflict, unless the
// vault's manifest is still at expectedGeneration (0 meaning no manifest):
// keep is only trustworthy for the manifest the caller has seen.
func (s *Store) PruneBlobs(ctx context.Context, vaultID string, expectedGeneration int64, keep map[string]bool, cutoff time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: prune blobs: %w", err)
	}
	defer tx.Rollback()

	var generation int64
	err = tx.QueryRowContext(ctx, "SELECT generation FROM manifests WHERE vault_id = ?", vaultID).Scan(&generation)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("store: prune blobs: %w", err)
	}
	if generation != expectedGeneration {
		return nil, ErrManifestConflict
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT id FROM blobs
		WHERE vault_id = ? AND last_uploaded_at < ?`,
		vaultID, cutoff.Unix(),
	)
	if err != nil {
		return nil, fmt.Errorf("store: prune blobs: %w", err)
	}
	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: prune blobs: %w", err)
		}
		if !keep[id] {
			candidates = append(candidates, id)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("store: prune blobs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: prune blobs: %w", err)
	}

	pruned := make([]string, 0, len(candidates))
	for _, id := range candidates {
		if _, err := tx.ExecContext(ctx, "DELETE FROM blobs WHERE vault_id = ? AND id = ?", vaultID, id); err != nil {
			return nil, fmt.Errorf("store: prune blobs: %w", err)
		}
		pruned = append(pruned, id)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: prune blobs: %w", err)
	}
	return pruned, nil
}

func (s *Store) GetManifest(ctx context.Context, vaultID string) (Manifest, error) {
	var m Manifest
	err := s.db.QueryRowContext(ctx, `
		SELECT vault_id, generation, ciphertext, updated_at
		FROM manifests
		WHERE vault_id = ?`,
		vaultID,
	).Scan(&m.VaultID, &m.Generation, &m.Ciphertext, &m.UpdatedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			return Manifest{}, ErrManifestNotFound
		}

		return Manifest{}, fmt.Errorf("store: get manifest: %w", err)
	}
	return m, nil
}

func (s *Store) PutManifest(ctx context.Context, vaultID string, expectedGeneration int64, ciphertext []byte) (Manifest, error) {
	return putManifest(ctx, s.db, vaultID, expectedGeneration, ciphertext)
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func putManifest(ctx context.Context, q queryRower, vaultID string, expectedGeneration int64, ciphertext []byte) (Manifest, error) {
	newGeneration := expectedGeneration + 1
	var m Manifest
	var err error

	if expectedGeneration == 0 {
		err = q.QueryRowContext(ctx, `
			INSERT INTO manifests (vault_id, generation, ciphertext)
			VALUES (?, ?, ?)
			ON CONFLICT (vault_id) DO NOTHING
			RETURNING vault_id, generation, ciphertext, updated_at`,
			vaultID, newGeneration, ciphertext,
		).Scan(&m.VaultID, &m.Generation, &m.Ciphertext, &m.UpdatedAt)
	} else {
		err = q.QueryRowContext(ctx, `
			UPDATE manifests
			SET generation = ?, ciphertext = ?, updated_at = CURRENT_TIMESTAMP
			WHERE vault_id = ? AND generation = ?
			RETURNING vault_id, generation, ciphertext, updated_at`,
			newGeneration, ciphertext, vaultID, expectedGeneration,
		).Scan(&m.VaultID, &m.Generation, &m.Ciphertext, &m.UpdatedAt)
	}

	if err != nil {
		if err == sql.ErrNoRows {
			return Manifest{}, ErrManifestConflict
		}

		return Manifest{}, fmt.Errorf("store: put manifest: %w", err)
	}
	return m, nil
}

// KDF is a vault's key derivation salt and Argon2id parameters.
type KDF struct {
	Salt      []byte
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// RekeyVault switches the vault to new key derivation settings and, in the
// same transaction, replaces the manifest with one encrypted under the new
// key. Like PutManifest it fails with ErrManifestConflict unless the manifest
// is still at expectedGeneration, so the salt and the manifest always match.
func (s *Store) RekeyVault(ctx context.Context, vaultID string, kdf KDF, expectedGeneration int64, ciphertext []byte) (Manifest, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Manifest{}, fmt.Errorf("store: rekey vault: %w", err)
	}
	defer tx.Rollback()

	m, err := putManifest(ctx, tx, vaultID, expectedGeneration, ciphertext)
	if err != nil {
		return Manifest{}, err
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE vaults
		SET kdf_salt = ?, kdf_time = ?, kdf_memory_kib = ?, kdf_threads = ?, updated_at = ?
		WHERE id = ?`,
		kdf.Salt, kdf.Time, kdf.MemoryKiB, kdf.Threads, time.Now().UTC(), vaultID,
	)
	if err != nil {
		return Manifest{}, fmt.Errorf("store: rekey vault: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Manifest{}, ErrVaultNotFound
	}

	if err := tx.Commit(); err != nil {
		return Manifest{}, fmt.Errorf("store: rekey vault: %w", err)
	}
	return m, nil
}
