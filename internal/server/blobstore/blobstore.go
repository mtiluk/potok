package blobstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrNotFound = errors.New("not found")

	// ErrHashMismatch means the uploaded bytes do not hash to the blob ID.
	ErrHashMismatch = errors.New("blob id does not match content hash")

	errInvalidID = errors.New("invalid ID")
)

type Store struct {
	dataDir string
}

func New(dataDir string) *Store {
	return &Store{dataDir: dataDir}
}

func validID(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}

	if strings.ContainsAny(s, `/\`) || strings.ContainsRune(s, 0) {
		return false
	}
	return true
}

// ValidBlobID reports whether s looks like a blob ID: a lowercase hex SHA-256.
func ValidBlobID(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (s *Store) vaultDir(vaultID string) string {
	return filepath.Join(s.dataDir, "vaults", vaultID)
}

func (s *Store) blobPath(vaultID, blobID string) string {
	return filepath.Join(s.vaultDir(vaultID), "blobs", blobID)
}

// Put stores r as the blob, without checking its hash.
func (s *Store) Put(vaultID, blobID string, r io.Reader) error {
	_, err := s.put(vaultID, blobID, r, false)
	return err
}

// PutVerified streams r to disk while hashing it, and keeps the blob only if
// its SHA-256 equals blobID; otherwise it returns ErrHashMismatch and leaves
// nothing behind. It never holds the whole blob in memory. It returns the
// number of bytes stored.
func (s *Store) PutVerified(vaultID, blobID string, r io.Reader) (int64, error) {
	return s.put(vaultID, blobID, r, true)
}

func (s *Store) put(vaultID, blobID string, r io.Reader, verify bool) (int64, error) {
	if !validID(vaultID) || !validID(blobID) {
		return 0, errInvalidID
	}

	dir := filepath.Join(s.vaultDir(vaultID), "blobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}

	tmp, err := os.CreateTemp(dir, blobID+".tmp-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	fail := func(err error) (int64, error) {
		tmp.Close()
		os.Remove(tmpPath)
		return 0, err
	}

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		return fail(err)
	}
	if verify && hex.EncodeToString(h.Sum(nil)) != blobID {
		return fail(ErrHashMismatch)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return 0, err
	}

	path := filepath.Join(dir, blobID)
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		// A concurrent upload of the same verified blob may already have put
		// identical bytes in place (Windows refuses to replace an open file).
		if verify {
			if _, statErr := os.Stat(path); statErr == nil {
				return n, nil
			}
		}
		return 0, err
	}

	return n, nil
}

func (s *Store) Get(vaultID, blobID string) (io.ReadCloser, error) {
	if !validID(vaultID) || !validID(blobID) {
		return nil, errInvalidID
	}

	blob, err := os.Open(s.blobPath(vaultID, blobID))
	if err != nil {
		return nil, ErrNotFound
	}

	return blob, nil
}

// Delete removes one blob. Deleting a blob that does not exist is not an error.
func (s *Store) Delete(vaultID, blobID string) error {
	if !validID(vaultID) || !validID(blobID) {
		return errInvalidID
	}
	err := os.Remove(s.blobPath(vaultID, blobID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// DeleteVault removes every blob stored for a vault.
func (s *Store) DeleteVault(vaultID string) error {
	if !validID(vaultID) {
		return errInvalidID
	}
	return os.RemoveAll(s.vaultDir(vaultID))
}
