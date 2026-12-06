package store

import (
	"context"
	"database/sql"
	"testing"

	"github.com/mtiluk/potok/internal/server/auth"
)

func TestCreateUserStoresOnlyKeyHash(t *testing.T) {
	s := newTestStore(t)
	user := seedUser(t, s, "a@example.com")

	if user.APIKey == "" {
		t.Fatal("CreateUser should return the plaintext key once")
	}

	var plaintext sql.NullString
	var hash string
	if err := s.db.QueryRow(`SELECT api_key, api_key_hash FROM users WHERE id = ?`, user.ID).Scan(&plaintext, &hash); err != nil {
		t.Fatal(err)
	}
	if plaintext.Valid {
		t.Errorf("api_key column = %q, want NULL", plaintext.String)
	}
	if hash != auth.HashAPIKey(user.APIKey) {
		t.Errorf("api_key_hash = %q, want hash of the returned key", hash)
	}
	if hash == user.APIKey {
		t.Error("api_key_hash holds the plaintext key")
	}
}

func TestUserByAPIKey(t *testing.T) {
	s := newTestStore(t)
	user := seedUser(t, s, "a@example.com")

	got, err := s.UserByAPIKey(context.Background(), user.APIKey)
	if err != nil {
		t.Fatalf("UserByAPIKey: %v", err)
	}
	if got.ID != user.ID {
		t.Errorf("UserByAPIKey returned user %q, want %q", got.ID, user.ID)
	}
	if got.APIKey != "" {
		t.Error("UserByAPIKey should not return a key")
	}

	for _, key := range []string{"", "potok_wrong", auth.HashAPIKey(user.APIKey)} {
		if _, err := s.UserByAPIKey(context.Background(), key); err != ErrUserNotFound {
			t.Errorf("UserByAPIKey(%q) error = %v, want ErrUserNotFound", key, err)
		}
	}
}

func TestMigrateHashesLegacyPlaintextKeys(t *testing.T) {
	s := newTestStore(t)
	const legacyKey = "potok_legacy-plaintext-key"

	// A row as it looked before migration 0004: plaintext key, no hash.
	if _, err := s.db.Exec(
		`INSERT INTO users (id, email, password_hash, api_key) VALUES ('legacy', 'old@example.com', 'x', ?)`,
		legacyKey,
	); err != nil {
		t.Fatal(err)
	}

	// Running Migrate again must backfill, and running it twice must be harmless.
	for i := 0; i < 2; i++ {
		if err := s.Migrate(); err != nil {
			t.Fatalf("Migrate (run %d): %v", i+1, err)
		}
	}

	var plaintext sql.NullString
	if err := s.db.QueryRow(`SELECT api_key FROM users WHERE id = 'legacy'`).Scan(&plaintext); err != nil {
		t.Fatal(err)
	}
	if plaintext.Valid {
		t.Errorf("legacy plaintext key was not cleared: %q", plaintext.String)
	}

	got, err := s.UserByAPIKey(context.Background(), legacyKey)
	if err != nil {
		t.Fatalf("legacy key no longer works: %v", err)
	}
	if got.ID != "legacy" {
		t.Errorf("UserByAPIKey returned %q, want legacy", got.ID)
	}
}
