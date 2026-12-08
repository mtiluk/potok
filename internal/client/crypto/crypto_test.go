package crypto

import (
	"bytes"
	"strings"
	"testing"
)

var (
	testSalt   = bytes.Repeat([]byte{1}, 16)
	testParams = KDFParams{Time: 1, MemoryKiB: 64 * 1024, Threads: 1}
)

func TestDeriveKeyDeterministic(t *testing.T) {
	a, err := DeriveKey([]byte("pass"), testSalt, testParams)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := DeriveKey([]byte("pass"), testSalt, testParams)
	if !bytes.Equal(a, b) || len(a) != 32 {
		t.Fatalf("keys differ or wrong length: %x %x", a, b)
	}
	c, _ := DeriveKey([]byte("other"), testSalt, testParams)
	if bytes.Equal(a, c) {
		t.Fatal("different passphrases gave the same key")
	}
}

func TestDeriveKeyRejectsOutOfBoundsParams(t *testing.T) {
	tests := []struct {
		name   string
		salt   []byte
		params KDFParams
		want   string
	}{
		{"short salt", []byte("short"), testParams, "salt"},
		{"zero params from an old server", testSalt, KDFParams{}, "memory"},
		{"memory too low", testSalt, KDFParams{Time: 3, MemoryKiB: 1024, Threads: 4}, "memory"},
		{"memory too high", testSalt, KDFParams{Time: 1, MemoryKiB: 4 * 1024 * 1024, Threads: 4}, "memory"},
		{"time zero", testSalt, KDFParams{Time: 0, MemoryKiB: 64 * 1024, Threads: 4}, "time"},
		{"time too high", testSalt, KDFParams{Time: 100, MemoryKiB: 64 * 1024, Threads: 4}, "time"},
		{"threads zero", testSalt, KDFParams{Time: 3, MemoryKiB: 64 * 1024, Threads: 0}, "threads"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := DeriveKey([]byte("pass"), test.salt, test.params)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("DeriveKey error = %v, want one mentioning %q", err, test.want)
			}
		})
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key, err := DeriveKey([]byte("pass"), testSalt, testParams)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := Encrypt(key, []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Decrypt(key, ct)
	if err != nil || string(pt) != "hello" {
		t.Fatalf("Decrypt = %q, %v", pt, err)
	}

	wrong, _ := DeriveKey([]byte("wrong"), testSalt, testParams)
	if _, err := Decrypt(wrong, ct); err == nil {
		t.Fatal("Decrypt with the wrong key succeeded")
	}
}

func TestNeedsUpgrade(t *testing.T) {
	legacy := KDFParams{Time: 1, MemoryKiB: 2 * 1024 * 1024, Threads: 4}
	if !legacy.NeedsUpgrade() {
		t.Error("2 GiB legacy params should need an upgrade")
	}
	if DefaultKDFParams.NeedsUpgrade() {
		t.Error("default params should not need an upgrade")
	}
	salt, err := NewSalt()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DeriveKey([]byte("pw"), salt, DefaultKDFParams); err != nil {
		t.Errorf("default params with NewSalt rejected: %v", err)
	}
}
