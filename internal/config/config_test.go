package config

import "testing"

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
