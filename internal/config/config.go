package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

const (
	defaultServerPort      = 8080
	defaultLogLevel        = "info"
	minJWTSecretLen        = 32
	minAPIKeyPepperLen     = 32
	webhookSecretKeyBytes  = 32
)

type Config struct {
	Server           ServerConfig
	Database         DatabaseConfig
	JWT              JWTConfig
	APIKeyPepper     []byte
	WebhookSecretKey string
	LogLevel         string

	DispatcherURL string
	IngestToken   string
	ResendAPIKey  string
}

type ServerConfig struct {
	Port           int
	TrustedProxies []netip.Prefix
}

// DefaultTrustedProxies returns the default loopback proxy prefixes
// (127.0.0.1/32 and ::1/128) used when TRUSTED_PROXIES is empty.
func DefaultTrustedProxies() []netip.Prefix {
	return []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("::1/128"),
	}
}

// ParseTrustedProxies parses a comma-separated list of IP addresses or CIDR
// prefixes. When raw is empty or whitespace-only, DefaultTrustedProxies is
// returned. Any empty or malformed entry returns an error.
func ParseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultTrustedProxies(), nil
	}

	parts := strings.Split(raw, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		entry := strings.TrimSpace(part)
		if entry == "" {
			return nil, errors.New("TRUSTED_PROXIES contains an empty entry")
		}

		if strings.Contains(entry, "/") {
			p, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES has invalid CIDR %q: %w", entry, err)
			}
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			prefixes = append(prefixes, p.Masked())
			continue
		}

		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES has invalid IP %q: %w", entry, err)
		}
		if addr.Zone() != "" {
			return nil, fmt.Errorf("TRUSTED_PROXIES entry %q must not include a zone", entry)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}

	return prefixes, nil
}

type DatabaseConfig struct {
	Host     string
	Port     int
	User     string
	Password string
	Name     string
}

// DSN returns the Postgres connection string for database/sql.
func (d DatabaseConfig) DSN() string {
	return fmt.Sprintf(
		"postgres://%s:%s@%s:%d/%s?sslmode=disable",
		d.User, d.Password, d.Host, d.Port, d.Name,
	)
}

type JWTConfig struct {
	Secret []byte
}

// Load reads configuration from environment variables and validates it.
// It fails fast on the first invalid value so the caller can exit at startup.
func Load() (*Config, error) {
	cfg := &Config{
		Server:   ServerConfig{Port: defaultServerPort},
		LogLevel: defaultLogLevel,

		DispatcherURL: getEnv("DISPATCHER_URL", "http://localhost:8080"), // Default local
		IngestToken:   os.Getenv("INGEST_TOKEN"),
		ResendAPIKey:  os.Getenv("RESEND_API_KEY"),
	}

	if v := os.Getenv("SERVER_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("SERVER_PORT is not a valid integer: %w", err)
		}
		cfg.Server.Port = p
	}

	trustedProxies, err := ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	if err != nil {
		return nil, err
	}
	cfg.Server.TrustedProxies = trustedProxies

	if v := os.Getenv("LOG_LEVEL"); v != "" {
		cfg.LogLevel = v
	}

	cfg.Database.Host = os.Getenv("POSTGRES_HOST")
	if cfg.Database.Host == "" {
		return nil, fmt.Errorf("POSTGRES_HOST is required")
	}
	cfg.Database.User = os.Getenv("POSTGRES_USER")
	cfg.Database.Password = os.Getenv("POSTGRES_PASSWORD")
	cfg.Database.Name = os.Getenv("POSTGRES_DB")

	required := []struct {
		name  string
		value string
	}{
		{"POSTGRES_HOST", cfg.Database.Host},
		{"POSTGRES_USER", cfg.Database.User},
		{"POSTGRES_PASSWORD", cfg.Database.Password},
		{"POSTGRES_DB", cfg.Database.Name},
	}
	for _, r := range required {
		if r.value == "" {
			return nil, fmt.Errorf("%s is required", r.name)
		}
	}

	portStr := os.Getenv("POSTGRES_PORT")
	if portStr == "" {
		return nil, errors.New("POSTGRES_PORT is required")
	}
	p, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("POSTGRES_PORT is not a valid integer: %w", err)
	}
	cfg.Database.Port = p

	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return nil, errors.New("JWT_SECRET is required")
	}
	if len(secret) < minJWTSecretLen {
		return nil, fmt.Errorf("JWT_SECRET must be at least %d bytes", minJWTSecretLen)
	}
	cfg.JWT.Secret = []byte(secret)

	pepper := os.Getenv("API_KEY_PEPPER")
	if pepper == "" {
		return nil, errors.New("API_KEY_PEPPER is required")
	}
	if len(pepper) < minAPIKeyPepperLen {
		return nil, fmt.Errorf("API_KEY_PEPPER must be at least %d bytes", minAPIKeyPepperLen)
	}
	pepperBytes := []byte(pepper)
	if bytes.Equal(pepperBytes, cfg.JWT.Secret) {
		return nil, errors.New("API_KEY_PEPPER must differ from JWT_SECRET")
	}
	cfg.APIKeyPepper = pepperBytes

	webhookSecretKey := os.Getenv("WEBHOOK_SECRET_KEY")
	if webhookSecretKey != "" {
		decoded, err := hex.DecodeString(webhookSecretKey)
		if err != nil {
			return nil, fmt.Errorf("WEBHOOK_SECRET_KEY is not valid hex: %w", err)
		}
		if len(decoded) != webhookSecretKeyBytes {
			return nil, fmt.Errorf("WEBHOOK_SECRET_KEY must decode to exactly %d bytes", webhookSecretKeyBytes)
		}
		keyBytes := []byte(webhookSecretKey)
		if bytes.Equal(keyBytes, cfg.JWT.Secret) || bytes.Equal(decoded, cfg.JWT.Secret) {
			return nil, errors.New("WEBHOOK_SECRET_KEY must differ from JWT_SECRET")
		}
		if bytes.Equal(keyBytes, cfg.APIKeyPepper) || bytes.Equal(decoded, cfg.APIKeyPepper) {
			return nil, errors.New("WEBHOOK_SECRET_KEY must differ from API_KEY_PEPPER")
		}
		cfg.WebhookSecretKey = webhookSecretKey
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
