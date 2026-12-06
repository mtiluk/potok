package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/sqlite"
	"github.com/golang-migrate/migrate/v4/source/iofs"

	"github.com/mtiluk/potok/internal/server/auth"
	"github.com/mtiluk/potok/migrations"
)

func (s *Store) migrator() (*migrate.Migrate, error) {
	source, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("store: read migrations: %w", err)
	}

	driver, err := sqlite.WithInstance(s.db, &sqlite.Config{})
	if err != nil {
		return nil, fmt.Errorf("store: migration driver: %w", err)
	}

	m, err := migrate.NewWithInstance("iofs", source, "sqlite", driver)
	if err != nil {
		return nil, fmt.Errorf("store: migrator: %w", err)
	}
	return m, nil
}

func (s *Store) Migrate() error {
	m, err := s.migrator()
	if err != nil {
		return err
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("store: apply migrations: %w", err)
	}
	return s.hashPlaintextAPIKeys(context.Background())
}

// hashPlaintextAPIKeys moves any API key still stored in plain text (from
// before migration 0004) into api_key_hash and clears the plaintext column.
// SQLite has no SHA-256 function, so this runs in Go after the migrations.
// It is idempotent: once every key is hashed it finds nothing to do.
func (s *Store) hashPlaintextAPIKeys(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: hash api keys: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id, api_key FROM users WHERE api_key IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("store: hash api keys: %w", err)
	}
	type pending struct{ id, key string }
	var users []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.key); err != nil {
			rows.Close()
			return fmt.Errorf("store: hash api keys: %w", err)
		}
		users = append(users, p)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: hash api keys: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: hash api keys: %w", err)
	}

	for _, u := range users {
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET api_key_hash = ?, api_key = NULL WHERE id = ?`,
			auth.HashAPIKey(u.key), u.id,
		); err != nil {
			return fmt.Errorf("store: hash api keys: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) Version() (version uint, dirty bool, err error) {
	m, err := s.migrator()
	if err != nil {
		return 0, false, err
	}

	version, dirty, err = m.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read schema version: %w", err)
	}
	return version, dirty, nil
}
