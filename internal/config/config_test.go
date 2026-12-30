package config

import (
	"net/netip"
	"slices"
	"testing"
)

func setBaseConfigEnv(t *testing.T) {
	t.Helper()
	t.Setenv("POSTGRES_HOST", "127.0.0.1")
	t.Setenv("POSTGRES_PORT", "5432")
	t.Setenv("POSTGRES_USER", "bookmarks")
	t.Setenv("POSTGRES_PASSWORD", "secret")
	t.Setenv("POSTGRES_DB", "bookmarks")
	t.Setenv("JWT_SECRET", "jwt_secret_with_at_least_32_bytes_length_123")
}

func TestLoad_APIKeyPepperValidation(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", "")
		if _, err := Load(); err == nil {
			t.Fatal("expected error when API_KEY_PEPPER is missing")
		}
	})

	t.Run("too short", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", "short_pepper")
		if _, err := Load(); err == nil {
			t.Fatal("expected error when API_KEY_PEPPER is shorter than 32 bytes")
		}
	})

	t.Run("matches jwt secret", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", "jwt_secret_with_at_least_32_bytes_length_123")
		if _, err := Load(); err == nil {
			t.Fatal("expected error when API_KEY_PEPPER equals JWT_SECRET")
		}
	})

	t.Run("valid", func(t *testing.T) {
		setBaseConfigEnv(t)
		const want = "api_key_pepper_with_at_least_32_bytes_length"
		t.Setenv("API_KEY_PEPPER", want)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if string(cfg.APIKeyPepper) != want {
			t.Fatalf("APIKeyPepper = %q, want %q", string(cfg.APIKeyPepper), want)
		}
	})
}

func TestLoad_TrustedProxies(t *testing.T) {
	const validPepper = "api_key_pepper_with_at_least_32_bytes_length"

	t.Run("defaults to loopback when empty", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", validPepper)
		t.Setenv("TRUSTED_PROXIES", "")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := []netip.Prefix{
			netip.MustParsePrefix("127.0.0.1/32"),
			netip.MustParsePrefix("::1/128"),
		}
		if !slices.Equal(cfg.Server.TrustedProxies, want) {
			t.Fatalf("TrustedProxies = %v, want %v", cfg.Server.TrustedProxies, want)
		}
	})

	t.Run("parses comma-separated IPs and CIDRs", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", validPepper)
		t.Setenv("TRUSTED_PROXIES", " 172.18.0.1 , 127.0.0.1/32, ::1, 10.0.0.0/8 ")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := []netip.Prefix{
			netip.MustParsePrefix("172.18.0.1/32"),
			netip.MustParsePrefix("127.0.0.1/32"),
			netip.MustParsePrefix("::1/128"),
			netip.MustParsePrefix("10.0.0.0/8"),
		}
		if !slices.Equal(cfg.Server.TrustedProxies, want) {
			t.Fatalf("TrustedProxies = %v, want %v", cfg.Server.TrustedProxies, want)
		}
	})

	invalidCases := []struct {
		name  string
		value string
	}{
		{name: "invalid ip", value: "not-an-ip"},
		{name: "invalid cidr", value: "172.18.0.1/33"},
		{name: "ip with port", value: "172.18.0.1:8080"},
		{name: "trailing comma empty entry", value: "172.18.0.1,"},
		{name: "middle empty entry", value: "172.18.0.1, ,127.0.0.1"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			setBaseConfigEnv(t)
			t.Setenv("API_KEY_PEPPER", validPepper)
			t.Setenv("TRUSTED_PROXIES", tc.value)

			if _, err := Load(); err == nil {
				t.Fatalf("expected error for TRUSTED_PROXIES=%q", tc.value)
			}
		})
	}
}

func TestLoad_WebhookSecretKey(t *testing.T) {
	const (
		validPepper = "api_key_pepper_with_at_least_32_bytes_length"
		validHexKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)

	t.Run("empty is allowed", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", validPepper)
		t.Setenv("WEBHOOK_SECRET_KEY", "")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.WebhookSecretKey != "" {
			t.Fatalf("WebhookSecretKey = %q, want empty", cfg.WebhookSecretKey)
		}
	})

	t.Run("valid 32-byte hex is accepted", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", validPepper)
		t.Setenv("WEBHOOK_SECRET_KEY", validHexKey)

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.WebhookSecretKey != validHexKey {
			t.Fatalf("WebhookSecretKey = %q, want %q", cfg.WebhookSecretKey, validHexKey)
		}
	})

	t.Run("invalid hex fails", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", validPepper)
		t.Setenv("WEBHOOK_SECRET_KEY", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz")

		if _, err := Load(); err == nil {
			t.Fatal("expected error for invalid hex WEBHOOK_SECRET_KEY")
		}
	})

	t.Run("wrong length fails", func(t *testing.T) {
		for _, bad := range []string{
			"0123456789abcdef0123456789abcdef",
			validHexKey + "00",
		} {
			setBaseConfigEnv(t)
			t.Setenv("API_KEY_PEPPER", validPepper)
			t.Setenv("WEBHOOK_SECRET_KEY", bad)

			if _, err := Load(); err == nil {
				t.Fatalf("expected error for wrong-length WEBHOOK_SECRET_KEY %q", bad)
			}
		}
	})

	t.Run("matches jwt secret fails", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("JWT_SECRET", validHexKey)
		t.Setenv("API_KEY_PEPPER", validPepper)
		t.Setenv("WEBHOOK_SECRET_KEY", validHexKey)

		if _, err := Load(); err == nil {
			t.Fatal("expected error when WEBHOOK_SECRET_KEY equals JWT_SECRET")
		}
	})

	t.Run("matches api key pepper fails", func(t *testing.T) {
		setBaseConfigEnv(t)
		t.Setenv("API_KEY_PEPPER", validHexKey)
		t.Setenv("WEBHOOK_SECRET_KEY", validHexKey)

		if _, err := Load(); err == nil {
			t.Fatal("expected error when WEBHOOK_SECRET_KEY equals API_KEY_PEPPER")
		}
	})
}
