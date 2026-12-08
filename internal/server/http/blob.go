package http

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/mtiluk/potok/internal/server/blobstore"
	"github.com/mtiluk/potok/internal/server/store"
)

func (h *Handler) PutBlob(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	vaultName := r.PathValue("name")
	blobID := r.PathValue("id")

	if vaultName == "" || blobID == "" {
		http.Error(w, "vault name and blob id are required", http.StatusBadRequest)
		return
	}
	if !blobstore.ValidBlobID(blobID) {
		http.Error(w, "blob id must be a lowercase hex SHA-256", http.StatusBadRequest)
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

	if !limitBody(w, r, h.maxBlob()) {
		return
	}

	// The same blob is often uploaded twice (by a retry, or by two devices).
	// If it is already stored, check the bytes but don't store them again.
	exists, err := h.store.HasBlob(r.Context(), vault.ID, blobID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if exists {
		hash := sha256.New()
		if _, err := io.Copy(hash, r.Body); err != nil {
			if isTooLarge(err) {
				http.Error(w, "blob too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		if hex.EncodeToString(hash.Sum(nil)) != blobID {
			http.Error(w, "blob id does not match content hash", http.StatusBadRequest)
			return
		}
		// Mark it freshly uploaded so a concurrent prune leaves it alone.
		touched, err := h.store.TouchBlob(r.Context(), vault.ID, blobID)
		if err != nil {
			internalError(w, r, err)
			return
		}
		if !touched {
			// Pruned between the two queries; the bytes are already read.
			http.Error(w, "blob was just pruned; upload it again", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Blob already exists\n"))
		return
	}

	size, err := h.blobStore.PutVerified(vault.ID, blobID, r.Body)
	if err != nil {
		switch {
		case errors.Is(err, blobstore.ErrHashMismatch):
			http.Error(w, "blob id does not match content hash", http.StatusBadRequest)
		case isTooLarge(err):
			http.Error(w, "blob too large", http.StatusRequestEntityTooLarge)
		default:
			internalError(w, r, err)
		}
		return
	}

	if err := h.store.PutBlob(r.Context(), vault.ID, blobID, size); err != nil {
		internalError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusCreated)
}

func (h *Handler) GetBlob(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	vaultName := r.PathValue("name")
	blobID := r.PathValue("id")

	if vaultName == "" || blobID == "" {
		http.Error(w, "vault name and blob id are required", http.StatusBadRequest)
		return
	}
	if !blobstore.ValidBlobID(blobID) {
		http.Error(w, "blob id must be a lowercase hex SHA-256", http.StatusBadRequest)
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

	blob, err := h.blobStore.Get(vault.ID, blobID)
	if err != nil {
		if errors.Is(err, blobstore.ErrNotFound) {
			http.Error(w, "blob not found", http.StatusNotFound)
			return
		}

		internalError(w, r, err)
		return
	}
	defer blob.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := io.Copy(w, blob); err != nil {
		internalError(w, r, err)
		return
	}
}

// DefaultPruneGrace is how long a blob is safe from pruning after it was last
// uploaded. Another device may be part-way through a push: it has uploaded
// blobs but not yet committed the manifest that refers to them.
const DefaultPruneGrace = 24 * time.Hour

func (h *Handler) pruneCutoff() time.Time {
	grace := h.pruneGrace
	if grace == 0 {
		grace = DefaultPruneGrace
	}
	if grace < 0 {
		grace = 0
	}
	// +1s because upload times are stored in whole seconds.
	return time.Now().Add(-grace).Add(time.Second)
}

// PruneBlobs deletes the vault's blobs that the current manifest does not use.
// The server cannot read the manifest, so the client sends the blob IDs it
// refers to, along with the generation it read them from. Nothing is deleted
// unless that generation is still current (409 otherwise), and blobs uploaded
// within the grace period are always kept.
func (h *Handler) PruneBlobs(w http.ResponseWriter, r *http.Request) {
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
		ExpectedGeneration *int64   `json:"expected_generation"`
		Keep               []string `json:"keep"`
	}
	// The keep list grows with the vault, like the manifest.
	if !limitBody(w, r, h.maxManifest()) {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if isTooLarge(err) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	if body.ExpectedGeneration == nil || *body.ExpectedGeneration < 0 {
		http.Error(w, "expected_generation is required and must not be negative", http.StatusBadRequest)
		return
	}

	keep := make(map[string]bool, len(body.Keep))
	for _, id := range body.Keep {
		if !blobstore.ValidBlobID(id) {
			http.Error(w, "keep must list blob ids", http.StatusBadRequest)
			return
		}
		keep[id] = true
	}

	pruned, err := h.store.PruneBlobs(r.Context(), vault.ID, *body.ExpectedGeneration, keep, h.pruneCutoff())
	if err != nil {
		if errors.Is(err, store.ErrManifestConflict) {
			http.Error(w, "manifest changed; prune again with the current one", http.StatusConflict)
			return
		}
		internalError(w, r, err)
		return
	}

	// The rows are already gone, so a file that fails to delete is only
	// wasted space; log it and carry on.
	for _, id := range pruned {
		if err := h.blobStore.Delete(vault.ID, id); err != nil {
			slog.Error("delete pruned blob", "vault_id", vault.ID, "blob_id", id, "err", err)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Pruned int `json:"pruned"`
	}{len(pruned)})
}
