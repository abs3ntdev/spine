package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory      uint32 = 65536
	argonIterations  uint32 = 3
	argonParallelism uint8  = 2
	argonSaltLen            = 16
	argonKeyLen      uint32 = 32
)

// Box provides authenticated symmetric encryption (AES-256-GCM) backed by a
// 32-byte key derived from a secret string via SHA-256.
type Box struct {
	key [32]byte
}

// NewBox initializes a Box from an arbitrary secret string.
func NewBox(secret string) *Box {
	return &Box{
		key: sha256.Sum256([]byte(secret)),
	}
}

// Encrypt encrypts plaintext using AES-256-GCM with a random nonce prepended
// to the returned ciphertext.
func (b *Box) Encrypt(plaintext string) ([]byte, error) {
	if b == nil {
		return nil, errors.New("crypto box is nil")
	}

	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return nil, fmt.Errorf("create aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}

	return gcm.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

// Decrypt decrypts ciphertext produced by Encrypt.
func (b *Box) Decrypt(ciphertext []byte) (string, error) {
	if b == nil {
		return "", errors.New("crypto box is nil")
	}

	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return "", fmt.Errorf("create aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create gcm: %w", err)
	}

	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return "", errors.New("ciphertext too short")
	}

	nonce, sealed := ciphertext[:nonceSize], ciphertext[nonceSize:]
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt ciphertext: %w", err)
	}
	return string(plain), nil
}

// GenerateToken returns numBytes of cryptographically secure randomness
// encoded as a lowercase hexadecimal string.
func GenerateToken(numBytes int) (string, error) {
	if numBytes <= 0 {
		return "", fmt.Errorf("numBytes must be positive, got %d", numBytes)
	}
	buf := make([]byte, numBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// HashPassword hashes password using Argon2id and encodes the result in
// standard PHC format: $argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}

	hash := argon2.IDKey([]byte(password), salt, argonIterations, argonMemory, argonParallelism, argonKeyLen)
	encodedSalt := base64.RawStdEncoding.EncodeToString(salt)
	encodedHash := base64.RawStdEncoding.EncodeToString(hash)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemory,
		argonIterations,
		argonParallelism,
		encodedSalt,
		encodedHash,
	), nil
}

// VerifyPassword verifies a plaintext password against a PHC-encoded Argon2id hash
// using constant-time comparison.
func VerifyPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errors.New("invalid argon2id hash format")
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return false, fmt.Errorf("parse argon2 version: %w", err)
	}
	if version != argon2.Version {
		return false, fmt.Errorf("unsupported argon2 version %d", version)
	}

	memory, iterations, parallelism, err := parseArgonParams(parts[3])
	if err != nil {
		return false, err
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("decode argon2 salt: %w", err)
	}
	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, fmt.Errorf("decode argon2 hash: %w", err)
	}
	if len(expectedHash) == 0 {
		return false, errors.New("empty argon2 hash")
	}

	computed := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, uint32(len(expectedHash)))
	if subtle.ConstantTimeCompare(computed, expectedHash) == 1 {
		return true, nil
	}
	return false, nil
}

func parseArgonParams(raw string) (memory uint32, iterations uint32, parallelism uint8, err error) {
	var seenM, seenT, seenP bool
	for _, kv := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return 0, 0, 0, fmt.Errorf("invalid argon2 param %q", kv)
		}
		n, parseErr := strconv.ParseUint(v, 10, 32)
		if parseErr != nil {
			return 0, 0, 0, fmt.Errorf("parse argon2 param %q: %w", k, parseErr)
		}
		switch k {
		case "m":
			memory = uint32(n)
			seenM = true
		case "t":
			iterations = uint32(n)
			seenT = true
		case "p":
			if n == 0 || n > 255 {
				return 0, 0, 0, fmt.Errorf("invalid argon2 parallelism %d", n)
			}
			parallelism = uint8(n)
			seenP = true
		default:
			return 0, 0, 0, fmt.Errorf("unknown argon2 param %q", k)
		}
	}
	if !seenM || !seenT || !seenP || memory == 0 || iterations == 0 {
		return 0, 0, 0, errors.New("incomplete argon2 parameters")
	}
	return memory, iterations, parallelism, nil
}
