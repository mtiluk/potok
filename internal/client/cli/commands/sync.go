package commands

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/mtiluk/potok/internal/client/vault"
	"github.com/mtiluk/potok/internal/protocol"
)

// ErrRollback means the server offered a manifest older than one this device
// has already pushed or pulled: the server is serving stale or replayed data.
var ErrRollback = errors.New("the server's copy of this vault is older than the one this device last synced")

// pushResult is what pushVaultFiles reports back.
type pushResult struct {
	Generation int64
	Files      int
	// Warnings lists files that will not pull on every platform.
	Warnings []string
}

// pushVaultFiles encrypts and uploads every file under root, then the
// manifest. lastSeen is the newest generation this device has synced; the
// push is refused if the server claims to be behind it.
func pushVaultFiles(client *transport.Client, name, root string, key []byte, lastSeen int64) (pushResult, error) {
	generation, err := client.CurrentManifestGeneration(name)
	if err != nil {
		return pushResult{}, err
	}
	if generation < lastSeen {
		return pushResult{}, fmt.Errorf("%w (server is at generation %d, this device last synced %d)", ErrRollback, generation, lastSeen)
	}

	files, err := vault.ScanVault(root)
	if err != nil {
		return pushResult{}, fmt.Errorf("failed to scan vault: %w", err)
	}

	manifest := protocol.Manifest{
		Version:    protocol.ManifestVersion,
		Generation: generation + 1,
		Files:      make([]protocol.ManifestFile, 0, len(files)),
	}

	// Two local names can map to one manifest path, e.g. the same name in
	// composed and decomposed Unicode on Linux. Refuse rather than drop one.
	manifestPaths := make([]string, len(files))
	byPath := make(map[string]string, len(files))
	for i, f := range files {
		mp := vault.ToManifestPath(f.Path)
		if other, dup := byPath[mp]; dup {
			return pushResult{}, fmt.Errorf("%q and %q have the same name once normalised; rename one of them", other, f.Path)
		}
		byPath[mp] = f.Path
		manifestPaths[i] = mp
	}

	for i, f := range files {
		plaintext, err := os.ReadFile(filepath.Join(root, f.Path))
		if err != nil {
			return pushResult{}, fmt.Errorf("failed to read %s: %w", f.Path, err)
		}

		ciphertext, err := crypto.Encrypt(key, plaintext)
		if err != nil {
			return pushResult{}, fmt.Errorf("failed to encrypt %s: %w", f.Path, err)
		}

		blobID, err := client.UploadBlob(name, ciphertext)
		if err != nil {
			return pushResult{}, fmt.Errorf("failed to upload %s: %w", f.Path, err)
		}

		manifest.Files = append(manifest.Files, protocol.ManifestFile{
			Path:    manifestPaths[i],
			BlobID:  blobID,
			Size:    f.Size,
			ModTime: f.ModTime,
		})
	}

	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return pushResult{}, fmt.Errorf("failed to encode manifest: %w", err)
	}

	manifestCiphertext, err := crypto.Encrypt(key, manifestJSON)
	if err != nil {
		return pushResult{}, fmt.Errorf("failed to encrypt manifest: %w", err)
	}

	newGeneration, err := client.PutManifest(name, generation, manifestCiphertext)
	if err != nil {
		return pushResult{}, err
	}
	if newGeneration != manifest.Generation {
		return pushResult{}, fmt.Errorf("server stored the manifest as generation %d, expected %d", newGeneration, manifest.Generation)
	}

	return pushResult{
		Generation: newGeneration,
		Files:      len(files),
		Warnings:   vault.PortabilityWarnings(manifestPaths),
	}, nil
}

// errNoManifest means the vault exists on the server but has never been pushed.
var errNoManifest = errors.New("vault has no manifest yet")

// pullResult is what pullVaultFiles reports back.
type pullResult struct {
	// Generation of the pulled manifest (0 for manifests pushed before
	// generations were recorded).
	Generation int64
	Files      int
	// Skipped lists files that could not be stored on this computer, with why.
	Skipped []string
}

// pullVaultFiles downloads, decrypts and writes the vault's files into root.
// It refuses manifests older than lastSeen and file paths that would land
// outside root. Files whose names this filesystem cannot store are skipped
// and reported, rather than failing the whole pull.
func pullVaultFiles(client *transport.Client, name, root string, key []byte, lastSeen int64) (pullResult, error) {
	manifestCiphertext, serverGeneration, found, err := client.FetchManifest(name)
	if err != nil {
		return pullResult{}, err
	}
	if !found {
		return pullResult{}, errNoManifest
	}

	manifestJSON, err := crypto.Decrypt(key, manifestCiphertext)
	if err != nil {
		return pullResult{}, fmt.Errorf("failed to decrypt manifest - wrong passphrase, or the ciphertext is corrupt: %w", err)
	}

	var manifest protocol.Manifest
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		return pullResult{}, fmt.Errorf("failed to parse decrypted manifest: %w", err)
	}

	if err := checkManifestGeneration(manifest.Generation, serverGeneration, lastSeen); err != nil {
		return pullResult{}, err
	}

	// os.Root also refuses paths that escape root through symlinks.
	vaultRoot, err := os.OpenRoot(root)
	if err != nil {
		return pullResult{}, fmt.Errorf("failed to open vault folder: %w", err)
	}
	defer vaultRoot.Close()

	caseInsensitive, err := isCaseInsensitive(vaultRoot)
	if err != nil {
		return pullResult{}, fmt.Errorf("failed to check the vault folder's filesystem: %w", err)
	}

	// Work out every file's local path before writing anything, so an unsafe
	// manifest changes nothing on disk.
	legacy := manifest.Version == 0
	type pullFile struct {
		local  string
		blobID string
	}
	var result pullResult
	var toWrite []pullFile
	taken := make(map[string]string, len(manifest.Files))
	for _, f := range manifest.Files {
		local, err := vault.FromManifestPath(f.Path, legacy)
		if errors.Is(err, vault.ErrUnsafePath) {
			return pullResult{}, fmt.Errorf("refusing to pull: manifest %v", err)
		}
		if err != nil {
			result.Skipped = append(result.Skipped, err.Error())
			continue
		}
		key := filepath.ToSlash(local)
		if caseInsensitive {
			key = vault.FoldCase(key)
		}
		if other, dup := taken[key]; dup {
			result.Skipped = append(result.Skipped, fmt.Sprintf("%q: this filesystem treats it as the same file as %q", f.Path, other))
			continue
		}
		taken[key] = f.Path
		toWrite = append(toWrite, pullFile{local: local, blobID: f.BlobID})
	}

	for _, f := range toWrite {
		ciphertext, err := client.DownloadBlob(name, f.blobID)
		if err != nil {
			return pullResult{}, fmt.Errorf("failed to download %s: %w", f.local, err)
		}

		plaintext, err := crypto.Decrypt(key, ciphertext)
		if err != nil {
			return pullResult{}, fmt.Errorf("failed to decrypt %s - wrong passphrase, or the blob is corrupt: %w", f.local, err)
		}

		if err := writePulledFile(vaultRoot, f.local, plaintext); err != nil {
			return pullResult{}, fmt.Errorf("failed to write %s: %w", f.local, err)
		}
	}

	result.Generation = manifest.Generation
	result.Files = len(toWrite)
	return result, nil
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

// isCaseInsensitive reports whether the filesystem under root treats names
// that differ only in letter case as the same file. It checks the real
// filesystem rather than guessing from the OS: macOS and Linux volumes can be
// either, and so can Windows folders.
func isCaseInsensitive(root *os.Root) (bool, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return false, err
	}
	name := ".potok-CaseProbe-" + hex.EncodeToString(suffix[:])
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	f.Close()
	defer root.Remove(name)

	_, err = root.Stat(strings.ToLower(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
