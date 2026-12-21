// Package config loads Floox's environment configuration and keeps the
// at-rest secret sealer.
package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DefaultOnyxBaseURL is Onyx's international cluster host (the American
// server entry in the tablet SDK's ServerInfo; the Chinese cluster uses
// send2boox.com).
const DefaultOnyxBaseURL = "https://push.boox.com"

type Config struct {
	Listen    string
	PublicURL string

	DatabaseURL string
	DataDir     string

	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCInternalURL  string
	OIDCProviderName string
	OIDCAdminClaim   string
	OIDCAdminValues  []string

	DexGRPCAddr string
	DexProxyURL string

	BootstrapAdminEmail string

	GatewayPublicURL string
	GatewayAdminURL  string
	GatewayUsername  string
	GatewayPassword  string
	GatewayDatabase  string

	AIBaseURL string
	AIAPIKey  string
	AIModel   string

	OnyxBaseURL string
}

// Load reads the FLOOX_* environment and validates it.
func Load() (Config, error) {
	cfg := Config{
		Listen:    env("FLOOX_LISTEN", ":8080"),
		PublicURL: strings.TrimRight(strings.TrimSpace(os.Getenv("FLOOX_PUBLIC_URL")), "/"),

		DataDir: env("FLOOX_DATA_DIR", "/var/lib/floox"),

		OIDCIssuer:       strings.TrimSpace(os.Getenv("FLOOX_OIDC_ISSUER")),
		OIDCClientID:     strings.TrimSpace(os.Getenv("FLOOX_OIDC_CLIENT_ID")),
		OIDCClientSecret: strings.TrimSpace(os.Getenv("FLOOX_OIDC_CLIENT_SECRET")),
		OIDCInternalURL:  strings.TrimRight(strings.TrimSpace(os.Getenv("FLOOX_OIDC_INTERNAL_URL")), "/"),
		OIDCProviderName: strings.TrimSpace(os.Getenv("FLOOX_OIDC_PROVIDER_NAME")),
		OIDCAdminClaim:   strings.TrimSpace(os.Getenv("FLOOX_OIDC_ADMIN_CLAIM")),

		DexGRPCAddr: strings.TrimSpace(os.Getenv("FLOOX_DEX_GRPC_ADDR")),
		DexProxyURL: strings.TrimSpace(os.Getenv("FLOOX_DEX_PROXY_URL")),

		BootstrapAdminEmail: strings.TrimSpace(os.Getenv("FLOOX_BOOTSTRAP_ADMIN_EMAIL")),

		GatewayPublicURL: strings.TrimSpace(os.Getenv("FLOOX_GATEWAY_PUBLIC_URL")),
		GatewayAdminURL:  strings.TrimSpace(os.Getenv("FLOOX_GATEWAY_ADMIN_URL")),
		GatewayUsername:  strings.TrimSpace(os.Getenv("FLOOX_GATEWAY_USERNAME")),
		GatewayPassword:  strings.TrimSpace(os.Getenv("FLOOX_GATEWAY_PASSWORD")),
		GatewayDatabase:  env("FLOOX_GATEWAY_DATABASE", "floox"),

		AIBaseURL: strings.TrimSpace(os.Getenv("FLOOX_AI_BASE_URL")),
		AIAPIKey:  strings.TrimSpace(os.Getenv("FLOOX_AI_API_KEY")),
		AIModel:   strings.TrimSpace(os.Getenv("FLOOX_AI_MODEL")),

		OnyxBaseURL: env("FLOOX_ONYX_BASE_URL", DefaultOnyxBaseURL),
	}
	cfg.DatabaseURL = env("FLOOX_DATABASE_URL", "sqlite://"+filepath.Join(cfg.DataDir, "floox.db"))

	for _, value := range strings.Split(os.Getenv("FLOOX_OIDC_ADMIN_VALUES"), ",") {
		if value = strings.TrimSpace(value); value != "" {
			cfg.OIDCAdminValues = append(cfg.OIDCAdminValues, value)
		}
	}
	if cfg.OIDCAdminClaim != "" && len(cfg.OIDCAdminValues) == 0 {
		return Config{}, fmt.Errorf("config: FLOOX_OIDC_ADMIN_VALUES is required when FLOOX_OIDC_ADMIN_CLAIM is set")
	}

	if cfg.PublicURL == "" {
		return Config{}, errors.New("config: FLOOX_PUBLIC_URL is required")
	}
	if u, err := url.Parse(cfg.PublicURL); err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Config{}, errors.New("config: FLOOX_PUBLIC_URL must be an http(s) URL")
	}
	if cfg.OIDCIssuer == "" {
		return Config{}, errors.New("config: FLOOX_OIDC_ISSUER is required")
	}
	if cfg.OIDCClientID == "" {
		return Config{}, errors.New("config: FLOOX_OIDC_CLIENT_ID is required")
	}
	if cfg.OIDCClientSecret == "" {
		return Config{}, errors.New("config: FLOOX_OIDC_CLIENT_SECRET is required")
	}
	if !strings.HasPrefix(cfg.DatabaseURL, "sqlite://") && !strings.HasPrefix(cfg.DatabaseURL, "postgres://") {
		return Config{}, errors.New("config: FLOOX_DATABASE_URL must be sqlite:// or postgres://")
	}
	return cfg, nil
}

// DexMode reports whether a bundled dex manages passwords.
func (c Config) DexMode() bool { return c.DexGRPCAddr != "" }

// SecureCookies reports whether the public URL is https.
func (c Config) SecureCookies() bool { return strings.HasPrefix(c.PublicURL, "https://") }

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// Sealer encrypts and decrypts secrets at rest with AES-256-GCM. Ciphertexts
// are base64(nonce || encrypted).
type Sealer struct{ aead cipher.AEAD }

const keySize = 32

// LoadSealer reads (or first creates) the 32-byte key at
// <dataDir>/secret.key and returns a Sealer bound to it.
func LoadSealer(dataDir string) (*Sealer, error) {
	path := filepath.Join(dataDir, "secret.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, keySize)
		if _, err = rand.Read(key); err != nil {
			return nil, fmt.Errorf("config: generate secret key: %w", err)
		}
		if err = os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, fmt.Errorf("config: create data dir: %w", err)
		}
		temporary, createErr := os.CreateTemp(dataDir, ".secret-*")
		if createErr != nil {
			return nil, createErr
		}
		defer os.Remove(temporary.Name())
		if _, err = temporary.Write(key); err != nil {
			temporary.Close()
			return nil, err
		}
		if err = temporary.Close(); err != nil {
			return nil, err
		}
		// Publish a complete key without replacing another first-start process's key.
		if err = os.Link(temporary.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		key, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, fmt.Errorf("config: read secret key: %w", err)
	}
	if len(key) != keySize {
		return nil, fmt.Errorf("config: secret key %s is %d bytes, want %d", path, len(key), keySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// Seal encrypts plaintext.
func (s *Sealer) Seal(plaintext []byte) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plaintext, nil)), nil
}

// Open decrypts a value produced by Seal.
func (s *Sealer) Open(sealed string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, err
	}
	if len(raw) < s.aead.NonceSize() {
		return nil, errors.New("config: sealed value too short")
	}
	return s.aead.Open(nil, raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():], nil)
}
