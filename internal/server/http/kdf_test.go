package http

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
)

func TestRekeyVaultEndpoint(t *testing.T) {
	f := newBlobFixture(t)
	if _, err := f.s.PutManifest(context.Background(), f.vault.ID, 0, []byte("old")); err != nil {
		t.Fatal(err)
	}

	rekey := func(mut func(map[string]any)) int {
		body := map[string]any{
			"kdf_salt":            []byte("0123456789abcdef"),
			"kdf_time":            3,
			"kdf_memory_kib":      65536,
			"kdf_threads":         4,
			"expected_generation": 1,
			"ciphertext":          base64.StdEncoding.EncodeToString([]byte("new")),
		}
		if mut != nil {
			mut(body)
		}
		raw, _ := json.Marshal(body)
		return f.do(http.MethodPut, "/vaults/notes/kdf", raw, map[string]string{"name": "notes"}, f.handler.RekeyVault).Code
	}

	for name, mut := range map[string]func(map[string]any){
		"short salt":        func(b map[string]any) { b["kdf_salt"] = []byte("short") },
		"too little memory": func(b map[string]any) { b["kdf_memory_kib"] = 1024 },
		"too much memory":   func(b map[string]any) { b["kdf_memory_kib"] = 4 * 1024 * 1024 },
		"zero time":         func(b map[string]any) { b["kdf_time"] = 0 },
		"zero threads":      func(b map[string]any) { b["kdf_threads"] = 0 },
		"no ciphertext":     func(b map[string]any) { b["ciphertext"] = "" },
	} {
		if code := rekey(mut); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}

	if code := rekey(func(b map[string]any) { b["expected_generation"] = 0 }); code != http.StatusConflict {
		t.Errorf("stale generation: status %d, want 409", code)
	}

	if code := rekey(nil); code != http.StatusOK {
		t.Fatalf("valid re-key: status %d", code)
	}
	v, err := f.s.VaultByName(context.Background(), f.user.ID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if string(v.KDFSalt) != "0123456789abcdef" || v.KDFMemoryKiB != 65536 {
		t.Errorf("vault after re-key: salt %q, memory %d", v.KDFSalt, v.KDFMemoryKiB)
	}
}
