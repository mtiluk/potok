package http

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtiluk/potok/internal/server/store"
)

// Bounds on the key derivation settings a client may give a vault. They match
// what clients will accept back.
const (
	minKDFSaltLen   = 16
	maxKDFSaltLen   = 64
	minKDFMemoryKiB = 64 * 1024
	maxKDFMemoryKiB = 2 * 1024 * 1024
	minKDFTime      = 1
	maxKDFTime      = 10
	minKDFThreads   = 1
	maxKDFThreads   = 16
)

// RekeyVault replaces a vault's key derivation salt and parameters together
// with its manifest, which the client has re-encrypted under the new key.
// Both change in one transaction, and only if the manifest is still at
// expected_generation (409 otherwise), so no client ever sees a salt that
// does not match the manifest.
func (h *Handler) RekeyVault(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	vaultName := r.PathValue("name")
	if vaultName == "" {
		http.Error(w, "vault name is required", http.StatusBadRequest)
		return
	}

	vault, err := h.store.VaultByName(r.Context(), user.ID, vaultName)
	if err != nil {
		if err == store.ErrVaultNotFound {
			http.Error(w, "vault not found", http.StatusNotFound)
			return
		}
		internalError(w, r, err)
		return
	}

	var body struct {
		KDFSalt            []byte `json:"kdf_salt"`
		KDFTime            uint32 `json:"kdf_time"`
		KDFMemoryKiB       uint32 `json:"kdf_memory_kib"`
		KDFThreads         uint8  `json:"kdf_threads"`
		ExpectedGeneration int64  `json:"expected_generation"`
		Ciphertext         string `json:"ciphertext"`
	}
	if !limitBody(w, r, h.maxManifest()) {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if isTooLarge(err) {
			http.Error(w, "manifest too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}

	switch {
	case len(body.KDFSalt) < minKDFSaltLen || len(body.KDFSalt) > maxKDFSaltLen:
		http.Error(w, "kdf_salt must be 16-64 bytes", http.StatusBadRequest)
		return
	case body.KDFMemoryKiB < minKDFMemoryKiB || body.KDFMemoryKiB > maxKDFMemoryKiB:
		http.Error(w, "kdf_memory_kib must be between 65536 and 2097152", http.StatusBadRequest)
		return
	case body.KDFTime < minKDFTime || body.KDFTime > maxKDFTime:
		http.Error(w, "kdf_time must be between 1 and 10", http.StatusBadRequest)
		return
	case body.KDFThreads < minKDFThreads || body.KDFThreads > maxKDFThreads:
		http.Error(w, "kdf_threads must be between 1 and 16", http.StatusBadRequest)
		return
	case body.ExpectedGeneration < 0:
		http.Error(w, "expected_generation must not be negative", http.StatusBadRequest)
		return
	case body.Ciphertext == "":
		http.Error(w, "ciphertext is required", http.StatusBadRequest)
		return
	}

	ciphertext, err := base64.StdEncoding.DecodeString(body.Ciphertext)
	if err != nil {
		http.Error(w, "ciphertext must be base64-encoded", http.StatusBadRequest)
		return
	}

	manifest, err := h.store.RekeyVault(r.Context(), vault.ID, store.KDF{
		Salt:      body.KDFSalt,
		Time:      body.KDFTime,
		MemoryKiB: body.KDFMemoryKiB,
		Threads:   body.KDFThreads,
	}, body.ExpectedGeneration, ciphertext)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrManifestConflict):
			http.Error(w, "manifest generation conflict", http.StatusConflict)
		case errors.Is(err, store.ErrVaultNotFound):
			http.Error(w, "vault not found", http.StatusNotFound)
		default:
			internalError(w, r, err)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Generation int64 `json:"generation"`
	}{manifest.Generation})
}
