package commands

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtiluk/potok/internal/client/config"
	"github.com/mtiluk/potok/internal/client/secrets"
	"github.com/zalando/go-keyring"
)

// fakeServer answers the doctor's requests with the given statuses.
func fakeServer(t *testing.T, health, me int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(health)
		case "/me":
			w.WriteHeader(me)
			json.NewEncoder(w).Encode(map[string]string{"email": "a@example.com"})
		case "/vaults/notes":
			json.NewEncoder(w).Encode(map[string]any{
				"name": "notes", "kdf_salt": make([]byte, 16),
				"kdf_time": 3, "kdf_memory_kib": 65536, "kdf_threads": 4,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runDoctor(t *testing.T, serverURL, vaultPath string, withPassphrase bool) (string, error) {
	t.Helper()
	t.Setenv("POTOK_CONFIG_DIR", t.TempDir())
	keyring.MockInit()
	cfg := &config.Config{ServerURL: serverURL, Vaults: []config.Vault{{Name: "notes", Path: vaultPath}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(secrets.APIKey, "test-key"); err != nil {
		t.Fatal(err)
	}
	if withPassphrase {
		if err := secrets.Set(secrets.VaultKeyName("notes"), "pw"); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	cmd := NewDoctorCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	return out.String(), err
}

func TestDoctorPasses(t *testing.T) {
	srv := fakeServer(t, http.StatusOK, http.StatusOK)
	out, err := runDoctor(t, srv.URL, t.TempDir(), true)
	if err != nil {
		t.Fatalf("doctor failed: %v\n%s", err, out)
	}
	for _, want := range []string{"Server is up", "a@example.com", `Vault "notes": OK`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestDoctorFailsOnUnhealthyServer(t *testing.T) {
	srv := fakeServer(t, http.StatusServiceUnavailable, http.StatusOK)
	out, err := runDoctor(t, srv.URL, t.TempDir(), true)
	if err == nil {
		t.Fatalf("doctor passed with an unhealthy server:\n%s", out)
	}
	if !strings.Contains(out, "health check failed") {
		t.Errorf("output does not mention the health check:\n%s", out)
	}
}

func TestDoctorFailsOnRejectedKey(t *testing.T) {
	srv := fakeServer(t, http.StatusOK, http.StatusUnauthorized)
	out, err := runDoctor(t, srv.URL, t.TempDir(), true)
	if err == nil || !strings.Contains(out, "API key rejected") {
		t.Fatalf("doctor err = %v, output:\n%s", err, out)
	}
}

func TestDoctorReportsVaultProblems(t *testing.T) {
	srv := fakeServer(t, http.StatusOK, http.StatusOK)
	out, err := runDoctor(t, srv.URL, filepath.Join(t.TempDir(), "missing"), false)
	if err == nil {
		t.Fatalf("doctor passed with a broken vault:\n%s", out)
	}
	for _, want := range []string{"is missing", "no stored passphrase"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
