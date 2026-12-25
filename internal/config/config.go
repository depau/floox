// Package config loads Floox's environment configuration and keeps the
// at-rest secret sealer.
package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
	// OIDCRequiredClaim gates every sign-in on one of OIDCRequiredValues.
	OIDCRequiredClaim  string
	OIDCRequiredValues []string

	DexGRPCAddr string
	DexProxyURL string

	// AllInOne makes serve run dex itself (the aio image).
	AllInOne bool

	BootstrapAdminEmail    string
	BootstrapAdminPassword string

	AIBaseURL string
	AIAPIKey  string
	AIModel   string

	OnyxBaseURL string

	// Catalogues are the Store catalogues set by the environment.
	Catalogues []Catalogue
	// GoogleTranslateKey serves users who turn Google on without their own key.
	GoogleTranslateKey string

	S3Endpoint  string
	S3AccessKey string
	S3SecretKey string
	S3Region    string
	S3Bucket    string
	S3Prefix    string
	// S3BucketLookupDNS selects virtual-host-style bucket addressing;
	// path-style (the default) is what self-hosted S3 servers usually want.
	S3BucketLookupDNS   bool
	S3DownloadsRedirect bool // redirect browser downloads to presigned URLs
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
		OIDCAdminValues:  list("FLOOX_OIDC_ADMIN_VALUES"),

		OIDCRequiredClaim:  strings.TrimSpace(os.Getenv("FLOOX_OIDC_REQUIRED_CLAIM")),
		OIDCRequiredValues: list("FLOOX_OIDC_REQUIRED_VALUES"),

		DexGRPCAddr: strings.TrimSpace(os.Getenv("FLOOX_DEX_GRPC_ADDR")),
		DexProxyURL: strings.TrimSpace(os.Getenv("FLOOX_DEX_PROXY_URL")),

		BootstrapAdminEmail: strings.TrimSpace(os.Getenv("FLOOX_BOOTSTRAP_ADMIN_EMAIL")),

		AIBaseURL: strings.TrimSpace(os.Getenv("FLOOX_AI_BASE_URL")),
		AIAPIKey:  strings.TrimSpace(os.Getenv("FLOOX_AI_API_KEY")),
		AIModel:   strings.TrimSpace(os.Getenv("FLOOX_AI_MODEL")),

		OnyxBaseURL: env("FLOOX_ONYX_BASE_URL", DefaultOnyxBaseURL),

		GoogleTranslateKey: strings.TrimSpace(os.Getenv("FLOOX_GOOGLE_TRANSLATE_API_KEY")),

		S3Endpoint:          strings.TrimSpace(os.Getenv("FLOOX_S3_ENDPOINT")),
		S3AccessKey:         strings.TrimSpace(os.Getenv("FLOOX_S3_ACCESS_KEY")),
		S3Region:            strings.TrimSpace(os.Getenv("FLOOX_S3_REGION")),
		S3Bucket:            strings.TrimSpace(os.Getenv("FLOOX_S3_BUCKET")),
		S3Prefix:            strings.TrimSpace(strings.Trim(os.Getenv("FLOOX_S3_PREFIX"), "/")),
		S3BucketLookupDNS:   os.Getenv("FLOOX_S3_BUCKET_LOOKUP") == "dns",
		S3DownloadsRedirect: os.Getenv("FLOOX_S3_DOWNLOADS") == "redirect",
	}
	var err error
	if cfg.Catalogues, err = catalogues(os.Environ()); err != nil {
		return Config{}, err
	}
	if cfg.S3SecretKey, err = secret("FLOOX_S3_SECRET_KEY"); err != nil {
		return Config{}, err
	}
	cfg.S3SecretKey = strings.TrimSpace(cfg.S3SecretKey)
	if cfg.BootstrapAdminPassword, err = secret("FLOOX_BOOTSTRAP_ADMIN_PASSWORD"); err != nil {
		return Config{}, err
	}
	if v := os.Getenv("FLOOX_S3_DOWNLOADS"); v != "" && v != "proxy" && v != "redirect" {
		return Config{}, errors.New("config: FLOOX_S3_DOWNLOADS must be proxy or redirect")
	}
	if v := os.Getenv("FLOOX_S3_BUCKET_LOOKUP"); v != "" && v != "path" && v != "dns" {
		return Config{}, errors.New("config: FLOOX_S3_BUCKET_LOOKUP must be path or dns")
	}
	if cfg.S3Endpoint != "" {
		if cfg.S3Bucket == "" || cfg.S3AccessKey == "" || cfg.S3SecretKey == "" {
			return Config{}, errors.New("config: FLOOX_S3_BUCKET, FLOOX_S3_ACCESS_KEY and FLOOX_S3_SECRET_KEY are required when FLOOX_S3_ENDPOINT is set")
		}
	}
	cfg.DatabaseURL = env("FLOOX_DATABASE_URL", "sqlite://"+filepath.Join(cfg.DataDir, "floox.db"))

	if cfg.OIDCAdminClaim != "" && len(cfg.OIDCAdminValues) == 0 {
		return Config{}, errors.New("config: FLOOX_OIDC_ADMIN_VALUES is required when FLOOX_OIDC_ADMIN_CLAIM is set")
	}
	if cfg.OIDCRequiredClaim != "" && len(cfg.OIDCRequiredValues) == 0 {
		return Config{}, errors.New("config: FLOOX_OIDC_REQUIRED_VALUES is required when FLOOX_OIDC_REQUIRED_CLAIM is set")
	}

	if cfg.PublicURL == "" {
		return Config{}, errors.New("config: FLOOX_PUBLIC_URL is required")
	}
	if u, err := url.Parse(cfg.PublicURL); err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Config{}, errors.New("config: FLOOX_PUBLIC_URL must be an http(s) URL")
	}
	if os.Getenv("FLOOX_ALL_IN_ONE") == "true" {
		if err = cfg.allInOne(os.Environ()); err != nil {
			return Config{}, err
		}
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
	if password := strings.TrimSpace(os.Getenv("FLOOX_DATABASE_PASSWORD")); password != "" {
		u, err := url.Parse(cfg.DatabaseURL)
		if err != nil || u.Scheme != "postgres" {
			return Config{}, errors.New("config: FLOOX_DATABASE_PASSWORD needs a postgres:// FLOOX_DATABASE_URL")
		}
		u.User = url.UserPassword(u.User.Username(), password) // Username is nil-safe
		cfg.DatabaseURL = u.String()
	}
	return cfg, nil
}

// allInOne points Floox at the dex that serve runs, on loopback only.
func (c *Config) allInOne(environ []string) error {
	for _, variable := range environ {
		name, value, _ := strings.Cut(variable, "=")
		if value != "" && (strings.HasPrefix(name, "FLOOX_OIDC_") || strings.HasPrefix(name, "FLOOX_DEX_")) {
			return fmt.Errorf("config: %s can't be used with the all-in-one image, which has its own sign-in: use the regular image for another OIDC provider", name)
		}
	}
	key, err := dataKey(c.DataDir, "dex-client.key")
	if err != nil {
		return err
	}
	c.AllInOne = true
	c.OIDCIssuer = c.PublicURL + "/dex"
	c.OIDCClientID = "floox"
	c.OIDCClientSecret = hex.EncodeToString(key)
	c.DexGRPCAddr = "127.0.0.1:5557"
	c.DexProxyURL = "http://127.0.0.1:5556"
	c.OIDCInternalURL = c.DexProxyURL + "/dex"
	return nil
}

// Catalogue is a Store catalogue set by FLOOX_CATALOGUE_<KEY>_URL, _NAME,
// _USERNAME and _PASSWORD. Its ID comes from the key: books remember it.
type Catalogue struct{ ID, Name, URL, Username, Password string }

func catalogues(environ []string) ([]Catalogue, error) {
	const prefix = "FLOOX_CATALOGUE_"
	byKey := map[string]*Catalogue{}
	for _, variable := range environ {
		name, value, _ := strings.Cut(variable, "=")
		rest, ok := strings.CutPrefix(name, prefix)
		if value = strings.TrimSpace(value); !ok || value == "" {
			continue
		}
		i := max(strings.LastIndexByte(rest, '_'), 0)
		key, field := rest[:i], strings.TrimPrefix(rest[i:], "_")
		c := byKey[key]
		if c == nil {
			c = &Catalogue{ID: "env-" + strings.ToLower(key), Name: key}
		}
		target := map[string]*string{"URL": &c.URL, "NAME": &c.Name, "USERNAME": &c.Username, "PASSWORD": &c.Password}[field]
		if key == "" || target == nil {
			return nil, fmt.Errorf("config: %s is not a catalogue setting: use %s<KEY>_URL, _NAME, _USERNAME or _PASSWORD", name, prefix)
		}
		*target, byKey[key] = value, c
	}
	var out []Catalogue
	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		c := byKey[key]
		// Not url.Parse's error: it repeats the URL, which can hold a key.
		if u, err := url.Parse(c.URL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("config: %s%s_URL must be an http(s) URL", prefix, key)
		}
		out = append(out, *c)
	}
	return out, nil
}

// DexMode reports whether a bundled dex manages passwords.
func (c Config) DexMode() bool { return c.DexGRPCAddr != "" }

// SecureCookies reports whether the public URL is https.
func (c Config) SecureCookies() bool { return strings.HasPrefix(c.PublicURL, "https://") }

// list reads a comma-separated variable, dropping blanks.
func list(key string) (values []string) {
	for _, value := range strings.Split(os.Getenv(key), ",") {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}
	return values
}

// secret reads a variable, or the file its _FILE variant names.
func secret(key string) (string, error) {
	path := strings.TrimSpace(os.Getenv(key + "_FILE"))
	if path == "" {
		return os.Getenv(key), nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("config: %s_FILE: %w", key, err)
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}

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

// dataKey reads (or first creates) the 32-byte key <dataDir>/<name>.
func dataKey(dataDir, name string) ([]byte, error) {
	path := filepath.Join(dataDir, name)
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err = createKey(dataDir, path); err == nil {
			key, err = os.ReadFile(path)
		}
	}
	if errors.Is(err, os.ErrPermission) {
		return nil, fmt.Errorf("config: user %d can't use the data directory %s: give the directory to that user, or run Floox as the user that owns it: %w", os.Getuid(), dataDir, err)
	} else if err != nil {
		return nil, fmt.Errorf("config: %s: %w", name, err)
	}
	if len(key) != keySize {
		return nil, fmt.Errorf("config: secret key %s is %d bytes, want %d", path, len(key), keySize)
	}
	return key, nil
}

func createKey(dataDir, path string) error {
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(dataDir, ".secret-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err = temporary.Write(key); err != nil {
		temporary.Close()
		return err
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	// Publish a complete key without replacing another first-start process's key.
	if err = os.Link(temporary.Name(), path); errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

// LoadSealer returns a Sealer bound to the key at <dataDir>/secret.key,
// created on first use.
func LoadSealer(dataDir string) (*Sealer, error) {
	key, err := dataKey(dataDir, "secret.key")
	if err != nil {
		return nil, err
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
