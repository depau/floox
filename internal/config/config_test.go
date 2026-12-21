package config

import (
	"os"
	"path/filepath"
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
	if cfg.Listen != ":8080" || cfg.PublicURL != "http://localhost:8080" || cfg.DatabaseURL != "sqlite:///var/lib/floox/floox.db" || cfg.GatewayDatabase != "floox" || cfg.OnyxBaseURL != DefaultOnyxBaseURL || cfg.SecureCookies() || cfg.DexMode() {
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
