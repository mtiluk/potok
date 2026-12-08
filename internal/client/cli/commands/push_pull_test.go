package commands

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/mtiluk/potok/internal/server/blobstore"
	httpapi "github.com/mtiluk/potok/internal/server/http"
	"github.com/mtiluk/potok/internal/server/store"
)

type testEnv struct {
	client  *transport.Client
	store   *store.Store
	dataDir string
	userID  string
}

func newTestServer(t *testing.T) *transport.Client {
	return newTestEnv(t).client
}

func newTestEnv(t *testing.T) testEnv {
	t.Helper()

	s, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	user, err := s.CreateUser(context.Background(), "a@example.com", "hunter2")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	dataDir := t.TempDir()
	handler := httpapi.NewHandler(s, *blobstore.New(dataDir))
	handler.SetPruneGrace(-1) // prune immediately, so tests can see it
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", handler.Health)
	mux.HandleFunc("POST /register", handler.Register)
	mux.Handle("POST /vaults", handler.APIKeyAuth(http.HandlerFunc(handler.CreateVault)))
	mux.Handle("GET /vaults", handler.APIKeyAuth(http.HandlerFunc(handler.ListVaults)))
	mux.Handle("GET /vaults/{name}", handler.APIKeyAuth(http.HandlerFunc(handler.VaultByName)))
	mux.Handle("DELETE /vaults/{name}", handler.APIKeyAuth(http.HandlerFunc(handler.DeleteVault)))
	mux.Handle("PUT /vaults/{name}/blobs/{id}", handler.APIKeyAuth(http.HandlerFunc(handler.PutBlob)))
	mux.Handle("GET /vaults/{name}/blobs/{id}", handler.APIKeyAuth(http.HandlerFunc(handler.GetBlob)))
	mux.Handle("POST /vaults/{name}/prune", handler.APIKeyAuth(http.HandlerFunc(handler.PruneBlobs)))
	mux.Handle("PUT /vaults/{name}/manifest", handler.APIKeyAuth(http.HandlerFunc(handler.PutManifest)))
	mux.Handle("GET /vaults/{name}/manifest", handler.APIKeyAuth(http.HandlerFunc(handler.GetManifest)))
	mux.Handle("PUT /vaults/{name}/kdf", handler.APIKeyAuth(http.HandlerFunc(handler.RekeyVault)))
	mux.Handle("GET /me", handler.APIKeyAuth(http.HandlerFunc(handler.Me)))

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return testEnv{
		client:  transport.New(srv.URL, user.APIKey),
		store:   s,
		dataDir: dataDir,
		userID:  user.ID,
	}
}

func writeVaultFile(t *testing.T, root, rel string, content []byte) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func vaultKey(t *testing.T, client *transport.Client, vaultName, passphrase string) []byte {
	t.Helper()
	remote, err := client.GetOrCreateVault(vaultName)
	if err != nil {
		t.Fatalf("GetOrCreateVault: %v", err)
	}
	key, err := crypto.DeriveKey([]byte(passphrase), remote.KDFSalt, remote.KDFParams())
	if err != nil {
		t.Fatalf("DeriveKey: %v", err)
	}
	return key
}

func pushVault(t *testing.T, client *transport.Client, vaultName, vaultPath, passphrase string) int64 {
	t.Helper()
	key := vaultKey(t, client, vaultName, passphrase)
	// Push as a device that is up to date with the server.
	current, err := client.CurrentManifestGeneration(vaultName)
	if err != nil {
		t.Fatalf("CurrentManifestGeneration: %v", err)
	}
	result, err := pushVaultFiles(client, vaultName, vaultPath, key, current)
	if err != nil {
		t.Fatalf("pushVaultFiles: %v", err)
	}
	return result.Generation
}

func pullVault(client *transport.Client, vaultName, destPath, passphrase string) error {
	remote, found, err := client.FetchVault(vaultName)
	if err != nil {
		return err
	}
	if !found {
		return errNotPushed
	}

	key, err := crypto.DeriveKey([]byte(passphrase), remote.KDFSalt, remote.KDFParams())
	if err != nil {
		return err
	}

	_, err = pullVaultFiles(client, vaultName, destPath, key, 0, nil)
	if errors.Is(err, errNoManifest) {
		return nil
	}
	return err
}

var errNotPushed = errors.New("vault has not been pushed")

func TestPushThenPullRoundTrip(t *testing.T) {
	client := newTestServer(t)

	source := t.TempDir()
	writeVaultFile(t, source, "note.md", []byte("hello, potok"))
	writeVaultFile(t, source, "daily/2026-09-16.md", []byte("today's entry"))
	writeVaultFile(t, source, "attachments/photo.png", []byte("binary-ish content"))

	pushVault(t, client, "notes", source, "hunter2")

	dest := t.TempDir()
	if err := pullVault(client, "notes", dest, "hunter2"); err != nil {
		t.Fatalf("pullVault: %v", err)
	}

	for _, rel := range []string{"note.md", filepath.Join("daily", "2026-09-16.md"), filepath.Join("attachments", "photo.png")} {
		want, err := os.ReadFile(filepath.Join(source, rel))
		if err != nil {
			t.Fatalf("read source %s: %v", rel, err)
		}
		got, err := os.ReadFile(filepath.Join(dest, rel))
		if err != nil {
			t.Fatalf("read pulled %s: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: pulled content = %q, want %q", rel, got, want)
		}
	}
}

func TestPushThenPullWrongPassphraseFails(t *testing.T) {
	client := newTestServer(t)

	source := t.TempDir()
	writeVaultFile(t, source, "note.md", []byte("hello, potok"))

	pushVault(t, client, "notes", source, "hunter2")

	dest := t.TempDir()
	err := pullVault(client, "notes", dest, "wrong-passphrase")
	if err == nil {
		t.Fatal("expected pull with the wrong passphrase to fail, got nil error")
	}
}

func TestPushCreatesRemoteVaultOnFirstPush(t *testing.T) {
	client := newTestServer(t)

	if _, found, err := client.FetchVault("notes"); err != nil {
		t.Fatalf("FetchVault (before push): %v", err)
	} else if found {
		t.Fatal("vault already exists before any push")
	}

	source := t.TempDir()
	writeVaultFile(t, source, "note.md", []byte("x"))
	pushVault(t, client, "notes", source, "hunter2")

	if _, found, err := client.FetchVault("notes"); err != nil {
		t.Fatalf("FetchVault (after push): %v", err)
	} else if !found {
		t.Fatal("vault was not created by push")
	}
}

func TestPushTwiceAdvancesGeneration(t *testing.T) {
	client := newTestServer(t)

	source := t.TempDir()
	writeVaultFile(t, source, "note.md", []byte("v1"))
	pushVault(t, client, "notes", source, "hunter2")

	gen1, err := client.CurrentManifestGeneration("notes")
	if err != nil {
		t.Fatalf("CurrentManifestGeneration: %v", err)
	}

	writeVaultFile(t, source, "note.md", []byte("v2"))
	pushVault(t, client, "notes", source, "hunter2")

	gen2, err := client.CurrentManifestGeneration("notes")
	if err != nil {
		t.Fatalf("CurrentManifestGeneration: %v", err)
	}

	if gen2 <= gen1 {
		t.Errorf("generation did not advance: gen1=%d gen2=%d", gen1, gen2)
	}

	dest := t.TempDir()
	if err := pullVault(client, "notes", dest, "hunter2"); err != nil {
		t.Fatalf("pullVault: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "note.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "v2" {
		t.Errorf("pulled content = %q, want %q (the second push's content)", got, "v2")
	}
}
