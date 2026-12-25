package config

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func cleanEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "FLOOX_") {
			t.Setenv(key, "")
		}
	}
}
func configured(t *testing.T) {
	t.Helper()
	cleanEnv(t)
	t.Setenv("FLOOX_PUBLIC_URL", "http://localhost:8080/")
	t.Setenv("FLOOX_OIDC_ISSUER", "http://localhost:5556/dex")
	t.Setenv("FLOOX_OIDC_CLIENT_ID", "floox")
	t.Setenv("FLOOX_OIDC_CLIENT_SECRET", "synthetic-secret")
}
func TestLoad(t *testing.T) {
	configured(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.PublicURL != "http://localhost:8080" || cfg.DatabaseURL != "sqlite:///var/lib/floox/floox.db" || cfg.OnyxBaseURL != DefaultOnyxBaseURL || cfg.SecureCookies() || cfg.DexMode() {
		t.Fatalf("unexpected defaults: %#v", cfg)
	}
	t.Setenv("FLOOX_DATA_DIR", "/tmp/floox")
	t.Setenv("FLOOX_OIDC_ADMIN_CLAIM", "groups")
	t.Setenv("FLOOX_OIDC_ADMIN_VALUES", " admins , owners ")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.OIDCAdminValues, ",") != "admins,owners" || cfg.DatabaseURL != "sqlite:///tmp/floox/floox.db" {
		t.Fatal("overrides not loaded")
	}
	t.Setenv("FLOOX_OIDC_REQUIRED_CLAIM", "groups")
	if _, err = Load(); err == nil || err.Error() != "config: FLOOX_OIDC_REQUIRED_VALUES is required when FLOOX_OIDC_REQUIRED_CLAIM is set" {
		t.Fatalf("required claim without values: %v", err)
	}
	t.Setenv("FLOOX_OIDC_REQUIRED_VALUES", "readers, ")
	if cfg, err = Load(); err != nil || strings.Join(cfg.OIDCRequiredValues, ",") != "readers" {
		t.Fatalf("required values not loaded: %v %v", cfg.OIDCRequiredValues, err)
	}
	for _, key := range []string{"FLOOX_PUBLIC_URL", "FLOOX_OIDC_ISSUER", "FLOOX_OIDC_CLIENT_ID", "FLOOX_OIDC_CLIENT_SECRET"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			if _, err := Load(); err == nil || err.Error() != "config: "+key+" is required" {
				t.Fatalf("got %v", err)
			}
		})
	}
	for _, address := range []string{"https://", "ftp://example.org", "http://example.org?bad=1"} {
		t.Setenv("FLOOX_PUBLIC_URL", address)
		if _, err := Load(); err == nil {
			t.Fatalf("accepted %q", address)
		}
	}
}
func TestLoadDatabasePassword(t *testing.T) {
	configured(t)
	const password = "p@ss/w:rd?#"
	t.Setenv("FLOOX_DATABASE_PASSWORD", password)
	if _, err := Load(); err == nil || err.Error() != "config: FLOOX_DATABASE_PASSWORD needs a postgres:// FLOOX_DATABASE_URL" {
		t.Fatalf("password with sqlite: %v", err)
	}
	t.Setenv("FLOOX_DATABASE_URL", "postgres://floox@db:5432/floox?sslmode=disable")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := u.User.Password(); got != password || u.User.Username() != "floox" || u.Host != "db:5432" {
		t.Fatalf("unexpected URL %q", cfg.DatabaseURL)
	}
}

func TestLoadS3(t *testing.T) {
	configured(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.S3Endpoint != "" || cfg.S3DownloadsRedirect {
		t.Fatalf("S3 should default to unset: %#v", cfg)
	}
	t.Setenv("FLOOX_S3_ENDPOINT", "s3.example.org:9000")
	if _, err := Load(); err == nil || err.Error() != "config: FLOOX_S3_BUCKET, FLOOX_S3_ACCESS_KEY and FLOOX_S3_SECRET_KEY are required when FLOOX_S3_ENDPOINT is set" {
		t.Fatalf("missing required S3 fields: %v", err)
	}
	t.Setenv("FLOOX_S3_BUCKET", "floox")
	t.Setenv("FLOOX_S3_ACCESS_KEY", "key")
	t.Setenv("FLOOX_S3_SECRET_KEY", "secret")
	t.Setenv("FLOOX_S3_REGION", "eu-central-1")
	t.Setenv("FLOOX_S3_PREFIX", "/prefix/")
	t.Setenv("FLOOX_S3_DOWNLOADS", "redirect")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.S3Bucket != "floox" || cfg.S3AccessKey != "key" || cfg.S3SecretKey != "secret" || cfg.S3Region != "eu-central-1" || cfg.S3Prefix != "prefix" || !cfg.S3DownloadsRedirect {
		t.Fatalf("S3 settings not loaded: %#v", cfg)
	}
	for key, typo := range map[string]string{"FLOOX_S3_DOWNLOADS": "redirects", "FLOOX_S3_BUCKET_LOOKUP": "virtual"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, typo)
			if _, err := Load(); err == nil {
				t.Fatalf("accepted %s=%s", key, typo)
			}
		})
	}
	// The secret can come from a file instead.
	t.Setenv("FLOOX_S3_SECRET_KEY", "")
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("file-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOOX_S3_SECRET_KEY_FILE", secretFile)
	if cfg, err = Load(); err != nil || cfg.S3SecretKey != "file-secret" {
		t.Fatalf("secret file not loaded: %q %v", cfg.S3SecretKey, err)
	}
}
func TestSealer(t *testing.T) {
	dir := t.TempDir()
	s, err := LoadSealer(dir)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.Seal([]byte("synthetic secret"))
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadSealer(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := reloaded.Open(sealed)
	if err != nil || string(raw) != "synthetic secret" {
		t.Fatalf("round trip: %q %v", raw, err)
	}
	info, err := os.Stat(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatal("key permissions")
	}
	other, err := LoadSealer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.Open(sealed); err == nil {
		t.Fatal("different key opened ciphertext")
	}
	for _, bad := range []string{"bad!", "AAAA", sealed[:len(sealed)-4] + "AAAA"} {
		if _, err = s.Open(bad); err == nil {
			t.Fatal("accepted invalid ciphertext")
		}
	}
}
func TestConcurrentFirstStart(t *testing.T) {
	dir := t.TempDir()
	const n = 8
	sealers := make([]*Sealer, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			var err error
			sealers[i], err = LoadSealer(dir)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	value, err := sealers[0].Seal([]byte("same key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sealers {
		if _, err = s.Open(value); err != nil {
			t.Error(err)
		}
	}
}

func TestCatalogues(t *testing.T) {
	list, err := catalogues([]string{"FLOOX_CATALOGUE_ZL_URL=http://localhost:8081/opds?key=k=1", "FLOOX_CATALOGUE_ZL_NAME= Z Library ",
		"FLOOX_CATALOGUE_MY_BOOKS_URL=https://books.test", "FLOOX_CATALOGUE_MY_BOOKS_USERNAME=u", "FLOOX_CATALOGUE_MY_BOOKS_PASSWORD=p",
		"FLOOX_CATALOGUE_UNUSED_URL=", "FLOOX_LISTEN=:1"})
	want := []Catalogue{{"env-my_books", "MY_BOOKS", "https://books.test", "u", "p"}, {"env-zl", "Z Library", "http://localhost:8081/opds?key=k=1", "", ""}}
	if err != nil || !slices.Equal(list, want) {
		t.Fatalf("%+v %v", list, err)
	}
	for variable, blamed := range map[string]string{
		"FLOOX_CATALOGUE_ZL_NAME=Books":                "FLOOX_CATALOGUE_ZL_URL",
		"FLOOX_CATALOGUE_ZL_URL=localhost:8081/secret": "FLOOX_CATALOGUE_ZL_URL",
		"FLOOX_CATALOGUE_ZL_URL=http://%zz/secret":     "FLOOX_CATALOGUE_ZL_URL",
		"FLOOX_CATALOGUE_ZL_URI=http://a.test/secret":  "FLOOX_CATALOGUE_ZL_URI",
		"FLOOX_CATALOGUE_URL=http://a.test/secret":     "FLOOX_CATALOGUE_URL",
	} {
		if _, err := catalogues([]string{variable}); err == nil || !strings.Contains(err.Error(), blamed) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", variable, err)
		}
	}
}

func TestLoadAllInOne(t *testing.T) {
	cleanEnv(t)
	dir := t.TempDir()
	t.Setenv("FLOOX_ALL_IN_ONE", "true")
	t.Setenv("FLOOX_DATA_DIR", dir)
	if _, err := Load(); err == nil || err.Error() != "config: FLOOX_PUBLIC_URL is required" {
		t.Fatalf("missing public URL: %v", err)
	}
	t.Setenv("FLOOX_PUBLIC_URL", "https://floox.example")
	first, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if first.OIDCIssuer != "https://floox.example/dex" || len(first.OIDCClientSecret) != 64 || !first.DexMode() {
		t.Fatalf("not set up for its own dex: %#v", first)
	}
	if again, err := Load(); err != nil || again.OIDCClientSecret != first.OIDCClientSecret {
		t.Fatalf("client secret changed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dir, "dex-client.key")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("client secret file: %v %v", info, err)
	}
	t.Run("external provider", func(t *testing.T) {
		t.Setenv("FLOOX_OIDC_ISSUER", "https://sso.example")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "FLOOX_OIDC_ISSUER") {
			t.Fatalf("external provider accepted: %v", err)
		}
	})
	t.Run("someone else's data directory", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can write anywhere")
		}
		t.Setenv("FLOOX_DATA_DIR", "/")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "can't use the data directory /:") {
			t.Fatalf("unwritable data directory: %v", err)
		}
	})
}

func TestLoadBootstrapPasswordFile(t *testing.T) {
	configured(t)
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(" spaces stay \n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOOX_BOOTSTRAP_ADMIN_PASSWORD_FILE", path)
	if cfg, err := Load(); err != nil || cfg.BootstrapAdminPassword != " spaces stay " {
		t.Fatalf("%q %v", cfg.BootstrapAdminPassword, err)
	}
}
