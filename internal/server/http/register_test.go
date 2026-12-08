package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mtiluk/potok/internal/server/store"
)

func postRegister(h *Handler, body, apiKey string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rec := httptest.NewRecorder()
	h.Register(rec, req)
	return rec
}

func registerBody(email string) string {
	return `{"email":"` + email + `","password":"hunter2"}`
}

func TestRegisterClosedByDefault(t *testing.T) {
	s := newTestStore(t)
	h := NewHandler(s, newTestBlobStore(t))

	// The first account registers itself and becomes the admin.
	first := postRegister(h, registerBody("admin@example.com"), "")
	if first.Code != http.StatusCreated {
		t.Fatalf("first registration: status %d, want 201 (body: %s)", first.Code, first.Body.String())
	}
	var admin struct {
		APIKey  string `json:"api_key"`
		IsAdmin bool   `json:"is_admin"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &admin); err != nil {
		t.Fatal(err)
	}
	if !admin.IsAdmin {
		t.Fatal("first account is not an admin")
	}

	// After that, strangers cannot register...
	if rec := postRegister(h, registerBody("stranger@example.com"), ""); rec.Code != http.StatusForbidden {
		t.Errorf("anonymous registration: status %d, want 403", rec.Code)
	}

	// ...and neither can a non-admin user create accounts.
	member, err := s.CreateUser(context.Background(), "member@example.com", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if rec := postRegister(h, registerBody("friend@example.com"), member.APIKey); rec.Code != http.StatusForbidden {
		t.Errorf("registration by a non-admin: status %d, want 403", rec.Code)
	}
	if rec := postRegister(h, registerBody("x@example.com"), "potok_not-a-real-key"); rec.Code != http.StatusForbidden {
		t.Errorf("registration with an unknown key: status %d, want 403", rec.Code)
	}

	// An admin can create accounts, which are not admins themselves.
	rec := postRegister(h, registerBody("new@example.com"), admin.APIKey)
	if rec.Code != http.StatusCreated {
		t.Fatalf("registration by admin: status %d, want 201 (body: %s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"is_admin":true`) {
		t.Error("account created by an admin is itself an admin")
	}
	if rec := postRegister(h, registerBody("new@example.com"), admin.APIKey); rec.Code != http.StatusConflict {
		t.Errorf("duplicate registration by admin: status %d, want 409", rec.Code)
	}
}

func TestRegisterOpen(t *testing.T) {
	h := NewHandler(newTestStore(t), newTestBlobStore(t))
	h.SetOpenRegistration(true)

	if rec := postRegister(h, registerBody("first@example.com"), ""); rec.Code != http.StatusCreated {
		t.Fatalf("first: status %d", rec.Code)
	}
	rec := postRegister(h, registerBody("second@example.com"), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("second with open registration: status %d, want 201", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"is_admin":true`) {
		t.Error("second account is an admin")
	}
}

func TestConcurrentFirstRegistrationsMakeOneAdmin(t *testing.T) {
	s := newTestStore(t)
	h := NewHandler(s, newTestBlobStore(t))

	const n = 8
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = postRegister(h, registerBody(strings.Repeat("a", i+1)+"@example.com"), "").Code
		}(i)
	}
	wg.Wait()

	created := 0
	for _, c := range codes {
		if c == http.StatusCreated {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("%d registrations succeeded on an empty server, want exactly 1 (codes %v)", created, codes)
	}
}

// failingStore makes every call that the handlers use fail with an error
// whose text must never reach a client.
type failingStore struct{ Store }

var errSecret = errors.New("open /srv/potok/secret.db: disk I/O error")

func (failingStore) HasUsers(context.Context) (bool, error) { return false, errSecret }
func (failingStore) UserByAPIKey(context.Context, string) (store.User, error) {
	return store.User{}, errSecret
}

func TestInternalErrorsAreNotSentToClients(t *testing.T) {
	h := NewHandler(failingStore{}, newTestBlobStore(t))

	checks := map[string]*httptest.ResponseRecorder{
		"register": postRegister(h, registerBody("a@example.com"), ""),
	}
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer potok_x")
	rec := httptest.NewRecorder()
	h.APIKeyAuth(http.HandlerFunc(h.Me)).ServeHTTP(rec, req)
	checks["auth middleware"] = rec

	for name, rec := range checks {
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status %d, want 500", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret.db") || strings.Contains(rec.Body.String(), "disk I/O") {
			t.Errorf("%s: response leaks the internal error: %q", name, rec.Body.String())
		}
	}
}
