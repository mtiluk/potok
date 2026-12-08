package transport

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtiluk/potok/internal/client/crypto"
)

// route is one canned answer from the fake server.
type route struct {
	status int
	body   string
	// check, if set, inspects the request (its body already read).
	check func(t *testing.T, r *http.Request, body []byte)
}

// fakeServer serves canned answers keyed by "METHOD /path" (the escaped
// path), and fails the test on any other request or a missing API key.
func fakeServer(t *testing.T, routes map[string]route) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer key" {
			t.Errorf("%s %s: Authorization = %q", r.Method, r.URL.EscapedPath(), got)
		}
		rt, ok := routes[r.Method+" "+r.URL.EscapedPath()]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.EscapedPath())
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if rt.check != nil {
			rt.check(t, r, body)
		}
		w.WriteHeader(rt.status)
		io.WriteString(w, rt.body)
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL+"/", "key")
}

func idOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

const vaultJSON = `{"id":"v1","name":"notes","kdf_salt":"AAAAAAAAAAAAAAAAAAAAAA==","kdf_time":3,"kdf_memory_kib":65536,"kdf_threads":4}`

func TestFetchVault(t *testing.T) {
	c := fakeServer(t, map[string]route{
		"GET /vaults/notes":   {status: 200, body: vaultJSON},
		"GET /vaults/missing": {status: 404},
		"GET /vaults/broken":  {status: 500},
	})

	v, found, err := c.FetchVault("notes")
	if err != nil || !found {
		t.Fatalf("FetchVault(notes) = %v, %v", found, err)
	}
	if v.ID != "v1" || len(v.KDFSalt) != 16 || v.KDFParams() != (crypto.KDFParams{Time: 3, MemoryKiB: 65536, Threads: 4}) {
		t.Errorf("decoded vault = %+v", v)
	}

	if _, found, err := c.FetchVault("missing"); err != nil || found {
		t.Errorf("FetchVault(missing) = %v, %v; want not found, no error", found, err)
	}
	if _, _, err := c.FetchVault("broken"); err == nil {
		t.Error("FetchVault on a 500 returned no error")
	}
}

func TestGetOrCreateVault(t *testing.T) {
	t.Run("returns an existing vault without creating it", func(t *testing.T) {
		// Any POST would be an unexpected request and fail the test.
		c := fakeServer(t, map[string]route{"GET /vaults/notes": {status: 200, body: vaultJSON}})
		if v, err := c.GetOrCreateVault("notes"); err != nil || v.ID != "v1" {
			t.Fatalf("GetOrCreateVault = %+v, %v", v, err)
		}
	})

	// Created now (201), or by another device a moment ago (409).
	for _, status := range []int{http.StatusCreated, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			created := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "GET" && !created:
					w.WriteHeader(404)
				case r.Method == "GET":
					io.WriteString(w, vaultJSON)
				case r.Method == "POST":
					created = true
					w.WriteHeader(status)
				}
			}))
			defer srv.Close()
			v, err := New(srv.URL, "key").GetOrCreateVault("notes")
			if err != nil || v.ID != "v1" {
				t.Fatalf("GetOrCreateVault after %d = %+v, %v", status, v, err)
			}
		})
	}

	t.Run("reports a refused create", func(t *testing.T) {
		c := fakeServer(t, map[string]route{
			"GET /vaults/bad": {status: 404},
			"POST /vaults":    {status: 400},
		})
		if _, err := c.GetOrCreateVault("bad"); err == nil {
			t.Error("no error for a 400 on create")
		}
	})
}

func TestUploadBlob(t *testing.T) {
	data := []byte("ciphertext")
	id := idOf(data)
	for _, status := range []int{200, 201} {
		c := fakeServer(t, map[string]route{
			"PUT /vaults/notes/blobs/" + id: {status: status, check: func(t *testing.T, r *http.Request, body []byte) {
				if string(body) != "ciphertext" {
					t.Errorf("uploaded %q", body)
				}
				if ct := r.Header.Get("Content-Type"); ct != "application/octet-stream" {
					t.Errorf("Content-Type = %q", ct)
				}
			}},
		})
		got, err := c.UploadBlob("notes", data)
		if err != nil || got != id {
			t.Errorf("UploadBlob with %d = %q, %v; want %q", status, got, err, id)
		}
	}

	c := fakeServer(t, map[string]route{"PUT /vaults/notes/blobs/" + id: {status: 413, body: "blob too large"}})
	if _, err := c.UploadBlob("notes", data); err == nil || !strings.Contains(err.Error(), "blob too large") {
		t.Errorf("UploadBlob on 413 error = %v", err)
	}
}

func TestDownloadBlob(t *testing.T) {
	data := []byte("ciphertext")
	id := idOf(data)
	other := idOf([]byte("other"))
	c := fakeServer(t, map[string]route{
		"GET /vaults/notes/blobs/" + id:    {status: 200, body: "ciphertext"},
		"GET /vaults/notes/blobs/" + other: {status: 200, body: "ciphertext"}, // swapped
		"GET /vaults/notes/blobs/" + strings.Repeat("0", 64): {status: 404, body: "blob not found"},
	})

	got, err := c.DownloadBlob("notes", id)
	if err != nil || string(got) != "ciphertext" {
		t.Errorf("DownloadBlob = %q, %v", got, err)
	}
	if _, err := c.DownloadBlob("notes", other); !errors.Is(err, ErrBlobMismatch) {
		t.Errorf("swapped blob error = %v, want ErrBlobMismatch", err)
	}
	if _, err := c.DownloadBlob("notes", strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("missing blob error = %v", err)
	}
}

func TestManifestCalls(t *testing.T) {
	ct := base64.StdEncoding.EncodeToString([]byte("sealed"))
	c := fakeServer(t, map[string]route{
		"GET /vaults/notes/manifest":   {status: 200, body: `{"generation":7,"ciphertext":"` + ct + `"}`},
		"GET /vaults/empty/manifest":   {status: 404},
		"GET /vaults/garbled/manifest": {status: 200, body: `{"generation":1,"ciphertext":"not base64!"}`},
		"PUT /vaults/notes/manifest": {status: 200, body: `{"generation":8}`, check: func(t *testing.T, r *http.Request, body []byte) {
			var req struct {
				ExpectedGeneration int64  `json:"expected_generation"`
				Ciphertext         string `json:"ciphertext"`
			}
			if err := json.Unmarshal(body, &req); err != nil || req.ExpectedGeneration != 7 || req.Ciphertext != ct {
				t.Errorf("put manifest body = %s", body)
			}
		}},
		"PUT /vaults/stale/manifest": {status: 409},
	})

	if gen, err := c.CurrentManifestGeneration("notes"); err != nil || gen != 7 {
		t.Errorf("CurrentManifestGeneration = %d, %v", gen, err)
	}
	if gen, err := c.CurrentManifestGeneration("empty"); err != nil || gen != 0 {
		t.Errorf("CurrentManifestGeneration(no manifest) = %d, %v", gen, err)
	}

	got, gen, found, err := c.FetchManifest("notes")
	if err != nil || !found || gen != 7 || string(got) != "sealed" {
		t.Errorf("FetchManifest = %q, %d, %v, %v", got, gen, found, err)
	}
	if _, _, found, err := c.FetchManifest("empty"); err != nil || found {
		t.Errorf("FetchManifest(no manifest) = %v, %v", found, err)
	}
	if _, _, _, err := c.FetchManifest("garbled"); err == nil {
		t.Error("FetchManifest accepted a non-base64 ciphertext")
	}

	if gen, err := c.PutManifest("notes", 7, []byte("sealed")); err != nil || gen != 8 {
		t.Errorf("PutManifest = %d, %v", gen, err)
	}
	if _, err := c.PutManifest("stale", 3, []byte("x")); !errors.Is(err, ErrConflict) {
		t.Errorf("PutManifest on 409 error = %v, want ErrConflict", err)
	}
}

func TestPruneBlobs(t *testing.T) {
	c := fakeServer(t, map[string]route{
		"POST /vaults/notes/prune": {status: 200, body: `{"pruned":3}`, check: func(t *testing.T, r *http.Request, body []byte) {
			if string(body) != "{\"expected_generation\":5,\"keep\":[]}\n" {
				t.Errorf("prune body = %s (keep must be [] not null)", body)
			}
		}},
		"POST /vaults/stale/prune": {status: 409},
		"POST /vaults/down/prune":  {status: 502},
	})
	if n, err := c.PruneBlobs("notes", 5, nil); err != nil || n != 3 {
		t.Errorf("PruneBlobs = %d, %v", n, err)
	}
	if _, err := c.PruneBlobs("stale", 5, nil); !errors.Is(err, ErrConflict) {
		t.Errorf("PruneBlobs on 409 error = %v", err)
	}
	if _, err := c.PruneBlobs("down", 5, nil); err == nil {
		t.Error("PruneBlobs on 502 returned no error")
	}
}

func TestRekeyVault(t *testing.T) {
	salt := []byte("0123456789abcdef")
	params := crypto.KDFParams{Time: 3, MemoryKiB: 65536, Threads: 4}
	c := fakeServer(t, map[string]route{
		"PUT /vaults/notes/kdf": {status: 200, body: `{"generation":2}`, check: func(t *testing.T, r *http.Request, body []byte) {
			var req struct {
				KDFSalt            []byte `json:"kdf_salt"`
				KDFTime            uint32 `json:"kdf_time"`
				KDFMemoryKiB       uint32 `json:"kdf_memory_kib"`
				KDFThreads         uint8  `json:"kdf_threads"`
				ExpectedGeneration int64  `json:"expected_generation"`
				Ciphertext         string `json:"ciphertext"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				t.Fatal(err)
			}
			if string(req.KDFSalt) != string(salt) || req.KDFTime != 3 || req.KDFMemoryKiB != 65536 || req.KDFThreads != 4 || req.ExpectedGeneration != 1 {
				t.Errorf("rekey body = %s", body)
			}
		}},
		"PUT /vaults/stale/kdf": {status: 409},
	})
	if gen, err := c.RekeyVault("notes", salt, params, 1, []byte("m")); err != nil || gen != 2 {
		t.Errorf("RekeyVault = %d, %v", gen, err)
	}
	if _, err := c.RekeyVault("stale", salt, params, 1, []byte("m")); !errors.Is(err, ErrConflict) {
		t.Errorf("RekeyVault on 409 error = %v", err)
	}
}

func TestReadMessage(t *testing.T) {
	resp := &http.Response{Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader("  bad name \n"))}
	if got := ReadMessage(resp); got != "bad name" {
		t.Errorf("ReadMessage = %q", got)
	}
}

func TestRequestFailsWhenServerIsDown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, _, err := New(url, "key").FetchVault("notes"); err == nil {
		t.Error("no error when the server is unreachable")
	}
}
