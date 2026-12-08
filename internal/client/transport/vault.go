package transport

import (
	"net/url"
	"strings"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mtiluk/potok/internal/client/crypto"
)

type Vault struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	KDFSalt      []byte    `json:"kdf_salt"`
	KDFTime      uint32    `json:"kdf_time"`
	KDFMemoryKiB uint32    `json:"kdf_memory_kib"`
	KDFThreads   uint8     `json:"kdf_threads"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// KDFParams returns the Argon2id settings the vault's key is derived with.
func (v Vault) KDFParams() crypto.KDFParams {
	return crypto.KDFParams{Time: v.KDFTime, MemoryKiB: v.KDFMemoryKiB, Threads: v.KDFThreads}
}

var ErrConflict = errors.New("manifest changed on the server since the last push - pull first, then push again")

func (c *Client) FetchVault(name string) (v Vault, found bool, err error) {
	response, err := c.RequestJSON(http.MethodGet, VaultPath(name), &v)
	if err != nil {
		return Vault{}, false, err
	}
	switch response.StatusCode {
	case http.StatusOK:
		return v, true, nil
	case http.StatusNotFound:
		return Vault{}, false, nil
	default:
		return Vault{}, false, fmt.Errorf("failed to look up vault %q: %s", name, response.Status)
	}
}

func (c *Client) GetOrCreateVault(name string) (Vault, error) {
	v, found, err := c.FetchVault(name)
	if err != nil {
		return Vault{}, err
	}
	if found {
		return v, nil
	}

	createResp, err := c.RequestJSONBody(http.MethodPost, "/vaults", struct {
		Name string `json:"name"`
	}{name}, nil)
	if err != nil {
		return Vault{}, err
	}
	// 409 means another device created it at the same moment; use that one.
	if createResp.StatusCode != http.StatusCreated && createResp.StatusCode != http.StatusConflict {
		return Vault{}, fmt.Errorf("failed to create vault %q on the server: %s", name, createResp.Status)
	}

	v, found, err = c.FetchVault(name)
	if err != nil {
		return Vault{}, err
	}
	if !found {
		return Vault{}, fmt.Errorf("vault %q was created but could not be found immediately after", name)
	}
	return v, nil
}

func (c *Client) UploadBlob(vaultName string, ciphertext []byte) (string, error) {
	sum := sha256.Sum256(ciphertext)
	blobID := hex.EncodeToString(sum[:])

	response, err := c.RequestBody(http.MethodPut, VaultPath(vaultName, "blobs", blobID), "application/octet-stream", bytes.NewReader(ciphertext))
	if err != nil {
		return "", err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upload rejected (%s): %s", response.Status, ReadMessage(response))
	}

	return blobID, nil
}

// ErrBlobMismatch means the server returned bytes that do not hash to the
// requested blob ID, so it sent a different (or corrupted) file.
var ErrBlobMismatch = errors.New("server returned a blob that does not match its ID")

// DownloadBlob fetches a blob and checks that its SHA-256 matches blobID.
// Blob IDs come from the encrypted, authenticated manifest, so this stops the
// server from swapping one file's contents for another's within a vault.
func (c *Client) DownloadBlob(vaultName, blobID string) ([]byte, error) {
	response, err := c.Request(http.MethodGet, VaultPath(vaultName, "blobs", blobID))
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed (%s): %s", response.Status, ReadMessage(response))
	}

	ciphertext, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(ciphertext)
	if hex.EncodeToString(sum[:]) != blobID {
		return nil, fmt.Errorf("%w: %s", ErrBlobMismatch, blobID)
	}
	return ciphertext, nil
}

type manifestGetResponse struct {
	Generation int64  `json:"generation"`
	Ciphertext string `json:"ciphertext"`
}

type manifestPutRequest struct {
	ExpectedGeneration int64  `json:"expected_generation"`
	Ciphertext         string `json:"ciphertext"`
}

type manifestPutResponse struct {
	Generation int64 `json:"generation"`
}

func (c *Client) CurrentManifestGeneration(vaultName string) (int64, error) {
	var m manifestGetResponse
	response, err := c.RequestJSON(http.MethodGet, VaultPath(vaultName, "manifest"), &m)
	if err != nil {
		return 0, err
	}
	switch response.StatusCode {
	case http.StatusOK:
		return m.Generation, nil
	case http.StatusNotFound:
		return 0, nil
	default:
		return 0, fmt.Errorf("failed to check current manifest generation: %s", response.Status)
	}
}

// FetchManifest returns the vault's encrypted manifest and the generation
// the server reports for it. The generation is not authenticated; callers
// should trust the one inside the decrypted manifest.
func (c *Client) FetchManifest(vaultName string) (ciphertext []byte, generation int64, found bool, err error) {
	var m manifestGetResponse
	response, err := c.RequestJSON(http.MethodGet, VaultPath(vaultName, "manifest"), &m)
	if err != nil {
		return nil, 0, false, err
	}
	switch response.StatusCode {
	case http.StatusOK:
		ciphertext, err := base64.StdEncoding.DecodeString(m.Ciphertext)
		if err != nil {
			return nil, 0, false, fmt.Errorf("server returned a non-base64 manifest ciphertext: %w", err)
		}
		return ciphertext, m.Generation, true, nil
	case http.StatusNotFound:
		return nil, 0, false, nil
	default:
		return nil, 0, false, fmt.Errorf("failed to fetch manifest: %s", response.Status)
	}
}

// PutManifest replaces the manifest if the server is still at
// expectedGeneration, and returns the new generation.
func (c *Client) PutManifest(vaultName string, expectedGeneration int64, ciphertext []byte) (int64, error) {
	var out manifestPutResponse
	response, err := c.RequestJSONBody(http.MethodPut, VaultPath(vaultName, "manifest"), manifestPutRequest{
		ExpectedGeneration: expectedGeneration,
		Ciphertext:         base64.StdEncoding.EncodeToString(ciphertext),
	}, &out)
	if err != nil {
		return 0, err
	}

	if response.StatusCode == http.StatusConflict {
		return 0, ErrConflict
	}
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("failed to push manifest: %s", response.Status)
	}

	return out.Generation, nil
}

type pruneRequest struct {
	ExpectedGeneration int64    `json:"expected_generation"`
	Keep               []string `json:"keep"`
}

type pruneResponse struct {
	Pruned int `json:"pruned"`
}

// PruneBlobs asks the server to delete the vault's blobs that are not in keep.
// The server only does so while the manifest is still at generation, and it
// keeps recently uploaded blobs regardless. It returns how many were deleted.
func (c *Client) PruneBlobs(vaultName string, generation int64, keep []string) (int, error) {
	if keep == nil {
		keep = []string{}
	}
	var out pruneResponse
	response, err := c.RequestJSONBody(http.MethodPost, VaultPath(vaultName, "prune"), pruneRequest{
		ExpectedGeneration: generation,
		Keep:               keep,
	}, &out)
	if err != nil {
		return 0, err
	}
	if response.StatusCode == http.StatusConflict {
		return 0, ErrConflict
	}
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("failed to prune blobs: %s", response.Status)
	}
	return out.Pruned, nil
}

type rekeyRequest struct {
	KDFSalt            []byte `json:"kdf_salt"`
	KDFTime            uint32 `json:"kdf_time"`
	KDFMemoryKiB       uint32 `json:"kdf_memory_kib"`
	KDFThreads         uint8  `json:"kdf_threads"`
	ExpectedGeneration int64  `json:"expected_generation"`
	Ciphertext         string `json:"ciphertext"`
}

// RekeyVault switches the vault to a new salt and key derivation parameters
// and replaces its manifest with one encrypted under the new key, if the
// server is still at expectedGeneration. It returns the new generation.
func (c *Client) RekeyVault(vaultName string, salt []byte, p crypto.KDFParams, expectedGeneration int64, ciphertext []byte) (int64, error) {
	var out manifestPutResponse
	response, err := c.RequestJSONBody(http.MethodPut, VaultPath(vaultName, "kdf"), rekeyRequest{
		KDFSalt:            salt,
		KDFTime:            p.Time,
		KDFMemoryKiB:       p.MemoryKiB,
		KDFThreads:         p.Threads,
		ExpectedGeneration: expectedGeneration,
		Ciphertext:         base64.StdEncoding.EncodeToString(ciphertext),
	}, &out)
	if err != nil {
		return 0, err
	}
	if response.StatusCode == http.StatusConflict {
		return 0, ErrConflict
	}
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("failed to re-key vault: %s", response.Status)
	}
	return out.Generation, nil
}

// VaultPath builds the request path for a vault, or for something under it,
// escaping each segment so a vault name such as "notes#1" or "50%" reaches
// the server intact.
func VaultPath(name string, sub ...string) string {
	segments := append([]string{"vaults", name}, sub...)
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return "/" + strings.Join(segments, "/")
}
