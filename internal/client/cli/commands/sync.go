package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/mtiluk/potok/internal/client/vault"
	"github.com/mtiluk/potok/internal/protocol"
)

// ErrRollback means the server offered a manifest older than one this device
// has already pushed or pulled: the server is serving stale or replayed data.
var ErrRollback = errors.New("the server's copy of this vault is older than the one this device last synced")

// pushVaultFiles encrypts and uploads every file under root, then the
// manifest. lastSeen is the newest generation this device has synced; the
// push is refused if the server claims to be behind it. It returns the new
// manifest generation and the number of files pushed.
func pushVaultFiles(client *transport.Client, name, root string, key []byte, lastSeen int64) (int64, int, error) {
	generation, err := client.CurrentManifestGeneration(name)
	if err != nil {
		return 0, 0, err
	}
	if generation < lastSeen {
		return 0, 0, fmt.Errorf("%w (server is at generation %d, this device last synced %d)", ErrRollback, generation, lastSeen)
	}

	files, err := vault.ScanVault(root)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to scan vault: %w", err)
	}

	manifest := protocol.Manifest{
		Generation: generation + 1,
		Files:      make([]protocol.ManifestFile, 0, len(files)),
	}

	for _, f := range files {
		plaintext, err := os.ReadFile(filepath.Join(root, f.Path))
		if err != nil {
			return 0, 0, fmt.Errorf("failed to read %s: %w", f.Path, err)
		}

		ciphertext, err := crypto.Encrypt(key, plaintext)
		if err != nil {
			return 0, 0, fmt.Errorf("failed to encrypt %s: %w", f.Path, err)
		}

		blobID, err := client.UploadBlob(name, ciphertext)
		if err != nil {
			return 0, 0, fmt.Errorf("failed to upload %s: %w", f.Path, err)
		}

		manifest.Files = append(manifest.Files, protocol.ManifestFile{
			Path:    f.Path,
			BlobID:  blobID,
			Size:    f.Size,
			ModTime: f.ModTime,
		})
	}

	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to encode manifest: %w", err)
	}

	manifestCiphertext, err := crypto.Encrypt(key, manifestJSON)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to encrypt manifest: %w", err)
	}

	newGeneration, err := client.PutManifest(name, generation, manifestCiphertext)
	if err != nil {
		return 0, 0, err
	}
	if newGeneration != manifest.Generation {
		return 0, 0, fmt.Errorf("server stored the manifest as generation %d, expected %d", newGeneration, manifest.Generation)
	}

	return newGeneration, len(files), nil
}

// errNoManifest means the vault exists on the server but has never been pushed.
var errNoManifest = errors.New("vault has no manifest yet")

// pullVaultFiles downloads, decrypts and writes the vault's files into root.
// It refuses manifests older than lastSeen and file paths that would land
// outside root. It returns the pulled manifest's generation (0 for manifests
// pushed before generations were recorded) and the number of files written.
func pullVaultFiles(client *transport.Client, name, root string, key []byte, lastSeen int64) (int64, int, error) {
	manifestCiphertext, serverGeneration, found, err := client.FetchManifest(name)
	if err != nil {
		return 0, 0, err
	}
	if !found {
		return 0, 0, errNoManifest
	}

	manifestJSON, err := crypto.Decrypt(key, manifestCiphertext)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to decrypt manifest - wrong passphrase, or the ciphertext is corrupt: %w", err)
	}

	var manifest protocol.Manifest
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		return 0, 0, fmt.Errorf("failed to parse decrypted manifest: %w", err)
	}

	if err := checkManifestGeneration(manifest.Generation, serverGeneration, lastSeen); err != nil {
		return 0, 0, err
	}

	// Check every path before writing anything, so a bad manifest changes nothing.
	for _, f := range manifest.Files {
		if !filepath.IsLocal(f.Path) {
			return 0, 0, fmt.Errorf("refusing to pull: manifest path %q is outside the vault folder", f.Path)
		}
	}

	// os.Root also refuses paths that escape root through symlinks.
	vaultRoot, err := os.OpenRoot(root)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to open vault folder: %w", err)
	}
	defer vaultRoot.Close()

	for _, f := range manifest.Files {
		ciphertext, err := client.DownloadBlob(name, f.BlobID)
		if err != nil {
			return 0, 0, fmt.Errorf("failed to download %s: %w", f.Path, err)
		}

		plaintext, err := crypto.Decrypt(key, ciphertext)
		if err != nil {
			return 0, 0, fmt.Errorf("failed to decrypt %s - wrong passphrase, or the blob is corrupt: %w", f.Path, err)
		}

		if err := writePulledFile(vaultRoot, f.Path, plaintext); err != nil {
			return 0, 0, fmt.Errorf("failed to write %s: %w", f.Path, err)
		}
	}

	return manifest.Generation, len(manifest.Files), nil
}

// checkManifestGeneration compares the generation inside the decrypted
// manifest (which the server cannot alter) with what the server claims and
// with the newest generation this device has seen.
func checkManifestGeneration(inner, server, lastSeen int64) error {
	if inner != 0 && inner != server {
		return fmt.Errorf("manifest says generation %d but the server reported %d", inner, server)
	}
	if inner < lastSeen {
		return fmt.Errorf("%w (server offered generation %d, this device last synced %d)", ErrRollback, inner, lastSeen)
	}
	return nil
}

// writePulledFile writes data to rel inside root, creating parent folders.
func writePulledFile(root *os.Root, rel string, data []byte) error {
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return root.WriteFile(rel, data, 0o644)
}
