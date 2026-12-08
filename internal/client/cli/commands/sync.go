package commands

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mtiluk/potok/internal/client/crypto"
	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/mtiluk/potok/internal/client/vault"
	"github.com/mtiluk/potok/internal/protocol"
)

// ErrRollback means the server offered a manifest older than one this device
// has already pushed or pulled: the server is serving stale or replayed data.
var ErrRollback = errors.New("the server's copy of this vault is older than the one this device last synced")

// ErrBehind means another device has pushed since this one last synced.
// Pushing now would throw its changes away, so the user must pull first.
var ErrBehind = errors.New("the server has changes this device has not pulled yet; run `potok pull` first")

// errNoManifest means the vault exists on the server but has never been pushed.
var errNoManifest = errors.New("vault has no manifest yet")

// fetchManifest downloads and decrypts the vault's manifest and checks its
// generation against what the server claims and what this device last saw.
// found is false if the vault has never been pushed.
func fetchManifest(client *transport.Client, name string, key []byte, lastSeen int64) (m protocol.Manifest, generation int64, found bool, err error) {
	ciphertext, generation, found, err := client.FetchManifest(name)
	if err != nil || !found {
		return protocol.Manifest{}, 0, found, err
	}

	plaintext, err := crypto.Decrypt(key, ciphertext)
	if err != nil {
		return protocol.Manifest{}, 0, false, fmt.Errorf("%w: failed to decrypt manifest - wrong passphrase, or the ciphertext is corrupt: %v", ErrFatal, err)
	}
	if err := json.Unmarshal(plaintext, &m); err != nil {
		return protocol.Manifest{}, 0, false, fmt.Errorf("failed to parse decrypted manifest: %w", err)
	}
	if err := checkManifestGeneration(m.Generation, generation, lastSeen); err != nil {
		return protocol.Manifest{}, 0, false, err
	}
	return m, generation, true, nil
}

// remoteFile is a manifest entry this computer can store, with where.
type remoteFile struct {
	protocol.ManifestFile
	// local is the path relative to the vault folder, in OS form.
	local string
	// key identifies the file on this filesystem: its manifest path, case
	// folded if the filesystem ignores case.
	key string
}

// fileKey is how files are matched up on this filesystem.
func fileKey(manifestPath string, caseInsensitive bool) string {
	if caseInsensitive {
		return vault.FoldCase(manifestPath)
	}
	return manifestPath
}

// placeRemoteFiles works out where each manifest entry goes on this computer.
// Entries this computer cannot store (names the OS forbids, or two names this
// filesystem treats as one) are returned in unplaced with a reason in skipped.
// A manifest path that would escape the vault is an error.
func placeRemoteFiles(m protocol.Manifest, caseInsensitive bool) (placed []remoteFile, unplaced []protocol.ManifestFile, skipped []string, err error) {
	legacy := m.Version == 0
	taken := make(map[string]string, len(m.Files))
	for _, f := range m.Files {
		local, err := vault.FromManifestPath(f.Path, legacy)
		if errors.Is(err, vault.ErrUnsafePath) {
			return nil, nil, nil, fmt.Errorf("%w: refusing to sync: manifest %w", ErrFatal, err)
		}
		if err != nil {
			unplaced = append(unplaced, f)
			skipped = append(skipped, err.Error())
			continue
		}
		key := fileKey(vault.ToManifestPath(local), caseInsensitive)
		if other, dup := taken[key]; dup {
			unplaced = append(unplaced, f)
			skipped = append(skipped, fmt.Sprintf("%q: this filesystem treats it as the same file as %q", f.Path, other))
			continue
		}
		taken[key] = f.Path
		placed = append(placed, remoteFile{ManifestFile: f, local: local, key: key})
	}
	return placed, unplaced, skipped, nil
}

// localFile is a file found in the vault folder.
type localFile struct {
	vault.FileInfo
	manifestPath string
}

// scanLocal lists the vault folder's files keyed by fileKey. It refuses two
// names that become one manifest path (the same name in composed and
// decomposed Unicode on Linux), rather than silently dropping one.
func scanLocal(root string, caseInsensitive bool) (map[string]localFile, []localFile, error) {
	files, err := vault.ScanVault(root)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to scan vault: %w", err)
	}
	byKey := make(map[string]localFile, len(files))
	byPath := make(map[string]string, len(files))
	ordered := make([]localFile, 0, len(files))
	for _, f := range files {
		mp := vault.ToManifestPath(f.Path)
		if other, dup := byPath[mp]; dup {
			return nil, nil, fmt.Errorf("%q and %q have the same name once normalised; rename one of them", other, f.Path)
		}
		byPath[mp] = f.Path
		lf := localFile{FileInfo: f, manifestPath: mp}
		byKey[fileKey(mp, caseInsensitive)] = lf
		ordered = append(ordered, lf)
	}
	return byKey, ordered, nil
}

// pushResult is what pushVaultFiles reports back.
type pushResult struct {
	Generation int64
	Files      int
	// Uploaded is how many files had changed and were uploaded; the rest
	// reused blobs already on the server.
	Uploaded int
	// Pruned is how many unused blobs the server deleted afterwards.
	Pruned int
	// NoChange means the server already matched the folder, so nothing was
	// pushed and the generation did not move.
	NoChange bool
	// Warnings lists files that will not pull on every platform, and
	// anything that went wrong after the push itself succeeded.
	Warnings []string
	// State is what this device and the server now agree on.
	State syncState
}

// pushVaultFiles makes the server's copy of the vault match the folder at
// root. Only files whose content changed are uploaded. lastSeen is the
// generation this device last synced: the push is refused if the server is
// behind it (rollback) or ahead of it (another device pushed; pull first).
// Afterwards it asks the server to delete blobs nothing refers to any more.
func pushVaultFiles(client *transport.Client, name, root string, key []byte, lastSeen int64) (pushResult, error) {
	return pushWith(client, name, root, key, key, nil, lastSeen)
}

// newKDF is the key derivation a re-keying push moves the vault to.
type newKDF struct {
	salt   []byte
	params crypto.KDFParams
}

// rekeyVaultFiles pushes the vault like pushVaultFiles, but encrypted under a
// key derived from passphrase with a fresh salt and crypto.DefaultKDFParams.
// The server switches the vault's salt, parameters and manifest in one step.
// Every file is uploaded again, and the blobs under the old key are pruned.
func rekeyVaultFiles(client *transport.Client, name, root string, oldKey, passphrase []byte, lastSeen int64) (pushResult, error) {
	salt, err := crypto.NewSalt()
	if err != nil {
		return pushResult{}, err
	}
	params := crypto.DefaultKDFParams
	newKey, err := crypto.DeriveKey(passphrase, salt, params)
	if err != nil {
		return pushResult{}, err
	}
	return pushWith(client, name, root, oldKey, newKey, &newKDF{salt: salt, params: params}, lastSeen)
}

// pushWith reads the current manifest with readKey and encrypts everything it
// uploads with writeKey. When rekey is set the keys differ, so nothing on the
// server can be reused, and the manifest is committed with the new settings.
func pushWith(client *transport.Client, name, root string, readKey, writeKey []byte, rekey *newKDF, lastSeen int64) (pushResult, error) {
	key := writeKey
	generation, err := client.CurrentManifestGeneration(name)
	if err != nil {
		return pushResult{}, err
	}
	if generation < lastSeen {
		return pushResult{}, fmt.Errorf("%w: %w (server is at generation %d, this device last synced %d)", ErrFatal, ErrRollback, generation, lastSeen)
	}
	if generation > lastSeen {
		return pushResult{}, fmt.Errorf("%w (server is at generation %d, this device last synced %d)", ErrBehind, generation, lastSeen)
	}

	// The current manifest says which contents the server already has, and
	// which files this computer could not pull and so must carry over.
	var remote protocol.Manifest
	if generation > 0 {
		var found bool
		remote, _, found, err = fetchManifest(client, name, readKey, lastSeen)
		if err != nil {
			return pushResult{}, err
		}
		if !found {
			return pushResult{}, fmt.Errorf("server reports generation %d but has no manifest", generation)
		}
	}
	reuse := make(map[string]string, len(remote.Files))
	for _, f := range remote.Files {
		if f.Hash != "" && rekey == nil {
			reuse[f.Hash] = f.BlobID
		}
	}

	caseInsensitive := false
	if len(remote.Files) > 0 {
		r, err := os.OpenRoot(root)
		if err != nil {
			return pushResult{}, fmt.Errorf("failed to open vault folder: %w", err)
		}
		caseInsensitive, err = isCaseInsensitive(r)
		r.Close()
		if err != nil {
			return pushResult{}, fmt.Errorf("failed to check the vault folder's filesystem: %w", err)
		}
	}

	_, files, err := scanLocal(root, caseInsensitive)
	if err != nil {
		return pushResult{}, err
	}

	manifest := protocol.Manifest{
		Version:    protocol.ManifestVersion,
		Generation: generation + 1,
		Files:      make([]protocol.ManifestFile, 0, len(files)),
	}
	state := syncState{Generation: generation + 1, Files: make(map[string]string, len(files))}
	manifestPaths := make([]string, 0, len(files))
	uploaded := 0

	for _, f := range files {
		blobID, ok := reuse[f.Hash]
		if !ok {
			plaintext, err := os.ReadFile(filepath.Join(root, f.Path))
			if err != nil {
				return pushResult{}, fmt.Errorf("failed to read %s: %w", f.Path, err)
			}
			// The file may have changed since it was scanned; describe what
			// is actually uploaded.
			sum := sha256.Sum256(plaintext)
			f.Hash = hex.EncodeToString(sum[:])
			f.Size = int64(len(plaintext))

			ciphertext, err := crypto.Encrypt(key, plaintext)
			if err != nil {
				return pushResult{}, fmt.Errorf("failed to encrypt %s: %w", f.Path, err)
			}
			blobID, err = client.UploadBlob(name, ciphertext)
			if err != nil {
				return pushResult{}, fmt.Errorf("failed to upload %s: %w", f.Path, err)
			}
			reuse[f.Hash] = blobID
			uploaded++
		}

		manifest.Files = append(manifest.Files, protocol.ManifestFile{
			Path:    f.manifestPath,
			BlobID:  blobID,
			Size:    f.Size,
			ModTime: f.ModTime,
			Hash:    f.Hash,
		})
		state.Files[f.manifestPath] = f.Hash
		manifestPaths = append(manifestPaths, f.manifestPath)
	}

	// Files this computer cannot store were never pulled here; their absence
	// from the folder is not a deletion, so keep them.
	var dropped []string
	if len(remote.Files) > 0 {
		_, unplaced, _, err := placeRemoteFiles(remote, caseInsensitive)
		if err != nil {
			return pushResult{}, err
		}
		have := make(map[string]bool, len(manifest.Files))
		for _, f := range manifest.Files {
			have[f.Path] = true
		}
		for _, f := range unplaced {
			if remote.Version == 0 {
				// Legacy manifests used the pusher's separator, so the path
				// cannot be carried into a new manifest safely.
				dropped = append(dropped, f.Path)
				continue
			}
			if have[f.Path] {
				continue
			}
			if rekey != nil {
				// Its blob is under the old key; re-encrypt it.
				f.BlobID, err = reencryptBlob(client, name, f.BlobID, readKey, writeKey)
				if err != nil {
					return pushResult{}, fmt.Errorf("failed to re-encrypt %s: %w", f.Path, err)
				}
			}
			manifest.Files = append(manifest.Files, f)
			have[f.Path] = true
		}
	}

	// Nothing changed: don't make every device pull a new generation.
	if rekey == nil && generation > 0 && sameFiles(remote.Files, manifest.Files) {
		state.Generation = generation
		result := pushResult{
			Generation: generation,
			Files:      len(files),
			NoChange:   true,
			Warnings:   vault.PortabilityWarnings(manifestPaths),
			State:      state,
		}
		for _, p := range dropped {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%q could not be stored on this computer and was pushed from an older potok, so it was left out; push from the device that has it to keep it", p))
		}
		if len(dropped) == 0 {
			return result, nil
		}
		result.NoChange = false // dropping a file is a change
	}

	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return pushResult{}, fmt.Errorf("failed to encode manifest: %w", err)
	}
	manifestCiphertext, err := crypto.Encrypt(key, manifestJSON)
	if err != nil {
		return pushResult{}, fmt.Errorf("failed to encrypt manifest: %w", err)
	}

	var newGeneration int64
	if rekey != nil {
		newGeneration, err = client.RekeyVault(name, rekey.salt, rekey.params, generation, manifestCiphertext)
	} else {
		newGeneration, err = client.PutManifest(name, generation, manifestCiphertext)
	}
	if errors.Is(err, transport.ErrConflict) {
		return pushResult{}, fmt.Errorf("%w (another device pushed while this push was running)", ErrBehind)
	}
	if err != nil {
		return pushResult{}, err
	}
	if newGeneration != manifest.Generation {
		return pushResult{}, fmt.Errorf("server stored the manifest as generation %d, expected %d", newGeneration, manifest.Generation)
	}

	result := pushResult{
		Generation: newGeneration,
		Files:      len(files),
		Uploaded:   uploaded,
		Warnings:   vault.PortabilityWarnings(manifestPaths),
		State:      state,
	}
	for _, p := range dropped {
		result.Warnings = append(result.Warnings, fmt.Sprintf("%q could not be stored on this computer and was pushed from an older potok, so it was left out; push from the device that has it to keep it", p))
	}

	// The push has succeeded; cleaning up old blobs is best effort.
	keep := make([]string, 0, len(manifest.Files))
	for _, f := range manifest.Files {
		keep = append(keep, f.BlobID)
	}
	pruned, err := client.PruneBlobs(name, newGeneration, keep)
	switch {
	case errors.Is(err, transport.ErrConflict):
		// Another device pushed in the meantime; its push will prune.
	case err != nil:
		result.Warnings = append(result.Warnings, fmt.Sprintf("could not delete old file versions on the server: %v", err))
	default:
		result.Pruned = pruned
	}

	return result, nil
}

// sameFiles reports whether two manifests list the same files with the same
// content. Modification times are ignored: touching a file is not a change.
func sameFiles(a, b []protocol.ManifestFile) bool {
	if len(a) != len(b) {
		return false
	}
	type entry struct{ blob, hash string }
	m := make(map[string]entry, len(a))
	for _, f := range a {
		if f.Hash == "" {
			return false // an old manifest without hashes; rewrite it once
		}
		m[f.Path] = entry{f.BlobID, f.Hash}
	}
	for _, f := range b {
		if e, ok := m[f.Path]; !ok || e != (entry{f.BlobID, f.Hash}) {
			return false
		}
	}
	return true
}

// reencryptBlob downloads a blob, decrypts it with oldKey, and uploads it
// encrypted with newKey, returning the new blob's ID.
func reencryptBlob(client *transport.Client, name, blobID string, oldKey, newKey []byte) (string, error) {
	ciphertext, err := client.DownloadBlob(name, blobID)
	if err != nil {
		return "", err
	}
	plaintext, err := crypto.Decrypt(oldKey, ciphertext)
	if err != nil {
		return "", err
	}
	ciphertext, err = crypto.Encrypt(newKey, plaintext)
	if err != nil {
		return "", err
	}
	return client.UploadBlob(name, ciphertext)
}

// pullResult is what pullVaultFiles reports back.
type pullResult struct {
	// Generation of the pulled manifest.
	Generation int64
	// Files is how many files the manifest has that this computer can store.
	Files int
	// Written lists files created or updated from the server.
	Written []string
	// Deleted lists files removed because another device deleted them.
	Deleted []string
	// Conflicts lists files changed both here and on another device. The
	// local version is kept and the other one saved next to it.
	Conflicts []string
	// Kept lists local changes pull left alone, with why.
	Kept []string
	// Skipped lists files that could not be stored on this computer, with why.
	Skipped []string
	// State is what this device and the server now agree on.
	State syncState
}

// pullVaultFiles brings the server's changes into the folder at root without
// losing local ones. base is the vault as this device last synced it (nil if
// unknown); comparing it with the local and remote copies shows who changed
// what:
//
//   - changed only on the server: updated here (with its modification time);
//   - changed only here: kept, for the next push to send;
//   - changed on both: the local file is kept and the server's version is
//     written beside it as a "sync-conflict" copy;
//   - deleted on the server and unchanged here: deleted here;
//   - deleted on the server but changed here: kept;
//   - deleted here and unchanged on the server: stays deleted.
//
// Without a base nothing is deleted, and differing files become conflicts.
// Manifests older than lastSeen and paths that would land outside root are
// refused. Files whose names this filesystem cannot store are skipped.
func pullVaultFiles(client *transport.Client, name, root string, key []byte, lastSeen int64, base map[string]string) (pullResult, error) {
	manifest, serverGeneration, found, err := fetchManifest(client, name, key, lastSeen)
	if err != nil {
		return pullResult{}, err
	}
	if !found {
		return pullResult{}, errNoManifest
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

	// Work out every file's local path before touching anything, so an unsafe
	// manifest changes nothing on disk.
	remote, _, skipped, err := placeRemoteFiles(manifest, caseInsensitive)
	if err != nil {
		return pullResult{}, err
	}

	local, localFiles, err := scanLocal(root, caseInsensitive)
	if err != nil {
		return pullResult{}, err
	}

	baseByKey := make(map[string]string, len(base))
	for p, h := range base {
		baseByKey[fileKey(p, caseInsensitive)] = h
	}

	result := pullResult{
		Generation: serverGeneration,
		Files:      len(remote),
		Skipped:    skipped,
		State:      syncState{Generation: serverGeneration, Files: make(map[string]string, len(remote))},
	}

	// download fetches a file's content and checks it against the manifest.
	download := func(f remoteFile) ([]byte, string, error) {
		ciphertext, err := client.DownloadBlob(name, f.BlobID)
		if err != nil {
			return nil, "", fmt.Errorf("failed to download %s: %w", f.local, err)
		}
		plaintext, err := crypto.Decrypt(key, ciphertext)
		if err != nil {
			return nil, "", fmt.Errorf("%w: failed to decrypt %s - wrong passphrase, or the blob is corrupt: %v", ErrFatal, f.local, err)
		}
		sum := sha256.Sum256(plaintext)
		hash := hex.EncodeToString(sum[:])
		if f.Hash != "" && f.Hash != hash {
			return nil, "", fmt.Errorf("%w: %s does not match the manifest's hash", ErrFatal, f.local)
		}
		return plaintext, hash, nil
	}

	write := func(rel string, f remoteFile, data []byte) error {
		if err := writePulledFile(vaultRoot, rel, data); err != nil {
			return fmt.Errorf("failed to write %s: %w", rel, err)
		}
		if !f.ModTime.IsZero() {
			if err := vaultRoot.Chtimes(rel, f.ModTime, f.ModTime); err != nil {
				return fmt.Errorf("failed to set the modification time of %s: %w", rel, err)
			}
		}
		return nil
	}

	inRemote := make(map[string]bool, len(remote))
	for _, f := range remote {
		inRemote[f.key] = true
		l, hasLocal := local[f.key]
		baseHash, inBase := baseByKey[f.key]
		remoteHash := f.Hash

		var data []byte
		if remoteHash == "" {
			// Old manifests have no hashes: the content is the only way to
			// tell whether the file changed.
			data, remoteHash, err = download(f)
			if err != nil {
				return pullResult{}, err
			}
		}
		result.State.Files[f.Path] = remoteHash

		switch {
		case hasLocal && l.Hash == remoteHash:
			continue // already the same
		case !hasLocal && inBase && baseHash == remoteHash:
			// Deleted here since the last sync, unchanged on the server:
			// the deletion stands, and the next push sends it.
			result.Kept = append(result.Kept, fmt.Sprintf("%s: deleted on this computer; not restored", f.local))
			continue
		case hasLocal && inBase && baseHash == remoteHash:
			// Changed only here; the next push sends it.
			continue
		}

		if data == nil {
			data, _, err = download(f)
			if err != nil {
				return pullResult{}, err
			}
		}

		if hasLocal && !(inBase && baseHash == l.Hash) {
			// Changed on both sides (or no record of the last sync): keep
			// the local file and put the server's next to it.
			copyPath, err := conflictPath(vaultRoot, l.Path, time.Now())
			if err != nil {
				return pullResult{}, err
			}
			if err := write(copyPath, f, data); err != nil {
				return pullResult{}, err
			}
			result.Conflicts = append(result.Conflicts, copyPath)
			continue
		}

		// New, or changed only on the server. Write to the local file's own
		// name if it has one (it may differ in case).
		target := f.local
		if hasLocal {
			target = l.Path
		}
		if err := write(target, f, data); err != nil {
			return pullResult{}, err
		}
		result.Written = append(result.Written, target)
	}

	for _, l := range localFiles {
		k := fileKey(l.manifestPath, caseInsensitive)
		if inRemote[k] {
			continue
		}
		baseHash, inBase := baseByKey[k]
		if !inBase {
			continue // new here; the next push sends it
		}
		if baseHash != l.Hash {
			result.Kept = append(result.Kept, fmt.Sprintf("%s: deleted on another device but changed here; kept", l.Path))
			continue
		}
		if err := vaultRoot.Remove(l.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return pullResult{}, fmt.Errorf("failed to delete %s: %w", l.Path, err)
		}
		removeEmptyParents(vaultRoot, l.Path)
		result.Deleted = append(result.Deleted, l.Path)
	}

	return result, nil
}

// conflictPath picks a free name for the server's copy of a conflicting
// file: "notes/idea.md" becomes "notes/idea.sync-conflict-20260102-150405.md".
func conflictPath(root *os.Root, rel string, now time.Time) (string, error) {
	ext := filepath.Ext(rel)
	stem := strings.TrimSuffix(rel, ext)
	stamp := now.Format("20060102-150405")
	for i := 1; i < 1000; i++ {
		candidate := stem + ".sync-conflict-" + stamp + ext
		if i > 1 {
			candidate = fmt.Sprintf("%s.sync-conflict-%s-%d%s", stem, stamp, i, ext)
		}
		if _, err := root.Lstat(candidate); errors.Is(err, fs.ErrNotExist) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no free name for a conflict copy of %s", rel)
}

// removeEmptyParents removes the folders above rel that are now empty.
func removeEmptyParents(root *os.Root, rel string) {
	for dir := filepath.Dir(rel); dir != "." && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if root.Remove(dir) != nil {
			return // not empty, or not ours to remove
		}
	}
}

// checkManifestGeneration compares the generation inside the decrypted
// manifest (which the server cannot alter) with what the server claims and
// with the newest generation this device has seen.
func checkManifestGeneration(inner, server, lastSeen int64) error {
	if inner != 0 && inner != server {
		return fmt.Errorf("%w: manifest says generation %d but the server reported %d", ErrFatal, inner, server)
	}
	if inner < lastSeen {
		return fmt.Errorf("%w: %w (server offered generation %d, this device last synced %d)", ErrFatal, ErrRollback, inner, lastSeen)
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
