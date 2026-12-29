package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestGenerateAndVerifyAPIKeyHMAC(t *testing.T) {
	pepper := []byte("test_pepper_with_at_least_32_bytes_length")
	otherPepper := []byte("different_pepper_with_at_least_32_bytes__")

	raw, prefix, hash, err := GenerateAPIKey(pepper)
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if !strings.HasPrefix(raw, APIKeyPrefix) {
		t.Fatalf("raw key missing prefix: %q", raw)
	}
	if len(raw) != len(APIKeyPrefix)+APIKeyRandomBytes*2 {
		t.Fatalf("unexpected raw key length: %d", len(raw))
	}
	if prefix != raw[:len(APIKeyPrefix)+APIKeyPrefixHexLen] {
		t.Fatalf("prefix = %q, want %q", prefix, raw[:len(APIKeyPrefix)+APIKeyPrefixHexLen])
	}
	if len(hash) != sha256.Size*2 {
		t.Fatalf("unexpected hmac hex length: %d", len(hash))
	}
	if !VerifyAPIKeyHMAC(raw, hash, pepper) {
		t.Fatal("expected valid HMAC verification")
	}
	if VerifyAPIKeyHMAC(raw, hash, otherPepper) {
		t.Fatal("expected failure with wrong pepper")
	}
	if VerifyAPIKeyHMAC(raw+"x", hash, pepper) {
		t.Fatal("expected failure with modified key")
	}
	if VerifyAPIKeyHMAC(raw, "not-hex", pepper) {
		t.Fatal("expected failure with invalid hex hash")
	}
	if VerifyAPIKeyHMAC(raw, hash, nil) {
		t.Fatal("expected failure with empty pepper")
	}
}

func TestGenerateAPIKey_RequiresPepper(t *testing.T) {
	if _, _, _, err := GenerateAPIKey(nil); err == nil {
		t.Fatal("expected error for empty pepper")
	}
}

func TestExtractAPIKeyPrefix(t *testing.T) {
	prefix, ok := ExtractAPIKeyPrefix("nuntix_live_12345678abcdef")
	if !ok || prefix != "nuntix_live_12345678" {
		t.Fatalf("got (%q, %v), want (nuntix_live_12345678, true)", prefix, ok)
	}
	if _, ok := ExtractAPIKeyPrefix("bad_12345678"); ok {
		t.Fatal("expected false for invalid prefix")
	}
	if _, ok := ExtractAPIKeyPrefix("nuntix_live_1234"); ok {
		t.Fatal("expected false for short key")
	}
}

func TestVerifyLegacyAPIKey(t *testing.T) {
	raw := "nuntix_live_12345678" + strings.Repeat("ab", 28)
	sum := sha256.Sum256([]byte(raw))
	shaHex := hex.EncodeToString(sum[:])
	bcryptHash, err := bcrypt.GenerateFromPassword([]byte(shaHex), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}

	if !VerifyLegacyAPIKey(raw, string(bcryptHash)) {
		t.Fatal("expected valid legacy key")
	}
	if VerifyLegacyAPIKey(raw+"x", string(bcryptHash)) {
		t.Fatal("expected invalid legacy key to fail")
	}
}
