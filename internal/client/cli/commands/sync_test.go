package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/mtiluk/potok/internal/protocol"
)

// pushCraftedManifest uploads content as one blob and pushes a manifest that
// lists it under each of the given paths, as a malicious or buggy client could.
func pushCraftedManifest(t *testing.T, client *transport.Client, key []byte, paths ...string) {
	t.Helper()
	ciphertext, err := crypto.Encrypt(key, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	blobID, err := client.UploadBlob("notes", ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := client.CurrentManifestGeneration("notes")
	if err != nil {
		t.Fatal(err)
	}
	m := protocol.Manifest{Version: protocol.ManifestVersion, Generation: generation + 1}
	for _, p := range paths {
		m.Files = append(m.Files, protocol.ManifestFile{Path: p, BlobID: blobID})
	}
	manifestJSON, _ := json.Marshal(m)
	manifestCiphertext, err := crypto.Encrypt(key, manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutManifest("notes", generation, manifestCiphertext); err != nil {
		t.Fatal(err)
	}
}

func TestPullRefusesPathsOutsideVault(t *testing.T) {
	bad := []string{"../escaped.txt", "sub/../../escaped.txt", filepath.Join(t.TempDir(), "abs.txt")}
	for _, badPath := range bad {
		t.Run(badPath, func(t *testing.T) {
			client := newTestServer(t)
			key := vaultKey(t, client, "notes", "hunter2")
			pushCraftedManifest(t, client, key, "fine.md", badPath)

			parent := t.TempDir()
			dest := filepath.Join(parent, "vault")
			if err := os.Mkdir(dest, 0o755); err != nil {
				t.Fatal(err)
			}

			_, err := pullVaultFiles(client, "notes", dest, key, 0, nil)
			if err == nil || !strings.Contains(err.Error(), "outside the vault folder") {
				t.Fatalf("pull error = %v, want a refusal", err)
			}
			if _, err := os.Stat(filepath.Join(parent, "escaped.txt")); !os.IsNotExist(err) {
				t.Error("file was written outside the vault")
			}
			// Paths are checked before anything is written.
			if _, err := os.Stat(filepath.Join(dest, "fine.md")); !os.IsNotExist(err) {
				t.Error("pull wrote files before refusing the manifest")
			}
		})
	}
}

func TestPullRefusesEscapeThroughSymlink(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	pushCraftedManifest(t, client, key, "link/escaped.txt")

	outside := t.TempDir()
	dest := t.TempDir()
	if err := linkDir(outside, filepath.Join(dest, "link")); err != nil {
		t.Skipf("cannot create a directory link here: %v", err)
	}

	if _, err := pullVaultFiles(client, "notes", dest, key, 0, nil); err == nil {
		t.Fatal("pull followed a symlink out of the vault")
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Error("file was written outside the vault through the symlink")
	}
}

func TestPullRefusesReplayedManifest(t *testing.T) {
	env := newTestEnv(t)
	src := t.TempDir()
	writeVaultFile(t, src, "a.md", []byte("v1"))
	pushVault(t, env.client, "notes", src, "hunter2")

	vaultRow, err := env.store.VaultByName(context.Background(), env.userID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	old, err := env.store.GetManifest(context.Background(), vaultRow.ID)
	if err != nil {
		t.Fatal(err)
	}

	writeVaultFile(t, src, "a.md", []byte("v2"))
	pushVault(t, env.client, "notes", src, "hunter2")

	// The server replays the generation-1 manifest as if it were new.
	if _, err := env.store.PutManifest(context.Background(), vaultRow.ID, 2, old.Ciphertext); err != nil {
		t.Fatal(err)
	}

	key := vaultKey(t, env.client, "notes", "hunter2")
	_, err = pullVaultFiles(env.client, "notes", t.TempDir(), key, 2, nil)
	if err == nil {
		t.Fatal("pull accepted a replayed manifest")
	}
}

func TestCheckManifestGeneration(t *testing.T) {
	tests := []struct {
		name                    string
		inner, server, lastSeen int64
		wantErr                 bool
		wantRollback            bool
	}{
		{"current", 3, 3, 3, false, false},
		{"newer than last seen", 5, 5, 3, false, false},
		{"older than last seen", 2, 2, 3, true, true},
		{"server number disagrees", 3, 9, 0, true, false},
		{"legacy manifest, never synced", 0, 4, 0, false, false},
		{"legacy manifest after a verified sync", 0, 4, 3, true, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := checkManifestGeneration(test.inner, test.server, test.lastSeen)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
			if errors.Is(err, ErrRollback) != test.wantRollback {
				t.Fatalf("errors.Is(err, ErrRollback) = %v, want %v", errors.Is(err, ErrRollback), test.wantRollback)
			}
		})
	}
}

func TestPushRefusesServerBehindLastSync(t *testing.T) {
	client := newTestServer(t)
	src := t.TempDir()
	writeVaultFile(t, src, "a.md", []byte("hello"))
	key := vaultKey(t, client, "notes", "hunter2")

	// This device last synced generation 5, but the server has nothing.
	_, err := pushVaultFiles(client, "notes", src, key, 5)
	if !errors.Is(err, ErrRollback) {
		t.Fatalf("push error = %v, want ErrRollback", err)
	}
}

func TestPushRecordsGenerationInsideManifest(t *testing.T) {
	client := newTestServer(t)
	src := t.TempDir()
	writeVaultFile(t, src, "a.md", []byte("hello"))
	key := vaultKey(t, client, "notes", "hunter2")

	for want := int64(1); want <= 2; want++ {
		writeVaultFile(t, src, "a.md", []byte(fmt.Sprintf("version %d", want)))
		res, err := pushVaultFiles(client, "notes", src, key, want-1)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Generation; got != want {
			t.Fatalf("push returned generation %d, want %d", got, want)
		}
		pulled, err := pullVaultFiles(client, "notes", t.TempDir(), key, want, nil)
		if err != nil || pulled.Generation != want {
			t.Fatalf("pull = generation %d, %v; want %d", pulled.Generation, err, want)
		}
	}
}

func TestPullRefusesSwappedBlobs(t *testing.T) {
	env := newTestEnv(t)
	src := t.TempDir()
	writeVaultFile(t, src, "a.md", []byte("contents of a"))
	writeVaultFile(t, src, "b.md", []byte("contents of b"))
	pushVault(t, env.client, "notes", src, "hunter2")

	vaultRow, err := env.store.VaultByName(context.Background(), env.userID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	blobDir := filepath.Join(env.dataDir, "vaults", vaultRow.ID, "blobs")
	entries, err := os.ReadDir(blobDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 blobs, got %d (%v)", len(entries), err)
	}

	// The server swaps the two files' contents on disk.
	pathA := filepath.Join(blobDir, entries[0].Name())
	pathB := filepath.Join(blobDir, entries[1].Name())
	a, _ := os.ReadFile(pathA)
	b, _ := os.ReadFile(pathB)
	if err := os.WriteFile(pathA, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathB, a, 0o644); err != nil {
		t.Fatal(err)
	}

	key := vaultKey(t, env.client, "notes", "hunter2")
	_, err = pullVaultFiles(env.client, "notes", t.TempDir(), key, 0, nil)
	if !errors.Is(err, transport.ErrBlobMismatch) {
		t.Fatalf("pull error = %v, want ErrBlobMismatch", err)
	}
}

// linkDir makes link point at target: a symlink, or on Windows without the
// symlink privilege, a directory junction (which needs no privilege).
func linkDir(target, link string) error {
	err := os.Symlink(target, link)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	return exec.Command("cmd", "/c", "mklink", "/J", link, target).Run()
}

// pushRawManifest pushes a manifest with the given version and paths,
// each pointing at its own blob containing the path itself.
func pushRawManifest(t *testing.T, client *transport.Client, key []byte, version int, paths ...string) {
	t.Helper()
	generation, err := client.CurrentManifestGeneration("notes")
	if err != nil {
		t.Fatal(err)
	}
	m := protocol.Manifest{Version: version, Generation: generation + 1}
	if version == 0 {
		m.Generation = 0 // legacy manifests had no generation either
	}
	for _, p := range paths {
		ciphertext, err := crypto.Encrypt(key, []byte(p))
		if err != nil {
			t.Fatal(err)
		}
		blobID, err := client.UploadBlob("notes", ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, protocol.ManifestFile{Path: p, BlobID: blobID})
	}
	manifestJSON, _ := json.Marshal(m)
	manifestCiphertext, err := crypto.Encrypt(key, manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutManifest("notes", generation, manifestCiphertext); err != nil {
		t.Fatal(err)
	}
}

func TestPushStoresPortablePaths(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	src := t.TempDir()
	writeVaultFile(t, src, filepath.Join("Daily", "2026", "note.md"), []byte("hi"))

	if _, err := pushVaultFiles(client, "notes", src, key, 0); err != nil {
		t.Fatal(err)
	}

	ciphertext, _, _, err := client.FetchManifest("notes")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := crypto.Decrypt(key, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	var m protocol.Manifest
	if err := json.Unmarshal(plain, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != protocol.ManifestVersion {
		t.Errorf("manifest version = %d, want %d", m.Version, protocol.ManifestVersion)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "Daily/2026/note.md" {
		t.Errorf("manifest paths = %+v, want Daily/2026/note.md", m.Files)
	}
}

func TestPullLegacyWindowsManifest(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	// What a Windows client pushed before paths were portable.
	pushRawManifest(t, client, key, 0, `Daily\note.md`)

	dest := t.TempDir()
	if _, err := pullVaultFiles(client, "notes", dest, key, 0, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "Daily", "note.md"))
	if err != nil {
		t.Fatalf("legacy backslash path was not pulled into a subfolder: %v", err)
	}
	if string(got) != `Daily\note.md` {
		t.Errorf("content = %q", got)
	}
}

func TestPullSkipsNamesThisSystemCannotStore(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	pushRawManifest(t, client, key, protocol.ManifestVersion, "ok.md", "meeting 10:30.md")

	dest := t.TempDir()
	res, err := pullVaultFiles(client, "notes", dest, key, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "ok.md")); err != nil {
		t.Errorf("ok.md was not pulled: %v", err)
	}
	if runtime.GOOS == "windows" {
		if res.Files != 1 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "10:30") {
			t.Errorf("on Windows: files %d, skipped %v; want 1 file and the colon name skipped", res.Files, res.Skipped)
		}
	} else if res.Files != 2 || len(res.Skipped) != 0 {
		t.Errorf("on %s: files %d, skipped %v; want both files", runtime.GOOS, res.Files, res.Skipped)
	}
}

func TestPullHandlesCaseCollisions(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	pushRawManifest(t, client, key, protocol.ManifestVersion, "Note.md", "note.md")

	dest := t.TempDir()
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	insensitive, err := isCaseInsensitive(root)
	root.Close()
	if err != nil {
		t.Fatal(err)
	}

	res, err := pullVaultFiles(client, "notes", dest, key, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if insensitive {
		if res.Files != 1 || len(res.Skipped) != 1 {
			t.Fatalf("case-insensitive filesystem: files %d, skipped %v; want 1 and 1", res.Files, res.Skipped)
		}
		got, _ := os.ReadFile(filepath.Join(dest, "Note.md"))
		if string(got) != "Note.md" {
			t.Errorf("the first file was overwritten by the second: content %q", got)
		}
	} else if res.Files != 2 || len(res.Skipped) != 0 {
		t.Fatalf("case-sensitive filesystem: files %d, skipped %v; want both", res.Files, res.Skipped)
	}

	// The probe file is cleaned up.
	entries, _ := os.ReadDir(dest)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".potok-") {
			t.Errorf("probe file %s left behind", e.Name())
		}
	}
}

func TestPushWarnsAboutUnportableNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cannot create a file named with a colon on Windows")
	}
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	src := t.TempDir()
	writeVaultFile(t, src, "meeting 10:30.md", []byte("x"))

	res, err := pushVaultFiles(client, "notes", src, key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "Windows") {
		t.Errorf("warnings = %v, want one about Windows", res.Warnings)
	}
}
