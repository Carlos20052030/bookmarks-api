package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"
)

var webhookSecretPattern = regexp.MustCompile(`^whsec_[0-9a-f]{64}$`)

const (
	testWebhookKeyHex      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testOtherWebhookKeyHex = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func TestGenerateWebhookSigningSecret(t *testing.T) {
	first, err := GenerateWebhookSigningSecret()
	if err != nil {
		t.Fatalf("GenerateWebhookSigningSecret() first: %v", err)
	}
	second, err := GenerateWebhookSigningSecret()
	if err != nil {
		t.Fatalf("GenerateWebhookSigningSecret() second: %v", err)
	}

	if !webhookSecretPattern.MatchString(first) {
		t.Fatalf("first secret = %q, want match %s", first, webhookSecretPattern.String())
	}
	if !webhookSecretPattern.MatchString(second) {
		t.Fatalf("second secret = %q, want match %s", second, webhookSecretPattern.String())
	}
	if first == second {
		t.Fatal("expected two generated secrets to differ")
	}
}

func TestNewWebhookSecretBox_Validation(t *testing.T) {
	cases := []struct {
		name   string
		hexKey string
	}{
		{name: "empty", hexKey: ""},
		{name: "invalid hex", hexKey: strings.Repeat("zz", 32)},
		{name: "too short", hexKey: strings.Repeat("ab", 31)},
		{name: "too long", hexKey: strings.Repeat("ab", 33)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewWebhookSecretBox(tc.hexKey); err == nil {
				t.Fatalf("NewWebhookSecretBox(%q) expected error, got nil", tc.hexKey)
			}
		})
	}

	if _, err := NewWebhookSecretBox(testWebhookKeyHex); err != nil {
		t.Fatalf("NewWebhookSecretBox(valid) unexpected error: %v", err)
	}
}

func TestWebhookSecretBox_EncryptDecrypt(t *testing.T) {
	box, err := NewWebhookSecretBox(testWebhookKeyHex)
	if err != nil {
		t.Fatalf("NewWebhookSecretBox: %v", err)
	}
	otherBox, err := NewWebhookSecretBox(testOtherWebhookKeyHex)
	if err != nil {
		t.Fatalf("NewWebhookSecretBox(other): %v", err)
	}

	const (
		sourceID  = "11111111-1111-4111-8111-111111111111"
		otherID   = "22222222-2222-4222-8222-222222222222"
		plaintext = "whsec_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)

	ct1, ver, err := box.Encrypt(sourceID, plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if ver != WebhookSecretKeyVersion {
		t.Fatalf("keyVersion = %d, want %d", ver, WebhookSecretKeyVersion)
	}

	// Nonce randomness: encrypting the same plaintext twice produces different ciphertexts.
	ct2, _, err := box.Encrypt(sourceID, plaintext)
	if err != nil {
		t.Fatalf("Encrypt second: %v", err)
	}
	if bytes.Equal(ct1, ct2) {
		t.Fatal("expected distinct ciphertexts for identical plaintext due to random nonce")
	}

	got, err := box.Decrypt(sourceID, ct1, ver)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got != plaintext {
		t.Fatalf("Decrypt = %q, want %q", got, plaintext)
	}

	t.Run("rejects mismatched AAD source UUID", func(t *testing.T) {
		if _, err := box.Decrypt(otherID, ct1, ver); err == nil {
			t.Fatal("expected error when decrypting with different sourceUUID AAD")
		}
	})

	t.Run("rejects wrong encryption key", func(t *testing.T) {
		if _, err := otherBox.Decrypt(sourceID, ct1, ver); err == nil {
			t.Fatal("expected error when decrypting with wrong key")
		}
	})

	t.Run("rejects unsupported key version", func(t *testing.T) {
		if _, err := box.Decrypt(sourceID, ct1, WebhookSecretKeyVersion+1); err == nil {
			t.Fatal("expected error for unsupported key version")
		}
	})

	t.Run("rejects truncated ciphertext", func(t *testing.T) {
		if _, err := box.Decrypt(sourceID, ct1[:5], ver); err == nil {
			t.Fatal("expected error for truncated ciphertext")
		}
	})

	t.Run("rejects tampered ciphertext", func(t *testing.T) {
		tampered := append([]byte(nil), ct1...)
		tampered[len(tampered)-1] ^= 0xff
		if _, err := box.Decrypt(sourceID, tampered, ver); err == nil {
			t.Fatal("expected error for tampered ciphertext")
		}
	})
}

func TestWebhookSignature_ComputeAndVerify(t *testing.T) {
	const secret = "whsec_test_secret_value"
	rawBody := []byte(`{"type":"invoice.paid","data":{"amount":1990}}`)

	// Independent reference computation using stdlib crypto/hmac.
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	expectedDigest := hex.EncodeToString(mac.Sum(nil))
	expectedHeader := "sha256=" + expectedDigest

	if got := ComputeWebhookSignature(secret, rawBody); got != expectedHeader {
		t.Fatalf("ComputeWebhookSignature = %q, want %q", got, expectedHeader)
	}

	t.Run("valid lowercase signature", func(t *testing.T) {
		if err := VerifyWebhookSignature(secret, rawBody, expectedHeader); err != nil {
			t.Fatalf("VerifyWebhookSignature(valid) = %v, want nil", err)
		}
	})

	t.Run("valid uppercase hex digest", func(t *testing.T) {
		upperHeader := "sha256=" + strings.ToUpper(expectedDigest)
		if err := VerifyWebhookSignature(secret, rawBody, upperHeader); err != nil {
			t.Fatalf("VerifyWebhookSignature(uppercase) = %v, want nil", err)
		}
	})

	t.Run("missing header", func(t *testing.T) {
		err := VerifyWebhookSignature(secret, rawBody, "")
		if !errors.Is(err, ErrMissingWebhookSignature) {
			t.Fatalf("err = %v, want ErrMissingWebhookSignature", err)
		}
	})

	invalidCases := []struct {
		name   string
		body   []byte
		header string
	}{
		{name: "wrong prefix", body: rawBody, header: "sha1=" + expectedDigest},
		{name: "missing prefix", body: rawBody, header: expectedDigest},
		{name: "invalid hex", body: rawBody, header: "sha256=" + strings.Repeat("zz", 32)},
		{name: "wrong length hex", body: rawBody, header: "sha256=" + expectedDigest[:60]},
		{name: "tampered body", body: []byte(`{"type":"invoice.paid","data":{"amount":9999}}`), header: expectedHeader},
		{name: "whitespace difference in body", body: []byte(`{"type": "invoice.paid","data":{"amount":1990}}`), header: expectedHeader},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyWebhookSignature(secret, tc.body, tc.header)
			if !errors.Is(err, ErrInvalidWebhookSignature) {
				t.Fatalf("err = %v, want ErrInvalidWebhookSignature", err)
			}
		})
	}
}
