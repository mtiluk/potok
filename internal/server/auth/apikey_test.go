package auth

import (
	"strings"
	"testing"
)

func TestGenerateAPIKey(t *testing.T) {
	valid, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey() error: %v", err)
	}

	if !strings.HasPrefix(valid, Prefix) {
		t.Errorf("GenerateAPIKey() = %v, want %v", valid, Prefix+valid)
	}
}

func TestHashAPIKey(t *testing.T) {
	a := HashAPIKey("potok_a")
	if a != HashAPIKey("potok_a") {
		t.Error("HashAPIKey is not deterministic")
	}
	if a == HashAPIKey("potok_b") {
		t.Error("different keys produced the same hash")
	}
	if len(a) != 64 || strings.Contains(a, "potok_a") {
		t.Errorf("HashAPIKey = %q, want 64 hex chars", a)
	}
}
