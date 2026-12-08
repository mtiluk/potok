package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/protocol"
	"github.com/mtiluk/potok/internal/server/store"
)

func TestRekeyMovesVaultToDefaultKDF(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// A vault with older settings (the real legacy ones need 2 GiB, too much
	// for a test, but the re-key path is the same).
	if _, err := env.client.GetOrCreateVault("notes"); err != nil {
		t.Fatal(err)
	}
	v, err := env.store.VaultByName(ctx, env.userID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	oldSalt := bytes.Repeat([]byte{7}, 16)
	if _, err := env.store.RekeyVault(ctx, v.ID, store.KDF{Salt: oldSalt, Time: 1, MemoryKiB: 64 * 1024, Threads: 1}, 0, []byte("placeholder")); err != nil {
		t.Fatal(err)
	}
	oldKey := vaultKey(t, env.client, "notes", "hunter2")

	// Content pushed under the old key, including a name Windows can't store.
	pushRawManifest(t, env.client, oldKey, protocol.ManifestVersion, "a.md", "meeting 10:30.md")
	d := newDevice(t, env.client, oldKey)
	d.pull()
	d.write("b.md", "new file")

	res, err := rekeyVaultFiles(env.client, "notes", d.dir, oldKey, []byte("hunter2"), d.gen)
	if err != nil {
		t.Fatalf("rekeyVaultFiles: %v", err)
	}

	remote, err := env.client.GetOrCreateVault("notes")
	if err != nil {
		t.Fatal(err)
	}
	if remote.KDFParams() != crypto.DefaultKDFParams {
		t.Errorf("params after re-key = %+v, want %+v", remote.KDFParams(), crypto.DefaultKDFParams)
	}
	if bytes.Equal(remote.KDFSalt, oldSalt) {
		t.Error("salt unchanged after re-key")
	}

	newKey := vaultKey(t, env.client, "notes", "hunter2")
	if bytes.Equal(newKey, oldKey) {
		t.Fatal("key unchanged after re-key")
	}

	// Everything, including the file this computer may not have stored,
	// decrypts with the new key.
	m, _, _, err := fetchManifest(env.client, "notes", newKey, res.Generation)
	if err != nil {
		t.Fatalf("manifest under new key: %v", err)
	}
	if len(m.Files) != 3 {
		t.Fatalf("manifest has %d files, want 3: %+v", len(m.Files), m.Files)
	}
	for _, f := range m.Files {
		ct, err := env.client.DownloadBlob("notes", f.BlobID)
		if err != nil {
			t.Fatalf("download %s: %v", f.Path, err)
		}
		if _, err := crypto.Decrypt(newKey, ct); err != nil {
			t.Errorf("%s does not decrypt with the new key: %v", f.Path, err)
		}
	}

	// The old blobs were pruned.
	entries, err := os.ReadDir(filepath.Join(env.dataDir, "vaults", v.ID, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Errorf("server holds %d blob file(s) after re-key, want 3", len(entries))
	}

	// Another device unlocks with the new settings and gets everything.
	other := newDevice(t, env.client, newKey)
	other.pull()
	other.expect("a.md", "a.md")
	other.expect("b.md", "new file")

	// The old key can no longer read the vault.
	if _, _, _, err := fetchManifest(env.client, "notes", oldKey, 0); err == nil {
		t.Error("old key still decrypts the manifest")
	}
}

func TestRekeyRefusedWhenBehind(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	a, b := newDevice(t, client, key), newDevice(t, client, key)
	a.write("a.md", "A")
	a.push()

	before, err := client.GetOrCreateVault("notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rekeyVaultFiles(client, "notes", b.dir, key, []byte("hunter2"), b.gen); err == nil {
		t.Fatal("re-key from a device that has not pulled succeeded")
	}
	after, err := client.GetOrCreateVault("notes")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.KDFSalt, after.KDFSalt) {
		t.Error("a refused re-key changed the salt")
	}
}
