package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

var Prefix = "potok_"

const keyBytes = 32

func GenerateAPIKey() (key string, err error) {
	raw := make([]byte, keyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("auth: generate key: %w", err)
	}
	key = Prefix + base64.RawURLEncoding.EncodeToString(raw)
	return key, nil
}

// HashAPIKey returns the hex SHA-256 of an API key. Keys are 256 bits of
// random data, so a fast unsalted hash is enough: there is nothing to
// brute-force, and a deterministic hash lets the server look a key up by index.
func HashAPIKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
