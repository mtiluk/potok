package transport

import "testing"

func TestVaultPath(t *testing.T) {
	cases := []struct {
		name string
		sub  []string
		want string
	}{
		{"notes", nil, "/vaults/notes"},
		{"notes", []string{"manifest"}, "/vaults/notes/manifest"},
		{"notes#1", []string{"blobs", "ab"}, "/vaults/notes%231/blobs/ab"},
		{"50%", nil, "/vaults/50%25"},
		{"a&b+c", nil, "/vaults/a&b+c"},
	}
	for _, c := range cases {
		if got := VaultPath(c.name, c.sub...); got != c.want {
			t.Errorf("VaultPath(%q, %q) = %q, want %q", c.name, c.sub, got, c.want)
		}
	}
}

func TestNewTrimsTrailingSlash(t *testing.T) {
	if c := New("https://potok.example.com/", "k"); c.serverURL != "https://potok.example.com" {
		t.Errorf("serverURL = %q", c.serverURL)
	}
}
