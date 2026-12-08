package commands

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mtiluk/potok/internal/client/config"
)

// syncState records what this device and the server last agreed a vault
// contained. Pull compares it with the local and remote copies to tell who
// changed or deleted a file since then (a three-way merge).
type syncState struct {
	// Generation is the manifest generation the files below come from.
	Generation int64 `json:"generation"`
	// Files maps each manifest path to the hex SHA-256 of its plaintext.
	Files map[string]string `json:"files"`
}

// syncStatePath is where a vault's sync state lives. The name is hex-encoded
// because vault names may be reserved file names on Windows (CON, NUL, ...).
func syncStatePath(vaultName string) (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "state", hex.EncodeToString([]byte(vaultName))+".json"), nil
}

// loadSyncState returns the vault's sync state, or nil if there is none.
func loadSyncState(vaultName string) (*syncState, error) {
	path, err := syncStatePath(vaultName)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sync state: %w", err)
	}
	var st syncState
	if err := json.Unmarshal(data, &st); err != nil {
		// A damaged state file only costs us the ability to spot deletions
		// on the next pull; start again rather than fail.
		return nil, nil
	}
	return &st, nil
}

// saveSyncState writes the vault's sync state atomically. It lists file
// names, so it is private to the user like the config.
func saveSyncState(vaultName string, st syncState) error {
	path, err := syncStatePath(vaultName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// deleteSyncState forgets the vault's sync state.
func deleteSyncState(vaultName string) error {
	path, err := syncStatePath(vaultName)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// baseFor returns the files of st if it describes generation lastSeen, the
// state this device last synced. Otherwise there is no trustworthy base and
// pull falls back to never deleting anything.
func baseFor(st *syncState, lastSeen int64) map[string]string {
	if st == nil || lastSeen == 0 || st.Generation != lastSeen || st.Files == nil {
		return nil
	}
	return st.Files
}
