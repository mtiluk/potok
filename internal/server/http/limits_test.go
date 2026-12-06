package http

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// unknownLength hides the body's size, so the request has no Content-Length
// and the limit has to trip while reading.
type unknownLength struct{ io.Reader }

func TestPutBlobRejectsOversizedBody(t *testing.T) {
	s := newTestStore(t)
	handler := newBlobTestHandler(t, s)
	handler.maxBlobBytes = 1024

	user, err := s.CreateUser(context.Background(), "a@example.com", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateVault(context.Background(), user.ID, "notes"); err != nil {
		t.Fatal(err)
	}

	put := func(body io.Reader, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/vaults/notes/blobs/"+id, body)
		req.Header.Set("Authorization", "Bearer "+user.APIKey)
		req.SetPathValue("name", "notes")
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		handler.APIKeyAuth(http.HandlerFunc(handler.PutBlob)).ServeHTTP(rec, req)
		return rec
	}

	big := bytes.Repeat([]byte("x"), 2048)
	if rec := put(bytes.NewReader(big), hashHex(big)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared length: status %d, want 413 (body: %s)", rec.Code, rec.Body.String())
	}
	if rec := put(unknownLength{bytes.NewReader(big)}, hashHex(big)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("unknown length: status %d, want 413 (body: %s)", rec.Code, rec.Body.String())
	}

	small := bytes.Repeat([]byte("y"), 1024)
	if rec := put(bytes.NewReader(small), hashHex(small)); rec.Code != http.StatusCreated {
		t.Errorf("body at the limit: status %d, want 201 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestPutManifestRejectsOversizedBody(t *testing.T) {
	s := newTestStore(t)
	handler := NewHandler(s, newTestBlobStore(t))
	handler.maxManifestBytes = 256

	user, err := s.CreateUser(context.Background(), "a@example.com", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateVault(context.Background(), user.ID, "notes"); err != nil {
		t.Fatal(err)
	}

	body := `{"expected_generation":0,"ciphertext":"` + strings.Repeat("A", 1024) + `"}`
	req := httptest.NewRequest(http.MethodPut, "/vaults/notes/manifest", unknownLength{strings.NewReader(body)})
	req.Header.Set("Authorization", "Bearer "+user.APIKey)
	req.SetPathValue("name", "notes")
	rec := httptest.NewRecorder()
	handler.APIKeyAuth(http.HandlerFunc(handler.PutManifest)).ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status %d, want 413 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestJSONEndpointsRejectOversizedBody(t *testing.T) {
	s := newTestStore(t)
	handler := NewHandler(s, newTestBlobStore(t))

	user, err := s.CreateUser(context.Background(), "a@example.com", "hunter2")
	if err != nil {
		t.Fatal(err)
	}

	huge := `{"email":"b@example.com","password":"` + strings.Repeat("p", int(DefaultMaxJSONBytes)) + `"}`

	t.Run("register", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/register", unknownLength{strings.NewReader(huge)})
		rec := httptest.NewRecorder()
		handler.Register(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status %d, want 413", rec.Code)
		}
	})

	t.Run("create vault", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/vaults", strings.NewReader(huge))
		req.Header.Set("Authorization", "Bearer "+user.APIKey)
		rec := httptest.NewRecorder()
		handler.APIKeyAuth(http.HandlerFunc(handler.CreateVault)).ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status %d, want 413", rec.Code)
		}
	})
}

func TestNewServerSetsTimeouts(t *testing.T) {
	srv := NewServer(":0", http.NewServeMux())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Errorf("timeouts not all set: header=%v read=%v write=%v idle=%v",
			srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes <= 0 {
		t.Error("MaxHeaderBytes not set")
	}
}
