package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"

	"golang.org/x/crypto/argon2"
)

func Encrypt(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: new cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: new gcm: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("crypto: generate nonce: %w", err)
	}

	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

func Decrypt(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: new cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: new gcm: %w", err)
	}

	if len(ciphertext) < gcm.NonceSize() {
		return nil, fmt.Errorf("crypto: ciphertext shorter than nonce")
	}

	nonce, sealed := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]

	plaintext, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, fmt.Errorf("crypto: decrypt: %w", err)
	}

	return plaintext, nil
}

// KDFParams are the Argon2id settings a vault's key is derived with. The
// server stores them alongside the vault's salt.
type KDFParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// DefaultKDFParams are the settings vaults get when created or re-keyed: the
// RFC 9106 second recommended option (t=3, m=64 MiB, p=4).
var DefaultKDFParams = KDFParams{Time: 3, MemoryKiB: 64 * 1024, Threads: 4}

// NeedsUpgrade reports whether a vault's key derivation is heavy enough that
// it should be re-keyed with DefaultKDFParams: vaults created before
// per-vault parameters need 2 GiB of memory to unlock, which phones and small
// machines do not have.
func (p KDFParams) NeedsUpgrade() bool {
	return p.MemoryKiB > 1024*1024
}

// NewSalt returns a fresh random salt for DeriveKey.
func NewSalt() ([]byte, error) {
	salt := make([]byte, minSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("crypto: generate salt: %w", err)
	}
	return salt, nil
}

// Bounds on parameters the client will accept from the server. The lower
// bounds stop a malicious server from weakening the key derivation so it can
// brute-force passphrases from what the client then uploads; the upper bounds
// stop it from making the client exhaust its memory or CPU.
const (
	minSaltLen      = 16
	minKDFMemoryKiB = 64 * 1024       // 64 MiB
	maxKDFMemoryKiB = 2 * 1024 * 1024 // 2 GiB, used by vaults created before per-vault parameters
	minKDFTime      = 1
	maxKDFTime      = 10
	maxKDFThreads   = 16
)

func (p KDFParams) validate(salt []byte) error {
	switch {
	case len(salt) < minSaltLen:
		return fmt.Errorf("crypto: kdf salt is %d bytes, want at least %d", len(salt), minSaltLen)
	case p.MemoryKiB < minKDFMemoryKiB || p.MemoryKiB > maxKDFMemoryKiB:
		return fmt.Errorf("crypto: kdf memory %d KiB is outside the allowed range %d-%d KiB", p.MemoryKiB, minKDFMemoryKiB, maxKDFMemoryKiB)
	case p.Time < minKDFTime || p.Time > maxKDFTime:
		return fmt.Errorf("crypto: kdf time %d is outside the allowed range %d-%d", p.Time, minKDFTime, maxKDFTime)
	case p.Threads < 1 || p.Threads > maxKDFThreads:
		return fmt.Errorf("crypto: kdf threads %d is outside the allowed range 1-%d", p.Threads, maxKDFThreads)
	}
	return nil
}

// DeriveKey derives a 256-bit key from a passphrase with Argon2id, refusing
// parameters outside the allowed bounds.
func DeriveKey(passphrase, salt []byte, p KDFParams) ([]byte, error) {
	if err := p.validate(salt); err != nil {
		return nil, err
	}
	return argon2.IDKey(passphrase, salt, p.Time, p.MemoryKiB, p.Threads, 32), nil
}
