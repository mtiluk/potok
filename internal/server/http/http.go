package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/mtiluk/potok/internal/server/blobstore"
	"github.com/mtiluk/potok/internal/server/store"
)

type Store interface {
	CreateVault(ctx context.Context, userID, name string) (store.Vault, error)
	VaultByName(ctx context.Context, userID, name string) (store.Vault, error)
	ListVaults(ctx context.Context, userID string) ([]store.Vault, error)
	DeleteVault(ctx context.Context, userID, name string) (bool, error)
	CreateUser(ctx context.Context, email, password string) (store.User, error)
	CreateFirstAdmin(ctx context.Context, email, password string) (store.User, error)
	HasUsers(ctx context.Context) (bool, error)
	UserByAPIKey(ctx context.Context, apiKey string) (store.User, error)
	PutBlob(ctx context.Context, vaultID, blobID string, sizeBytes int64) error
	HasBlob(ctx context.Context, vaultID, blobID string) (bool, error)
	TouchBlob(ctx context.Context, vaultID, blobID string) (bool, error)
	PruneBlobs(ctx context.Context, vaultID string, expectedGeneration int64, keep map[string]bool, cutoff time.Time) ([]string, error)
	GetManifest(ctx context.Context, vaultID string) (store.Manifest, error)
	PutManifest(ctx context.Context, vaultID string, expectedGeneration int64, ciphertext []byte) (store.Manifest, error)
	RekeyVault(ctx context.Context, vaultID string, kdf store.KDF, expectedGeneration int64, ciphertext []byte) (store.Manifest, error)
}

// vaultNamePattern is what a vault name may look like: 1-64 characters, none
// of them a path separator, a character Windows forbids in file names, or a
// space, and not starting with a dot or a dash.
var vaultNamePattern = regexp.MustCompile(`^[^/\\:*?"<>| .-][^/\\:*?"<>| ]{0,63}$`)

type Handler struct {
	store     Store
	blobStore blobstore.Store

	// Body size limits; zero means the Default* value in limits.go.
	maxJSONBytes     int64
	maxManifestBytes int64
	maxBlobBytes     int64

	// openRegistration lets anyone register. When false (the default), only
	// the very first account can register itself; after that, an admin's API
	// key is needed to create accounts.
	openRegistration bool

	// pruneGrace is how long a newly uploaded blob is safe from pruning; zero
	// means DefaultPruneGrace. Negative means no grace (tests).
	pruneGrace time.Duration
}

func NewHandler(s Store, bs blobstore.Store) *Handler {
	return &Handler{store: s, blobStore: bs}
}

// SetPruneGrace sets how long newly uploaded blobs are safe from pruning.
// Zero means DefaultPruneGrace; a negative duration means no grace at all.
func (h *Handler) SetPruneGrace(d time.Duration) {
	h.pruneGrace = d
}

// SetOpenRegistration sets whether anyone may register (ALLOW_REGISTRATION).
func (h *Handler) SetOpenRegistration(open bool) {
	h.openRegistration = open
}

func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		ID        string    `json:"id"`
		Email     string    `json:"email"`
		IsAdmin   bool      `json:"is_admin"`
		CreatedAt time.Time `json:"created_at"`
	}{
		ID:        user.ID,
		Email:     user.Email,
		IsAdmin:   user.IsAdmin,
		CreatedAt: user.CreatedAt,
	})
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}

	if !limitBody(w, r, h.maxJSON()) {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if isTooLarge(err) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}

	if body.Email == "" || body.Password == "" {
		http.Error(w, "email and password are required", http.StatusBadRequest)
		return
	}

	ctx := r.Context()

	// The first account on a new server registers itself and becomes the admin.
	hasUsers, err := h.store.HasUsers(ctx)
	if err != nil {
		internalError(w, r, err)
		return
	}
	var user store.User
	created := false
	if !hasUsers {
		user, err = h.store.CreateFirstAdmin(ctx, body.Email, body.Password)
		switch {
		case err == nil:
			created = true
		case errors.Is(err, store.ErrUsersExist):
			// Another registration got there first; the normal rules apply.
		default:
			internalError(w, r, err)
			return
		}
	}

	if !created {
		if !h.openRegistration {
			isAdmin, err := h.requestIsFromAdmin(r)
			if err != nil {
				internalError(w, r, err)
				return
			}
			if !isAdmin {
				http.Error(w, "registration is closed: ask an admin to create your account", http.StatusForbidden)
				return
			}
		}

		user, err = h.store.CreateUser(ctx, body.Email, body.Password)
		if err != nil {
			if errors.Is(err, store.ErrUserExists) {
				http.Error(w, "user already exists", http.StatusConflict)
				return
			}
			internalError(w, r, err)
			return
		}
	}

	// Return the new user's API key - it is the only way the client learns it -
	// but never the password hash or other internal fields.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(struct {
		ID        string    `json:"id"`
		Email     string    `json:"email"`
		APIKey    string    `json:"api_key"`
		IsAdmin   bool      `json:"is_admin"`
		CreatedAt time.Time `json:"created_at"`
	}{
		ID:        user.ID,
		Email:     user.Email,
		APIKey:    user.APIKey,
		IsAdmin:   user.IsAdmin,
		CreatedAt: user.CreatedAt,
	})
}

func (h *Handler) CreateVault(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var body struct {
		Name string `json:"name"`
	}

	if !limitBody(w, r, h.maxJSON()) {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if isTooLarge(err) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Malformed request", http.StatusBadRequest)
		return
	}

	if !vaultNamePattern.MatchString(body.Name) {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}

	vault, err := h.store.CreateVault(r.Context(), user.ID, body.Name)
	if err != nil {
		if err == store.ErrVaultExists {
			http.Error(w, "vault already exists", http.StatusConflict)
			return
		}

		internalError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusCreated)
	w.Write(fmt.Appendf(nil, "Vault created: %s", vault.Name))
}

func (h *Handler) ListVaults(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	vaults, err := h.store.ListVaults(r.Context(), user.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(vaults)
}

func (h *Handler) VaultByName(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// TODO: Implement case insensitive name matching (will need modifiying in store)
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}

	vault, err := h.store.VaultByName(r.Context(), user.ID, name)
	if err != nil {
		if err == store.ErrVaultNotFound {
			http.Error(w, "vault not found", http.StatusNotFound)
			return
		}

		internalError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(vault)
}

func (h *Handler) DeleteVault(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}

	vault, err := h.store.VaultByName(r.Context(), user.ID, name)
	if err != nil && !errors.Is(err, store.ErrVaultNotFound) {
		internalError(w, r, err)
		return
	}

	deleted, err := h.store.DeleteVault(r.Context(), user.ID, name)
	if err != nil {
		internalError(w, r, err)
		return
	}

	// The rows are gone; now remove the blob files too. A failure here leaves
	// only unreachable files behind, so log it rather than fail the request.
	if deleted && vault.ID != "" {
		if err := h.blobStore.DeleteVault(vault.ID); err != nil {
			slog.Error("delete vault blobs", "vault_id", vault.ID, "err", err)
		}
	}

	w.WriteHeader(http.StatusOK)
	if deleted {
		w.Write([]byte("Vault deleted"))
	} else {
		w.Write([]byte("No vault deleted"))
	}
}
