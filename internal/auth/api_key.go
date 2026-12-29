package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

const (
	APIKeyPrefix       = "nuntix_live_"
	APIKeyPrefixHexLen = 8
	APIKeyRandomBytes  = 32

	APIKeyHashVersionV1 = "v1"
	APIKeyHashVersionV2 = "v2"
)

// GenerateAPIKey creates a random API key, its display prefix, and its v2 HMAC-SHA256 hex digest.
func GenerateAPIKey(pepper []byte) (rawKey, prefix, hash string, err error) {
	if len(pepper) == 0 {
		return "", "", "", fmt.Errorf("api key pepper is required")
	}
	b := make([]byte, APIKeyRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", fmt.Errorf("read random bytes: %w", err)
	}
	hexSecret := hex.EncodeToString(b)
	rawKey = APIKeyPrefix + hexSecret
	prefix = APIKeyPrefix + hexSecret[:APIKeyPrefixHexLen]
	hash = ComputeAPIKeyHMAC(rawKey, pepper)
	return rawKey, prefix, hash, nil
}

// ExtractAPIKeyPrefix validates the key format and returns the lookup/display prefix
// ("nuntix_live_" + first 8 hex chars).
func ExtractAPIKeyPrefix(rawKey string) (string, bool) {
	if !strings.HasPrefix(rawKey, APIKeyPrefix) {
		return "", false
	}
	hexPart := strings.TrimPrefix(rawKey, APIKeyPrefix)
	if len(hexPart) < APIKeyPrefixHexLen {
		return "", false
	}
	return APIKeyPrefix + hexPart[:APIKeyPrefixHexLen], true
}

// ComputeAPIKeyHMAC returns the lowercase hex-encoded HMAC-SHA256 digest of rawKey using pepper.
func ComputeAPIKeyHMAC(rawKey string, pepper []byte) string {
	mac := hmac.New(sha256.New, pepper)
	mac.Write([]byte(rawKey))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyAPIKeyHMAC compares a computed HMAC-SHA256 digest against a stored hex digest in constant time.
func VerifyAPIKeyHMAC(rawKey, storedHashHex string, pepper []byte) bool {
	if len(pepper) == 0 {
		return false
	}
	storedBytes, err := hex.DecodeString(storedHashHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, pepper)
	mac.Write([]byte(rawKey))
	return hmac.Equal(mac.Sum(nil), storedBytes)
}

// VerifyLegacyAPIKey checks a raw key against a v1 hash (bcrypt of hex-encoded SHA-256).
func VerifyLegacyAPIKey(rawKey, bcryptHash string) bool {
	shaHash := sha256.Sum256([]byte(rawKey))
	shaHex := hex.EncodeToString(shaHash[:])
	return bcrypt.CompareHashAndPassword([]byte(bcryptHash), []byte(shaHex)) == nil
}
