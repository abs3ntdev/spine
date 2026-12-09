package crypto

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBoxEncryptDecrypt(t *testing.T) {
	box := NewBox("super-secret-spine-key")

	plaintexts := []string{
		"",
		"hc_live_token_1234567890",
		"unicode-books-📚-日本語",
	}

	for _, pt := range plaintexts {
		ct1, err := box.Encrypt(pt)
		require.NoError(t, err)

		ct2, err := box.Encrypt(pt)
		require.NoError(t, err)
		require.NotEqual(t, ct1, ct2, "each encryption should use a fresh random nonce")

		got, err := box.Decrypt(ct1)
		require.NoError(t, err)
		require.Equal(t, pt, got)
	}

	ct, err := box.Encrypt("secret-token")
	require.NoError(t, err)

	otherBox := NewBox("different-secret-key")
	_, err = otherBox.Decrypt(ct)
	require.Error(t, err, "decrypting with a different key must fail")

	tampered := append([]byte(nil), ct...)
	tampered[len(tampered)-1] ^= 0xff
	_, err = box.Decrypt(tampered)
	require.Error(t, err, "decrypting tampered ciphertext must fail")

	_, err = box.Decrypt([]byte("short"))
	require.Error(t, err, "decrypting truncated ciphertext must fail")
}

func TestGenerateToken(t *testing.T) {
	tok1, err := GenerateToken(32)
	require.NoError(t, err)
	require.Len(t, tok1, 64)
	require.Equal(t, strings.ToLower(tok1), tok1)

	tok2, err := GenerateToken(32)
	require.NoError(t, err)
	require.NotEqual(t, tok1, tok2)

	_, err = GenerateToken(0)
	require.Error(t, err)

	_, err = GenerateToken(-4)
	require.Error(t, err)
}

func TestHashAndVerifyPassword(t *testing.T) {
	encoded, err := HashPassword("correct-horse-battery-staple")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(encoded, "$argon2id$v=19$m=65536,t=3,p=2$"))

	encoded2, err := HashPassword("correct-horse-battery-staple")
	require.NoError(t, err)
	require.NotEqual(t, encoded, encoded2, "salts must be unique per hash")

	ok, err := VerifyPassword("correct-horse-battery-staple", encoded)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = VerifyPassword("wrong-password", encoded)
	require.NoError(t, err)
	require.False(t, ok)

	ok, err = VerifyPassword("anything", "not-a-phc-hash")
	require.Error(t, err)
	require.False(t, ok)
}
