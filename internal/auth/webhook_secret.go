package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	// WebhookSecretKeyVersion identifies the active encryption key format/version.
	WebhookSecretKeyVersion int16 = 1

	webhookSecretPrefix        = "whsec_"
	webhookSecretRandomBytes   = 32
	webhookSecretKeyBytes      = 32
	webhookSignaturePrefix     = "sha256="
	webhookSourceAADPrefix     = "webhook_source:"
)

var (
	// ErrMissingWebhookSignature is returned when the signature header is empty.
	ErrMissingWebhookSignature = errors.New("missing webhook signature")

	// ErrInvalidWebhookSignature is returned when the signature header is malformed
	// or does not match the expected HMAC-SHA256 digest.
	ErrInvalidWebhookSignature = errors.New("invalid webhook signature")
)

// GenerateWebhookSigningSecret creates a random webhook signing secret with
// prefix "whsec_" followed by 32 random bytes encoded as lowercase hex.
func GenerateWebhookSigningSecret() (string, error) {
	b := make([]byte, webhookSecretRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate webhook signing secret: %w", err)
	}
	return webhookSecretPrefix + hex.EncodeToString(b), nil
}

// WebhookSecretBox encrypts and decrypts webhook source signing secrets at rest
// using AES-256-GCM bound to each webhook source UUID via AAD.
type WebhookSecretBox struct {
	gcm cipher.AEAD
}

// NewWebhookSecretBox validates a 32-byte hex-encoded AES-256 key and returns a box.
func NewWebhookSecretBox(hexKey string) (*WebhookSecretBox, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("decode webhook secret key hex: %w", err)
	}
	if len(key) != webhookSecretKeyBytes {
		return nil, fmt.Errorf("webhook secret key must be exactly %d bytes", webhookSecretKeyBytes)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create aes-gcm: %w", err)
	}

	return &WebhookSecretBox{gcm: gcm}, nil
}

func webhookSourceAAD(sourceUUID string) []byte {
	return []byte(webhookSourceAADPrefix + sourceUUID)
}

// Encrypt encrypts plaintext with AES-256-GCM using a fresh random nonce and
// sourceUUID as associated data, returning nonce || ciphertext || tag.
func (b *WebhookSecretBox) Encrypt(sourceUUID, plaintext string) ([]byte, int16, error) {
	if b == nil || b.gcm == nil {
		return nil, 0, errors.New("webhook secret box is not initialized")
	}

	nonce := make([]byte, b.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, fmt.Errorf("generate webhook secret nonce: %w", err)
	}

	sealed := b.gcm.Seal(nonce, nonce, []byte(plaintext), webhookSourceAAD(sourceUUID))
	return sealed, WebhookSecretKeyVersion, nil
}

// Decrypt verifies keyVersion and AAD, then decrypts nonce || ciphertext || tag.
func (b *WebhookSecretBox) Decrypt(sourceUUID string, ciphertext []byte, keyVersion int16) (string, error) {
	if b == nil || b.gcm == nil {
		return "", errors.New("webhook secret box is not initialized")
	}
	if keyVersion != WebhookSecretKeyVersion {
		return "", fmt.Errorf("unsupported webhook secret key version: %d", keyVersion)
	}

	nonceSize := b.gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return "", errors.New("webhook secret ciphertext is too short")
	}

	nonce := ciphertext[:nonceSize]
	encrypted := ciphertext[nonceSize:]
	plaintext, err := b.gcm.Open(nil, nonce, encrypted, webhookSourceAAD(sourceUUID))
	if err != nil {
		return "", fmt.Errorf("decrypt webhook secret: %w", err)
	}
	return string(plaintext), nil
}

// ComputeWebhookSignature returns "sha256=" followed by the lowercase hex-encoded
// HMAC-SHA256 digest of rawBody keyed with secret.
func ComputeWebhookSignature(secret string, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	return webhookSignaturePrefix + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhookSignature validates a "sha256=<hex>" signature header against
// rawBody using constant-time HMAC comparison.
func VerifyWebhookSignature(secret string, rawBody []byte, headerValue string) error {
	if headerValue == "" {
		return ErrMissingWebhookSignature
	}
	if !strings.HasPrefix(headerValue, webhookSignaturePrefix) {
		return ErrInvalidWebhookSignature
	}

	providedHex := strings.TrimPrefix(headerValue, webhookSignaturePrefix)
	providedBytes, err := hex.DecodeString(providedHex)
	if err != nil || len(providedBytes) != sha256.Size {
		return ErrInvalidWebhookSignature
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	if !hmac.Equal(mac.Sum(nil), providedBytes) {
		return ErrInvalidWebhookSignature
	}
	return nil
}
