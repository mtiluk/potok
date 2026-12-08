package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mtiluk/potok/internal/server/store"
)

type blobFixture struct {
	t       *testing.T
	s       *store.Store
	handler *Handler
	user    store.User
	vault   store.Vault
}

func newBlobFixture(t *testing.T) *blobFixture {
	t.Helper()
	s := newTestStore(t)
	h := newBlobTestHandler(t, s)
	h.pruneGrace = -1
	user, err := s.CreateUser(context.Background(), "a@example.com", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	vault, err := s.CreateVault(context.Background(), user.ID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	return &blobFixture{t: t, s: s, handler: h, user: user, vault: vault}
}

func (f *blobFixture) do(method, path string, body []byte, pathValues map[string]string, fn http.HandlerFunc) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.user.APIKey)
	for k, v := range pathValues {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.APIKeyAuth(fn).ServeHTTP(rec, req)
	return rec
}

func (f *blobFixture) put(content []byte) (string, *httptest.ResponseRecorder) {
	id := hashHex(content)
	rec := f.do(http.MethodPut, "/vaults/notes/blobs/"+id, content,
		map[string]string{"name": "notes", "id": id}, f.handler.PutBlob)
	return id, rec
}

func (f *blobFixture) prune(gen int64, keep ...string) *httptest.ResponseRecorder {
	if keep == nil {
		keep = []string{}
	}
	body, _ := json.Marshal(map[string]any{"expected_generation": gen, "keep": keep})
	return f.do(http.MethodPost, "/vaults/notes/prune", body,
		map[string]string{"name": "notes"}, f.handler.PruneBlobs)
}

func (f *blobFixture) blobExists(id string) bool {
	f.t.Helper()
	has, err := f.s.HasBlob(context.Background(), f.vault.ID, id)
	if err != nil {
		f.t.Fatal(err)
	}
	rc, err := f.handler.blobStore.Get(f.vault.ID, id)
	if err == nil {
		rc.Close()
	}
	if has != (err == nil) {
		f.t.Fatalf("blob %s: row exists %v but file exists %v", id, has, err == nil)
	}
	return has
}

func TestPutBlobRejectsMalformedID(t *testing.T) {
	f := newBlobFixture(t)
	for _, id := range []string{"abc", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		rec := f.do(http.MethodPut, "/vaults/notes/blobs/"+id, []byte("x"),
			map[string]string{"name": "notes", "id": id}, f.handler.PutBlob)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT blob %q: status %d, want 400", id, rec.Code)
		}
	}
}

func TestPutBlobConcurrentDuplicates(t *testing.T) {
	f := newBlobFixture(t)
	content := []byte("uploaded by several devices at once")

	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, rec := f.put(content)
			codes[i] = rec.Code
		}(i)
	}
	wg.Wait()

	for i, c := range codes {
		if c != http.StatusCreated && c != http.StatusOK {
			t.Errorf("upload %d: status %d, want 200 or 201", i, c)
		}
	}
	if !f.blobExists(hashHex(content)) {
		t.Error("blob not stored")
	}
}

func TestPutBlobExistingStillVerifiesContent(t *testing.T) {
	f := newBlobFixture(t)
	id, rec := f.put([]byte("original"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("first upload: %d", rec.Code)
	}
	rec = f.do(http.MethodPut, "/vaults/notes/blobs/"+id, []byte("tampered"),
		map[string]string{"name": "notes", "id": id}, f.handler.PutBlob)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("re-upload with wrong bytes: status %d, want 400", rec.Code)
	}
}

func TestPruneBlobsEndpoint(t *testing.T) {
	f := newBlobFixture(t)
	keepID, _ := f.put([]byte("still referenced"))
	dropID, _ := f.put([]byte("no longer referenced"))
	if _, err := f.s.PutManifest(context.Background(), f.vault.ID, 0, []byte("ct")); err != nil {
		t.Fatal(err)
	}

	t.Run("rejects a stale generation", func(t *testing.T) {
		if rec := f.prune(0, keepID); rec.Code != http.StatusConflict {
			t.Fatalf("status %d, want 409 (body %s)", rec.Code, rec.Body)
		}
		if !f.blobExists(dropID) {
			t.Error("a refused prune deleted a blob")
		}
	})

	t.Run("rejects a missing generation", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/vaults/notes/prune", []byte(`{"keep":[]}`),
			map[string]string{"name": "notes"}, f.handler.PruneBlobs)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
	})

	t.Run("rejects malformed ids in keep", func(t *testing.T) {
		if rec := f.prune(1, "../x"); rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
	})

	t.Run("keeps blobs inside the grace period", func(t *testing.T) {
		f.handler.pruneGrace = 0 // default: a day
		defer func() { f.handler.pruneGrace = -1 }()
		if rec := f.prune(1, keepID); rec.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", rec.Code, rec.Body)
		}
		if !f.blobExists(dropID) {
			t.Error("a just-uploaded blob was pruned")
		}
	})

	t.Run("deletes unreferenced blobs", func(t *testing.T) {
		rec := f.prune(1, keepID)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", rec.Code, rec.Body)
		}
		var resp struct{ Pruned int }
		if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil || resp.Pruned != 1 {
			t.Errorf("response pruned=%d (%v), want 1", resp.Pruned, err)
		}
		if f.blobExists(dropID) {
			t.Error("unreferenced blob survived")
		}
		if !f.blobExists(keepID) {
			t.Error("referenced blob was pruned")
		}
	})
}

func TestDeleteVaultRemovesBlobFiles(t *testing.T) {
	f := newBlobFixture(t)
	id, _ := f.put([]byte("goes with the vault"))

	rec := f.do(http.MethodDelete, "/vaults/notes", nil, map[string]string{"name": "notes"}, f.handler.DeleteVault)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: status %d", rec.Code)
	}
	if rc, err := f.handler.blobStore.Get(f.vault.ID, id); err == nil {
		rc.Close()
		t.Error("blob file survived vault deletion")
	}
}
