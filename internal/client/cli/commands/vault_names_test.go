package commands

import "testing"

// Vault names may contain characters that mean something in a URL.
func TestSyncVaultWithURLSpecialName(t *testing.T) {
	for _, name := range []string{"notes#1", "50%", "a&b+c"} {
		t.Run(name, func(t *testing.T) {
			client := newTestServer(t)
			key := vaultKey(t, client, name, "hunter2")

			src := t.TempDir()
			writeVaultFile(t, src, "note.md", []byte("hi"))
			if _, err := pushVaultFiles(client, name, src, key, 0); err != nil {
				t.Fatalf("push: %v", err)
			}

			v, found, err := client.FetchVault(name)
			if err != nil || !found || v.Name != name {
				t.Fatalf("FetchVault(%q) = %q, %v, %v", name, v.Name, found, err)
			}

			dest := t.TempDir()
			if _, err := pullVaultFiles(client, name, dest, key, 0, nil); err != nil {
				t.Fatalf("pull: %v", err)
			}
		})
	}
}
