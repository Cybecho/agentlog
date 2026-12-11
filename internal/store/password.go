package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Password hashing parameters (PBKDF2-HMAC-SHA256).
const (
	PasswordHashScheme     = "pbkdf2-sha256"
	PasswordHashIterations = 210_000
	passwordSaltLen        = 16
	passwordKeyLen         = 32
	// maxVerifyIterations bounds work when verifying stored hashes.
	maxVerifyIterations = 10_000_000
)

// pbkdf2SHA256 implements PBKDF2 (RFC 8018) with HMAC-SHA256.
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hLen := prf.Size()
	blocks := (keyLen + hLen - 1) / hLen
	dk := make([]byte, 0, blocks*hLen)
	u := make([]byte, hLen)
	t := make([]byte, hLen)
	var idx [4]byte
	for block := 1; block <= blocks; block++ {
		binary.BigEndian.PutUint32(idx[:], uint32(block))
		prf.Reset()
		prf.Write(salt)
		prf.Write(idx[:])
		u = prf.Sum(u[:0])
		copy(t, u)
		for n := 1; n < iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for i := range t {
				t[i] ^= u[i]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// HashPassword returns "pbkdf2-sha256$210000$<salt_hex>$<dk_hex>" for password.
func HashPassword(password string) (string, error) {
	salt := make([]byte, passwordSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("store: password salt: %w", err)
	}
	dk := pbkdf2SHA256([]byte(password), salt, PasswordHashIterations, passwordKeyLen)
	return fmt.Sprintf("%s$%d$%s$%s", PasswordHashScheme, PasswordHashIterations,
		hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPassword reports whether password matches an encoded hash produced by
// HashPassword. Malformed hashes never match.
func VerifyPassword(password, encoded string) bool {
	ok, err := verifyPassword(password, encoded)
	return err == nil && ok
}

func verifyPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != PasswordHashScheme {
		return false, errors.New("store: unsupported password hash format")
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 || iter > maxVerifyIterations {
		return false, errors.New("store: invalid iteration count")
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false, errors.New("store: invalid salt")
	}
	want, err := hex.DecodeString(parts[3])
	if err != nil || len(want) == 0 || len(want) > 64 {
		return false, errors.New("store: invalid derived key")
	}
	got := pbkdf2SHA256([]byte(password), salt, iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
